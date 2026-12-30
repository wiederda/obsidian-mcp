// Package mcp exposes the vault and search APIs of obsidian-mcp as Model
// Context Protocol (MCP) tools.
//
// The package is a thin adapter: every file operation is delegated to
// internal/filesystem and every search to internal/search. It contains no
// parallel file system or search logic and no protocol implementation of its
// own; protocol handling is provided by the official Go SDK
// (github.com/modelcontextprotocol/go-sdk).
//
// Tools are registered on an [sdk.Server] created by [NewServer]. The server
// is transport independent: the stdio command connects it to STDIN/STDOUT via
// [Serve], tests use the SDK's in-memory transports, and a later HTTP mode can
// attach the same server without changing the tools.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/core"
	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
)

// ServerInstructions is sent to clients during initialization. It explains
// the common rules of all tools in a compact form.
const ServerInstructions = "Local access to an Obsidian vault. All tool paths are relative " +
	"to the vault root (forward or backward slashes allowed) and can never leave the vault. " +
	"Read-only tools: vault_list, vault_tree, vault_read, vault_search, vault_status. " +
	"Modifying tools: vault_create, vault_update, vault_append, vault_move, vault_delete. " +
	"Use vault_status to inspect MCP, vault and SQLite availability when a tool reports VAULT_UNAVAILABLE or storage_error. " +
	"Use vault_search to find notes and vault_read to fetch content; keep the returned revision " +
	"and pass it as expect_revision to vault_update or vault_append to avoid overwriting concurrent changes. " +
	"Optionally record explicit feedback for a vault_search result with vault_feedback " +
	"(search_id, result_id, rating useful|not_useful|neutral, optional reason). Feedback is only " +
	"recorded when a client calls vault_feedback; it is never derived from reading files."

// Options configures NewServer.
type Options struct {
	// Version is reported as the MCP server implementation version. An empty
	// value uses core.Version.
	Version string
	// Logger receives server diagnostics such as recovered handler panics.
	// A nil logger discards diagnostics. In stdio mode the logger must write
	// to STDERR (or a log file), never to STDOUT.
	Logger *slog.Logger
	// Feedback enables the explicit feedback tool and the feedback-based
	// search relevance adjustment. When nil, vault_search works without
	// feedback and vault_feedback reports that feedback storage is
	// unavailable.
	Feedback *feedback.Service
	// Context controls the lifetime of the low-frequency availability
	// monitor. When non-nil, NewServer starts a background monitor that
	// rechecks the configured vault path and probes SQLite storage at
	// MonitorInterval. The CLI passes the process/session context so a
	// recovered vault becomes available again without a restart.
	Context context.Context
	// MonitorInterval overrides DefaultMonitorInterval for the availability
	// monitor. Non-positive values use the default.
	MonitorInterval time.Duration
}

// NewServer creates an MCP server that exposes the given vault as tools.
// The vault must not be nil; it is safe for concurrent use by the server.
func NewServer(vault *filesystem.Vault, opts Options) *sdk.Server {
	return newServer(vault, opts, nil)
}

// newServer is NewServer with an internal hook to adjust the tool state before
// the server starts. Production callers use NewServer and pass nil; tests use
// the hook to inject deterministic failures of the score lookup.
func newServer(vault *filesystem.Vault, opts Options, configure func(*tools)) *sdk.Server {
	if vault == nil {
		panic("mcp: vault must not be nil")
	}
	version := opts.Version
	if version == "" {
		version = core.Version
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	srv := sdk.NewServer(&sdk.Implementation{
		Name:        core.Name,
		Title:       "Obsidian Vault MCP Server",
		Description: "Local access to an Obsidian vault: list, read, search and modify notes inside the configured vault.",
		Version:     version,
	}, &sdk.ServerOptions{
		Instructions: ServerInstructions,
		Logger:       sdkLogger(logger),
		// Start without the SDK's legacy default logging capability; the
		// tools and resources capabilities are added automatically when
		// tools and the status resource are registered.
		Capabilities:       &sdk.ServerCapabilities{},
		SubscribeHandler:   subscribeStatusResource,
		UnsubscribeHandler: unsubscribeStatusResource,
	})

	t := &tools{
		vault:           vault,
		logger:          logger,
		feedback:        opts.Feedback,
		server:          srv,
		storageStatus:   &storageTracker{},
		monitorInterval: opts.MonitorInterval,
	}
	if t.feedback != nil {
		t.scoreForRevision = t.feedback.ScoreForRevision
	}
	if configure != nil {
		configure(t)
	}
	registerTools(srv, t)
	srv.AddResource(&sdk.Resource{
		URI:         StatusResourceURI,
		Name:        "status",
		Title:       "Server, vault and SQLite status",
		Description: "Machine-readable availability status of the MCP server, the configured vault and SQLite storage. Subscribe to this resource to receive resources/updated notifications when availability changes.",
		MIMEType:    "application/json",
	}, t.readStatusResource)

	statusSnapshots.Store(srv, t.statusSnapshot)
	vault.SetAvailabilityListener(t.onVaultAvailabilityChange)
	t.initStorageStatus()
	t.startMonitor(opts.Context)
	return srv
}

// Serve runs srv over newline-delimited JSON on stdin/stdout until ctx is
// cancelled or stdin reaches EOF (the client closed the connection). That is
// the MCP STDIO framing used by the SDK; STDOUT carries protocol messages
// only, diagnostics go through the logger configured in NewServer.
//
// A clean shutdown (stdin EOF, client disconnect or context cancellation)
// returns nil; only unexpected transport failures are returned as errors.
func Serve(ctx context.Context, srv *sdk.Server, stdin io.Reader, stdout io.Writer) error {
	var transport sdk.Transport
	if stdin == os.Stdin && stdout == os.Stdout {
		// A separate pipe lets cancellation close the transport even when
		// the OS input pipe is still held open by another process. Closing
		// os.Stdin itself can block on a pending Windows pipe read.
		reader, writer := io.Pipe()
		defer reader.Close()
		go func() {
			_, err := io.Copy(writer, stdin)
			_ = writer.CloseWithError(err)
		}()
		transport = &sdk.IOTransport{
			Reader: reader,
			Writer: nopWriteCloser{stdout},
		}
	} else {
		// Injected streams are used for tests and embedding.
		transport = &sdk.IOTransport{
			Reader: io.NopCloser(stdin),
			Writer: nopWriteCloser{stdout},
		}
	}
	err := srv.Run(ctx, transport)
	switch {
	case err == nil,
		errors.Is(err, context.Canceled),
		errors.Is(err, io.EOF),
		errors.Is(err, sdk.ErrConnectionClosed):
		return nil
	default:
		return err
	}
}

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }

type tools struct {
	vault           *filesystem.Vault
	logger          *slog.Logger
	feedback        *feedback.Service
	server          *sdk.Server
	storageStatus   *storageTracker
	monitorInterval time.Duration
	// monitorDone is closed when the availability monitor goroutine started
	// with Options.Context exits. It lets tests wait for a clean monitor
	// shutdown before removing test resources.
	monitorDone <-chan struct{}
	// scoreForRevision reads the feedback score after a feedback event was
	// stored. NewServer wires it to feedback.ScoreForRevision; the field lets
	// tests inject a deterministic score lookup failure.
	scoreForRevision func(path, contentHash string) (feedback.Score, error)
}

// registerTools adds all vault and search tools to srv. Every handler maps the
// tool input directly to one call of the internal API.
func registerTools(srv *sdk.Server, t *tools) {
	readOnly := func(title string) *sdk.ToolAnnotations {
		return &sdk.ToolAnnotations{
			Title:           title,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: boolPtr(false),
			OpenWorldHint:   boolPtr(false),
		}
	}
	modifying := func(title string, destructive, idempotent bool) *sdk.ToolAnnotations {
		return &sdk.ToolAnnotations{
			Title:           title,
			ReadOnlyHint:    false,
			IdempotentHint:  idempotent,
			DestructiveHint: boolPtr(destructive),
			OpenWorldHint:   boolPtr(false),
		}
	}

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_list",
		Description: "Read-only: list the direct children of a directory in the Obsidian vault. " +
			"Returns files, directories and symbolic links sorted by name. Symbolic links are reported " +
			"but never followed. Paths are relative to the vault root; omit path to list the vault root.",
		Annotations: readOnly("List vault directory"),
	}, recoverHandler(t.logger, t.list))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_tree",
		Description: "Read-only: show the directory tree below a directory in the Obsidian vault, " +
			"recursively up to max_depth. Symbolic links are listed but never followed. " +
			"Paths are relative to the vault root; omit path for the vault root.",
		Annotations: readOnly("Show vault tree"),
	}, recoverHandler(t.logger, t.tree))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_read",
		Description: "Read-only: read the UTF-8 text content of a file in the Obsidian vault and return " +
			"its revision (SHA-256 of the content). Fails for directories, binary files, files that are not " +
			"valid UTF-8 and files above the size limit. Pass the returned revision as expect_revision to " +
			"vault_update or vault_append to protect against concurrent changes.",
		Annotations: readOnly("Read vault file"),
	}, recoverHandler(t.logger, t.read))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_create",
		Description: "Modifies the vault: create a new UTF-8 text file inside the Obsidian vault. " +
			"Never overwrites an existing file unless overwrite is true; missing parent directories are " +
			"only created when create_parents is true. Returns the affected vault-relative path.",
		Annotations: modifying("Create vault file", false, false),
	}, recoverHandler(t.logger, t.create))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_update",
		Description: "Modifies the vault: replace the complete content of an existing UTF-8 text file " +
			"inside the Obsidian vault with new content. Does not create missing files. If expect_revision " +
			"is set, the update fails with code conflict when the file content no longer has that revision. " +
			"Returns the affected vault-relative path and the new revision.",
		Annotations: modifying("Update vault file", true, true),
	}, recoverHandler(t.logger, t.update))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_append",
		Description: "Modifies the vault: append UTF-8 text to the end of an existing text file inside " +
			"the Obsidian vault; the existing content is preserved. By default a newline is inserted first " +
			"if the file does not end with one (set ensure_newline to false to append byte for byte). " +
			"Does not create missing files. If expect_revision is set, the append fails with code conflict " +
			"when the file content no longer has that revision. Returns the affected vault-relative path.",
		Annotations: modifying("Append to vault file", false, false),
	}, recoverHandler(t.logger, t.appendContent))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_move",
		Description: "Modifies the vault: move or rename a file, directory or symbolic link inside the " +
			"Obsidian vault. Fails if the destination exists unless overwrite is true (files only); the " +
			"destination's parent directory must exist. Returns the new vault-relative path.",
		Annotations: modifying("Move vault entry", true, false),
	}, recoverHandler(t.logger, t.move))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_delete",
		Description: "Modifies the vault: delete a file, symbolic link or directory inside the Obsidian " +
			"vault. Deleting a directory requires recursive=true and then removes the directory and all of " +
			"its contents; without recursive a directory is refused. The vault root can never be deleted.",
		Annotations: modifying("Delete vault entry", true, false),
	}, recoverHandler(t.logger, t.delete))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_search",
		Description: "Read-only: local full-text search over the Markdown files (.md) in the Obsidian " +
			"vault. Searches file names, content, ATX headings and Obsidian tags. Terms are literal (no regex); " +
			"double quotes group a phrase; a term starting with '#' matches an Obsidian tag of exactly that " +
			"name. Returns documents ranked by relevance with snippets, line and column, section headings and " +
			"stable IDs. Every search reads the files directly, so changes are always visible.",
		Annotations: readOnly("Search vault"),
	}, recoverHandler(t.logger, t.search))

	sdk.AddTool(srv, &sdk.Tool{
		Name: "vault_feedback",
		Description: "Records explicit feedback: rate one result of a previous vault_search call. " +
			"search_id and result_id must come from the same search response; the server verifies that " +
			"the result belongs to that search and that the document still has the content revision it " +
			"had during the search. rating is useful, not_useful or neutral; reason is optional. " +
			"Every call stores a new immutable feedback event and never overwrites earlier ratings. " +
			"Feedback is used only as an additional relevance factor; it never removes documents from search results.",
		Annotations: modifying("Record search feedback", false, false),
	}, recoverHandler(t.logger, t.recordFeedback))

	sdk.AddTool(srv, &sdk.Tool{
		Name: StatusToolName,
		Description: "Read-only: report the current availability of the MCP server, the configured vault " +
			"and SQLite storage as machine-readable status JSON. The vault is checked on a low-frequency " +
			"background interval, so this call returns the cached state without touching the file system. " +
			"When a vault tool fails with code VAULT_UNAVAILABLE, the message and retryable flag are safe " +
			"to inspect; retry the operation later instead of assuming the file is missing.",
		Annotations: readOnly("Show server, vault and storage status"),
	}, recoverHandler(t.logger, t.statusTool))
}

func boolPtr(b bool) *bool { return &b }

// recoverHandler turns a panic inside a tool handler into an internal_error
// tool result, so a single failing call can never terminate the server.
func recoverHandler[In, Out any](logger *slog.Logger, h sdk.ToolHandlerFor[In, Out]) sdk.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *sdk.CallToolRequest, in In) (res *sdk.CallToolResult, out Out, err error) {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("tool handler panicked", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
				res = errorResult(codeInternal, "internal server error")
				var zero Out
				out = zero
				err = nil
			}
		}()
		return h(ctx, req, in)
	}
}
