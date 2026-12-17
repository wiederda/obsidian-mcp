package search

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"obsidian-mcp/internal/filesystem"
)

// buildScaleVault creates a synthetic vault for performance measurements:
// folders*perFolder Markdown files (about 3.5 KB each) plus non-Markdown
// attachments. Contents contain headings, tags, frontmatter and a few
// paragraphs of German filler text.
func buildScaleVault(b *testing.B, folders, perFolder int) *filesystem.Vault {
	b.Helper()
	root := b.TempDir()
	paragraph := "Dies ist ein Absatz mit Beispieltext für die lokale Suche im Vault. " +
		"Die Suche arbeitet direkt auf den Markdown-Dateien und verwendet keinen Index. "
	for folder := 0; folder < folders; folder++ {
		dir := filepath.Join(root, fmt.Sprintf("bereich-%02d", folder))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for file := 0; file < perFolder; file++ {
			var sb strings.Builder
			fmt.Fprintf(&sb, "---\ntags:\n  - projekt\n  - bereich/%d\n---\n\n", folder)
			fmt.Fprintf(&sb, "# Dokument %d-%d\n\n", folder, file)
			sb.WriteString("## Einleitung\n\n")
			for p := 0; p < 6; p++ {
				sb.WriteString(paragraph)
				sb.WriteString("\n\n")
			}
			if file%5 == 0 {
				sb.WriteString("Besonderer Suchbegriff für seltene Treffer im Dokument.\n\n")
			}
			sb.WriteString("## Details\n\n")
			for p := 0; p < 6; p++ {
				sb.WriteString(paragraph)
				sb.WriteString("\n\n")
			}
			fmt.Fprintf(&sb, "Abschluss mit dem Tag #projekt und Verweis auf Bereich %d.\n", folder)
			name := filepath.Join(dir, fmt.Sprintf("notiz-%02d-%02d.md", folder, file))
			if err := os.WriteFile(name, []byte(sb.String()), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	// Attachments must be skipped quickly.
	for i := 0; i < 20; i++ {
		name := filepath.Join(root, fmt.Sprintf("anhang-%02d.png", i))
		if err := os.WriteFile(name, []byte("kein markdown suchbegriff"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	v, err := filesystem.Open(root)
	if err != nil {
		b.Fatal(err)
	}
	return v
}

// BenchmarkSearchVault uses 10 folders with 30 Markdown files each
// (300 files, about 1.1 MB of Markdown).
func BenchmarkSearchVault(b *testing.B) {
	v := buildScaleVault(b, 10, 30)
	benchmarkSearchVault(b, v)
}

// BenchmarkSearchVaultLarge uses 40 folders with 25 Markdown files each
// (1000 files, about 3.7 MB of Markdown).
func BenchmarkSearchVaultLarge(b *testing.B) {
	v := buildScaleVault(b, 40, 25)
	b.Run("common-term", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := Search(v, Options{Query: "Suchbegriff"}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func benchmarkSearchVault(b *testing.B, v *filesystem.Vault) {
	b.Helper()
	cases := []struct {
		name string
		opts Options
	}{
		{"common-term", Options{Query: "Suchbegriff"}},
		{"two-terms-and", Options{Query: "Suchbegriff Dokument", Mode: ModeAND}},
		{"two-terms-or", Options{Query: "Suchbegriff seltene", Mode: ModeOR}},
		{"rare-term", Options{Query: "seltene"}},
		{"filename-term", Options{Query: "notiz"}},
		{"heading-only", Options{Query: "Einleitung", MatchTypes: []MatchType{MatchHeading}}},
		{"tag-only", Options{Query: "#projekt", MatchTypes: []MatchType{MatchTag}}},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Search(v, tc.opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
