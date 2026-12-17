package search

import (
	"reflect"
	"strings"
	"testing"

	"obsidian-mcp/internal/filesystem"
)

func TestSearchSingleTermBasicFields(t *testing.T) {
	f := newFixture(t)
	f.write("Projekte/Alpha.md", "# Alpha Projekt\n\nEinleitung mit Alpha und beta.\n\n## Details\n\nNoch ein alpha hier.\n")

	resp := mustSearch(t, f, Options{Query: "alpha"})

	if len(resp.Results) != 1 {
		t.Fatalf("got %d results, want 1: %v", len(resp.Results), pathsOf(resp))
	}
	doc := resp.Results[0]
	if doc.Path != "Projekte/Alpha.md" || doc.Name != "Alpha.md" {
		t.Errorf("path/name = %q/%q", doc.Path, doc.Name)
	}
	if resp.Mode != ModeAND {
		t.Errorf("default mode = %q, want %q", resp.Mode, ModeAND)
	}
	if !reflect.DeepEqual(resp.Terms, []string{"alpha"}) {
		t.Errorf("terms = %v", resp.Terms)
	}
	if resp.CaseSensitive {
		t.Error("default should be case-insensitive")
	}
	if !reflect.DeepEqual(doc.MatchedTerms, []string{"alpha"}) {
		t.Errorf("matched terms = %v", doc.MatchedTerms)
	}
	rev, err := f.v.ExistingRevision("Projekte/Alpha.md")
	if err != nil {
		t.Fatalf("ExistingRevision: %v", err)
	}
	if doc.Revision != rev || doc.Revision == "" {
		t.Errorf("revision = %q, want %q", doc.Revision, rev)
	}
	if doc.Score <= 0 {
		t.Errorf("score = %v, want > 0", doc.Score)
	}
	if resp.TotalDocuments != 1 || resp.Truncated {
		t.Errorf("total=%d truncated=%v", resp.TotalDocuments, resp.Truncated)
	}
	if resp.ScannedFiles != 1 {
		t.Errorf("scanned files = %d, want 1", resp.ScannedFiles)
	}
	if resp.SearchID == "" {
		t.Error("search id is empty")
	}
	if !strings.HasPrefix(doc.ID, resp.SearchID+":") {
		t.Errorf("document id %q does not start with search id %q", doc.ID, resp.SearchID)
	}

	if doc.TotalMatches != 4 || len(doc.Matches) != 4 {
		t.Fatalf("matches = %d (total %d), want 4", len(doc.Matches), doc.TotalMatches)
	}
	// Reading order: file name, heading, then content.
	fname := doc.Matches[0]
	if fname.Type != MatchFilename || fname.Line != 0 || fname.Column != 1 || fname.Snippet != "Alpha.md" {
		t.Errorf("filename match = %+v", fname)
	}
	h := doc.Matches[1]
	if h.Type != MatchHeading || h.Line != 1 || h.Column != 3 || h.Heading != "Alpha Projekt" || h.HeadingLevel != 1 {
		t.Errorf("heading match = %+v", h)
	}
	c1 := doc.Matches[2]
	if c1.Type != MatchContent || c1.Line != 3 || c1.Column != 16 || c1.Heading != "Alpha Projekt" || c1.HeadingLevel != 1 {
		t.Errorf("content match 1 = %+v", c1)
	}
	if c1.Snippet != "Einleitung mit Alpha und beta." {
		t.Errorf("snippet 1 = %q", c1.Snippet)
	}
	c2 := doc.Matches[3]
	if c2.Type != MatchContent || c2.Line != 7 || c2.Column != 10 || c2.Heading != "Details" || c2.HeadingLevel != 2 {
		t.Errorf("content match 2 = %+v", c2)
	}
	if resp.DurationMs < 0 {
		t.Errorf("negative duration")
	}
}

func TestSearchANDAndOR(t *testing.T) {
	f := newFixture(t)
	f.write("eins.md", "apfel und banane")
	f.write("zwei.md", "apfel")
	f.write("drei.md", "banane")
	f.write("vier.md", "birne")

	and := mustSearch(t, f, Options{Query: "apfel banane", Mode: ModeAND})
	if got := pathsOf(and); !reflect.DeepEqual(got, []string{"eins.md"}) {
		t.Errorf("AND = %v, want [eins.md]", got)
	}
	if and.Mode != ModeAND {
		t.Errorf("mode = %q", and.Mode)
	}

	or := mustSearch(t, f, Options{Query: "apfel banane", Mode: ModeOR})
	if len(or.Results) != 3 {
		t.Fatalf("OR returned %d results, want 3: %v", len(or.Results), pathsOf(or))
	}
	if hasPath(or, "vier.md") {
		t.Error("OR must not return documents without any term")
	}
	if or.Results[0].Path != "eins.md" {
		t.Errorf("first OR result = %q, want eins.md (most terms matched)", or.Results[0].Path)
	}
	if len(or.Results[0].MatchedTerms) != 2 {
		t.Errorf("best OR result matched terms = %v", or.Results[0].MatchedTerms)
	}
	// Ties are sorted by path.
	if or.Results[1].Path != "drei.md" || or.Results[2].Path != "zwei.md" {
		t.Errorf("tie order = %v", pathsOf(or))
	}
	// Mode is case-insensitive in the option.
	upper := mustSearch(t, f, Options{Query: "apfel banane", Mode: "OR"})
	if !reflect.DeepEqual(pathsOf(upper), pathsOf(or)) {
		t.Errorf("mode OR (upper) = %v", pathsOf(upper))
	}
}

func TestSearchCaseSensitivity(t *testing.T) {
	f := newFixture(t)
	f.write("gross.md", "Das ist ein Überblick.")
	f.write("klein.md", "ein überblick")

	insensitive := mustSearch(t, f, Options{Query: "ÜBERBLICK"})
	if len(insensitive.Results) != 2 {
		t.Fatalf("case-insensitive got %v, want both documents", pathsOf(insensitive))
	}

	sensitive := mustSearch(t, f, Options{Query: "Überblick", CaseSensitive: true})
	if got := pathsOf(sensitive); !reflect.DeepEqual(got, []string{"gross.md"}) {
		t.Errorf("case-sensitive = %v, want [gross.md]", got)
	}
	if !sensitive.CaseSensitive {
		t.Error("response should report case_sensitive=true")
	}

	// Lowercase query in case-sensitive mode still matches the lowercase file.
	lower := mustSearch(t, f, Options{Query: "überblick", CaseSensitive: true})
	if got := pathsOf(lower); !reflect.DeepEqual(got, []string{"klein.md"}) {
		t.Errorf("case-sensitive lowercase = %v, want [klein.md]", got)
	}

	none := mustSearch(t, f, Options{Query: "ÜBERBLICK", CaseSensitive: true})
	if len(none.Results) != 0 {
		t.Errorf("case-sensitive uppercase got %v, want none", pathsOf(none))
	}

	// Duplicate terms are normalised according to the case rule.
	dup := mustSearch(t, f, Options{Query: "überblick Überblick"})
	if len(dup.Terms) != 1 {
		t.Errorf("terms = %v, want one deduplicated term", dup.Terms)
	}
}

func TestSearchUmlautsAndSpecialCharacters(t *testing.T) {
	f := newFixture(t)
	f.write("spezial.md", "Über die Brücke mit C++ und a.b sowie (Klammer) und 100% sicher.\n")

	cases := []struct {
		query string
		col   int
	}{
		{"über", 1},
		{"BRÜCKE", 10},
		{"c++", 21},
		{"a.b", 29},
		{"(Klammer)", 39},
		{"100%", 53},
	}
	for _, tc := range cases {
		resp := mustSearch(t, f, Options{Query: tc.query, MatchTypes: []MatchType{MatchContent}})
		if len(resp.Results) != 1 {
			t.Errorf("query %q returned %d results, want 1", tc.query, len(resp.Results))
			continue
		}
		m := resp.Results[0].Matches[0]
		if m.Column != tc.col {
			t.Errorf("query %q: column = %d, want %d (rune position)", tc.query, m.Column, tc.col)
		}
		if m.Line != 1 {
			t.Errorf("query %q: line = %d, want 1", tc.query, m.Line)
		}
	}

	// Special characters are matched literally, not as a regular expression.
	for _, query := range []string{"axb", "c+++", "a+b", "Klammers", "[Klammer]"} {
		resp := mustSearch(t, f, Options{Query: query})
		if len(resp.Results) != 0 {
			t.Errorf("query %q unexpectedly matched %v", query, pathsOf(resp))
		}
	}
}

func TestSearchFilenameOnly(t *testing.T) {
	f := newFixture(t)
	f.write("Ziel/Projektplan.md", "völlig anderer Inhalt")
	f.write("anderes.md", "kein Treffer")

	resp := mustSearch(t, f, Options{Query: "projektplan"})
	if got := pathsOf(resp); !reflect.DeepEqual(got, []string{"Ziel/Projektplan.md"}) {
		t.Fatalf("results = %v", got)
	}
	doc := resp.Results[0]
	if len(doc.Matches) != 1 {
		t.Fatalf("matches = %+v", doc.Matches)
	}
	m := doc.Matches[0]
	if m.Type != MatchFilename || m.Line != 0 || m.Column != 1 || m.Heading != "" {
		t.Errorf("filename match = %+v", m)
	}
	if m.Snippet != "Projektplan.md" {
		t.Errorf("snippet = %q", m.Snippet)
	}
}

func TestSearchPhraseInQuotes(t *testing.T) {
	f := newFixture(t)
	f.write("eins.md", "Ein Plugin System für alles.")
	f.write("zwei.md", "Plugin-System ohne Leerzeichen")
	f.write("drei.md", "System Plugin in umgekehrter Reihenfolge")

	resp := mustSearch(t, f, Options{Query: `"Plugin System"`})
	if len(resp.Terms) != 1 || resp.Terms[0] != "Plugin System" {
		t.Fatalf("terms = %v", resp.Terms)
	}
	if got := pathsOf(resp); !reflect.DeepEqual(got, []string{"eins.md"}) {
		t.Errorf("phrase results = %v, want [eins.md]", got)
	}
}

func TestSearchMatchTypeFilter(t *testing.T) {
	f := newFixture(t)
	f.write("thema.md", "---\ntags: [thema]\n---\n# Thema\n\nThema im Text.\n")

	t.Run("filename", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchFilename}})
		doc := docByPath(t, resp, "thema.md")
		for _, m := range doc.Matches {
			if m.Type != MatchFilename {
				t.Errorf("unexpected match type %q", m.Type)
			}
		}
		if len(doc.Matches) != 1 {
			t.Errorf("matches = %+v", doc.Matches)
		}
	})

	t.Run("heading", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchHeading}})
		doc := docByPath(t, resp, "thema.md")
		if len(doc.Matches) != 1 {
			t.Fatalf("matches = %+v", doc.Matches)
		}
		m := doc.Matches[0]
		if m.Type != MatchHeading || m.Line != 4 || m.Column != 3 || m.Heading != "Thema" || m.HeadingLevel != 1 {
			t.Errorf("heading match = %+v", m)
		}
	})

	t.Run("tag", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchTag}})
		doc := docByPath(t, resp, "thema.md")
		if len(doc.Matches) != 1 {
			t.Fatalf("matches = %+v", doc.Matches)
		}
		m := doc.Matches[0]
		if m.Type != MatchTag || m.Line != 2 || m.Column != 8 || m.Heading != "" {
			t.Errorf("tag match = %+v", m)
		}
	})

	t.Run("content includes headings", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchContent}})
		doc := docByPath(t, resp, "thema.md")
		// Frontmatter line, the heading line (as content because heading
		// matching is disabled) and the body line.
		if len(doc.Matches) != 3 {
			t.Fatalf("matches = %+v", doc.Matches)
		}
		for _, m := range doc.Matches {
			if m.Type != MatchContent {
				t.Errorf("unexpected match type %q", m.Type)
			}
		}
		lines := []int{doc.Matches[0].Line, doc.Matches[1].Line, doc.Matches[2].Line}
		if !reflect.DeepEqual(lines, []int{2, 4, 6}) {
			t.Errorf("lines = %v, want [2 4 6]", lines)
		}
	})

	t.Run("multiple types", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "thema", MatchTypes: []MatchType{MatchFilename, MatchHeading}})
		doc := docByPath(t, resp, "thema.md")
		types := map[MatchType]bool{}
		for _, m := range doc.Matches {
			types[m.Type] = true
		}
		if !types[MatchFilename] || !types[MatchHeading] || types[MatchContent] || types[MatchTag] {
			t.Errorf("match types = %v", types)
		}
	})
}

func TestSearchOnlyMarkdownFiles(t *testing.T) {
	f := newFixture(t)
	f.write("notiz.md", "suchwort im markdown")
	f.write("gross.MD", "suchwort in grosser endung")
	f.write("kein-md.txt", "suchwort im text")
	f.write("notiz.md.bak", "suchwort im backup")
	f.write("bild.png", "suchwort im bild")
	f.write("ohne-endung", "suchwort ohne endung")

	resp := mustSearch(t, f, Options{Query: "suchwort"})
	got := map[string]bool{}
	for _, p := range pathsOf(resp) {
		got[p] = true
	}
	want := map[string]bool{"notiz.md": true, "gross.MD": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("searched files = %v, want %v", got, want)
	}
}

// The response must stay compatible with the filesystem package: revisions
// identify the exact content that was searched.
func TestSearchRevisionMatchesVaultAPI(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "inhalt eins")
	first := mustSearch(t, f, Options{Query: "inhalt"})
	rev1, err := f.v.ExistingRevision("a.md")
	if err != nil {
		t.Fatal(err)
	}
	if first.Results[0].Revision != rev1 {
		t.Fatalf("revision = %q, want %q", first.Results[0].Revision, rev1)
	}

	f.write("a.md", "inhalt zwei")
	second := mustSearch(t, f, Options{Query: "inhalt"})
	rev2, err := f.v.ExistingRevision("a.md")
	if err != nil {
		t.Fatal(err)
	}
	if second.Results[0].Revision != rev2 || rev1 == rev2 {
		t.Errorf("revision did not change: %q vs %q (current %q)", first.Results[0].Revision, second.Results[0].Revision, rev2)
	}
	// The read result from the vault API has the same type contract.
	read, err := f.v.Read("a.md", filesystem.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if read.Revision != rev2 {
		t.Errorf("vault read revision = %q, exist = %q", read.Revision, rev2)
	}
}
