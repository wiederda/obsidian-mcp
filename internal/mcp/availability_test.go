package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
	"obsidian-mcp/internal/storage"
)

const availabilityTestInterval = 25 * time.Millisecond

// newAvailabilityFixture creates an in-memory MCP session whose vault handle
// is bound to root via OpenConfigured (so a missing root is accepted as an
// unavailable vault) and whose availability monitor runs at interval.
func newAvailabilityFixture(t *testing.T, root string, interval time.Duration, clientOpts *sdk.ClientOptions) *fixture {
	t.Helper()
	vault, err := filesystem.OpenConfigured(root)
	if err != nil {
		t.Fatalf("filesystem.OpenConfigured(%q): %v", root, err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	fb := feedback.New(store)

	ctx, cancel := context.WithCancel(context.Background())
	var serverTools *tools
	server := newServer(vault, Options{
		Feedback:        fb,
		Context:         ctx,
		MonitorInterval: interval,
	}, func(t *tools) { serverTools = t })
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, serverTransport) }()

	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-availability-test", Version: "1.0.0"}, clientOpts)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		_ = store.Close()
		t.Fatalf("client.Connect: %v", err)
	}

	f := &fixture{t: t, root: root, vault: vault, store: store, feedback: fb, session: session, done: done, cancel: cancel}
	t.Cleanup(func() {
		session.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("server did not stop after session close")
		}
		waitForMonitorStop(t, serverTools)
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return f
}

// readStatus calls the vault_status tool and decodes its structured output
// without calling t.Fatal, so it can also be used from polling loops.
func readStatus(session *sdk.ClientSession) (statusOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: StatusToolName, Arguments: map[string]any{}})
	if err != nil {
		return statusOutput{}, err
	}
	if res == nil {
		return statusOutput{}, fmt.Errorf("vault_status returned no result")
	}
	if res.IsError {
		return statusOutput{}, fmt.Errorf("vault_status returned an error: %s", toolResultText(res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return statusOutput{}, fmt.Errorf("marshal vault_status output: %w", err)
	}
	var out statusOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return statusOutput{}, fmt.Errorf("decode vault_status output: %w", err)
	}
	return out, nil
}

func mustStatus(t *testing.T, session *sdk.ClientSession) statusOutput {
	t.Helper()
	st, err := readStatus(session)
	if err != nil {
		t.Fatalf("vault_status: %v", err)
	}
	return st
}

// callErrorDetail calls a tool and decodes the structured error payload.
func callErrorDetail(session *sdk.ClientSession, name string, args map[string]any) (toolError, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return toolError{}, err
	}
	if res == nil {
		return toolError{}, fmt.Errorf("tool %s returned no result", name)
	}
	if !res.IsError {
		return toolError{}, fmt.Errorf("tool %s succeeded, want error result", name)
	}
	var env toolErrorEnvelope
	if err := json.Unmarshal([]byte(toolResultText(res)), &env); err != nil {
		return toolError{}, fmt.Errorf("tool %s error is not structured JSON: %w (%q)", name, err, toolResultText(res))
	}
	return env.Error, nil
}

func waitForStatus(t *testing.T, session *sdk.ClientSession, wantStatus, wantVault string) statusOutput {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last statusOutput
	var lastErr error
	for time.Now().Before(deadline) {
		st, err := readStatus(session)
		if err == nil {
			last = st
			if st.Status == wantStatus && st.Components.Vault == wantVault {
				return st
			}
		} else {
			lastErr = err
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("status did not become status=%q vault=%q within timeout: last=%+v err=%v", wantStatus, wantVault, last, lastErr)
	return statusOutput{}
}

func assertVaultUnavailable(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) {
	t.Helper()
	got, err := callErrorDetail(session, name, args)
	if err != nil {
		t.Fatalf("%s during outage: %v", name, err)
	}
	if got.Code != codeVaultUnavailable {
		t.Errorf("%s error code = %q, want %q (message %q)", name, got.Code, codeVaultUnavailable, got.Message)
	}
	if got.Message != vaultUnavailableMessage {
		t.Errorf("%s error message = %q, want %q", name, got.Message, vaultUnavailableMessage)
	}
	if !got.Retryable {
		t.Errorf("%s error is not marked retryable: %+v", name, got)
	}
	for _, forbidden := range []string{"not found", "no such file", "empty"} {
		if strings.Contains(strings.ToLower(got.Message), forbidden) {
			t.Errorf("%s unavailable error must not look like %q: %q", name, forbidden, got.Message)
		}
	}
}

func TestVaultStatusToolAndResourceHealthy(t *testing.T) {
	f := newAvailabilityFixture(t, t.TempDir(), availabilityTestInterval, nil)

	st := mustStatus(t, f.session)
	if st.Status != statusOK || st.Components.MCP != componentAvailable ||
		st.Components.Vault != componentAvailable || st.Components.Storage != componentAvailable {
		t.Fatalf("healthy status = %+v, want ok with all components available", st)
	}
	if !st.Vault.Available || st.Vault.LastSuccessfulCheck == nil || st.Vault.Message == "" {
		t.Errorf("vault detail incomplete: %+v", st.Vault)
	}
	if !st.Storage.Available || st.Storage.LastSuccessfulCheck == nil || st.Storage.Message == "" {
		t.Errorf("storage detail incomplete: %+v", st.Storage)
	}
	if st.LastStatusChange == nil || st.CheckedAt == nil || st.Message == "" {
		t.Errorf("overall status incomplete: %+v", st)
	}

	resources, err := f.session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	foundResource := false
	for _, r := range resources.Resources {
		if r.URI == StatusResourceURI {
			foundResource = true
			if r.MIMEType != "application/json" {
				t.Errorf("status resource MIME type = %q, want application/json", r.MIMEType)
			}
		}
	}
	if !foundResource {
		t.Fatalf("status resource %q not listed: %+v", StatusResourceURI, resources.Resources)
	}
	resource, err := f.session.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: StatusResourceURI})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(resource.Contents) != 1 || resource.Contents[0].Text == "" {
		t.Fatalf("status resource contents = %+v, want one JSON text", resource.Contents)
	}
	var fromResource statusOutput
	if err := json.Unmarshal([]byte(resource.Contents[0].Text), &fromResource); err != nil {
		t.Fatalf("status resource is not valid JSON: %v (%s)", err, resource.Contents[0].Text)
	}
	if fromResource.Status != statusOK || fromResource.Components.Vault != componentAvailable {
		t.Errorf("status resource = %+v, want ok/available", fromResource)
	}
}

func TestStartupWithoutVaultIsDegradedAndRecoversAutomatically(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	f := newAvailabilityFixture(t, root, availabilityTestInterval, nil)

	st := mustStatus(t, f.session)
	if st.Status != statusDegraded || st.Components.MCP != componentAvailable ||
		st.Components.Vault != componentUnavailable || st.Components.Storage != componentAvailable {
		t.Fatalf("startup status without vault = %+v, want degraded with only vault unavailable", st)
	}
	if st.Message != statusVaultUnavailableMessage || st.Vault.Message != statusVaultUnavailableMessage {
		t.Errorf("status messages = %q / %q, want vault unavailable message", st.Message, st.Vault.Message)
	}
	if st.Vault.LastSuccessfulCheck != nil {
		t.Errorf("LastSuccessfulCheck = %v before vault was ever reachable, want nil", st.Vault.LastSuccessfulCheck)
	}
	if st.Vault.LastStatusChange == nil || st.Cause == "" {
		t.Errorf("degraded status lacks change/cause: %+v", st)
	}

	// Vault tools report structured unavailability (never empty results).
	assertVaultUnavailable(t, f.session, "vault_list", map[string]any{})
	assertVaultUnavailable(t, f.session, "vault_read", map[string]any{"path": "note.md"})
	assertVaultUnavailable(t, f.session, "vault_search", map[string]any{"query": "Suchwort"})
	assertVaultUnavailable(t, f.session, "vault_create", map[string]any{"path": "new.md", "content": "x"})

	// The vault directory appears later (for example the NAS mount completes).
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create vault directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n\nSuchwort\n"), 0o644); err != nil {
		t.Fatalf("write note: %v", err)
	}
	recovered := waitForStatus(t, f.session, statusOK, componentAvailable)
	if !recovered.Vault.Available || recovered.Vault.LastSuccessfulCheck == nil {
		t.Errorf("recovered status incomplete: %+v", recovered)
	}
	res := f.callOK("vault_read", map[string]any{"path": "note.md"})
	read := decodeStructured[struct {
		Content string `json:"content"`
	}](t, res)
	if read.Content != "# Note\n\nSuchwort\n" {
		t.Errorf("vault_read after recovery = %q", read.Content)
	}
	res = f.callOK("vault_search", map[string]any{"query": "Suchwort"})
	found := decodeStructured[struct {
		Results []struct {
			Path string `json:"path"`
		} `json:"results"`
	}](t, res)
	if len(found.Results) != 1 || found.Results[0].Path != "note.md" {
		t.Errorf("vault_search after recovery = %+v, want note.md", found)
	}
	f.callOK("vault_create", map[string]any{"path": "created.md", "content": "created"})
	if _, err := os.Stat(filepath.Join(root, "created.md")); err != nil {
		t.Errorf("vault_create after recovery did not write into the configured vault: %v", err)
	}
}

func TestVaultOutageDuringSessionRejectsAllToolsAndRecovers(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "vault")
	away := filepath.Join(parent, "vault.nas")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n\nSuchwort\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newAvailabilityFixture(t, root, availabilityTestInterval, nil)

	// Create a recorded search while the vault is healthy so vault_feedback
	// has a valid server-side result to validate during the outage.
	res := f.callOK("vault_search", map[string]any{"query": "Suchwort"})
	found := decodeStructured[struct {
		SearchID string `json:"search_id"`
		Results  []struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"results"`
	}](t, res)
	if found.SearchID == "" || len(found.Results) != 1 {
		t.Fatalf("initial search = %+v, want one result with search_id", found)
	}

	// Simulate an unmounted NAS with a local directory at the mountpoint.
	if err := os.Rename(root, away); err != nil {
		t.Fatalf("move vault away: %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create local placeholder directory: %v", err)
	}

	// The first operation detects the outage; the session and server stay up.
	assertVaultUnavailable(t, f.session, "vault_list", map[string]any{})
	st := mustStatus(t, f.session)
	if st.Status != statusDegraded || st.Components.MCP != componentAvailable ||
		st.Components.Vault != componentUnavailable || st.Components.Storage != componentAvailable {
		t.Fatalf("status during outage = %+v, want degraded with vault unavailable and storage available", st)
	}
	if st.Vault.LastSuccessfulCheck == nil {
		t.Errorf("last successful vault check was lost during outage: %+v", st.Vault)
	}
	if st.Vault.LastStatusChange == nil || st.Vault.Cause == "" {
		t.Errorf("outage status lacks change/cause: %+v", st.Vault)
	}

	// Every vault tool fails with the same structured retryable error.
	toolCases := []struct {
		name string
		args map[string]any
	}{
		{"vault_list", map[string]any{}},
		{"vault_tree", map[string]any{"path": ""}},
		{"vault_read", map[string]any{"path": "note.md"}},
		{"vault_search", map[string]any{"query": "Suchwort"}},
		{"vault_create", map[string]any{"path": "new.md", "content": "written"}},
		{"vault_update", map[string]any{"path": "note.md", "content": "changed"}},
		{"vault_append", map[string]any{"path": "note.md", "content": "appended"}},
		{"vault_move", map[string]any{"from": "note.md", "to": "moved.md"}},
		{"vault_delete", map[string]any{"path": "note.md"}},
	}
	for _, tc := range toolCases {
		assertVaultUnavailable(t, f.session, tc.name, tc.args)
	}

	// Feedback validates the search result in SQLite first and then reaches
	// the unavailable vault revision check: SQLite is still available and the
	// error is reported as vault unavailability, not as storage failure.
	assertVaultUnavailable(t, f.session, "vault_feedback", map[string]any{
		"search_id": found.SearchID,
		"result_id": found.Results[0].ID,
		"rating":    "useful",
	})
	if st := mustStatus(t, f.session); st.Components.Storage != componentAvailable {
		t.Errorf("storage became unavailable during vault outage: %+v", st.Storage)
	}

	// Nothing was written or created in the local placeholder directory.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read placeholder directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("local placeholder directory was modified during outage: %v", entries)
	}

	// Restoring the real vault makes the same session usable again without
	// restarting the server.
	if err := os.Remove(root); err != nil {
		t.Fatalf("remove placeholder: %v", err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatalf("restore vault: %v", err)
	}
	recovered := waitForStatus(t, f.session, statusOK, componentAvailable)
	if recovered.Vault.LastSuccessfulCheck == nil || recovered.Vault.Cause != "" {
		t.Errorf("recovered vault detail = %+v, want success and empty cause", recovered.Vault)
	}
	res = f.callOK("vault_read", map[string]any{"path": "note.md"})
	read := decodeStructured[struct {
		Content string `json:"content"`
	}](t, res)
	if read.Content != "# Note\n\nSuchwort\n" {
		t.Errorf("vault_read after recovery = %q, want original content", read.Content)
	}
	res = f.callOK("vault_search", map[string]any{"query": "Suchwort"})
	afterRecovery := decodeStructured[struct {
		SearchID string `json:"search_id"`
		Results  []struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"results"`
	}](t, res)
	if len(afterRecovery.Results) != 1 || afterRecovery.Results[0].Path != "note.md" {
		t.Errorf("vault_search after recovery = %+v, want note.md", afterRecovery)
	}
	f.callOK("vault_create", map[string]any{"path": "after-recovery.md", "content": "ok"})
	if _, err := os.Stat(filepath.Join(root, "after-recovery.md")); err != nil {
		t.Errorf("write after recovery failed: %v", err)
	}
}

func TestStatusResourceSubscriptionReceivesVaultChanges(t *testing.T) {
	updates := make(chan string, 16)
	clientOpts := &sdk.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *sdk.ResourceUpdatedNotificationRequest) {
			if req != nil && req.Params != nil {
				updates <- req.Params.URI
			}
		},
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "vault")
	away := filepath.Join(parent, "vault.nas")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newAvailabilityFixture(t, root, availabilityTestInterval, clientOpts)
	ctx := context.Background()
	if err := f.session.Subscribe(ctx, &sdk.SubscribeParams{URI: StatusResourceURI}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	waitUpdate := func() {
		t.Helper()
		select {
		case uri := <-updates:
			if uri != StatusResourceURI {
				t.Errorf("status update URI = %q, want %q", uri, StatusResourceURI)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no resources/updated notification for the status resource")
		}
	}

	// Outage notification.
	if err := os.Rename(root, away); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	waitUpdate()
	st := mustStatus(t, f.session)
	if st.Status != statusDegraded || st.Components.Vault != componentUnavailable {
		t.Fatalf("status after outage notification = %+v, want degraded vault unavailable", st)
	}
	resource, err := f.session.ReadResource(ctx, &sdk.ReadResourceParams{URI: StatusResourceURI})
	if err != nil {
		t.Fatalf("ReadResource after outage: %v", err)
	}
	var fromResource statusOutput
	if err := json.Unmarshal([]byte(resource.Contents[0].Text), &fromResource); err != nil {
		t.Fatalf("parse status resource: %v", err)
	}
	if fromResource.Status != statusDegraded || fromResource.Components.Vault != componentUnavailable {
		t.Errorf("status resource after outage = %+v, want degraded/vault unavailable", fromResource)
	}

	// Recovery notification.
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatal(err)
	}
	waitUpdate()
	if st := mustStatus(t, f.session); st.Status != statusOK || st.Components.Vault != componentAvailable {
		t.Fatalf("status after recovery notification = %+v, want ok/vault available", st)
	}

	// After Unsubscribe no further notifications are delivered, but the
	// status remains readable through vault_status.
	if err := f.session.Unsubscribe(ctx, &sdk.UnsubscribeParams{URI: StatusResourceURI}); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}
	for {
		select {
		case <-updates:
			continue
		default:
		}
		break
	}
	if err := os.Rename(root, away); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	st = waitForStatus(t, f.session, statusDegraded, componentUnavailable)
	select {
	case uri := <-updates:
		t.Errorf("received notification %q after Unsubscribe", uri)
	case <-time.After(150 * time.Millisecond):
	}
	if st.Components.Storage != componentAvailable {
		t.Errorf("storage status during vault outage = %+v, want available", st.Storage)
	}
}

func TestSQLiteAvailabilityIsTrackedSeparately(t *testing.T) {
	f := newAvailabilityFixture(t, t.TempDir(), availabilityTestInterval, nil)
	if err := os.WriteFile(filepath.Join(f.root, "note.md"), []byte("# Note\n\nSuchwort\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := f.callOK("vault_search", map[string]any{"query": "Suchwort"})
	found := decodeStructured[struct {
		SearchID string `json:"search_id"`
		Results  []struct {
			ID string `json:"id"`
		} `json:"results"`
	}](t, res)

	// Closing the database makes SQLite operations fail. The next tool call
	// records the observed storage failure without a per-request probe, while
	// the vault stays available and search still works without feedback.
	if err := f.store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	res = f.callOK("vault_search", map[string]any{"query": "Suchwort"})
	stillFound := decodeStructured[struct {
		Results []struct {
			Path string `json:"path"`
		} `json:"results"`
	}](t, res)
	if len(stillFound.Results) != 1 || stillFound.Results[0].Path != "note.md" {
		t.Errorf("search with unavailable feedback storage = %+v, want normal result", stillFound)
	}
	st := mustStatus(t, f.session)
	if st.Status != statusDegraded || st.Components.MCP != componentAvailable ||
		st.Components.Vault != componentAvailable || st.Components.Storage != componentUnavailable {
		t.Fatalf("status with closed SQLite = %+v, want degraded with only storage unavailable", st)
	}
	if st.Message != storageUnavailableMessage || st.Storage.Message != storageUnavailableMessage || st.Storage.Cause == "" {
		t.Errorf("storage unavailable status detail = %+v / %+v", st, st.Storage)
	}

	// The vault still works while storage is unavailable.
	if _, err := os.Stat(filepath.Join(f.root, "note.md")); err != nil {
		t.Fatalf("vault file vanished: %v", err)
	}
	f.callOK("vault_read", map[string]any{"path": "note.md"})

	// Feedback submission reports a retryable storage_error, distinct from
	// VAULT_UNAVAILABLE and from validation errors.
	res = f.callTool("vault_feedback", map[string]any{
		"search_id": found.SearchID,
		"result_id": found.Results[0].ID,
		"rating":    "useful",
	})
	if !res.IsError {
		t.Fatal("vault_feedback with closed SQLite succeeded, want storage_error")
	}
	var env toolErrorEnvelope
	if err := json.Unmarshal([]byte(toolResultText(res)), &env); err != nil {
		t.Fatalf("vault_feedback error is not structured JSON: %v", err)
	}
	if env.Error.Code != codeFeedbackStorage || !env.Error.Retryable {
		t.Errorf("vault_feedback storage error = %+v, want retryable %s", env.Error, codeFeedbackStorage)
	}
}

// TestStorageMonitorRecovery verifies that the periodic storage probe clears
// a cached storage outage again after a successful Ping.
func TestStorageMonitorRecovery(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "feedback.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	fb := feedback.New(store)
	tools := &tools{
		logger:        slog.New(slog.DiscardHandler),
		feedback:      fb,
		storageStatus: &storageTracker{},
	}
	ctx := context.Background()
	tools.initStorageStatus()
	if !tools.storageStatus.snapshot().Available {
		t.Fatal("storage not available after successful startup probe")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	if detail, changed := tools.refreshStorage(ctx); !changed || detail.Available {
		t.Fatalf("refreshStorage after close = %+v changed=%v, want unavailable transition", detail, changed)
	}
	// Simulate the underlying storage becoming usable again (for example a
	// transient lock or I/O error clearing) with a freshly opened handle to
	// the same database path.
	reopened, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open after close: %v", err)
	}
	defer reopened.Close()
	tools.feedback = feedback.New(reopened)
	if detail, changed := tools.refreshStorage(ctx); !changed || !detail.Available {
		t.Fatalf("refreshStorage after recovery = %+v changed=%v, want available", detail, changed)
	}
}

// httpAvailabilityServer hosts the MCP HTTP handler around a server whose
// vault root is bound with OpenConfigured and whose monitor runs at interval.
type httpAvailabilityServer struct {
	root   string
	vault  *filesystem.Vault
	store  *storage.DB
	ts     *httptest.Server
	cancel context.CancelFunc
}

func newHTTPAvailabilityServer(t *testing.T, root string, interval time.Duration) *httpAvailabilityServer {
	t.Helper()
	vault, err := filesystem.OpenConfigured(root)
	if err != nil {
		t.Fatalf("filesystem.OpenConfigured: %v", err)
	}
	store, err := storage.Open(filepath.Join(t.TempDir(), "feedback.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var serverTools *tools
	srv := newServer(vault, Options{
		Feedback:        feedback.New(store),
		Context:         ctx,
		MonitorInterval: interval,
	}, func(t *tools) { serverTools = t })
	handler, err := NewHTTPHandler(srv, HTTPOptions{})
	if err != nil {
		cancel()
		_ = store.Close()
		t.Fatalf("NewHTTPHandler: %v", err)
	}
	ts := httptest.NewServer(handler)
	h := &httpAvailabilityServer{root: root, vault: vault, store: store, ts: ts, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		waitForMonitorStop(t, serverTools)
		ts.Close()
		if err := store.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return h
}

func (h *httpAvailabilityServer) connect(t *testing.T, clientOpts *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	client := sdk.NewClient(&sdk.Implementation{Name: "obsidian-mcp-http-availability-test", Version: "1.0.0"}, clientOpts)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   h.ts.URL + DefaultHTTPPath,
		HTTPClient: h.ts.Client(),
	}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect over Streamable HTTP: %v", err)
	}
	t.Cleanup(func() {
		session.Close()
		cancel()
	})
	return session
}

func healthJSON(t *testing.T, url string, method string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("new health request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("health request: %v", err)
	}
	defer resp.Body.Close()
	var body []byte
	if method != http.MethodHead {
		var err error
		body, err = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			t.Fatalf("read health response: %v", err)
		}
	}
	return resp.StatusCode, body, resp.Header.Clone()
}

func waitForHealth(t *testing.T, url string, wantStatus string) (statusOutput, []byte) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last statusOutput
	var lastBody []byte
	for time.Now().Before(deadline) {
		code, body, _ := healthJSON(t, url, http.MethodGet)
		if code == http.StatusOK {
			var st statusOutput
			if err := json.Unmarshal(body, &st); err == nil {
				last, lastBody = st, body
				if st.Status == wantStatus {
					return st, body
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("health status did not become %q: last=%+v body=%s", wantStatus, last, lastBody)
	return statusOutput{}, nil
}

func TestHTTPHealthAndConcurrentClientsDuringVaultOutage(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "vault")
	away := filepath.Join(parent, "vault.nas")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.md"), []byte("# Note\n\nSuchwort\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHTTPAvailabilityServer(t, root, availabilityTestInterval)
	healthURL := h.ts.URL + "/healthz"

	code, body, header := healthJSON(t, healthURL, http.MethodGet)
	if code != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "application/json") {
		t.Fatalf("healthy /healthz = %d %q %q", code, header.Get("Content-Type"), body)
	}
	var st statusOutput
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("healthy /healthz is not JSON: %v (%s)", err, body)
	}
	if st.Status != statusOK || st.Components.MCP != componentAvailable ||
		st.Components.Vault != componentAvailable || st.Components.Storage != componentAvailable {
		t.Fatalf("healthy /healthz = %+v, want ok/all available", st)
	}
	headCode, headBody, _ := healthJSON(t, healthURL, http.MethodHead)
	if headCode != http.StatusOK || len(headBody) != 0 {
		t.Errorf("HEAD /healthz = %d body %q, want 200 with empty body", headCode, headBody)
	}

	// Keep four concurrent HTTP MCP sessions open across the outage.
	sessions := make([]*sdk.ClientSession, 4)
	for i := range sessions {
		sessions[i] = h.connect(t, nil)
	}

	if err := os.Rename(root, away); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	degraded, body := waitForHealth(t, healthURL, statusDegraded)
	if degraded.Components.MCP != componentAvailable || degraded.Components.Vault != componentUnavailable ||
		degraded.Components.Storage != componentAvailable {
		t.Fatalf("degraded /healthz = %+v, want mcp available, vault unavailable, storage available", degraded)
	}
	if !strings.Contains(string(body), "last_successful_check") {
		t.Errorf("degraded /healthz body lacks last_successful_check: %s", body)
	}
	headCode, headBody, _ = healthJSON(t, healthURL, http.MethodHead)
	if headCode != http.StatusOK || len(headBody) != 0 {
		t.Errorf("HEAD /healthz degraded = %d body %q, want 200 with empty body", headCode, headBody)
	}

	// Concurrent clients keep their sessions and receive consistent errors
	// or cached status without blocking on the missing vault.
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i, session := range sessions {
		wg.Add(1)
		go func(i int, session *sdk.ClientSession) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for j := 0; j < 10; j++ {
				switch j % 4 {
				case 0:
					res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "vault_search", Arguments: map[string]any{"query": "Suchwort"}})
					if err != nil {
						errCh <- fmt.Errorf("session %d search transport error: %w", i, err)
						continue
					}
					var env toolErrorEnvelope
					if !res.IsError || json.Unmarshal([]byte(toolResultText(res)), &env) != nil ||
						env.Error.Code != codeVaultUnavailable || !env.Error.Retryable {
						errCh <- fmt.Errorf("session %d search during outage = isError:%v text:%s", i, res.IsError, toolResultText(res))
					}
				case 1:
					st, err := readStatus(session)
					if err != nil {
						errCh <- fmt.Errorf("session %d status: %w", i, err)
						continue
					}
					if st.Status != statusDegraded || st.Components.Storage != componentAvailable {
						errCh <- fmt.Errorf("session %d status during outage = %+v", i, st)
					}
				case 2:
					res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "vault_create", Arguments: map[string]any{"path": fmt.Sprintf("client-%d-%d.md", i, j), "content": "x"}})
					if err != nil {
						errCh <- fmt.Errorf("session %d create transport error: %w", i, err)
						continue
					}
					if !res.IsError {
						errCh <- fmt.Errorf("session %d create during outage succeeded", i)
					}
				case 3:
					if _, err := session.ListTools(ctx, nil); err != nil {
						errCh <- fmt.Errorf("session %d ListTools during outage: %w", i, err)
					}
				}
			}
		}(i, session)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	// The local placeholder directory must still be empty.
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("placeholder directory after concurrent calls = %v, %v; want empty", entries, err)
	}

	// A new MCP session can still connect during the outage and query status.
	late := h.connect(t, nil)
	lateStatus, err := readStatus(late)
	if err != nil {
		t.Fatalf("late session vault_status: %v", err)
	}
	if lateStatus.Status != statusDegraded || lateStatus.Components.Vault != componentUnavailable {
		t.Errorf("late session status = %+v, want degraded/vault unavailable", lateStatus)
	}
	late.Close()

	// Restore the vault. All original sessions remain usable and /healthz
	// returns to ok without restarting the server.
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatal(err)
	}
	waitForHealth(t, healthURL, statusOK)
	for i, session := range sessions {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "vault_read", Arguments: map[string]any{"path": "note.md"}})
		cancel()
		if err != nil || res == nil || res.IsError {
			t.Errorf("session %d vault_read after recovery: res=%v err=%v", i, res, err)
		}
	}
}
