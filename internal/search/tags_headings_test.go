package search

import (
	"reflect"
	"testing"
)

func TestSearchHeadingsAndSections(t *testing.T) {
	f := newFixture(t)
	f.write("h.md", "---\ntitel: Test\n---\n\n# Eins\n\nText eins.\n\n## Zwei ##\n\nText zwei.\n\n### Drei\n\nText drei.\n\n###### Sechs\n\nText sechs.\n\n####### Sieben\n\nText sieben.\n\n#keinTitel\n\nText danach.\n")

	t.Run("heading matches", func(t *testing.T) {
		cases := []struct {
			query string
			line  int
			col   int
			title string
			level int
		}{
			{"Eins", 5, 3, "Eins", 1},
			{"Zwei", 9, 4, "Zwei", 2},
			{"Drei", 13, 5, "Drei", 3},
			{"Sechs", 17, 8, "Sechs", 6},
		}
		for _, tc := range cases {
			resp := mustSearch(t, f, Options{Query: tc.query, MatchTypes: []MatchType{MatchHeading}})
			if len(resp.Results) != 1 {
				t.Errorf("%q: got %d results, want 1", tc.query, len(resp.Results))
				continue
			}
			doc := resp.Results[0]
			if len(doc.Matches) != 1 {
				t.Errorf("%q: matches = %+v", tc.query, doc.Matches)
				continue
			}
			m := doc.Matches[0]
			if m.Type != MatchHeading || m.Line != tc.line || m.Column != tc.col || m.Heading != tc.title || m.HeadingLevel != tc.level {
				t.Errorf("%q: match = %+v, want line %d col %d title %q level %d", tc.query, m, tc.line, tc.col, tc.title, tc.level)
			}
		}
	})

	t.Run("seven hashes and missing space are not headings", func(t *testing.T) {
		for _, query := range []string{"Sieben", "keinTitel"} {
			resp := mustSearch(t, f, Options{Query: query, MatchTypes: []MatchType{MatchHeading}})
			if len(resp.Results) != 0 {
				t.Errorf("%q unexpectedly produced heading matches: %+v", query, resp.Results)
			}
		}
	})

	t.Run("content assigned to enclosing heading", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "Text", MatchTypes: []MatchType{MatchContent}})
		doc := docByPath(t, resp, "h.md")
		type want struct {
			line  int
			title string
			level int
		}
		wants := []want{
			{7, "Eins", 1},
			{11, "Zwei", 2},
			{15, "Drei", 3},
			{19, "Sechs", 6},
			{23, "Sechs", 6}, // under "####### Sieben" (not a heading) and "#keinTitel" (a tag, not a heading)
			{27, "Sechs", 6},
		}
		if len(doc.Matches) != len(wants) {
			t.Fatalf("matches = %d, want %d: %+v", len(doc.Matches), len(wants), doc.Matches)
		}
		for i, w := range wants {
			m := doc.Matches[i]
			if m.Line != w.line || m.Heading != w.title || m.HeadingLevel != w.level {
				t.Errorf("match %d = line %d heading %q/%d, want line %d heading %q/%d",
					i, m.Line, m.Heading, m.HeadingLevel, w.line, w.title, w.level)
			}
		}
	})

	t.Run("frontmatter has no heading", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "Test", MatchTypes: []MatchType{MatchContent}})
		doc := docByPath(t, resp, "h.md")
		if len(doc.Matches) != 1 || doc.Matches[0].Line != 2 || doc.Matches[0].Heading != "" {
			t.Errorf("matches = %+v", doc.Matches)
		}
	})

	t.Run("tag line is not a heading", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#keinTitel"})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		doc := resp.Results[0]
		tags := matchesOfType(doc, MatchTag)
		if len(tags) != 1 || tags[0].Line != 25 || tags[0].Column != 1 {
			t.Errorf("tag matches = %+v", tags)
		}
	})
}

func TestSearchFencedCodeAndSetext(t *testing.T) {
	f := newFixture(t)
	f.write("fence.md", "# Echt\n\n```\n# Kein Titel\n#tagImCode\n```\n\nText unter Echt.\n\n~~~\n## Auch kein Titel\n~~~\n")
	f.write("setext.md", "Setext Titel\n=====\n\nText.\n")

	headingOnly := mustSearch(t, f, Options{Query: "Titel", MatchTypes: []MatchType{MatchHeading}})
	if len(headingOnly.Results) != 0 {
		t.Errorf("unexpected heading matches: %+v", headingOnly.Results)
	}

	content := mustSearch(t, f, Options{Query: "Titel", MatchTypes: []MatchType{MatchContent}})
	doc := docByPath(t, content, "fence.md")
	if len(doc.Matches) != 2 {
		t.Fatalf("fenced content matches = %+v", doc.Matches)
	}
	for _, m := range doc.Matches {
		if m.Heading != "Echt" || m.HeadingLevel != 1 {
			t.Errorf("match %+v not assigned to heading Echt", m)
		}
	}
	if doc.Matches[0].Line != 4 || doc.Matches[1].Line != 11 {
		t.Errorf("lines = %d, %d, want 4, 11", doc.Matches[0].Line, doc.Matches[1].Line)
	}

	// With the default match types, code fences are still content, not headings.
	all := mustSearch(t, f, Options{Query: "Titel"})
	docAll := docByPath(t, all, "fence.md")
	for _, m := range docAll.Matches {
		if m.Type != MatchContent {
			t.Errorf("unexpected match type %q for %q", m.Type, m.Term)
		}
	}

	// Tags inside code fences are not recognised.
	tag := mustSearch(t, f, Options{Query: "#tagImCode"})
	if len(tag.Results) != 0 {
		t.Errorf("tag in code fence matched: %+v", tag.Results)
	}

	// Setext headings are not supported and stay ordinary content.
	setext := mustSearch(t, f, Options{Query: "Setext", MatchTypes: []MatchType{MatchContent}})
	docSetext := docByPath(t, setext, "setext.md")
	for _, m := range docSetext.Matches {
		if m.Type != MatchContent || m.Line != 1 || m.Heading != "" {
			t.Errorf("setext match = %+v", m)
		}
	}
}

func TestSearchObsidianTags(t *testing.T) {
	f := newFixture(t)
	f.write("tag.md", "---\ntags:\n  - projekt\n  - Projekt/VBXD\ntag: [alpha, \"beta\"]\n---\n\n# Überschrift #keinTag\n\nText mit #projekt und #projekt/vbxd sowie #123 und #123abc.\nURL https://example.com/page#projekt und Text#projekt.\nCode `#projekt` und Ende #alpha/beta.\n\n#projekt am Zeilenanfang\n")

	t.Run("exact inline and frontmatter tag", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#projekt"})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		doc := resp.Results[0]
		tags := matchesOfType(doc, MatchTag)
		if len(tags) != 3 || doc.TotalMatches != 3 {
			t.Fatalf("tag matches = %+v (total %d), want 3", tags, doc.TotalMatches)
		}
		type want struct {
			line  int
			col   int
			title string
		}
		wants := []want{
			{3, 5, ""},
			{10, 10, "Überschrift #keinTag"},
			{14, 1, "Überschrift #keinTag"},
		}
		for i, w := range wants {
			m := tags[i]
			if m.Line != w.line || m.Column != w.col || m.Heading != w.title {
				t.Errorf("tag match %d = line %d col %d heading %q, want line %d col %d heading %q",
					i, m.Line, m.Column, m.Heading, w.line, w.col, w.title)
			}
			if m.Term != "#projekt" {
				t.Errorf("term = %q", m.Term)
			}
		}
		if tags[1].Snippet != "Text mit #projekt und #projekt/vbxd sowie #123 und #123abc." {
			t.Errorf("snippet = %q", tags[1].Snippet)
		}
	})

	t.Run("nested tag is a different tag", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#projekt/vbxd"})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		if len(tags) != 2 {
			t.Fatalf("matches = %+v, want frontmatter + inline", tags)
		}
		if tags[0].Line != 4 || tags[0].Column != 5 || tags[1].Line != 10 || tags[1].Column != 23 {
			t.Errorf("matches = %+v", tags)
		}
	})

	t.Run("frontmatter variants", func(t *testing.T) {
		for _, tc := range []struct {
			query string
			line  int
			col   int
		}{
			{"#alpha", 5, 7},
			{"#beta", 5, 15},
		} {
			resp := mustSearch(t, f, Options{Query: tc.query})
			if len(resp.Results) != 1 {
				t.Errorf("%q: results = %v", tc.query, pathsOf(resp))
				continue
			}
			tags := matchesOfType(resp.Results[0], MatchTag)
			// #alpha also occurs nested in #alpha/beta; exact search returns only frontmatter alpha.
			if len(tags) != 1 || tags[0].Line != tc.line || tags[0].Column != tc.col {
				t.Errorf("%q: matches = %+v, want line %d col %d", tc.query, tags, tc.line, tc.col)
			}
		}
	})

	t.Run("nested alpha/beta", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#alpha/beta"})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		if len(tags) != 1 || tags[0].Line != 12 || tags[0].Column != 26 {
			t.Errorf("matches = %+v", tags)
		}
	})

	t.Run("heading and invalid tags are ignored", func(t *testing.T) {
		if resp := mustSearch(t, f, Options{Query: "#keinTag"}); len(resp.Results) != 0 {
			t.Errorf("#keinTag in heading matched: %+v", resp.Results)
		}
		// URL fragment, attached and code-span occurrences are ignored.
		resp := mustSearch(t, f, Options{Query: "#projekt", MaxMatchesPerFile: 50})
		tags := matchesOfType(resp.Results[0], MatchTag)
		for _, m := range tags {
			if m.Line == 11 || m.Line == 12 || m.Line == 8 {
				t.Errorf("invalid tag occurrence on line %d matched: %+v", m.Line, m)
			}
		}
	})

	t.Run("digit rule", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#123abc"})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		if len(tags) != 1 || tags[0].Line != 10 {
			t.Errorf("matches = %+v", tags)
		}
	})

	t.Run("plain term matches tags by substring", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "projekt", MatchTypes: []MatchType{MatchTag}})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		// frontmatter projekt, Projekt/VBXD, inline #projekt, #projekt/vbxd, line-start #projekt
		if len(tags) != 5 {
			t.Errorf("tag matches = %d, want 5: %+v", len(tags), tags)
		}
	})

	t.Run("case-sensitive tag lookup", func(t *testing.T) {
		resp := mustSearch(t, f, Options{Query: "#projekt", CaseSensitive: true})
		if len(resp.Results) != 1 {
			t.Fatalf("results = %v", pathsOf(resp))
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		if len(tags) != 3 {
			t.Errorf("case-sensitive #projekt matches = %d, want 3", len(tags))
		}
	})
}

func TestSearchFrontmatterTagVariants(t *testing.T) {
	f := newFixture(t)
	f.write("fm.md", "---\ntitle: Notiz\ntags:\n  - eins\n  - zwei/drei\ntag: [vier, \"fünf\"]\naliases:\n  - kein-tag\n---\nText.\n")

	cases := []struct {
		query string
		line  int
		col   int
	}{
		{"#eins", 4, 5},
		{"#zwei/drei", 5, 5},
		{"#vier", 6, 7},
		{"#fünf", 6, 14},
	}
	for _, tc := range cases {
		resp := mustSearch(t, f, Options{Query: tc.query})
		if len(resp.Results) != 1 {
			t.Errorf("%q: results = %v", tc.query, pathsOf(resp))
			continue
		}
		tags := matchesOfType(resp.Results[0], MatchTag)
		if len(tags) != 1 || tags[0].Line != tc.line || tags[0].Column != tc.col {
			t.Errorf("%q: matches = %+v, want line %d col %d", tc.query, tags, tc.line, tc.col)
		}
	}
	if resp := mustSearch(t, f, Options{Query: "#kein-tag"}); len(resp.Results) != 0 {
		t.Errorf("alias was treated as tag: %+v", resp.Results)
	}
	if resp := mustSearch(t, f, Options{Query: "#title"}); len(resp.Results) != 0 {
		t.Errorf("frontmatter key was treated as tag: %+v", resp.Results)
	}
}

func TestSearchTagOrderStable(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "#alpha #beta")
	resp := mustSearch(t, f, Options{Query: "#beta #alpha", Mode: ModeAND})
	if len(resp.Results) != 1 {
		t.Fatalf("results = %v", pathsOf(resp))
	}
	doc := resp.Results[0]
	if !reflect.DeepEqual(doc.MatchedTerms, []string{"#beta", "#alpha"}) {
		t.Errorf("matched terms = %v", doc.MatchedTerms)
	}
	if len(doc.Matches) != 2 {
		t.Fatalf("matches = %+v", doc.Matches)
	}
	// Returned matches are in reading order (column order).
	if doc.Matches[0].Column != 1 || doc.Matches[1].Column != 8 {
		t.Errorf("columns = %d, %d", doc.Matches[0].Column, doc.Matches[1].Column)
	}
}
