package search

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"obsidian-mcp/internal/filesystem"
)

func TestSearchFreshness(t *testing.T) {
	f := newFixture(t)

	empty := mustSearch(t, f, Options{Query: "apfel"})
	if len(empty.Results) != 0 || empty.TotalDocuments != 0 || empty.ScannedFiles != 0 {
		t.Fatalf("empty vault result = %+v", empty)
	}
	if empty.Results == nil {
		t.Error("Results must be an empty slice, not nil")
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"results":[]`) {
		t.Errorf("empty results must serialise as []: %s", raw)
	}

	// New file is found immediately, without any index refresh.
	if _, err := f.v.Create("neu.md", []byte("ein apfel"), filesystem.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	resp := mustSearch(t, f, Options{Query: "apfel"})
	doc := docByPath(t, resp, "neu.md")
	rev1 := doc.Revision

	// Changed file is found with the new content, old term disappears.
	rev, err := f.v.ExistingRevision("neu.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Update("neu.md", []byte("eine birne"), filesystem.UpdateOptions{ExpectRevision: rev}); err != nil {
		t.Fatal(err)
	}
	if resp := mustSearch(t, f, Options{Query: "apfel"}); len(resp.Results) != 0 {
		t.Errorf("stale content still found: %v", pathsOf(resp))
	}
	resp = mustSearch(t, f, Options{Query: "birne"})
	doc = docByPath(t, resp, "neu.md")
	if doc.Revision == rev1 {
		t.Error("revision was not updated")
	}
	current, err := f.v.ExistingRevision("neu.md")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Revision != current {
		t.Errorf("revision = %q, want current %q", doc.Revision, current)
	}

	// Append is picked up as well.
	resp = mustSearch(t, f, Options{Query: "birne"})
	if _, err := f.v.Append("neu.md", []byte(" und apfel"), filesystem.AppendOptions{ExpectRevision: resp.Results[0].Revision}); err != nil {
		t.Fatal(err)
	}
	both := mustSearch(t, f, Options{Query: "apfel birne", Mode: ModeAND})
	if !hasPath(both, "neu.md") {
		t.Errorf("appended content not found: %v", pathsOf(both))
	}

	// Rename changes the reported path, no stale entry remains.
	if _, err := f.v.Create("ordner/platzhalter.md", []byte("kein treffer"), filesystem.CreateOptions{CreateParents: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.Move("neu.md", "ordner/verschoben.md", filesystem.MoveOptions{}); err != nil {
		t.Fatal(err)
	}
	moved := mustSearch(t, f, Options{Query: "birne"})
	if got := pathsOf(moved); len(got) != 1 || got[0] != "ordner/verschoben.md" {
		t.Errorf("after move = %v", got)
	}

	// Deleted file disappears.
	if err := f.v.Delete("ordner/verschoben.md", filesystem.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if resp := mustSearch(t, f, Options{Query: "birne"}); len(resp.Results) != 0 {
		t.Errorf("deleted file still found: %v", pathsOf(resp))
	}
	if resp := mustSearch(t, f, Options{Query: "apfel"}); len(resp.Results) != 0 {
		t.Errorf("deleted file still found: %v", pathsOf(resp))
	}
}

func TestSearchSkippedFiles(t *testing.T) {
	f := newFixture(t)
	f.write("gut.md", "suchwort")
	f.write("kaputt.md", "suchwort \xff\xfe")
	f.write("binaer.md", "suchwort\x00mit nullbyte")
	f.write("gross.md", "suchwort "+strings.Repeat("x", 5000))

	resp := mustSearch(t, f, Options{Query: "suchwort", MaxFileBytes: 1000})
	if !hasPath(resp, "gut.md") {
		t.Errorf("good file missing: %v", pathsOf(resp))
	}
	if resp.ScannedFiles != 4 {
		t.Errorf("scanned files = %d, want 4", resp.ScannedFiles)
	}
	wants := map[string]string{
		"kaputt.md": SkipInvalidUTF8,
		"binaer.md": SkipBinary,
		"gross.md":  SkipTooLarge,
	}
	for path, reason := range wants {
		sk := skippedByPath(resp, path)
		if sk == nil {
			t.Errorf("missing skipped entry for %s (skipped: %+v)", path, resp.Skipped)
			continue
		}
		if sk.Reason != reason {
			t.Errorf("%s reason = %q, want %q (error: %s)", path, sk.Reason, reason, sk.Error)
		}
		if sk.Error == "" {
			t.Errorf("%s has empty error text", path)
		}
	}
	for _, r := range resp.Results {
		if r.Path != "gut.md" {
			t.Errorf("unexpected result %q", r.Path)
		}
	}
}

func TestSearchSkipsHiddenEntries(t *testing.T) {
	f := newFixture(t)
	f.write("sichtbar.md", "suchwort")
	f.write(".versteckt.md", "suchwort")
	f.write(".obsidian/konfig.md", "suchwort")
	f.write("ordner/.versteckt.md", "suchwort")
	f.write("ordner/sichtbar.md", "suchwort")
	f.write(".git/notiz.md", "suchwort")

	resp := mustSearch(t, f, Options{Query: "suchwort"})
	got := pathsOf(resp)
	want := []string{"ordner/sichtbar.md", "sichtbar.md"}
	if len(got) != len(want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("results = %v, want %v", got, want)
			break
		}
	}
	if resp.ScannedFiles != 2 {
		t.Errorf("scanned files = %d, want 2", resp.ScannedFiles)
	}
}

func TestSearchSkipsSymlinks(t *testing.T) {
	f := newFixture(t)
	f.write("echt.md", "suchwort im echten dokument")
	f.write("ordner/inhalt.md", "suchwort im unterordner")

	linkFile := filepath.Join(f.root, "link.md")
	if err := os.Symlink(filepath.Join(f.root, "echt.md"), linkFile); err != nil {
		t.Skipf("symlinks not available on this system: %v", err)
	}
	linkDir := filepath.Join(f.root, "linkordner")
	if err := os.Symlink(filepath.Join(f.root, "ordner"), linkDir); err != nil {
		t.Skipf("directory symlinks not available on this system: %v", err)
	}

	resp := mustSearch(t, f, Options{Query: "suchwort"})
	got := pathsOf(resp)
	want := []string{"echt.md", "ordner/inhalt.md"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("results = %v, want %v (symlinks must not be searched)", got, want)
	}
}

func TestSearchUnreadableFileIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file permission checks are not meaningful on this platform/user")
	}
	f := newFixture(t)
	f.write("lesbar.md", "suchwort")
	f.write("unlesbar.md", "suchwort")
	full := filepath.Join(f.root, "unlesbar.md")
	if err := os.Chmod(full, 0); err != nil {
		t.Skipf("cannot remove read permission: %v", err)
	}
	defer func() { _ = os.Chmod(full, 0o644) }()

	resp := mustSearch(t, f, Options{Query: "suchwort"})
	if !hasPath(resp, "lesbar.md") {
		t.Errorf("readable file missing")
	}
	sk := skippedByPath(resp, "unlesbar.md")
	if sk == nil || sk.Reason != SkipUnreadable {
		t.Errorf("skipped = %+v, want reason %q", resp.Skipped, SkipUnreadable)
	}
}

func TestSearchInvalidInput(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "inhalt")

	cases := []struct {
		name string
		opts Options
		want error
	}{
		{"empty query", Options{Query: ""}, ErrEmptyQuery},
		{"whitespace query", Options{Query: "  \t\n "}, ErrEmptyQuery},
		{"only empty quotes", Options{Query: `""`}, ErrEmptyQuery},
		{"unterminated quote", Options{Query: `"offen`}, ErrInvalidQuery},
		{"tag without name", Options{Query: "#"}, ErrInvalidQuery},
		{"tag only digits", Options{Query: "#123"}, ErrInvalidQuery},
		{"tag double slash", Options{Query: "#a//b"}, ErrInvalidQuery},
		{"tag trailing slash", Options{Query: "#a/"}, ErrInvalidQuery},
		{"tag with invalid char", Options{Query: "#a.b"}, ErrInvalidQuery},
		{"unknown mode", Options{Query: "x", Mode: "xor"}, ErrInvalidOption},
		{"unknown match type", Options{Query: "x", MatchTypes: []MatchType{"bogus"}}, ErrInvalidOption},
		{"negative max results", Options{Query: "x", MaxResults: -1}, ErrInvalidOption},
		{"negative matches per file", Options{Query: "x", MaxMatchesPerFile: -1}, ErrInvalidOption},
		{"negative snippet length", Options{Query: "x", SnippetLength: -1}, ErrInvalidOption},
		{"negative max file bytes", Options{Query: "x", MaxFileBytes: -1}, ErrInvalidOption},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Search(f.v, tc.opts)
			requireErrorIs(t, err, tc.want)
		})
	}

	_, err := Search(nil, Options{Query: "x"})
	requireErrorIs(t, err, ErrInvalidOption)

	// A single bad file never aborts the search, errors from options do.
	if resp, err := Search(f.v, Options{Query: "inhalt"}); err != nil || len(resp.Results) != 1 {
		t.Errorf("valid search: resp=%+v err=%v", resp, err)
	}
}

func TestSearchConcurrentUse(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 8; i++ {
		f.write(fmt.Sprintf("datei-%d.md", i), fmt.Sprintf("# Titel %d\n\nsuchwort alpha beta %d\n", i, i))
	}

	queries := []Options{
		{Query: "suchwort"},
		{Query: "alpha beta", Mode: ModeAND},
		{Query: "alpha gamma", Mode: ModeOR},
		{Query: "titel", MatchTypes: []MatchType{MatchHeading}},
		{Query: "suchwort", MaxResults: 3, SnippetLength: 30},
		{Query: "beta", CaseSensitive: true},
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				opts := queries[(id+i)%len(queries)]
				resp, err := Search(f.v, opts)
				if err != nil {
					errs <- fmt.Errorf("goroutine %d: %w", id, err)
					return
				}
				if resp.SearchID == "" {
					errs <- fmt.Errorf("goroutine %d: empty search id", id)
					return
				}
				if len(resp.Results) > opts.MaxResults && opts.MaxResults > 0 {
					errs <- fmt.Errorf("goroutine %d: %d results exceed limit %d", id, len(resp.Results), opts.MaxResults)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// Searchers run while another goroutine creates, changes, renames and deletes
// files. No search may fail or panic; vanished files are reported as skipped
// or simply not returned.
func TestSearchDuringConcurrentModification(t *testing.T) {
	f := newFixture(t)
	f.write("stabil.md", "suchwort stabiler inhalt")
	f.write("wechsel.md", "suchwort version eins")

	const rounds = 30
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writer. Write errors are intentionally ignored: the search must cope
	// with files changing or disappearing underneath it either way.
	wechsel := filepath.Join(f.root, "wechsel.md")
	temporaer := filepath.Join(f.root, "temporaer.md")
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(stop)
		for i := 0; i < rounds; i++ {
			_ = os.WriteFile(wechsel, []byte(fmt.Sprintf("suchwort version %d", i)), 0o644)
			_ = os.WriteFile(temporaer, []byte("suchwort"), 0o644)
			if i%2 == 0 {
				_ = os.Remove(temporaer)
			}
			if i%3 == 0 {
				_ = os.Remove(wechsel)
				_ = os.WriteFile(wechsel, []byte("wieder da suchwort"), 0o644)
			}
		}
	}()

	// Searchers
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				resp, err := Search(f.v, Options{Query: "suchwort", MaxMatchesPerFile: 5})
				if err != nil {
					t.Errorf("search during modification failed: %v", err)
					return
				}
				if !hasPath(resp, "stabil.md") {
					t.Errorf("stable file missing in results: %v", pathsOf(resp))
					return
				}
				for _, r := range resp.Results {
					if r.Revision == "" || len(r.Matches) == 0 {
						t.Errorf("incomplete result during modification: %+v", r)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
