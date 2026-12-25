package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"obsidian-mcp/internal/feedback"
	"obsidian-mcp/internal/filesystem"
)

// Status tool, resource and overall status values. The status JSON is exposed
// both through a read-only tool (works for clients that do not process
// notifications) and through an MCP resource that can be subscribed to for
// active updates.
const (
	StatusToolName       = "vault_status"
	StatusResourceURI    = "obsidian-mcp://status"
	statusOK             = "ok"
	statusDegraded       = "degraded"
	componentAvailable   = "available"
	componentUnavailable = "unavailable"

	statusVaultAvailableMessage   = "Configured vault is available."
	statusVaultUnavailableMessage = "Configured vault is currently unavailable."
	storageAvailableMessage       = "SQLite storage is available."
	storageUnavailableMessage     = "SQLite storage is currently unavailable."
	allAvailableMessage           = "MCP server, vault and SQLite storage are available."
)

// DefaultMonitorInterval is the low-frequency interval at which the periodic
// availability monitor probes the configured vault and SQLite storage. It is
// deliberately conservative so a slow or unreachable NAS is not hammered.
const DefaultMonitorInterval = 30 * time.Second

const storageProbeTimeout = 5 * time.Second

type statusComponents struct {
	MCP     string `json:"mcp"`
	Vault   string `json:"vault"`
	Storage string `json:"storage"`
}

type componentDetail struct {
	Available           bool       `json:"available"`
	LastCheck           *time.Time `json:"last_check"`
	LastSuccessfulCheck *time.Time `json:"last_successful_check"`
	LastStatusChange    *time.Time `json:"last_status_change"`
	Message             string     `json:"message"`
	Cause               string     `json:"cause,omitempty"`
}

// statusOutput is the machine-readable status returned by vault_status, the
// status resource and the local health endpoint. It never contains absolute
// filesystem paths or raw operating system error text.
type statusOutput struct {
	Status           string           `json:"status"`
	Components       statusComponents `json:"components"`
	Vault            componentDetail  `json:"vault"`
	Storage          componentDetail  `json:"storage"`
	LastStatusChange *time.Time       `json:"last_status_change"`
	Message          string           `json:"message"`
	Cause            string           `json:"cause,omitempty"`
	CheckedAt        *time.Time       `json:"checked_at"`
}

type statusInput struct{}

// statusSnapshots maps each sdk.Server created by NewServer to its cached
// status snapshot provider. The HTTP health endpoint is wired only with the
// SDK server, and the status must be readable without touching the file system.
var statusSnapshots sync.Map // map[*sdk.Server]func() statusOutput

func statusProvider(srv *sdk.Server) (func() statusOutput, bool) {
	if srv == nil {
		return nil, false
	}
	v, ok := statusSnapshots.Load(srv)
	if !ok {
		return nil, false
	}
	fn, ok := v.(func() statusOutput)
	return fn, ok
}

// storageTracker stores the last observed state of SQLite storage. It is
// independent of the vault state so a vault outage never implies a storage
// outage.
type storageTracker struct {
	mu          sync.Mutex
	available   bool
	initialized bool
	lastCheck   time.Time
	lastSuccess time.Time
	lastChange  time.Time
	message     string
	cause       string
}

func (s *storageTracker) set(available bool, cause string, now time.Time) (componentDetail, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := !s.initialized || s.available != available
	s.initialized = true
	s.available = available
	s.lastCheck = now
	if available {
		s.lastSuccess = now
		s.message = storageAvailableMessage
		s.cause = ""
	} else {
		if cause == "" {
			cause = "SQLite storage is not accessible"
		}
		s.message = storageUnavailableMessage
		s.cause = cause
	}
	if changed {
		s.lastChange = now
	}
	return s.detailLocked(), changed
}

func (s *storageTracker) snapshot() componentDetail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.detailLocked()
}

func (s *storageTracker) detailLocked() componentDetail {
	return componentDetail{
		Available:           s.available,
		LastCheck:           timePtr(s.lastCheck),
		LastSuccessfulCheck: timePtr(s.lastSuccess),
		LastStatusChange:    timePtr(s.lastChange),
		Message:             s.message,
		Cause:               s.cause,
	}
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	copied := t.UTC()
	return &copied
}

func (t *tools) initStorageStatus() {
	now := time.Now().UTC()
	if t.feedback == nil {
		t.storageStatus.set(false, "SQLite storage is not configured", now)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), storageProbeTimeout)
	defer cancel()
	if err := t.feedback.Ping(ctx); err != nil {
		t.logger.Warn("SQLite storage is not available at startup", "error", err)
		t.storageStatus.set(false, "SQLite storage is not accessible", now)
		return
	}
	t.storageStatus.set(true, "", now)
}

// refreshStorage probes SQLite storage and records availability changes. It
// returns whether the observed state changed. The probe is serialized through
// the periodic monitor, not performed for every tool request.
func (t *tools) refreshStorage(ctx context.Context) (componentDetail, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	cause := ""
	if t.feedback == nil {
		cause = "SQLite storage is not configured"
	} else {
		probeCtx, cancel := context.WithTimeout(ctx, storageProbeTimeout)
		defer cancel()
		if err := t.feedback.Ping(probeCtx); err != nil {
			if ctx.Err() != nil {
				// The monitor is shutting down; do not record the canceled
				// probe as a storage outage.
				return t.storageStatus.snapshot(), false
			}
			t.logger.Warn("SQLite storage probe failed", "error", err)
			cause = "SQLite storage is not accessible"
		}
	}
	detail, changed := t.storageStatus.set(cause == "", cause, now)
	if changed {
		t.logger.Info("SQLite storage availability changed", "available", detail.Available, "cause", detail.Cause)
	}
	return detail, changed
}

// markStorageUnavailable records a storage failure observed during a tool
// request without performing an additional probe. The periodic monitor clears
// the state again after a successful probe.
func (t *tools) markStorageUnavailable(cause string) {
	if t.feedback == nil {
		return
	}
	t.feedback.MarkUnavailable()
	detail, changed := t.storageStatus.set(false, cause, time.Now().UTC())
	if changed {
		t.logger.Warn("SQLite storage became unavailable", "cause", detail.Cause)
		t.notifyStatusChange("storage")
	}
}

// recordStorageFailure updates the cached storage state when a feedback
// operation failed because of the storage layer. Validation and vault errors
// are not storage failures.
func (t *tools) recordStorageFailure(err error) {
	if t.feedback == nil || err == nil {
		return
	}
	if errors.Is(err, filesystem.ErrUnavailable) ||
		errors.Is(err, filesystem.ErrInvalidPath) ||
		errors.Is(err, filesystem.ErrOutsideVault) ||
		errors.Is(err, filesystem.ErrNotFound) ||
		errors.Is(err, filesystem.ErrAlreadyExists) ||
		errors.Is(err, filesystem.ErrNotDirectory) ||
		errors.Is(err, filesystem.ErrIsDirectory) ||
		errors.Is(err, filesystem.ErrNotRegularFile) ||
		errors.Is(err, filesystem.ErrSymlink) ||
		errors.Is(err, filesystem.ErrBrokenLink) ||
		errors.Is(err, filesystem.ErrBinaryFile) ||
		errors.Is(err, filesystem.ErrNotText) ||
		errors.Is(err, filesystem.ErrTooLarge) ||
		errors.Is(err, filesystem.ErrConflict) ||
		errors.Is(err, filesystem.ErrTooManyEntries) ||
		errors.Is(err, filesystem.ErrInvalidOption) ||
		errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, fs.ErrInvalid) {
		return
	}
	if errors.Is(err, feedback.ErrInvalidRating) ||
		errors.Is(err, feedback.ErrReasonTooLong) ||
		errors.Is(err, feedback.ErrInvalidReason) ||
		errors.Is(err, feedback.ErrUnknownSearch) ||
		errors.Is(err, feedback.ErrUnknownResult) ||
		errors.Is(err, feedback.ErrResultMismatch) ||
		errors.Is(err, feedback.ErrDocumentMissing) ||
		errors.Is(err, feedback.ErrDocumentChanged) {
		return
	}
	t.markStorageUnavailable("SQLite storage is not accessible")
}

func (t *tools) startMonitor(ctx context.Context) {
	if ctx == nil {
		return
	}
	interval := t.monitorInterval
	if interval <= 0 {
		interval = DefaultMonitorInterval
	}
	done := make(chan struct{})
	t.monitorDone = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t.runAvailabilityProbe(ctx)
			}
		}
	}()
}

// runAvailabilityProbe checks the actual configured vault path again and
// probes SQLite storage. It runs only from the serialized periodic monitor.
func (t *tools) runAvailabilityProbe(ctx context.Context) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	// Check invokes the availability listener synchronously if the state
	// changed; the listener only logs and triggers an asynchronous
	// notification.
	t.vault.Check()
	if _, changed := t.refreshStorage(ctx); changed {
		t.notifyStatusChange("storage")
	}
}

func (t *tools) onVaultAvailabilityChange(a filesystem.Availability) {
	if a.Available {
		t.logger.Info("vault availability changed", "available", true)
	} else {
		t.logger.Warn("vault availability changed", "available", false, "cause", a.Cause)
	}
	t.notifyStatusChange("vault")
}

// notifyStatusChange sends a best-effort MCP resources/updated notification
// for the status resource to sessions that subscribed to it. Clients that do
// not subscribe are not assumed to process notifications; they can read the
// status through vault_status or the status resource at any time.
func (t *tools) notifyStatusChange(reason string) {
	srv := t.server
	if srv == nil {
		return
	}
	snapshot := t.statusSnapshot()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), storageProbeTimeout)
		defer cancel()
		if err := srv.ResourceUpdated(ctx, &sdk.ResourceUpdatedNotificationParams{URI: StatusResourceURI}); err != nil {
			t.logger.Debug("cannot send status resource update", "reason", reason, "error", err)
			return
		}
		t.logger.Debug("status change notification sent", "reason", reason, "status", snapshot.Status)
	}()
}

// statusSnapshot builds the current machine-readable status from the cached
// vault and storage availability state without touching the file system.
func (t *tools) statusSnapshot() statusOutput {
	va := t.vault.Status()
	st := t.storageStatus.snapshot()

	vaultState := componentUnavailable
	if va.Available {
		vaultState = componentAvailable
	}
	storageState := componentUnavailable
	if st.Available {
		storageState = componentAvailable
	}
	overall := statusOK
	if !va.Available || !st.Available {
		overall = statusDegraded
	}

	message := allAvailableMessage
	cause := ""
	switch {
	case !va.Available:
		message = statusVaultUnavailableMessage
		cause = va.Cause
		if cause == "" {
			cause = "configured vault path is not accessible"
		}
	case !st.Available:
		message = storageUnavailableMessage
		cause = st.Cause
	}

	lastChange := laterTime(va.LastChange, timeValue(st.LastStatusChange))
	checkedAt := laterTime(va.LastCheck, timeValue(st.LastCheck))

	vaultMessage := va.Message
	if vaultMessage == "" {
		if va.Available {
			vaultMessage = statusVaultAvailableMessage
		} else {
			vaultMessage = statusVaultUnavailableMessage
		}
	}

	return statusOutput{
		Status: overall,
		Components: statusComponents{
			MCP:     componentAvailable,
			Vault:   vaultState,
			Storage: storageState,
		},
		Vault: componentDetail{
			Available:           va.Available,
			LastCheck:           timePtr(va.LastCheck),
			LastSuccessfulCheck: timePtr(va.LastSuccess),
			LastStatusChange:    timePtr(va.LastChange),
			Message:             vaultMessage,
			Cause:               va.Cause,
		},
		Storage:          st,
		LastStatusChange: timePtr(lastChange),
		Message:          message,
		Cause:            cause,
		CheckedAt:        timePtr(checkedAt),
	}
}

func timeValue(p *time.Time) time.Time {
	if p == nil {
		return time.Time{}
	}
	return *p
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (t *tools) statusTool(_ context.Context, _ *sdk.CallToolRequest, _ statusInput) (*sdk.CallToolResult, statusOutput, error) {
	return nil, t.statusSnapshot(), nil
}

func (t *tools) readStatusResource(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
	if req == nil || req.Params == nil || req.Params.URI != StatusResourceURI {
		return nil, sdk.ResourceNotFoundError(StatusResourceURI)
	}
	data, err := json.Marshal(t.statusSnapshot())
	if err != nil {
		return nil, fmt.Errorf("cannot encode status: %w", err)
	}
	return &sdk.ReadResourceResult{
		Contents: []*sdk.ResourceContents{{
			URI:      StatusResourceURI,
			MIMEType: "application/json",
			Text:     string(data),
		}},
	}, nil
}

func subscribeStatusResource(_ context.Context, req *sdk.SubscribeRequest) error {
	if req == nil || req.Params == nil || req.Params.URI != StatusResourceURI {
		return errors.New("unknown resource URI")
	}
	return nil
}

func unsubscribeStatusResource(_ context.Context, req *sdk.UnsubscribeRequest) error {
	if req == nil || req.Params == nil || req.Params.URI != StatusResourceURI {
		return errors.New("unknown resource URI")
	}
	return nil
}
