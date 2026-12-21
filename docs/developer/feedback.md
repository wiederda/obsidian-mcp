# Feedbacksystem für Suchergebnisse (`internal/feedback`)

Das Feedbacksystem ergänzt die lokale Suche um ausdrücklich vom MCP-Client
abgegebene Bewertungen einzelner Suchergebnisse. Es ersetzt oder beschränkt die
Textsuche nicht: Bewertungen sind ausschließlich ein zusätzlicher
Relevanzfaktor. Bewertungen entstehen nur durch einen Aufruf der internen API
oder des MCP-Tools `vault_feedback`; Lesen oder Abrufen einer Datei erzeugt
niemals automatisch Feedback.

## Interne API (`internal/feedback`)

Die API ist unabhängig von MCP, STDIO und HTTP und verwendet für alle
Datenbankzugriffe ausschließlich die zentrale Storage-Schicht
(`internal/storage`). Das Paket enthält kein SQL und öffnet keine eigenen
SQLite-Verbindungen.

Wesentliche Typen und Funktionen:

```go
svc := feedback.New(store)

// Suchvorgang und Ergebnis-Identitäten für spätere Zuordnung speichern.
err := svc.RecordSearch(resp)

// Ausdrückliches Feedback speichern (jeder Aufruf erzeugt ein neues Ereignis).
fb, err := svc.AddFeedback(feedback.FeedbackRequest{
    SearchID: resp.SearchID,
    ResultID: result.ID,
    Rating:   feedback.RatingUseful, // useful | not_useful | neutral
    Reason:   "hilfreiche Erklärung",
}, revisionChecker)

// Historie und Score abrufen.
history, err := svc.HistoryForDocument("notes/a.md")
resultHistory, err := svc.HistoryForSearchResult(resp.SearchID, result.ID)
score, err := svc.ScoreForDocument("notes/a.md")            // alle Revisionen
revScore, err := svc.ScoreForRevision("notes/a.md", rev)    // exakte Revision
weights, err := svc.SearchWeights()                         // Gewichte für Suche
```

- `RecordSearch` speichert nur Such-ID, Suchbegriff, Modus, Zeitpunkt sowie
  Ergebnis-ID, relativen Pfad, Dokument-ID und Inhalts-Hash (Revision) der
  zurückgegebenen Ergebnisse – keine Markdown-Inhalte.
- `AddFeedback` prüft Bewertungswert, Länge der Begründung (höchstens 2000
  Unicode-Zeichen), Zuordnung von Such-ID und Ergebnis-ID sowie – sofern ein
  `RevisionChecker` übergeben wird – Existenz und unveränderte Revision der
  Datei. Bei einem Fehler wird nichts gespeichert.
- Ein Dokument bzw. ein Suchergebnis darf mehrfach bewertet werden. Jede
  Bewertung ist ein eigenständiges, unveränderliches Ereignis; vorhandene
  Bewertungen werden nie überschrieben.
- Die Historie bleibt auch erhalten, wenn die ursprüngliche Datei später
  gelöscht oder verschoben wird.
- `ErrInvalidRating`, `ErrReasonTooLong`, `ErrUnknownSearch`, `ErrUnknownResult`,
  `ErrResultMismatch`, `ErrDocumentChanged`, `ErrDocumentMissing` und
  `ErrUnavailable` sind stabile Fehlerwerte der API.

## Scoreberechnung

Der Dokument-Score wird dynamisch aus den gespeicherten Ereignissen berechnet;
ein Gesamtwert wird nicht dauerhaft gespeichert. Die Formel ist in
`ComputeScore` gekapselt (`internal/feedback/feedback.go`):

```text
score = (positive - negative) / (positive + negative)
```

- `useful` zählt positiv, `not_useful` negativ.
- `neutral` wird bei der Berechnung nicht berücksichtigt.
- Gibt es keine positiven oder negativen Bewertungen, ist `Score.Valid` false
  und es gibt keinen Score.
- Ansonsten liegt der Wert im Bereich `[-1, +1]`.

Beispiele:

| Bewertungen | Score |
|---|---:|
| 3 × useful | +1,00 |
| 2 × useful, 1 × not_useful | +0,33 |
| 1 × useful, 1 × not_useful | 0,00 |
| 3 × not_useful | −1,00 |
| nur neutral | kein Score |
| keine Bewertungen | kein Score |

`ScoreForDocument` aggregiert alle Revisionen eines Pfads für die Historie;
für die Suche und für die Score-Ausgabe des MCP-Tools wird ausschließlich die
revisionsgenaue Berechnung (`ScoreForRevision`) verwendet.

## Einfluss auf die Suche

Die Suchoption `search.Options.RelevanceAdjustment` nimmt einen optionalen
Callback `func(path, revision string) float64` entgegen, der die
Textrelevanz eines Treffers additiv ergänzt. Die MCP-Schicht übergibt dort
`Weights.Bonus` aus `feedback.Service.SearchWeights()`.

Gewichtungsformel (`MaxRelevanceBonus = 2.0`, `FullConfidenceRatings = 3.0`):

```text
bonus = MaxRelevanceBonus * score * min(1, (positive + negative) / FullConfidenceRatings)
```

Eigenschaften und verbindliche Regeln:

1. Die ursprüngliche Textrelevanz bleibt die Grundlage; der Bonus wird nur
   addiert.
2. Der Bonus liegt zwischen `-2.0` und `+2.0`. Ein einzelnes `useful` ergibt
   `+0.67`, drei `useful` ergeben `+2.0`; analog sinkt der Bonus bei negativen
   Bewertungen. Die Skalierung mit der Anzahl informativer Bewertungen schützt
   vor einseitiger Gewichtung durch einzelne Bewertungen.
3. Nicht bewertete Dokumente und Dokumente mit ausschließlich neutralen
   Bewertungen erhalten `0`.
4. Ein negativer Bonus reduziert nur die Relevanz. Ein passendes Dokument
   bleibt in `Results`, solange das Ergebnislimit es nicht aufgrund der
   Sortierung abschneidet; es wird nie dauerhaft ausgeschlossen.
5. Die Treffermenge (alle Dokumente, die die Suchanfrage inhaltlich erfüllen)
   ändert sich durch Feedback nicht. Nur die Reihenfolge und damit bei
   gesetztem `MaxResults` die Auswahl der vordersten Treffer kann sich ändern.
6. Feedback wird nur auf die exakte Inhaltsrevision angewendet, für die es
   abgegeben wurde. Nach einer Bearbeitung des Dokuments erhält der neue Inhalt
   keinen Bonus aus alten Bewertungen; die historischen Ereignisse bleiben
   erhalten.
7. Ist der Feedback-Speicher vorübergehend nicht verfügbar, läuft die normale
   Suche ohne Gewichtung weiter; die Aufzeichnung des Suchvorgangs entfällt in
   diesem Fall.

Die Gewichte sind zentral in `internal/feedback/feedback.go` definiert und
können dort angepasst werden, ohne historische Datensätze zu verändern. Die
Formel und das Skalierungsverhalten sind durch Tests in
`internal/feedback/feedback_test.go` abgesichert.

## Datenhaltung (`internal/storage`)

Die zentrale SQLite-Schicht verwendet `modernc.org/sqlite` (pure Go, kein CGO,
Windows- und Linux-tauglich). Die Datenbank wird über `storage.path` in der
JSON-Konfiguration festgelegt, relative Pfade werden gegen das
Konfigurationsverzeichnis aufgelöst. Der Standardpfad ist `data/feedback.db`.
Ein Pfad innerhalb des Vaults wird abgelehnt.

Beim Programmstart wird die Datenbank geöffnet, konfiguriert und migriert:

- `PRAGMA busy_timeout = 5000`
- `PRAGMA journal_mode = WAL`
- `PRAGMA synchronous = NORMAL`
- `PRAGMA foreign_keys = ON`
- Eine Verbindung pro Prozess (`SetMaxOpenConns(1)`), WAL und Busy-Timeout für
  parallele Zugriffe mehrerer Prozesse auf derselben lokalen Datei.
- Beschädigte oder nicht zugängliche Datenbanken führen zu einem Fehler und
  werden weder überschrieben noch still neu erstellt.

Das Schema ist über `PRAGMA user_version` versioniert (`SchemaVersion = 3`).
Migrationen laufen transaktional und werden nicht erneut angewendet:

| Version | Inhalt |
|---|---|
| 1 | `searches` (Search-ID, Query, Modus, Ordner, Zeitpunkt) und `search_results` (Search-ID, Ergebnis-ID, Pfad, Dokument-ID, Revision) |
| 2 | `feedback` (Feedback-ID, Search-ID, Ergebnis-ID, Pfad, Dokument-ID, Inhalts-Hash, Bewertung mit `CHECK`-Constraint, Begründung, Zeitpunkt) |
| 3 | Index `idx_searches_created_at` für die Aufbewahrungsbereinigung der Suchhistorie |

Zusätzliche Indizes bestehen auf `search_results(result_id)`,
`idx_searches_created_at(created_at, search_id)`, `feedback(path)`,
`feedback(path, content_hash)` und `feedback(search_id, result_id)`. Es werden
keine vollständigen Markdown-Inhalte, Anhänge oder Zugangsdaten gespeichert.
`CheckIntegrity()` führt SQLites `integrity_check` aus.

### Aufbewahrung der Suchhistorie

Jeder erfolgreiche `vault_search` zeichnet den Suchvorgang mit Such-ID, Query
(maximal 2048 Bytes), Modus, Ordner, Zeitpunkt sowie den Ergebnis-Identitäten
auf. Damit die Datenbank im Dauerbetrieb nicht unbegrenzt wächst, bereinigt
`RecordSearch` die Suchhistorie nach folgenden Vorgaben:

- Suchvorgänge, die älter als 30 Tage sind (`DefaultSearchRetention`), werden
  entfernt.
- Zusätzlich bleiben höchstens die neuesten 5000 nicht referenzierten
  Suchvorgänge erhalten (`DefaultSearchHistoryKeep`).
- Suchvorgänge, auf die sich Feedback-Ereignisse beziehen, sowie die
  Feedback-Ereignisse selbst werden **nie** durch die Aufbewahrung gelöscht.
- Die zugehörigen `search_results` werden per `ON DELETE CASCADE` mit dem
  Suchvorgang entfernt.

## MCP-Tool `vault_feedback`

Das Tool wird immer angeboten und verwendet die interne Feedback-API. Die
MCP-Schicht zeichnet jeden erfolgreichen `vault_search`-Aufruf samt
Ergebnis-Identitäten auf, damit Feedback serverseitig geprüft werden kann.

Eingabeparameter:

| Parameter | Pflicht | Bedeutung |
|---|---|---|
| `search_id` | ja | `search_id` aus der `vault_search`-Antwort |
| `result_id` | ja | `results[].id` aus derselben `vault_search`-Antwort |
| `rating` | ja | `useful`, `not_useful` oder `neutral` (Groß-/Kleinschreibung und umgebende Leerzeichen werden toleriert) |
| `reason` | nein | optionale Begründung, höchstens 2000 Unicode-Zeichen |

Ein Pfad ist kein Eingabeparameter. Pfad, Dokument-ID und Inhalts-Hash werden
serverseitig aus dem aufgezeichneten Suchergebnis gelesen; zusätzliche
Argumente werden von der Schemaprüfung abgelehnt. Der Client kann daher weder
eine beliebige Ergebnis-ID noch einen fremden Dokumentpfad bewerten.

Ausgabe:

```json
{
  "feedback_id": 1,
  "search_id": "...",
  "result_id": "...",
  "path": "notes/a.md",
  "rating": "useful",
  "reason": "hilfreiche Erklärung",
  "created_at": "2026-...",
  "score_after": 1.0
}
```

`score_after` ist der aktuelle, revisionsgenaue Score des bewerteten Dokuments
nach dem Speichern des Ereignisses. Jeder erfolgreiche Aufruf erzeugt ein neues
Ereignis und überschreibt keine frühere Bewertung.

### Fehlerfälle

| Situation | Fehlercode (`error.code`) |
|---|---|
| ungültiger Bewertungswert oder Begründung zu lang | `invalid_feedback` |
| unbekannte Such-ID | `unknown_search` |
| unbekannte Ergebnis-ID | `unknown_result` |
| Ergebnis-ID gehört zu einem anderen Suchvorgang | `result_mismatch` |
| Dokument wurde seit der Suche verändert | `document_changed` |
| Dokument existiert nicht mehr | `document_missing` |
| Feedback-Speicher nicht verfügbar oder SQLite-Schreibfehler | `storage_error` |
| unerwarteter Fehler bei der Revisionsprüfung | `storage_error` |

Fehlermeldungen enthalten keine absoluten Pfade oder rohen Betriebssystem- bzw.
SQLite-Fehlertexte; diese werden nur auf STDERR protokolliert. Ein ungültiger
oder fehlgeschlagener Aufruf speichert nichts.

## Tests

Automatisierte Tests unter Windows und Linux (bzw. plattformübergreifend
kompilierbar) decken ab:

- `internal/storage/storage_test.go`: Initialisierung, Migrationen,
  WAL-Modus, Integritätsprüfung, Wiederöffnen, beschädigte Datenbank,
  zukünftige Schema-Version, Transaktions-Rollback, Zuordnung und Historie.
- `internal/feedback/feedback_test.go`: alle Bewertungswerte, Begründung,
  mehrfache Bewertungen, unveränderte Historie, Score-Tabelle, Bonusformel,
  unbekannte/falsche IDs, geänderte/gelöschte Dokumente, historische Bewertung
  nach Löschung, Suchintegration (positiv, negativ, neutral, neue Dokumente,
  unveränderte Treffermenge, Revisionsbindung) sowie parallele Schreib- und
  Lesezugriffe.
- `internal/mcp/feedback_tools_test.go`: MCP-Tool `vault_feedback`,
  strukturierte Fehlercodes, serverseitige Pfad-/Zuordnungsprüfung,
  Immunität gegen eingeschleusten Pfadparameter, Suche mit positivem und
  negativem Feedback.
- `cmd/obsidian-mcp/stdio_test.go`: End-to-End-Aufruf über STDIO inklusive
  Suche, Feedback, Datenbankanlage und Fehlerfall bei beschädigter Datenbank.

## Einschränkungen

- Nicht referenzierte Suchvorgänge werden nach 30 Tagen bzw. oberhalb von
  5000 Einträgen entfernt; Feedback-Ereignisse und die von ihnen referenzierten
  Suchvorgänge bleiben dauerhaft erhalten. Es gibt keine automatische Löschung
  oder Kürzung von Feedback-Ereignissen.
- Es gibt keine automatischen Bewertungen, keine semantische Suche und keine
  externen Feedbackdienste.
- Backup und Wiederherstellung der SQLite-Datei sind nicht Teil dieses
  Auftrags; die Datenbank liegt unabhängig vom Vault unter `storage.path`.
