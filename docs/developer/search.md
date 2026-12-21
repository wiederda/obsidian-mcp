# Lokale Suche (`internal/search`)

Das Paket `internal/search` stellt die lokale Suche über den konfigurierten
Obsidian-Vault bereit. Sie ist unabhängig von MCP, STDIO, HTTP, KI-Modellen
und SQLite; die MCP-Schicht reicht optional einen Relevanz-Callback aus dem
Feedbacksystem herein und zeichnet Suchvorgänge im Storage auf.
Alle Suchanfragen laufen vollständig lokal; es werden keine externen Dienste,
Cloud-Dienste oder Embedding-Modelle verwendet.

Die Suche arbeitet **direkt auf den Markdown-Dateien** und verwendet keinen
persistenten Index und keine zusätzliche Datenbank. Jeder Dateizugriff läuft
über die Vault-API aus `internal/filesystem` (Auftrag 2); damit gelten die
Pfad- und Symlink-Sicherheitsregeln unverändert.

## Einbindung

```go
import "obsidian-mcp/internal/search"

resp, err := search.Search(vault, search.Options{
    Query:             "architektur symlinks",
    Mode:              search.ModeAND,
    Folder:            "Projekte",             // optional, vault-relativ
    MaxResults:        20,
    MaxMatchesPerFile: 5,
    SnippetLength:     120,
    // Optional: zusätzlicher Relevanzbonus, z. B. weights.Bonus aus
    // internal/feedback (siehe feedback.md).
    RelevanceAdjustment: nil,
})
if err != nil {
    // z. B. errors.Is(err, search.ErrEmptyQuery)
    return err
}
for _, doc := range resp.Results {
    fmt.Println(doc.Path, doc.Score)
    for _, m := range doc.Matches {
        fmt.Printf("  %s Zeile %d: %s\n", m.Type, m.Line, m.Snippet)
    }
}
```

`Search` ist zustandslos und sicher für gleichzeitige Aufrufe. Ein
`*filesystem.Vault` darf von mehreren Suchvorgängen parallel genutzt werden.

## Suchumfang

| Bereich | Verhalten |
|---|---|
| Dateiname | Teilstring-Suche im Dateinamen (ohne Groß-/Kleinschreibung, sofern nicht `CaseSensitive`). Fundstelle: `line = 0`, `column` = Zeichenposition im Dateinamen. |
| Dateiinhalt | Suche in jeder Zeile des vollständigen Markdown-Texts (inklusive YAML-Frontmatter und Codeblöcken). |
| Überschriften | ATX-Überschriften der Ebenen 1–6 (`#` bis `######`, bis zu drei führende Leerzeichen, Leerzeichen/Tab nach den `#`). Schließende `#`-Folgen werden entfernt. Setext-Überschriften werden nicht erkannt. |
| Tags | Obsidian-Tags im Fließtext und in der YAML-Frontmatter, auch verschachtelt (`#projekt/vbxd`). |
| Ordner | `Folder` begrenzt die Suche auf ein Vault-Unterverzeichnis (auch rekursiv). |

Es werden ausschließlich `.md`-Dateien durchsucht (Endung ohne
Groß-/Kleinschreibung, also auch `.MD`). Andere Dateien und Anhänge werden
weder gelesen noch als Treffer geliefert. Dateien, die größer als
`MaxFileBytes` sind, werden übersprungen und gemeldet.

Verzeichnis- und Dateinamen, die mit `.` beginnen, werden beim Durchsuchen
übersprungen (z. B. `.obsidian`, `.trash`, `.git`). Wird ein solcher Ordner
ausdrücklich als `Folder` angegeben, wird er gelesen.

Symbolische Links innerhalb des Vaults werden weder als Datei noch als
Verzeichnis verfolgt (keine doppelten Treffer, keine Zyklen). Wird `Folder`
selbst auf einen Link gesetzt, gelten die Regeln der Vault-API: interne Links
werden aufgelöst, externe abgelehnt.

## Anfrage

`Options` (Nullwerte bedeuten die jeweilige Vorgabe):

| Feld | Bedeutung | Vorgabe |
|---|---|---|
| `Query` | Ein oder mehrere Suchbegriffe, durch Leerraum getrennt. Doppelte Anführungszeichen gruppieren eine Phrase mit Leerzeichen (`"plugin system"`). | Pflichtfeld, sonst `ErrEmptyQuery` |
| `Mode` | `ModeAND` (`"and"`): jeder Begriff muss treffen. `ModeOR` (`"or"`): mindestens ein Begriff muss treffen. | `ModeAND` |
| `Folder` | Optionaler vault-relativer Unterordner mit `/`-Trennung. | Vault-Wurzel |
| `MatchTypes` | Optionale Einschränkung auf `filename`, `heading`, `tag`, `content`. Leer = alle vier. | alle |
| `MaxResults` | Maximale Anzahl zurückgegebener Dokumente. | `20` |
| `MaxMatchesPerFile` | Maximale Anzahl zurückgegebener Fundstellen je Dokument. | `10` |
| `SnippetLength` | Ungefähre maximale Länge eines Snippets in Unicode-Zeichen. | `160` |
| `CaseSensitive` | Deaktiviert die standardmäßige Groß-/Kleinschreibungs-Ignoranz. | `false` |
| `MaxFileBytes` | Maximale Größe einer gelesenen Markdown-Datei in Bytes. Größere Dateien werden übersprungen und gemeldet. | `8 MiB` (`filesystem.DefaultMaxReadBytes`) |

### Begriffe

- Begriffe werden durch Leerraum getrennt; doppelte Anführungszeichen fassen
  eine Phrase zusammen. Eine Phrase wird als zusammenhängende Zeichenfolge
  **innerhalb einer Zeile** gesucht (Leerraum in der Phrase muss exakt passen).
  Nicht abgeschlossene Anführungszeichen liefern `ErrInvalidQuery`.
- Doppelte Begriffe werden entfernt; bei standardmäßig
  groß-/kleinschreibungsunabhängiger Suche gelten `alpha` und `ALPHA` als
  derselbe Begriff. `Terms` in der Antwort enthält die Begriffe in
  Anfragereihenfolge.
- Begriffe werden **literal** gesucht (kein Regex, keine Wildcards). `c++`,
  `a.b` oder `(Klammer)` treffen genau diese Zeichenfolge.
- **Tag-Begriff:** Ein Begriff, der mit `#` beginnt, trifft nur Obsidian-Tags,
  deren vollständiger Name (ohne `#`) exakt dem Begriff entspricht. `#projekt`
  trifft also `#projekt`, aber **nicht** `#projekt/vbxd`. Tag-Begriffe werden
  nur ausgewertet, wenn der Treffertyp `tag` zugelassen ist; ohne `tag` können
  sie nicht treffen. Ungültige Tag-Namen (`#`, `#123`, `#a//b`, `#a/`) liefern
  `ErrInvalidQuery`.
- **Einfacher Begriff (ohne `#`):** trifft Dateiname, Überschrift, Fließtext
  und – sofern `tag` zugelassen ist – Tags, deren Name den Begriff als
  Teilstring enthält. `projekt` findet daher auch `#projekt/vbxd`.

### Groß-/Kleinschreibung und Sonderzeichen

- Standardmäßig wird ohne Beachtung der Groß-/Kleinschreibung gesucht. Die
  Umsetzung faltet Unicode-Zeichen einzeln mit `unicode.ToLower`; Umlaute und
  andere Buchstaben mit Groß-/Kleinschreibung werden korrekt behandelt (`Ü`
  trifft `ü`). Es findet keine Transliteration und keine Normalisierung statt
  (`ß` und `ss` sind verschieden, `Straße` trifft nicht `STRASSE`).
- Mit `CaseSensitive: true` wird byte- und zeichengenau verglichen. Das gilt
  einheitlich auch für Tag-Namen und Tag-Begriffe (`#Projekt` trifft dann
  nicht `#projekt`).
- Fundstellen werden auf dem tatsächlichen Dateiinhalt berechnet. `Line` ist
  die 1-basierte Zeilennummer (CRLF und LF werden gleich behandelt, ein
  führendes UTF-8-BOM wird ignoriert), `Column` die 1-basierte
  Unicode-Zeichenposition in der Zeile (bzw. im Dateinamen bei
  Dateinamen-Treffern).

## Überschriften und Abschnitte

- Erkannt werden ATX-Überschriften der Ebenen 1–6 außerhalb von
  YAML-Frontmatter und eingezäunten Codeblöcken (``` bzw. ~~~, mindestens drei
  Zeichen, auch mit bis zu drei führenden Leerzeichen).
- `#Titel` ohne Leerzeichen nach dem `#` ist keine Überschrift.
- Text in Überschriftzeilen wird als Treffertyp `heading` gemeldet. Bei
  aktivierter Überschriften-Suche werden Überschriftzeilen nicht zusätzlich
  als `content` gemeldet. Ist `heading` nicht zugelassen (z. B.
  `MatchTypes: []MatchType{MatchContent}`), werden Überschriftzeilen als
  normaler Inhalt durchsucht, damit die Inhaltssuche den vollständigen
  Markdown-Text abdeckt.
- Jede Fundstelle wird der **letzten vorangehenden Überschrift** zugeordnet
  (`Match.Heading`, `Match.HeadingLevel`). Das ist die übergeordnete
  Überschrift im Dokumentfluss, unabhängig davon, ob ihre Ebene höher,
  gleich oder tiefer ist. Fundstellen vor der ersten Überschrift (z. B. in
  der Frontmatter) haben keine Überschrift.
- Die Zuordnung entsteht aus der beim Parsen mitgeführten Abschnittsgrenze,
  nicht aus einer Textsuche nach Überschriftentexten. Überschriften in
  Codeblöcken verändern den Abschnitt nicht.

## Tags

Erkannt werden:

- **Fließtext:** `#` am Zeilenanfang oder nach Leerraum, gefolgt von
  Buchstaben, Ziffern, `_`, `-` und `/`. Der Name muss mindestens ein
  Nicht-Ziffernzeichen enthalten, darf nicht mit `/` beginnen oder enden und
  kein `//` enthalten. Verschachtelte Tags wie `#projekt/vbxd` sind erlaubt.
- **Nicht als Tag:** Überschriftzeilen (werden als Überschrift verarbeitet),
  Zeilen der YAML-Frontmatter (außer den `tags`/`tag`-Werten), URL-Fragmente
  und an Wörter angehängte Zeichenfolgen (`Text#projekt`), sowie `#`-Folgen
  in Inline-Code-Spans (`` `#projekt` ``) und in eingezäunten Codeblöcken.
  Die Regeln sind bewusst konservativ; `#123` ist kein Tag.
- **YAML-Frontmatter:** Der Block muss in Zeile 1 mit `---` beginnen und mit
  `---` oder `...` enden. Gelesen wird der Schlüssel `tags` oder `tag` (ohne
  Beachtung der Groß-/Kleinschreibung) in diesen Formen:

  ```yaml
  tags: [projekt, vbx]
  tags: projekt, vbx
  tags:
    - projekt
    - vbx
  tag: [alpha, "beta"]
  ```

  Anführungszeichen und eckige Klammern werden entfernt, ein führendes `#`
  wird abgestreift. Andere Frontmatter-Schlüssel (z. B. `aliases`) werden
  nicht als Tags interpretiert. Die Frontmatter wird zusätzlich als
  Dateiinhalt durchsucht.

Tag-Namen werden exakt (vollständig) verglichen; die Schreibweise folgt der
Regel für Groß-/Kleinschreibung (`#Projekt` und `#projekt` sind bei
standardmäßiger Suche gleich, verschachtelte Namen bleiben aber
unterschiedliche Tags).

## Snippets

- Jede Fundstelle hat ein eigenes Snippet mit Kontext aus derselben Zeile,
  in der Originalschreibweise des Dokuments (keine Normalisierung, kein
  Lowercasing).
- Die Länge in Unicode-Zeichen ist auf `SnippetLength` begrenzt (Vorgabe
  160). Gekürzte Seiten werden mit `…` markiert; die Auslassungszeichen
  zählen zum Budget.
- Ist die Zeile kürzer als das Limit, wird sie unverändert zurückgegeben.
  Ist der Suchbegriff selbst mindestens so lang wie das Limit (abzüglich
  Platz für Auslassungszeichen), wird der Begriff ohne Kontext
  zurückgegeben, damit er immer sichtbar bleibt.
- `Match.Line` und `Match.Column` gehören immer zum Snippet.

## Relevanz und Sortierung

Jedes Dokument erhält eine Punktzahl als Summe der Beiträge seiner
passenden Begriffe. Verwendet werden feste, hier dokumentierte Gewichte
(`internal/search/search.go`):

| Faktor | Gewicht | Erläuterung |
|---|---|---|
| Dateiname | `10` | je Begriff, der im Dateinamen vorkommt |
| Tag | `8` | je Begriff, der in mindestens einem Tag trifft |
| Überschrift | `6` | je Begriff, der in mindestens einer Überschrift vorkommt |
| Fließtext | `1,5 · ln(1 + n)`, max. `5` | `n` = Anzahl der Vorkommen des Begriffs im Fließtext |
| Abdeckung | `4 · (passende Begriffe / alle Begriffe)` | belohnt Dokumente, die mehr Suchbegriffe abdecken |
| Alle Begriffe | `+2` | Bonus, wenn jeder Suchbegriff trifft |

Eigenschaften:

- Ein einzelnes Vorkommen in Dateiname, Tag oder Überschrift wiegt mehr als
  viele Vorkommen im Fließtext (maximal 5 Punkte pro Begriff). Die Sortierung
  beruht nicht auf der reinen Trefferanzahl.
- Bei gleicher Punktzahl stehen Dokumente mit mehr passenden Begriffen vorn;
  danach wird aufsteigend nach Pfad sortiert (`a < b`, byteweise).
- Die Punktzahl ist auf das Dokument bezogen; `MatchedTerms` nennt die
  passenden Begriffe in Anfragereihenfolge. Die Textgewichte sind konstant.
- Optional kann `Options.RelevanceAdjustment` einen zusätzlichen Bonus
  (z. B. aus dem Feedbacksystem, siehe [`feedback.md`](feedback.md)) addieren.
  Der Callback erhält Pfad und Inhaltsrevision des Treffers, verändert die
  Treffermenge nicht und wird nur auf die Relevanzsortierung angewendet.
  Nicht endliche Rückgabewerte werden ignoriert.

### Fundstellen je Datei

`MaxMatchesPerFile` begrenzt die zurückgegebenen Fundstellen eines Dokuments.
Vor der Begrenzung werden alle Fundstellen nach Priorität geordnet
(`filename` > `tag` > `heading` > `content`, dann Zeile, Spalte, Begriff);
die ersten `MaxMatchesPerFile` bleiben erhalten. `TotalMatches` nennt die
Anzahl vor der Begrenzung. Die zurückgegebenen `Matches` stehen in
Lesereihenfolge (Zeile, Spalte, dann Typ-Priorität, Begriff).

## Ergebnisstruktur und Identität

```go
type Response struct {
    SearchID       string           // zufällige ID dieses Suchvorgangs (16 Byte, hex)
    Query          string           // Anfrage wie übergeben
    Mode           Mode             // "and" | "or"
    Terms          []string         // normalisierte, deduplizierte Begriffe
    CaseSensitive  bool
    Results        []DocumentResult // nie nil (JSON: [])
    TotalDocuments int              // Treffer vor MaxResults
    Truncated      bool             // true, wenn MaxResults gekürzt hat
    ScannedFiles   int              // gelesene .md-Dateien (inkl. übersprungener)
    Skipped        []SkippedFile    // übersprungene Dateien/Ordner mit Grund
    DurationMs     int64
}

type DocumentResult struct {
    ID           string   // SearchID + ":" + DocumentID
    DocumentID   string   // SHA-256 (hex) des vault-relativen Pfads
    Path, Name   string
    Score        float64
    MatchedTerms []string
    Revision     string   // SHA-256 (hex) des gelesenen Inhalts
    TotalMatches int
    Matches      []Match  // Lesereihenfolge
}

type Match struct {
    ID           string    // DocumentID + ":" + SHA-256(type, term, line, column, revision)
    Type         MatchType // "filename" | "heading" | "tag" | "content"
    Term         string    // Begriff wie in der Anfrage
    Heading      string    // letzte vorangehende Überschrift (leer, wenn keine)
    HeadingLevel int
    Line         int       // 1-basiert; 0 bei Dateinamen-Treffern
    Column       int       // 1-basierte Zeichenposition
    Snippet      string
}
```

Identitäten für die Feedback-Zuordnung:

- `SearchID` identifiziert einen Suchvorgang eindeutig (kryptographischer
  Zufall, 16 Byte). Jeder `Search`-Aufruf erhält eine neue ID.
- `DocumentID` ist über Suchvorgänge hinweg stabil für denselben
  vault-relativen Pfad. Gleicher Inhalt unter verschiedenen Pfaden ergibt
  verschiedene Dokument-IDs.
- `DocumentResult.ID` referenziert das konkrete Dokument innerhalb des
  Suchvorgangs.
- `Match.ID` referenziert die konkrete Fundstelle innerhalb des Dokuments.
  Sie ist für unveränderten Inhalt und gleiche Anfrage stabil und ändert sich,
  wenn sich Inhalt (Revision), Treffertyp, Begriff oder Position ändern.
- Die MCP-Schicht speichert `SearchID`, `DocumentResult.ID`, Pfad,
  Dokument-ID und Revision im zentralen SQLite-Storage, damit `vault_feedback`
  die Zuordnung serverseitig prüfen kann. Das Suchpaket selbst bleibt
  zustandslos und hält keine Daten.

## Aktualität, Fehler und übersprungene Dateien

- Es gibt keinen Cache und keinen Index. Jede Suche liest die Dateien neu;
  neue, geänderte, verschobene und gelöschte Dateien sind damit sofort
  berücksichtigt.
- Eine Suche ist **kein** transaktionaler Schnappschuss über alle Dateien:
  Änderungen zwischen dem Auflisten und dem Lesen einzelner Dateien sind
  möglich. Das Lesen einer einzelnen Datei über `vault.Read` liefert Inhalt
  und Revision konsistent aus demselben Lesevorgang.
- Verschwindet eine Datei oder ein Unterordner zwischen Auflisten und Lesen,
  bricht die Suche nicht ab; der Eintrag landet mit Grund in `Skipped`.
- Fehler bei einzelnen Dateien werden nie zu einem Fehler der gesamten Suche.

`Search` liefert nur in diesen Fällen einen Fehler:

| Fehler | Ursache |
|---|---|
| `ErrEmptyQuery` | `Query` enthält keinen Begriff |
| `ErrInvalidQuery` | nicht abgeschlossenes Anführungszeichen oder ungültiger Tag-Begriff |
| `ErrInvalidOption` | unbekannter Modus/Treffertyp, negative Zahl, `nil`-Vault |
| Fehler der Vault-API | `Folder` fehlt (`filesystem.ErrNotFound`), ist keine Ordner (`ErrNotDirectory`), verletzt die Pfadregeln (`ErrOutsideVault`, `ErrInvalidPath`), ist nicht lesbar oder ein Symlink zeigt nach außen (`ErrOutsideVault`). Fehler beim Wurzelordner der Suche brechen ab. |

`SkippedFile` (`Path`, `Reason`, `Error`):

| `Reason` | Bedeutung |
|---|---|
| `unreadable` | Datei nicht lesbar (`fs.ErrPermission`) |
| `invalid_utf8` | ungültiges UTF-8 (`filesystem.ErrNotText`) |
| `binary` | NUL-Bytes erkannt (`filesystem.ErrBinaryFile`) |
| `too_large` | Datei größer als `MaxFileBytes` |
| `vanished` | zwischen Auflisten und Lesen verschwunden, kein Verzeichnis/keine Datei mehr oder Link nicht auflösbar |
| `error` | sonstiger Lesefehler |

## Performanz und Speicher

Entscheidung: **Direkte Dateisuche ohne Index.** Für die erwartete
Vault-Größe ist die Suche ausreichend schnell, immer aktuell und ohne
zusätzliche Datenbank oder Synchronisationslogik. Ein Index (gegebenenfalls in
SQLite) wird erst eingeführt, wenn Messungen auf einem realen Vault den Bedarf zeigen;
die öffentliche `Search`-API bleibt dabei unverändert und kann intern auf
einen Index umgestellt werden.

Messung (Windows, Intel Core i7-8750H, Go 1.27.5, warmer Dateisystem-Cache,
`go test -bench BenchmarkSearchVault -benchmem`, synthetischer Vault mit
Überschriften, Frontmatter, Tags und etwa 3,5 KB pro Datei):

| Vault | Anfrage | Dauer pro Suche | Allokationen |
|---|---|---|---|
| 300 Dateien, ca. 1,1 MB | `Suchbegriff` (60 Treffer) | 383 ms | 4,4 MB, 41.229 |
| 300 Dateien, ca. 1,1 MB | `Suchbegriff Dokument` AND | 382 ms | 4,9 MB, 50.417 |
| 300 Dateien, ca. 1,1 MB | `Suchbegriff seltene` OR | 383 ms | 4,8 MB, 49.513 |
| 300 Dateien, ca. 1,1 MB | `notiz` (Dateiname) | 378 ms | 4,5 MB, 43.272 |
| 300 Dateien, ca. 1,1 MB | `Einleitung` nur Überschrift | 376 ms | 4,3 MB, 36.912 |
| 300 Dateien, ca. 1,1 MB | `#projekt` nur Tags | 374 ms | 4,8 MB, 39.017 |
| 1000 Dateien, ca. 3,7 MB | `Suchbegriff` | 1276 ms | 14,9 MB, 136.855 |
| 28 Dateien, 0,33 MB (reales 2Brain-Archiv) | `Obsidian` OR | 50 ms | nicht gemessen |

Die Laufzeit skaliert etwa linear mit der Zahl der Markdown-Dateien und der
Datenmenge (ca. 1,3 ms pro Datei auf dem Referenzsystem; die Kosten entstehen
überwiegend beim Lesen und Hashen der Dateien über die Vault-API). Die
Allokationen wachsen linear mit der Dateigröße, nicht mit einem dauerhaften
Speicherbedarf:

- Der Vault-Inhalt wird **nicht** dauerhaft im Arbeitsspeicher gehalten.
  Während einer Suche wird immer nur eine Datei gelesen und ausgewertet; ihr
  Text wird danach verworfen.
- Es werden keine Threads oder Hintergrundüberwachung gestartet.
- Erhalten bleiben nur die Ergebnisstrukturen (Pfad, Metadaten, Treffer,
  Snippets) im Umfang von `MaxResults`/`MaxMatchesPerFile`; `Skipped` wächst
  mit der Zahl der Problemdateien.
- Sehr große Markdown-Dateien werden durch `MaxFileBytes` (Vorgabe 8 MiB)
  begrenzt und als `too_large` übersprungen.
- Gleichzeitige Suchanfragen teilen sich keinen veränderlichen Zustand;
  jede Anfrage hält nur ihren eigenen Zustand. Die Parallelität wird durch
  die Dateisystemleistung begrenzt, nicht durch Sperren.

Die Benchmark-Quellen liegen in `internal/search/benchmark_test.go` und
können auf der Zielplattform erneut ausgeführt werden:

```bash
go test -run '^$' -bench 'BenchmarkSearchVault' -benchtime=5x -benchmem ./internal/search/
```

## Tests

Die Tests unter `internal/search` sind plattformunabhängig (Windows und
Linux):

- `search_test.go`: einzelne Begriffe, AND/OR, Groß-/Kleinschreibung,
  Umlaute und Sonderzeichen, Dateinamensuche, Phrasen in Anführungszeichen,
  Einschränkung der Treffertypen, ausschließlich `.md`, Revisionsabgleich mit
  der Vault-API.
- `tags_headings_test.go`: Überschriftenebenen 1–6, Schließen von `#`,
  Abschnittszuordnung, Codeblöcke, Setext, Frontmatter, Inline- und
  Frontmatter-Tags (Listen, Flow-Listen, Anführungszeichen, verschachtelte
  Tags), Abgrenzung von Überschriftentags, URL-Fragmenten, Wortanhängseln
  und Inline-Code, exakte vs. Teilstring-Tagsuche.
- `limits_results_test.go`: Ordnerbegrenzung, Ergebnis- und Fundstellenlimit,
  Snippets (Länge, Kontext, Schreibweise, mehrere Fundstellen), Relevanz-
  sortierung und dokumentierte Gewichte, Eindeutigkeit und Stabilität der IDs.
- `freshness_errors_test.go`: neue/geänderte/gelöschte/verschobene Dateien,
  fehlerhafte UTF-8-Inhalte, Binärdateien, zu große Dateien, unlesbare Dateien
  (unter Linux, nicht als root), verborgene Einträge, Symlinks (werden
  übersprungen, sofern das System Symlinks erlaubt), ungültige Eingaben,
  gleichzeitige Nutzung und Änderungen während einer laufenden Suche.
- `benchmark_test.go`: Messläufe für 300 und 1000 Dateien.

Nicht ausgeführt werden können in dieser Umgebung die Linux-Tests und
`-race` (kein Linux/WSL und kein CGO/gcc); die Tests werden für Linux
kompiliert.

## Einschränkungen

- Keine Fuzzy-Suche, keine Stemm-/Lemmatisierung, keine Relevanzberechnung
  aus der Trefferverteilung über das Dokument (nur Häufigkeit im Fließtext,
  Abdeckung und Bereichsbonus).
- Phrasen treffen nicht über Zeilengrenzen hinweg; reguläre Ausdrücke und
  Wildcards werden nicht unterstützt.
- Die YAML-Auswertung ist auf `tags`/`tag` beschränkt (Listen, Flow-Listen,
  kommagetrennte Werte); allgemeine YAML-Strukturen, gequotete Escapes oder
  Tag-Objekte werden nicht interpretiert.
- Setext-Überschriften werden nicht erkannt.
- HTML-Kommentare werden nicht gesondert behandelt; Tags darin können
  gefunden werden.
- Es gibt keine Paginierung über `MaxResults` hinaus; `Truncated` und
  `TotalDocuments` zeigen an, dass weitere Treffer existieren.
