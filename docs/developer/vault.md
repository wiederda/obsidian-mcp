# Vault-Zugriff – interne API (`internal/filesystem`)

Das Paket `internal/filesystem` stellt den sicheren Zugriff auf einen
konfigurierten Obsidian-Vault bereit. Es ist unabhängig von MCP, HTTP, STDIO
und Betriebssystemdiensten und wird von beiden Transporten gemeinsam
verwendet.

Alle Pfade in der API sind **relativ zum Vault**. Absolute Pfade, Laufwerke,
UNC-Pfade und `..`-Segmente werden abgelehnt.

## Einbindung

```go
import "obsidian-mcp/internal/filesystem"

vault, err := filesystem.Open(cfg.Vault.Path) // beim Programmstart
if err != nil {
    // verständlicher Fehler, z. B. Vault fehlt oder ist nicht lesbar
}

res, err := vault.Read("Projekte/Notiz.md", filesystem.ReadOptions{})
if err != nil {
    // z. B. errors.Is(err, filesystem.ErrNotFound)
}
fmt.Println(string(res.Content), res.Revision)
```

`Open` validiert das Verzeichnis (vorhanden, Verzeichnis, lesbar), löst
symbolische Links im Vault-Pfad einmalig auf und speichert die normalisierte,
absolute Form. Es gibt keinen Rückfall auf ein anderes Verzeichnis.

Für den MCP-Server wird stattdessen `OpenConfigured` verwendet: Strukturelle
Konfigurationsfehler (leerer Pfad, Datei statt Verzeichnis, Datei als Vorfahr)
werden sofort gemeldet; ein fehlender oder vorübergehend nicht erreichbarer
Vault-Pfad wird als Zustand „nicht verfügbar“ übernommen, sodass der Server
trotzdem starten kann:

```go
vault, err := filesystem.OpenConfigured(cfg.Vault.Path)
if err != nil {
    // Konfigurationsfehler
}
// vault.Status().Available meldet den zwischengespeicherten Zustand.
// vault.Check() prüft den konfigurierten Pfad erneut (durch den Monitor).
```

## Typen

```go
type Kind string // "file", "directory", "symlink"

type Entry struct {
    Path     string    // vault-relativ, mit "/" als Trenner
    Name     string    // letzter Pfadbestandteil
    Kind     Kind      // file | directory | symlink
    IsDir    bool      // nur echte Verzeichnisse, nicht Symlinks auf Verzeichnisse
    Extension string   // Erweiterung mit Punkt, nur bei Dateien
    Size     int64     // Bytes (bei Symlinks: der Link selbst)
    Modified time.Time // Änderungszeitpunkt
    Depth    int       // nur Tree: Tiefe relativ zum Startverzeichnis (1 = direktes Kind)
    ExternalTarget bool // Symlink: Ziel liegt außerhalb des Vaults
    BrokenLink     bool // Symlink: Ziel nicht auflösbar
}

type ReadResult struct {
    Entry    Entry
    Content  []byte
    Revision string // SHA-256 von Content, hex-kodiert
}
```

Optionen (Nullwerte bedeuten Vorgabe):

| Option | Felder | Vorgabe |
|---|---|---|
| `ReadOptions` | `MaxBytes` | `DefaultMaxReadBytes` = 8 MiB |
| `CreateOptions` | `Overwrite`, `CreateParents` | beide `false` |
| `UpdateOptions` | `ExpectRevision` | leer = keine Prüfung |
| `AppendOptions` | `ExpectRevision`, `EnsureNewline` | leer / `false` |
| `MoveOptions` | `Overwrite` | `false` |
| `DeleteOptions` | `Recursive` | `false` |
| `TreeOptions` | `MaxDepth`, `MaxEntries` | 8 / 10000 |

## Funktionen

| Funktion | Verhalten |
|---|---|
| `Open(path) (*Vault, error)` | Öffnet und validiert den Vault. Fehler bei leerem, fehlendem, nicht lesbarem Pfad oder wenn der Pfad kein Verzeichnis ist. |
| `OpenConfigured(path) (*Vault, error)` | Bindet einen Vault-Handle; strukturelle Konfigurationsfehler werden gemeldet, ein fehlender/nicht erreichbarer Pfad wird als nicht verfügbarer Vault akzeptiert. |
| `(*Vault) Root() string` | Normalisierter, absoluter Vault-Pfad. |
| `(*Vault) Status() Availability` | Zwischengespeicherter Zustand (`Available`, `LastCheck`, `LastSuccess`, `LastChange`, `Message`, `Cause`), ohne Dateisystemzugriff. |
| `(*Vault) Available() bool` | Zwischengespeicherte Verfügbarkeit, ohne Dateisystemzugriff. |
| `(*Vault) Check() Availability` | Serialisierte erneute Prüfung des konfigurierten Vault-Pfads inkl. Wurzelidentität; aktualisiert den Status und benachrichtigt den optionalen Listener bei Zustandswechsel. |
| `(*Vault) SetAvailabilityListener(func(Availability))` | Registriert einen Callback für Verfügbarkeitswechsel (ohne interne Locks während des Aufrufs). |
| `List(rel) ([]Entry, error)` | Direkte Kinder eines Verzeichnisses, nach Namen sortiert. `""`/`"."` = Vault-Wurzel. Symlinks werden als `symlink` gelistet, nicht verfolgt. |
| `Tree(rel, TreeOptions) ([]Entry, error)` | Rekursive Auflistung unterhalb eines Verzeichnisses inklusive dieses Verzeichnisses' Kinder (nicht des Startverzeichnisses selbst). `Depth` relativ zum Start, `Path` relativ zum Vault. Begrenzung über `MaxDepth` und `MaxEntries` (`ErrTooManyEntries`). Symlinks werden gelistet, aber nie betreten. |
| `Read(rel, ReadOptions) (ReadResult, error)` | Liest eine UTF-8-Textdatei vollständig und liefert Inhalt, Eintrag und Revision. Binärdateien (`ErrBinaryFile`), ungültiges UTF-8 (`ErrNotText`), zu große Dateien (`ErrTooLarge`), Verzeichnisse (`ErrIsDirectory`) werden abgelehnt. |
| `Create(rel, content, CreateOptions) (Entry, error)` | Erstellt eine neue Textdatei. Vorhandene Dateien werden nur mit `Overwrite` ersetzt. Fehlende Elternverzeichnisse nur mit `CreateParents`. Verweigert Symlinks am Zielpfad (`ErrSymlink`). |
| `Update(rel, content, UpdateOptions) (Entry, error)` | Ersetzt den Inhalt einer vorhandenen Textdatei atomar. Mit `ExpectRevision` schlägt die Änderung bei abweichendem Stand mit `ErrConflict` fehl. |
| `Append(rel, content, AppendOptions) (Entry, error)` | Hängt Text bytegenau an. `EnsureNewline` fügt ein einzelnes `\n` ein, wenn die Datei nicht auf `\n` endet (CRLF bleibt erhalten). Ebenfalls atomar und mit optionaler Revision. |
| `Move(from, to, MoveOptions) (Entry, error)` | Benennt Datei, Verzeichnis oder Symlink um bzw. verschiebt ihn. Vorhandene Ziele nur mit `Overwrite`. Verzeichnisse nicht in sich selbst. Verschiebt bei Symlinks den Link selbst. |
| `Delete(rel, DeleteOptions) error` | Löscht Datei oder Symlink; Verzeichnisse nur mit `Recursive`. Die Vault-Wurzel kann nie gelöscht werden. Bei Symlinks wird nur der Link entfernt. |
| `Exists(rel) (bool, error)` | Prüft die Existenz des Pfads selbst (bei Symlinks ohne Folgeprüfung des Ziels). Ungültige Pfade außerhalb des Vaults sind Fehler, nicht `false`. |
| `ExistingRevision(rel) (string, error)` | Liefert die Revision einer vorhandenen Textdatei, ohne sie vollständig in den Speicher zu laden. |

## Pfadregeln

Die Regeln gelten auf allen Plattformen identisch, damit sich ein Vault unter
Windows und Linux gleich verhält:

- `\` und `/` werden beide als Trennzeichen behandelt.
- Abgelehnt mit `ErrOutsideVault`: absolute Pfade (`/…`), Laufwerksbuchstaben
  (`C:…`), UNC-Pfade (`\\server\share`), jedes `..`-Segment (auch
  `a/../b`, das wird nicht „weggereinigt“).
- Abgelehnt mit `ErrInvalidPath`: NUL-Bytes, Doppelpunkte (verhindert
  NTFS-Altströme wie `datei.md:stream`), Windows-Gerätenamen (`CON`, `PRN`,
  `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, auch mit Erweiterung oder
  angehängten Leerzeichen).
- Es gibt keine automatische Korrektur eines Pfads zu einem anderen Ziel.

## Symbolische Links

- Links werden immer erkannt (`Lstat`, `filepath.EvalSymlinks`) und ihr Ziel
  wird auf den Vault begrenzt.
- **Außerhalb des Vaults:** `Read`, `Update`, `Append`, `ExistingRevision`,
  `List`, `Tree` auf dem Link oder einem Pfad darunter liefern
  `ErrOutsideVault`. `Tree` betritt verlinkte Verzeichnisse nicht (auch keine
  internen), sodass weder Zyklen noch Ausbrüche entstehen. `Create` auf einem
  Link liefert `ErrSymlink`.
- **Innerhalb des Vaults:** `Read`/`Update`/`Append` folgen dem Link und
  arbeiten auf dem Ziel (der Link bleibt Link). `List` auf einem
  verlinkten Verzeichnis folgt, `Tree` nicht.
- **`Delete` und `Move`** wirken immer auf den Link selbst, nie auf sein Ziel
  – unabhängig davon, wohin er zeigt.
- **Kaputte Links** liefern bei Inhaltsoperationen `ErrBrokenLink`, werden in
  `List`/`Tree` mit `BrokenLink` markiert, existieren für `Exists` und können
  gelöscht oder verschoben werden.

Plattformbesonderheiten:

| Plattform | Verhalten |
|---|---|
| Windows | Symlinks (Datei und Verzeichnis) sind verfügbar, wenn der Prozess die Berechtigung hat (Entwicklermodus oder erhöht). Ohne Berechtigung werden die Symlink-Tests mit `t.Skip` übersprungen, statt fehlzuschlagen. Pfadvergleiche sind case-insensitiv (`isWithin`). Laufwerks- und UNC-Regeln greifen zusätzlich zu den plattformunabhängigen Regeln immer. |
| Linux | Symlinks folgen der POSIX-Semantik. Pfadvergleiche sind case-sensitiv. Die Regeln für Laufwerke/UNC/Gerätenamen gelten absichtlich auch hier. |

## Text und Binärdateien

- Textdateien müssen gültiges UTF-8 ohne NUL-Bytes sein. `.md`-Dateien werden
  ohne jede Interpretation von Frontmatter, Tags oder Links bytegenau gelesen
  und geschrieben.
- Binärdateien und Anhänge werden von `List`/`Tree` sichtbar gemacht und können
  mit `Move`/`Delete` verwaltet werden. `Read`, `Update` und `Append` lehnen
  sie ab (`ErrBinaryFile` bzw. `ErrNotText`), damit sie nie versehentlich als
  Text verarbeitet werden.
- `Read`, `Update` und `Append` sind auf `DefaultMaxReadBytes` (8 MiB) pro
  Datei begrenzt, um den Speicher nicht unkontrolliert zu belegen.
- Ein BOM oder CRLF-Zeilenenden werden unverändert erhalten.

## Schreibverhalten und Nebenläufigkeit

- **Atomar:** `Create` mit `Overwrite`, `Update` und `Append` schreiben in eine
  temporäre Datei (`.obsidian-mcp-*.tmp`) im selben Verzeichnis, rufen `Sync`
  auf und benennen sie dann über das Ziel um. Bei einem Fehler bleibt die
  ursprüngliche Datei unverändert und die temporäre Datei wird entfernt.
  `Create` ohne `Overwrite` nutzt `O_EXCL`, um ein Überschreiben zu verhindern.
- **Revisionen:** `Read`/`ExistingRevision` liefern eine SHA-256-Revision.
  `Update`/`Append` mit `ExpectRevision` prüfen den aktuellen Inhalt vor dem
  Schreiben und erneut unmittelbar vor dem Umbenennen der temporären Datei.
  Weicht der Inhalt jeweils ab, wird der Schreibvorgang mit `ErrConflict`
  abgebrochen; die Zieldatei und ihr externer Inhalt bleiben unverändert, die
  temporäre Datei wird entfernt. Ist die Datei zwischenzeitlich gelöscht oder
  ersetzt (z. B. durch ein Verzeichnis), bricht der Schreibvorgang ebenfalls ab
  (`ErrNotFound` bzw. passender Dateifehler), ohne sie wiederherzustellen;
  Fehler beim erneuten Lesen führen zum Abbruch. Dadurch werden Änderungen
  durch andere Prozesse oder Bearbeiter mit hoher Wahrscheinlichkeit erkannt.
  Zwischen der abschließenden Revisionsprüfung und dem Umbenennen bleibt ein
  kleines Restrisiko, weil eine portable atomare Compare-and-Swap-Operation
  für Dateiinhalt und Umbenennen mit den normalen Go-Dateisystem-APIs nicht
  verfügbar ist; ein garantierter Schutz gegen sämtliche externen
  Schreibzugriffe wird nicht zugesagt. Ohne `ExpectRevision` bleibt das
  bisherige Verhalten ohne zweite Prüfung bestehen.
- **Innerhalb des Prozesses** serialisiert ein Mutex alle Schreiboperationen
  (`Create`, `Update`, `Append`, `Move`, `Delete`). Gleichzeitige `Append`s
  verlieren dadurch keine Daten.
- **Schreibgeschützte Dateien:** Dateien ohne Schreib-Bits werden mit
  `fs.ErrPermission` abgelehnt, auch wenn ein atomares Umbenennen das auf
  POSIX technisch erlauben würde.
- **Metadaten:** `Update`/`Append` erhalten die Dateirechte, aber nicht die
  ursprüngliche Änderungszeit (die Datei ist neu geschrieben).

## Fehler

Alle Fehler sind mit Kontext versehen (Pfad, Ursache) und mit `errors.Is`
prüfbar:

| Sentinel | Bedeutung |
|---|---|
| `ErrInvalidPath` | syntaktisch ungültig oder verboten (NUL, `:`, Gerätename, Vault-Wurzel unzulässig) |
| `ErrOutsideVault` | Pfad oder Symlink-Ziel außerhalb des Vaults |
| `ErrNotFound` | Pfad existiert nicht (auch fehlendes Elternverzeichnis) |
| `ErrAlreadyExists` | Ziel existiert bereits |
| `ErrNotDirectory` | Verzeichnis erwartet |
| `ErrIsDirectory` | Datei erwartet (oder rekursives Löschen nicht freigegeben) |
| `ErrNotRegularFile` | Sonderdatei statt regulärer Datei |
| `ErrSymlink` | Operation verweigert Symbolic Link (z. B. `Create` auf Link) |
| `ErrBrokenLink` | Symbolic Link mit unauflösbarem Ziel |
| `ErrBinaryFile` | NUL-Bytes erkannt |
| `ErrNotText` | kein gültiges UTF-8 |
| `ErrTooLarge` | Datei über `MaxBytes` bzw. `DefaultMaxReadBytes` |
| `ErrConflict` | Revision stimmt nicht mit dem aktuellen Inhalt überein |
| `ErrTooManyEntries` | `Tree` überschreitet `MaxEntries` |
| `ErrUnavailable` | der konfigurierte Vault selbst ist nicht verfügbar (fehlender/nicht erreichbarer Pfad, Berechtigungsentzug oder ersetzte Wurzel); bewusst getrennt von `ErrNotFound` für fehlende Dateien im verfügbaren Vault |

## Verfügbarkeit und NAS-Ausfälle

- Jede Operation prüft bei zwischengespeichert verfügbarem Vault leichtgewichtig
  die Wurzelidentität, bevor sie auf Dateien zugreift. Ist der Vault bereits
  als nicht verfügbar markiert, kehrt sie sofort mit `ErrUnavailable` zurück,
  ohne pro Anfrage einen blockierenden Probe-Aufruf auszuführen.
- Die Wurzelidentität (`os.SameFile`: Gerät/Inode auf Unix, Volumenseriennummer
  und Dateiindex auf Windows) wird beim ersten Erfolg als Basis gespeichert.
  Verschwindet der Vault oder erscheint an einem nicht eingebundenen
  NAS-Mountpoint ein lokales Platzhalterverzeichnis, wird dieses als andere
  Wurzel erkannt und nie als Vault verwendet oder beschrieben. Unter Windows
  wird die Identität dafür über einen geöffneten Handle eifrig erfasst, weil
  `os.Stat` sie sonst erst beim späteren `os.SameFile`-Vergleich über den Pfad
  nachladen würde.
- `Check()` prüft stets den tatsächlichen konfigurierten Pfad (inkl.
  Symlink-Auflösung, Verzeichnis- und Lesbarkeitsprüfung) und aktualisiert
  `LastCheck`, `LastSuccessfulCheck` und `LastStatusChange`. Ein
  zwischengespeicherter Ausfall wird nicht durch einen einzelnen
  fehlgeschlagenen Request, sondern durch den periodischen Monitor
  zurückgenommen.
- Ein Auffangwert für die Wurzelidentität entsteht erst nach einem
  erfolgreichen Zugriff. Existiert beim allerersten Start bereits ein lokales
  Platzhalterverzeichnis am konfigurierten Pfad, kann es ohne vorherige
  NAS-Verbindung nicht von einem echten leeren Vault unterschieden werden.
- Dateisystem-Systemaufrufe (auch `os.Stat`/Verzeichnisöffnung) sind nicht
  kontext- oder timeout-fähig. Bei einem hart hängenden NAS kann ein laufender
  Probe- oder Tool-Aufruf blockieren; der Monitor serialisiert Probes
  (`probeMu`) und verhindert so, dass sich Prüfungen anhäufen. Eine
  Wiederherstellung erfolgt automatisch, sobald der konfigurierte Pfad wieder
  erreichbar ist; es gibt keinen Fallback auf lokale Kopien oder andere
  Verzeichnisse.

## Sicherheitsgrenzen und Einschränkungen

- **Kein Sandboxing:** Der Schutz beruht auf Pfadprüfung in der Anwendung. Ein
  Prozess mit Dateisystemrechten könnte den Vault weiterhin direkt lesen; die
  API verhindert das nicht.
- **TOCTOU:** Pfadprüfung und Dateizugriff sind getrennte Systemaufrufe. Ein
  lokaler Angreifer mit Schreibrechten im Vault könnte in diesem Fenster
  Symlinks austauschen. Dadurch wird das Fenster verkleinert (aufgelöste
  reale Pfade, `Lstat` vor der Operation, `O_EXCL` beim Erstellen), aber nicht
  vollständig geschlossen. Go-Standardmittel bieten kein `openat2`/`O_NOFOLLOW`
  plattformübergreifend.
- **Keine prozessübergreifende Dateisperre:** Revisionen erkennen fremde
  Änderungen nur, wenn der Aufrufer `ExpectRevision` setzt. Ein Aufruf ohne
  Revision überschreibt eine zwischenzeitlich geänderte Datei. Mit
  `ExpectRevision` wird die Revision vor dem Schreiben und erneut unmittelbar
  vor dem Umbenennen geprüft; zwischen letzter Prüfung und Umbenennen bleibt
  ein kleines Restfenster, das mit den verfügbaren Go-Dateisystem-APIs nicht
  atomar geschlossen werden kann.
- **Keine Rechteprüfung:** Die API prüft keine Benutzerrechte oder ACLs und
  keine Virenscanner-/Cloud-Sperren. Zugriffsfehler des Betriebssystems werden
  weitergereicht.
- **Dateisystemgrenzen:** Atomarität hängt von Umbenennen im selben
  Verzeichnis ab. Netzwerkfreigaben oder exotische Dateisysteme können
  abweichendes Verhalten zeigen.
- **Binär-Erkennung ist ein Heuristik-Schutz:** NUL-Bytes und ungültiges
  UTF-8 werden erkannt; eine Binärdatei, die rein zufällig gültiges UTF-8
  ohne NUL-Bytes ist, wird als Text behandelt.
- **Kein Index, keine Interpretation:** Das Paket legt keine Datenbank an und
  interpretiert keine Markdown-Struktur.
- Die `.obsidian`-Konfiguration des Vaults ist erreichbar, sofern sie im
  Vault liegt; es gibt keine gesonderte Sonderbehandlung.

## Tests

Die Tests unter `internal/filesystem` decken ab:

- `operations_test.go`: Open, List, Tree, Read, Create, Update, Append, Move,
  Delete, Exists, Revisionskonflikte (einschließlich deterministischer externer
  Änderung, Löschung und Ersetzung zwischen den Revisionsprüfungen für Update
  und Append), paralleles Appending, schreibgeschützte Dateien, unlesbare
  Dateien, nicht beschreibbare Verzeichnisse, keine zurückbleibenden temporären
  Dateien.
- `security_test.go`: Traversal über `..`, gemischte Trennzeichen, absolute
  Pfade, Laufwerks- und UNC-Pfade, Gerätenamen/Doppelpunkte, Symlinks auf
  externe Dateien und Verzeichnisse, interne Symlinks, kaputte Symlinks,
  Schutz des Vault-Wurzelverzeichnisses.
- `path_test.go`: Pfadnormalisierung, Ablehnungsregeln, Containment-Prüfung.
- `availability_test.go`: Start mit fehlendem Vault und Wiederherstellung,
  strukturelle Konfigurationsfehler, Wurzelersetzung durch lokales
  Platzhalterverzeichnis ohne Schreibzugriff, entfernte Vault-Wurzel,
  UNIX-Berechtigungsausfall, Zeitstempel und Listener-Ereignisse nur bei
  Zustandswechseln.

Plattformabhängige Tests werden nur übersprungen, wenn die Prüfung auf der
Plattform nicht aussagekräftig ist (Lese-/Verzeichnisrechte unter Windows oder
als root). Wird unter Windows kein Symlink erstellt (fehlende Berechtigung),
werden die Symlink-Tests übersprungen statt falsch zu schlagen.
