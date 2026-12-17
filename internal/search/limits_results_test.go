package search

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"obsidian-mcp/internal/filesystem"
)

func TestSearchFolderRestriction(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "suchwort")
	f.write("ordner/b.md", "suchwort")
	f.write("ordner/unter/c.md", "suchwort")
	f.write("anderer/d.md", "suchwort")

	cases := []struct {
		folder string
		want   []string
	}{
		{"", []string{"a.md", "anderer/d.md", "ordner/b.md", "ordner/unter/c.md"}},
		{"ordner", []string{"ordner/b.md", "ordner/unter/c.md"}},
		{"ordner/unter", []string{"ordner/unter/c.md"}},
	}
	for _, tc := range cases {
		resp := mustSearch(t, f, Options{Query: "suchwort", Folder: tc.folder})
		got := pathsOf(resp)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("folder %q: results = %v, want %v", tc.folder, got, tc.want)
		}
	}

	_, err := Search(f.v, Options{Query: "suchwort", Folder: "gibt-es-nicht"})
	requireErrorIs(t, err, filesystem.ErrNotFound)

	_, err = Search(f.v, Options{Query: "suchwort", Folder: "a.md"})
	requireErrorIs(t, err, filesystem.ErrNotDirectory)

	_, err = Search(f.v, Options{Query: "suchwort", Folder: "../anderer"})
	if !errors.Is(err, filesystem.ErrOutsideVault) && !errors.Is(err, filesystem.ErrInvalidPath) {
		t.Errorf("traversal folder error = %v, want vault path error", err)
	}

	_, err = Search(f.v, Options{Query: "suchwort", Folder: "/absolut"})
	if !errors.Is(err, filesystem.ErrOutsideVault) && !errors.Is(err, filesystem.ErrInvalidPath) {
		t.Errorf("absolute folder error = %v, want vault path error", err)
	}
}

func TestSearchMaxResults(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 10; i++ {
		f.write(fmt.Sprintf("datei-%02d.md", i), "suchwort")
	}

	resp := mustSearch(t, f, Options{Query: "suchwort", MaxResults: 3})
	if len(resp.Results) != 3 {
		t.Fatalf("results = %d, want 3", len(resp.Results))
	}
	if resp.TotalDocuments != 10 {
		t.Errorf("total documents = %d, want 10", resp.TotalDocuments)
	}
	if !resp.Truncated {
		t.Error("truncated = false, want true")
	}
	if got := pathsOf(resp); !reflect.DeepEqual(got, []string{"datei-00.md", "datei-01.md", "datei-02.md"}) {
		t.Errorf("results = %v", got)
	}

	all := mustSearch(t, f, Options{Query: "suchwort", MaxResults: 50})
	if len(all.Results) != 10 || all.TotalDocuments != 10 || all.Truncated {
		t.Errorf("unlimited: results=%d total=%d truncated=%v", len(all.Results), all.TotalDocuments, all.Truncated)
	}
}

func TestSearchMaxMatchesPerFile(t *testing.T) {
	f := newFixture(t)
	var b strings.Builder
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&b, "Zeile %d mit suchwort.\n", i)
	}
	f.write("viele.md", b.String())

	resp := mustSearch(t, f, Options{Query: "suchwort", MaxMatchesPerFile: 2})
	doc := docByPath(t, resp, "viele.md")
	if len(doc.Matches) != 2 || doc.TotalMatches != 5 {
		t.Fatalf("matches = %d, total = %d, want 2 / 5", len(doc.Matches), doc.TotalMatches)
	}
	if doc.Matches[0].Line != 1 || doc.Matches[1].Line != 2 {
		t.Errorf("kept lines = %d, %d, want 1, 2", doc.Matches[0].Line, doc.Matches[1].Line)
	}

	all := mustSearch(t, f, Options{Query: "suchwort", MaxMatchesPerFile: 100})
	if got := len(docByPath(t, all, "viele.md").Matches); got != 5 {
		t.Errorf("matches = %d, want 5", got)
	}
}

func TestSearchSnippets(t *testing.T) {
	f := newFixture(t)
	line := strings.Repeat("x", 100) + " SuchWort " + strings.Repeat("y", 100)
	f.write("lang.md", line+"\n")
	f.write("mehrfach.md", "suchwort am Anfang und nochmal suchwort am Ende.\n")

	t.Run("bounded length keeps term context and spelling", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "suchwort", SnippetLength: 40})
		doc := docByPath(t, resp, "lang.md")
		m := doc.Matches[0]
		if m.Column != 102 || m.Line != 1 {
			t.Errorf("position = line %d col %d, want line 1 col 102", m.Line, m.Column)
		}
		if n := utf8.RuneCountInString(m.Snippet); n > 40 {
			t.Errorf("snippet has %d runes, want <= 40: %q", n, m.Snippet)
		}
		if !strings.Contains(m.Snippet, "SuchWort") {
			t.Errorf("snippet lost the original spelling: %q", m.Snippet)
		}
		if !strings.HasPrefix(m.Snippet, "…") || !strings.HasSuffix(m.Snippet, "…") {
			t.Errorf("truncated snippet should be marked: %q", m.Snippet)
		}
	})

	t.Run("term fills snippet", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "suchwort", SnippetLength: 10})
		doc := docByPath(t, resp, "lang.md")
		if got := doc.Matches[0].Snippet; got != "SuchWort" {
			t.Errorf("snippet = %q, want %q", got, "SuchWort")
		}
	})

	t.Run("large snippet limit returns full line", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "suchwort", SnippetLength: 1000})
		doc := docByPath(t, resp, "lang.md")
		if got := doc.Matches[0].Snippet; got != line {
			t.Errorf("snippet changed: %q", got)
		}
	})

	t.Run("multiple occurrences get separate snippets", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "suchwort", SnippetLength: 20, MaxMatchesPerFile: 10})
		doc := docByPath(t, resp, "mehrfach.md")
		if len(doc.Matches) != 2 {
			t.Fatalf("matches = %+v", doc.Matches)
		}
		for i, m := range doc.Matches {
			if !strings.Contains(strings.ToLower(m.Snippet), "suchwort") {
				t.Errorf("match %d snippet missing term: %q", i, m.Snippet)
			}
			if n := utf8.RuneCountInString(m.Snippet); n > 20 {
				t.Errorf("match %d snippet has %d runes, want <= 20: %q", i, n, m.Snippet)
			}
		}
		if doc.Matches[0].Column != 1 || doc.Matches[1].Column != 32 {
			t.Errorf("columns = %d, %d, want 1, 32", doc.Matches[0].Column, doc.Matches[1].Column)
		}
	})
}

func TestSearchRelevanceOrdering(t *testing.T) {
	f := newFixture(t)
	f.write("thema.md", "nichts")
	f.write("tag.md", "---\ntags: [thema]\n---\n\nText.")
	f.write("ueberschrift.md", "# Thema\n\nkein weiterer Treffer.")
	f.write("viele.md", strings.Repeat("thema ", 40))
	f.write("einmal.md", "Nur einmal thema im Text.")

	resp := mustSearch(t, f, Options{Query: "thema"})
	got := pathsOf(resp)
	want := []string{"thema.md", "tag.md", "ueberschrift.md", "viele.md", "einmal.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v\nwant    %v", got, want)
	}
	scores := make([]float64, len(resp.Results))
	for i, r := range resp.Results {
		scores[i] = r.Score
	}
	for i := 1; i < len(scores); i++ {
		if scores[i] > scores[i-1] {
			t.Errorf("scores not descending: %v", scores)
		}
	}
	// A single heading hit must outrank many body occurrences.
	if docByPath(t, resp, "ueberschrift.md").Score <= docByPath(t, resp, "viele.md").Score {
		t.Errorf("heading document did not outrank repeated content: %v", scores)
	}
}

func TestSearchRelevanceScoresAreDocumented(t *testing.T) {
	f := newFixture(t)
	f.write("nur-inhalt.md", "thema\n")
	resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchContent}})
	got := resp.Results[0].Score
	want := weightContent*math.Log(1+1) + weightCoverage + weightAllTerms
	if diff := got - want; diff < -1e-9 || diff > 1e-9 {
		t.Errorf("score = %v, want %v", got, want)
	}
}

func TestSearchIdentity(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "gleicher inhalt suchwort")
	f.write("b.md", "gleicher inhalt suchwort")

	first := mustSearch(t, f, Options{Query: "suchwort"})
	second := mustSearch(t, f, Options{Query: "suchwort"})

	if first.SearchID == "" || second.SearchID == "" {
		t.Fatal("empty search id")
	}
	if first.SearchID == second.SearchID {
		t.Error("search ids should differ per search invocation")
	}

	byPath1 := map[string]DocumentResult{}
	byPath2 := map[string]DocumentResult{}
	for _, r := range first.Results {
		byPath1[r.Path] = r
	}
	for _, r := range second.Results {
		byPath2[r.Path] = r
	}
	a1, a2 := byPath1["a.md"], byPath2["a.md"]
	b1 := byPath1["b.md"]

	if a1.DocumentID == "" || a1.DocumentID == b1.DocumentID {
		t.Errorf("document ids must differ per path: %q vs %q", a1.DocumentID, b1.DocumentID)
	}
	if a1.DocumentID != a2.DocumentID {
		t.Errorf("document id is not stable across searches: %q vs %q", a1.DocumentID, a2.DocumentID)
	}
	if a1.ID == b1.ID || a1.ID == a2.ID {
		t.Errorf("result ids must be unique per search and document: %q %q %q", a1.ID, b1.ID, a2.ID)
	}
	if !strings.HasPrefix(a1.ID, first.SearchID+":") || !strings.HasSuffix(a1.ID, a1.DocumentID) {
		t.Errorf("result id %q does not reference search %q and document %q", a1.ID, first.SearchID, a1.DocumentID)
	}

	// Match ids are unique within a result, stable for unchanged content and
	// shared document id prefix.
	seen := map[string]bool{}
	for _, r := range first.Results {
		for _, m := range r.Matches {
			if m.ID == "" {
				t.Fatalf("empty match id in %s", r.Path)
			}
			if seen[m.ID] {
				t.Errorf("duplicate match id %q", m.ID)
			}
			seen[m.ID] = true
			if !strings.HasPrefix(m.ID, r.DocumentID+":") {
				t.Errorf("match id %q lacks document id prefix %q", m.ID, r.DocumentID)
			}
		}
	}
	if len(a1.Matches) != len(a2.Matches) {
		t.Fatalf("match count changed between identical searches")
	}
	for i := range a1.Matches {
		if a1.Matches[i].ID != a2.Matches[i].ID {
			t.Errorf("match id %d not stable: %q vs %q", i, a1.Matches[i].ID, a2.Matches[i].ID)
		}
	}

	// A content change keeps the document id but changes the revision-bound
	// match ids and the search-relative result id.
	f.write("a.md", "geänderter inhalt suchwort")
	third := mustSearch(t, f, Options{Query: "suchwort"})
	a3 := docByPath(t, third, "a.md")
	if a3.DocumentID != a1.DocumentID {
		t.Errorf("document id changed with content: %q vs %q", a3.DocumentID, a1.DocumentID)
	}
	if a3.Revision == a1.Revision {
		t.Error("revision did not change")
	}
	if a3.Matches[0].ID == a1.Matches[0].ID {
		t.Error("match id should change when content revision changes")
	}
}

func TestSearchResultIDsUniqueAcrossResults(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 5; i++ {
		f.write(fmt.Sprintf("d%d.md", i), "suchwort suchwort")
	}
	resp := mustSearch(t, f, Options{Query: "suchwort", MaxMatchesPerFile: 10})
	ids := map[string]bool{}
	for _, r := range resp.Results {
		if ids[r.ID] {
			t.Errorf("duplicate result id %q", r.ID)
		}
		ids[r.ID] = true
	}
	if len(ids) != 5 {
		t.Errorf("unique result ids = %d, want 5", len(ids))
	}
}
