package search

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"obsidian-mcp/internal/filesystem"
)

type fixture struct {
	t    *testing.T
	root string
	v    *filesystem.Vault
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	v, err := filesystem.Open(dir)
	if err != nil {
		t.Fatalf("filesystem.Open: %v", err)
	}
	return &fixture{t: t, root: v.Root(), v: v}
}

// write creates or replaces a file with raw content, bypassing the vault API.
// This is intentional: the search must work on the actual file contents.
func (f *fixture) write(rel string, content string) {
	f.t.Helper()
	full := filepath.Join(f.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", rel, err)
	}
}

func (f *fixture) remove(rel string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.root, filepath.FromSlash(rel))); err != nil {
		f.t.Fatalf("remove %s: %v", rel, err)
	}
}

func mustSearch(t *testing.T, f *fixture, opts Options) *Response {
	t.Helper()
	resp, err := Search(f.v, opts)
	if err != nil {
		t.Fatalf("Search(%+v): %v", opts, err)
	}
	return resp
}

func pathsOf(resp *Response) []string {
	out := make([]string, len(resp.Results))
	for i, r := range resp.Results {
		out[i] = r.Path
	}
	return out
}

func docByPath(t *testing.T, resp *Response, path string) *DocumentResult {
	t.Helper()
	for i := range resp.Results {
		if resp.Results[i].Path == path {
			return &resp.Results[i]
		}
	}
	t.Fatalf("result for %q not found (got %v)", path, pathsOf(resp))
	return nil
}

func hasPath(resp *Response, path string) bool {
	for _, r := range resp.Results {
		if r.Path == path {
			return true
		}
	}
	return false
}

func matchesOfType(doc DocumentResult, typ MatchType) []Match {
	var out []Match
	for _, m := range doc.Matches {
		if m.Type == typ {
			out = append(out, m)
		}
	}
	return out
}

func skippedByPath(resp *Response, path string) *SkippedFile {
	for i := range resp.Skipped {
		if resp.Skipped[i].Path == path {
			return &resp.Skipped[i]
		}
	}
	return nil
}

func requireErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}
