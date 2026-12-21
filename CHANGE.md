# Entwickler- und Änderungshistorie

Dieses Dokument bündelt Entwicklungsziele, Architektur, technische
Entscheidungen, Implementierungsstand, Datenbank- und Schnittstellenänderungen,
Sicherheitsmaßnahmen, bekannte technische Schulden und relevante Testergebnisse
von `obsidian-mcp`.

Die Anwenderdokumentation beginnt in [`README.md`](README.md). Fachliche
Detailbeschreibungen der internen Pakete stehen unter
[`docs/developer/`](docs/developer/).

**Stand:** 2026-12-20, Aufträge 1 bis 9a umgesetzt, Auftrag 10
(Anwenderdokumentation) abgeschlossen. Maßgeblich ist stets der aktuelle
Repository-Stand; ältere Auftragstexte oder frühere README-Fassungen können
überholte Zwischenstände enthalten.

## Entwicklungsziele und Projektentscheidungen

`obsidian-mcp` ist ein lokaler MCP-Server (Model Context Protocol), der einen
Obsidian-Vault für KI-Agenten wie OpenCode oder Codex zugänglich macht. Der
Vault bleibt die maßgebliche Datenquelle; SQLite dient ausschließlich
zusätzlichen Anwendungsdaten (Suchhistorie, Feedback).

Zentrale Entscheidungen:

| Thema | Entscheidung | Begründung |
|---|---|---|
| Sprache | Go, Modul `obsidian-mcp` | Cross-Builds für Windows/Linux, einfache Verteilung |
| Abhängigkeiten | `github.com/modelcontextprotocol/go-sdk v1.9.1`, `modernc.org/sqlite v1.41.0`, `golang.org/x/sys v0.41.0` | MCP-Protokoll und SQLite ohne CGO; SQLite ist in die Binärdatei integriert |
| Architektur | Fachlogik unabhängig von Transport und Betriebsform | STDIO, HTTP, Windows-Dienst, systemd und Docker nutzen dieselben Pakete und Tool-Handler |
| Vault-Zugriff | Alle Dateizugriffe über `internal/filesystem` | Einheitliche Pfad-, Symlink- und Revisionsregeln für alle Transporte |
| Suche | Direkte Dateisuche über die Vault-API, kein Index | Immer aktuell, kein Synchronisationsaufwand; ein Index bleibt spätere Option hinter unveränderter API |
| Storage | SQLite über zentrale Schicht `internal/storage` | Kein SQL in anderen Paketen; kontrollierte Migrationen und Integritätsprüfung |
| Feedback | Nur ausdrücklich über `vault_feedback`; unveränderliche Ereignisse | Keine automatische Ableitung aus Lesezugriffen; revisionsgenauer Bonus |
| Transporte | STDIO und MCP Streamable HTTP mit demselben Server | Lokaler Einstieg und zentrale Bereitstellung ohne zweite Fachlogik |
| Konfiguration | Eine strikte JSON-Datei, relative Pfade relativ zur Konfigurationsdatei | Konfiguration und Datenverzeichnis bleiben gemeinsam verschiebbar |
| Betriebsformen | Manuell (`serve`), nativer Dienst (Windows SCM/systemd), Docker | Dienst- und Containerverwaltung durch das Betriebssystem, keine eigene Service-Engine |
| Version | `core.Version`, Standard `0.1.0`, per `-ldflags "-X obsidian-mcp/internal/core.Version=<version>"` überschreibbar | Build-Information ohne Codewiederholung |

## Architektur und interne Komponenten

```text
cmd/obsidian-mcp/   CLI (version, config, stdio, serve, healthcheck, service)
internal/config/    JSON-Konfiguration, Vorgaben, Pfadauflösung, Validierung
internal/core/      Name, Version, Health-Pfad
internal/filesystem Vault-API: Pfadregeln, Symlinks, Lese-/Schreiboperationen,
                    Atomarität, Revisionen, Verfügbarkeit/Wurzelidentität
internal/search/    Lokale Volltextsuche auf .md-Dateien
internal/storage/   SQLite-Verbindung, Schema, Migrationen, Retention, Integrität
internal/feedback/  Suchhistorie, Feedback-Ereignisse, Scores, Relevanzbonus
internal/mcp/       MCP-Server, Tools, Resource, Fehlerabbildung,
                    Streamable HTTP, Authentifizierung, /healthz, Statusmonitor
internal/service/   Native Dienstintegration Windows SCM / Linux systemd
config/             Beispielkonfigurationen (lokal und Docker)
docker/             Docker-/CI-/Compose-Dateien (siehe technische Schulden)
docs/               Anwender- und Entwicklerdokumentation
build/              Cross-Build-/Testskript
```

Grundsätze:

1. Obsidian-Funktionalität ist nicht an einen MCP-Transport gebunden.
2. STDIO und HTTP rufen dieselben Tool-Handler und internen APIs auf; im
   HTTP-Paket gibt es keine eigene Fachlogik.
3. Kernlogik ist unabhängig von Betriebssystemdiensten; Plattformcode ist auf
   `internal/service` sowie Dateisystem-/SCM-/systemd-spezifische Teile begrenzt.
4. Die Vault-Dateien bleiben die maßgebliche Datenquelle; SQLite ersetzt sie
   nicht.
5. Fehler einzelner Anfragen oder Dateien beenden weder Server noch andere
   Clients/Sessions.

## Abgeschlossene Implementierungsaufträge

### Auftrag 1 – Projektgrundlage und Architektur

- Go-Modul, CLI-Gerüst, JSON-Konfiguration mit Vorgaben und gesammelter
  Validierung, Tests, Windows-/Linux-Builds.
- Befehle zunächst `version`, `config`, `stdio`, `serve`, `help`; `stdio` und
  `serve` meldeten anfangs klar „noch nicht implementiert“ (Exit-Code 1),
  statt Funktionalität vorzutäuschen.
- Exit-Codes: `0` Erfolg, `1` Laufzeit-/Konfigurationsfehler, `2`
  Aufruf-/Syntaxfehler. STDOUT nur für Ergebnisse/Protokoll, STDERR für
  Diagnosen.
- Konfigurationssuche `-config` > `OBSIDIAN_MCP_CONFIG` > plattformabhängiger
  Standardpfad; relative Pfade relativ zur Konfigurationsdatei; unbekannte
  JSON-Felder und Daten nach dem Objekt werden abgelehnt.
- Vorgaben: `storage.path=data/feedback.db`, `server.address=127.0.0.1`,
  `server.port=49190`. Leere Platzhalterpakete wurden vermieden.

### Auftrag 2 – Sicherer Vault-Zugriff (`internal/filesystem`)

- Vault-relative Pfade für alle Operationen; Ablehnung absoluter Pfade,
  Laufwerke, UNC-Pfade, jedes `..`-Segments, NUL-Bytes, Doppelpunkte,
  Windows-Gerätenamen (auch mit Erweiterung/Leerzeichen) und Symlinks aus dem
  Vault heraus.
- Symlink-Behandlung über `Lstat`/`EvalSymlinks`; `Tree` betritt keine
  verlinkten Verzeichnisse; `Move`/`Delete` wirken auf den Link selbst;
  kaputte Links werden markiert und können gelöscht/verschoben werden.
- Textoperationen nur für gültiges UTF-8 ohne NUL-Bytes, maximal 8 MiB pro
  Datei (`DefaultMaxReadBytes`); Binärdateien werden aufgelistet und können
  verwaltet, aber nicht als Text gelesen/geändert werden.
- Atomare Schreibvorgänge über temporäre Datei `.obsidian-mcp-*.tmp` im selben
  Verzeichnis, `Sync` und Umbenennen; `Create` ohne `Overwrite` nutzt `O_EXCL`.
- SHA-256-Revisionen; `Update`/`Append` mit `ExpectRevision` liefern bei
  Abweichung `ErrConflict`. Schreiboperationen sind innerhalb des Prozesses
  serialisiert.
- APIs: `List`, `Tree`, `Read`, `Create`, `Update`, `Append`, `Move`, `Delete`,
  `Exists`, `ExistingRevision`; Optionen u. a. `CreateParents`, `Overwrite`,
  `ExpectRevision`, `EnsureNewline`, `Recursive`, `MaxDepth` (8),
  `MaxEntries` (10000).
- Plattformunterschiede dokumentiert: Windows case-insensitive Pfadvergleiche,
  Symlink-Rechte; Linux case-sensitiv; Laufwerks-/UNC-/Gerätenamenregeln gelten
  absichtlich auf beiden Plattformen.

### Auftrag 3 – Lokale Suche (`internal/search`)

- Zustandslose Suche direkt auf `.md`-Dateien (Endung auch `.MD`) über die
  Vault-API; keine Indexdatei, keine externe Abhängigkeit, keine Cloud- oder
  Embedding-Dienste.
- Literale Begriffe (kein Regex/Wildcard), Phrasen in doppelten
  Anführungszeichen (innerhalb einer Zeile), Standard-AND, optional OR;
  Duplikate werden entfernt.
- Treffertypen `filename`, `heading`, `tag`, `content`; ATX-Überschriften
  Ebenen 1–6; Obsidian-Tags im Fließtext und YAML-Frontmatter (verschachtelt);
  `#tag` trifft exakt den vollständigen Tag, einfache Begriffe als Teilstring.
- Versteckte Einträge (`.`-Präfix) werden übersprungen, außer der Ordner wird
  ausdrücklich als `Folder` gewählt; Symlinks werden nicht verfolgt.
- Vorgaben: `MaxResults=20`, `MaxMatchesPerFile=10`, `SnippetLength=160`,
  `MaxFileBytes=8 MiB`, `Mode=AND`, `CaseSensitive=false`.
- Relevanzgewichte: Dateiname 10, Tag 8, Überschrift 6, Inhalt
  `1.5*ln(1+n)` maximal 5, Abdeckung 4, alle Begriffe +2; optionaler additiver
  Feedback-Bonus.
- Einzelne fehlerhafte/unlesbare/verschwundene Dateien brechen die Suche nicht
  ab, sondern landen in `Skipped` mit Grund (`unreadable`, `invalid_utf8`,
  `binary`, `too_large`, `vanished`, `error`).

### Auftrag 4 – MCP-Server über STDIO (`internal/mcp`)

- MCP-Server mit `github.com/modelcontextprotocol/go-sdk`; STDIO-Transport, bei
  dem STDOUT ausschließlich dem Protokoll vorbehalten bleibt und Logs auf
  Warn-Ebene nach STDERR gehen.
- Tool-Handler mit Eingabevalidierung, stabilen strukturierten Fehlercodes im
  JSON-Text (`{"error":{"code":...,"message":...}}`) und Panic-Schutz
  (`internal_error`).
- Anbindung an Vault- und Such-API; Suchläufe werden für späteres Feedback
  aufgezeichnet.

### Auftrag 5 – SQLite-Datenhaltung (`internal/storage`)

- `modernc.org/sqlite` (pure Go, kein CGO), eine Verbindung pro Prozess
  (`SetMaxOpenConns(1)`), `WAL`, `busy_timeout=5000`, `synchronous=NORMAL`,
  `foreign_keys=ON`.
- Schema über `PRAGMA user_version` versioniert; Migrationen transaktional.
  Aktueller Stand: **Schemaversion 3**.
  - Version 1: `searches`, `search_results`
  - Version 2: `feedback` (append-only, `CHECK`-Constraint für Bewertung)
  - Version 3 (Auftrag 9): Index `idx_searches_created_at(created_at, search_id)`
- Beschädigte/nicht zugängliche Datenbanken werden nicht still überschrieben
  oder neu initialisiert; `CheckIntegrity()` führt `integrity_check` aus.
- Keine vollständigen Markdown-Inhalte, Anhänge oder Zugangsdaten in der
  Datenbank.

### Auftrag 6 – Feedbacksystem (`internal/feedback`)

- API unabhängig von MCP/Transport; alle Datenbankzugriffe über
  `internal/storage`.
- `RecordSearch` speichert Such-ID, Query (max. 2048 Bytes), Modus, Ordner,
  Zeitpunkt und Ergebnis-Identitäten (relativer Pfad, Dokument-ID,
  Inhalts-Revision).
- `AddFeedback` speichert unveränderliche Ereignisse; Bewertungen `useful`,
  `not_useful`, `neutral`; optionale Begründung max. 2000 Unicode-Zeichen;
  Zuordnung und optional Existenz/Revisionsgleichheit der Datei werden geprüft
  (`invalid_feedback`, `unknown_search`, `unknown_result`, `result_mismatch`,
  `document_changed`, `document_missing`, `storage_error`).
- Dokument-Score `(positive - negative) / (positive + negative)`; `neutral`
  zählt nicht; keine positiven/negativen Bewertungen ergeben keinen Score.
- Relevanzbonus für die Suche:
  `2.0 * score * min(1, (positive + negative) / 3)`, rein additiv, auf exakte
  Inhaltsrevision begrenzt. Negative Bewertungen schließen Dokumente nie aus,
  nur die Reihenfolge kann sich ändern.
- Lesen einer Datei erzeugt niemals automatisch Feedback. Historie bleibt auch
  nach Löschen/Verschieben der Datei erhalten.
- MCP-Tool `vault_feedback`.

### Auftrag 7 – MCP über HTTP Streamable HTTP

- Befehl `serve`; SDK-Streamable-HTTP-Handler mit denselben Tools/APIs wie
  STDIO; zustandsbehaftete Sessions, Standard-Timeout inaktiver Sessions
  30 Minuten; DELETE beendet Sessions, unbekannte Session-IDs liefern 404.
- Standardbindung Loopback `127.0.0.1:49190`, Endpunkt `/mcp` (konfigurierbar
  über `server.path`).
- Authentifizierung: statisches Bearer-Token; Konfiguration nennt nur den Namen
  der Umgebungsvariable (`server.auth.token_env`), Wert aus Umgebung oder
  `<NAME>_FILE`; konstanter Zeitvergleich; Token wird nie geloggt. Nicht-lokale
  Bindung ohne Token wird beim Start abgelehnt. `/healthz` ist bei
  konfigurierter Authentifizierung ebenfalls geschützt.
- Kein eigenes TLS; Reverse Proxy empfohlen.
- Mehrere Clients/Sessions getrennt; Schreiboperationen im Prozess serialisiert,
  Revisionsprüfung über `expect_revision`.
- Geordneter Shutdown bei `SIGTERM`/`Ctrl+C` mit `server.shutdown_timeout`
  (Vorgabe 10 s), danach Schließen verbleibender Verbindungen und der
  SQLite-Verbindung.

### Auftrag 8 – Serviceintegration und Docker-Betrieb

**Native Dienste (`internal/service`, `service`-CLI):**

- Stabile Dienstnamen `obsidian-mcp`; Windows-Anzeigename
  `Obsidian MCP Server`, Dienstkommandozeile `"<exe>" serve -config "<abs
  config>"`, Standardkonto `NT AUTHORITY\LocalService`, Recovery 5 s/10 s/30 s
  (Zähler-Reset 86400 s) auch für Non-Crash-Failures.
- Linux-systemd-Unit `/etc/systemd/system/obsidian-mcp.service` mit
  `Type=simple`, `After/Wants=network-online.target`, `StartLimitIntervalSec=60`,
  `StartLimitBurst=5`, `Restart=on-failure`, `RestartSec=5s`, `KillSignal=SIGTERM`,
  `NoNewPrivileges=true`, `PrivateTmp=true`; `TimeoutStopSec` =
  `shutdown_timeout + 10s` (mindestens 15 s). Standardbenutzer
  `obsidian-mcp`; Root wird abgelehnt.
- Befehle `service install|uninstall|status`. `install` validiert die
  Konfiguration, speichert Ausführbar- und Konfigurationspfad absolut und
  verweigert nicht-lokale Bindungen ohne Authentifizierung. Bei gesetztem
  `server.auth.token_env` ist `-env-file` mit geschützter `KEY=VALUE`-Datei
  erforderlich (Linux Modus `0600`); Windows speichert die Einträge in der
  Dienstumgebung (Registry `Environment`).
- `uninstall` stoppt einen laufenden Dienst kontrolliert und entfernt nur die
  Registrierung; Konfiguration, SQLite-Datenbank, Vault und Logs bleiben
  erhalten. `status` fragt den echten Dienstmanager ab (keine lokale
  Statusdatei).
- Flags: `-config`, `-user`, `-group` (Linux), `-password-env`,
  `-start auto|manual` (Windows zusätzlich `delayed`), `-env-file`.
- Der Mini-Auftrag zur Dienst-CLI ist in diesen Befehlen umgesetzt; die
  Dienstverwaltung erfolgt über SCM/systemd, nicht über eine eigene
  Statusdatei oder Vault-Marker.

**Docker (Dateien unter `docker/`):**

- Zielplattform ausschließlich `linux/amd64`; `docker/Dockerfile` besteht aus
  einer Fetch-Stage (`alpine:3`), die bei leerem `VERSION` automatisch das
  neueste GitHub-Release ermittelt (`/releases/latest`) und die vorgebaute
  Linux-AMD64-Binärdatei samt `.sha256`-Datei direkt aus dem GitHub-Release
  (`https://github.com/<REPOSITORY>/releases/download/v<VERSION>/...`) lädt.
  Sie prüft das Prüfsummenformat und die Datei mit `sha256sum -c` (optional
  zusätzlich gegen `EXPECTED_SHA256`). Die Runtime-Stage
  `gcr.io/distroless/static-debian12:nonroot` enthält ausschließlich
  `/app/obsidian-mcp` (keine Go-Toolchain, keine Shell).
- Build nur im GitLab-CI-Job `build-and-publish-image`: Der Job übergibt
  `REPOSITORY`, `VERSION` und optional `EXPECTED_SHA256` als Build-Argumente
  an `docker build ... -f docker/Dockerfile docker` und pusht nach
  `$CI_REGISTRY_IMAGE/obsidian-mcp:<RELEASE_VERSION>`; kein `latest`, kein
  ARM64.
- Compose verwendet ausschließlich fertige Images (kein `build:`), Volumes
  `/vault`, `/data`, `/config`, `/logs`; `/data` muss lokales Dateisystem sein
  (kein SMB/NFS). Lauf als `PUID:PGID` (nicht root), `read_only: true`,
  `cap_drop: ALL`, `no-new-privileges`, `tmpfs /tmp`; `VAULT_READ_ONLY` und
  `CONFIG_READ_ONLY` konfigurierbar.
- Healthcheck über `/app/obsidian-mcp healthcheck -config ...`; `/healthz`
  liefert `ok` oder `degraded`; `healthcheck` endet bei `ok` und `degraded` mit
  Exit-Code 0, damit ein vorübergehender Vault-Ausfall keine Neustartschleife
  auslöst.
- Optionale feste Container-IP über `docker/docker-compose.static-ip.yml`;
  Anleitungen für Synology DSM und Portainer in [`docs/docker.md`](docs/docker.md).

### Auftrag 9 – Sicherheit, Belastbarkeit und Stabilität

- Prüfung und Härtung der bestehenden Implementierung ohne neue
  Produktfunktionen; Schwerpunkte: Pfad-/Symlink-Grenzen, Race-Condition-Risiko,
  Eingabevalidierung der MCP-Tools, Session-Isolation, parallele Zugriffe,
  SQLite-Integrität, Feedback-Zuordnung unter Last, Fehlerbehandlung,
  NAS-Ausfälle, Plattformvergleich, Docker-Prüfung, Langzeitstabilität.
- Aufbewahrung der Suchhistorie eingeführt: Nicht durch Feedback referenzierte
  Suchvorgänge werden nach 30 Tagen (`DefaultSearchRetention`) und oberhalb der
  neuesten 5000 Einträge (`DefaultSearchHistoryKeep`) bereinigt; Schema v3 mit
  Index `idx_searches_created_at`. Feedback-Ereignisse und ihre referenzierten
  Suchvorgänge werden nie durch Retention gelöscht.
- Zusätzliche Sicherheits-/Belastungstests (u. a.
  `internal/filesystem/security_auftrag9_test.go`, erweiterte MCP-/Storage-/
  Feedback-Tests) sowie GitHub-Client-Beobachtungen siehe unten.
- Bekannte verbleibende Grenzen siehe Abschnitt „Sicherheitsmaßnahmen und
  technische Einschränkungen“; der Docker-Containerlauf und echte
  SCM-/systemd-Installationen sind nicht Teil der automatisierten
  Windows-Build-Tests.

### Auftrag 9a – Vault-Verfügbarkeit und Statuskommunikation

- MCP-Server startet unabhängig von der momentanen Vault-Verfügbarkeit.
  `filesystem.OpenConfigured` akzeptiert einen fehlenden/vorübergehend nicht
  erreichbaren Vault als `degraded`; strukturelle Fehler (leer, Datei statt
  Verzeichnis, Datei als Vorfahr, invalid) bleiben Konfigurationsfehler.
- Verfügbarkeit wird getrennt für MCP-Server, Vault und SQLite geführt und
  über Tool `vault_status`, MCP-Resource `obsidian-mcp://status` (abonnierbar)
  und `/healthz` (GET/HEAD, JSON, ohne Dateisystem-/DB-Zugriff und ohne
  absolute Pfade) kommuniziert. Zustandswechsel senden
  `notifications/resources/updated` an abonnierte Sessions; Clients ohne
  Subscription-Unterstützung fragen den Status über Tool/Resource/Fehler ab.
- Hintergrundmonitor prüft niederfrequent (Vorgabe 30 s,
  `Options.MonitorInterval`) tatsächlichen Pfad und SQLite; Vault-Ausfall lässt
  HTTP-Verbindungen und MCP-Sessions bestehen, nach Wiederkehr funktionieren
  die Tools ohne Neustart wieder.
- Vault-Tools liefern bei Ausfall `VAULT_UNAVAILABLE` mit
  `"retryable": true`; Suche bricht ab statt leere Ergebnisse vorzutäuschen.
- Wurzelidentität (`os.SameFile`: Gerät/Inode bzw. Windows-Volumenseriennummer/
  Dateiindex) wird nach erstem Erfolg gespeichert; ein lokales
  Platzhalterverzeichnis an einem nicht eingebundenen NAS-Mountpoint wird daran
  erkannt und nie beschrieben. Einschränkung: Existiert ein solches
  Platzhalterverzeichnis bereits beim allerersten Start vor der ersten
  NAS-Verbindung, ist es von einem echten leeren Vault nicht unterscheidbar.
- Tool-Liste wuchs auf **11 Tools**: `vault_list`, `vault_tree`, `vault_read`,
  `vault_create`, `vault_update`, `vault_append`, `vault_move`, `vault_delete`,
  `vault_search`, `vault_feedback`, `vault_status`; zusätzlich Resource
  `obsidian-mcp://status` und `/healthz`.
- CLI-Befehl `healthcheck [-config] [-url] [-timeout]` (Vorgabe 5 s) mit
  Exit-Code 0 für `ok` und `degraded`, Exit-Code 1 bei HTTP-/Auth-/Netzfehler.

### Auftrag 10 – Anwenderdokumentation und README-Neugestaltung

- `README.md` vollständig auf Anwenderperspektive umgestellt (Projektzweck,
  Funktionen, Voraussetzungen, Windows-/Linux-STDIO-Schnellstart,
  Konfiguration, OpenCode/Codex, Transport-/Betriebsarten, Sicherheit,
  Fehlerbehebung, Dokumentationslinks).
- Entwickler-, Architektur- und Entscheidungsinformationen in dieser
  `CHANGE.md` zusammengeführt.
- Neue Anwenderdokumente: [`docs/installation.md`](docs/installation.md),
  [`docs/configuration.md`](docs/configuration.md),
  [`docs/clients.md`](docs/clients.md),
  [`docs/troubleshooting.md`](docs/troubleshooting.md). Bestehende
  Anwender-/Betriebsdokumente [`docs/http.md`](docs/http.md),
  [`docs/service.md`](docs/service.md), [`docs/docker.md`](docs/docker.md)
  geprüft und korrigiert.
- Fachbeschreibungen `vault.md`, `search.md`, `feedback.md` nach
  [`docs/developer/`](docs/developer/) verschoben; veraltete Aussagen korrigiert
  (u. a. `SchemaVersion = 2` → `3`; Vault-Ausfall fälschlich als Startfehler).
- Keine Änderungen an Programmcode, CLI, Konfigurationsformat, Datenbank oder
  Architektur; offene Fragen/Inkonsistenzen sind dokumentiert.

## Schnittstellen- und Datenbankänderungen im Überblick

### CLI

Aktuelle Befehle:

```text
obsidian-mcp version | -v | --version
obsidian-mcp config    [-config <pfad>]
obsidian-mcp stdio     [-config <pfad>]
obsidian-mcp serve     [-config <pfad>]
obsidian-mcp healthcheck [-config <pfad>] [-url <url>] [-timeout <dauer>]
obsidian-mcp service install   [-config <pfad>] [weitere Flags]
obsidian-mcp service uninstall [-config <pfad>]
obsidian-mcp service status    [-config <pfad>]
obsidian-mcp service help | -h | --help
obsidian-mcp help | -h | --help
```

`uninstall`/`status` akzeptieren `-config` nur aus Kompatibilität; der Dienst
wird über seinen stabilen Namen identifiziert.

### Konfiguration

- Felder: `vault.path`, `storage.path`, `logging.path`, `server.address`,
  `server.port`, `server.path`, `server.auth.token_env`,
  `server.shutdown_timeout`.
- Vorgaben: `storage.path=data/feedback.db`, `server.address=127.0.0.1`,
  `server.port=49190`, `server.path=/mcp`, `server.shutdown_timeout=10s`.
- Validierung sammelt alle Fehler; unbekannte Felder/Daten nach dem Objekt sind
  Fehler. `storage.path`/`logging.path` dürfen nicht im Vault liegen und nicht
  identisch sein. Elternverzeichnisse von `storage.path` und `logging.path`
  müssen existieren; die SQLite-Datei selbst wird beim ersten Start angelegt.
- `vault.path`: Strukturelle Fehler sind Konfigurationsfehler; fehlender oder
  nicht erreichbarer Vault ist Laufzeitverfügbarkeit (`degraded`).

### MCP

- Tools: 11 (siehe Auftrag 9a), Resource `obsidian-mcp://status`, HTTP-Endpunkt
  `server.path` (Vorgabe `/mcp`) und `/healthz`.
- Fehlercodes: `invalid_input`, `invalid_search`, `invalid_path`, `not_found`,
  `access_denied`, `already_exists`, `conflict`, `is_directory`,
  `not_directory`, `not_regular_file`, `binary_file`, `not_text`, `too_large`,
  `too_many_entries`, `operation_failed`, `internal_error`, `VAULT_UNAVAILABLE`,
  `invalid_feedback`, `unknown_search`, `unknown_result`, `result_mismatch`,
  `document_changed`, `document_missing`, `storage_error`.

### SQLite-Schema

| Version | Änderung |
|---|---|
| 1 | Tabellen `searches`, `search_results` |
| 2 | Tabelle `feedback` inkl. `CHECK`-Constraint und Indizes |
| 3 | Index `idx_searches_created_at(created_at, search_id)` für Retention |

Retention: 30 Tage (`DefaultSearchRetention`) bzw. neueste 5000 nicht
referenzierte Suchvorgänge (`DefaultSearchHistoryKeep`); referenzierte
Suchvorgänge und Feedback nie löschen. Suchbegriffe max. 2048 Bytes.

## Sicherheitsmaßnahmen und technische Einschränkungen

### Vault-Grenzen

- Pfadregeln gelten plattformübergreifend identisch; geprüft wird nicht nur
  die Zeichenkette, sondern auch das aufgelöste Symlink-Ziel.
- **Kein Sandboxing:** Wer direkten Dateisystemzugriff auf den Vault hat, kann
  ihn unabhängig von `obsidian-mcp` lesen oder ändern.
- **TOCTOU-Restrisiko:** Pfadprüfung und Dateizugriff sind getrennte
  Systemaufrufe; ein lokaler Angreifer mit Schreibrechten im Vault könnte
  Symlinks im Prüf-/Zugriffsfenster austauschen. Das Fenster ist durch
  aufgelöste reale Pfade, `Lstat` und `O_EXCL` verkleinert, aber mit
  Go-Standardmitteln nicht vollständig geschlossen.
- **Keine prozessübergreifende Dateisperre:** Revisionen erkennen fremde
  Änderungen nur, wenn der Aufrufer `expect_revision` setzt; ohne Revision kann
  eine zwischenzeitlich geänderte Datei überschrieben werden.
- Binär-Erkennung ist heuristisch (NUL-Bytes/UTF-8); eine Binärdatei, die
  zufällig gültiges UTF-8 ohne NUL-Bytes ist, wird als Text behandelt.
- Dateisystem-Systemaufrufe sind nicht timeout-fähig; bei hart hängendem NAS
  kann ein laufender Probe-/Tool-Aufruf blockieren. Monitor-Probes sind
  serialisiert.
- Die `.obsidian`-Konfiguration ist erreichbar, sofern sie im Vault liegt;
  keine Sonderbehandlung.

### Transport und HTTP

- STDIO: STDOUT ausschließlich MCP-Protokoll; Diagnosen STDERR.
- HTTP: Standard Loopback; externe Bindung nur mit Bearer-Token; Token nie in
  Konfiguration/Logs/Fehlermeldungen; konstanter Zeitvergleich; Session-Bindung
  an Token-Identität durch das SDK; kein eigenes TLS (Reverse Proxy nötig).
- Tool-Fehler enthalten keine absoluten Pfade; unerwartete Handler-Panics
  werden als `internal_error` beantwortet.
- SQLite enthält keine vollständigen Markdown-Kopien; Feedback-Ereignisse
  bleiben dauerhaft erhalten (keine automatische Löschung).

### Vault-Verfügbarkeit

- Kein Absturz/Beenden bei fehlendem Vault; wiederholbarer Fehler
  `VAULT_UNAVAILABLE`; getrennte Statusanzeige; automatische Erholung ohne
  Neustart.
- Lokale Platzhalter unter nicht eingebundenen NAS-Mountpoints werden nach
  erfolgreichem Erstzugriff anhand der Wurzelidentität erkannt und nicht
  beschrieben (Erststart-Einschränkung siehe Auftrag 9a).
- Kein Fallback auf lokale Kopien oder andere Verzeichnisse.

### Dienst- und Docker-Betrieb

- Dienste laufen mit eingeschränkten Konten; keine pauschalen Rechte, keine
  automatischen Firewall-Änderungen. `uninstall` löscht keine Daten.
- Docker: unprivilegiert, schreibgeschütztes Root-Dateisystem, Capabilities
  entfernt, `no-new-privileges`, nur lokale SQLite-Volumes, kein Build auf dem
  NAS, nur `linux/amd64` und versionierte Tags.

## Relevante Testergebnisse

### Automatisierte Go-Tests und Builds

- `go test ./...` deckt Konfiguration, CLI, STDIO, Vault-Pfad-/Symlinkregeln,
  Suchlogik/-grenzen, Storage/Migrationen/Retention, Feedback, MCP-Protokoll,
  HTTP (Auth, Sessions, Streaming, parallele Clients, `/healthz`, Shutdown),
  Verfügbarkeit/Wiederherstellung sowie Windows-/Linux-Dienstlogik (mit
  simuliertem Runner/SCM) ab.
- Cross-Builds für Windows/amd64 und Linux/amd64 mit `CGO_ENABLED=0`.
- Windows- und Linux-spezifische Pfad-/Symlinktests: unter Windows werden
  Symlink-Tests ohne entsprechende Berechtigung übersprungen; Linux-Tests und
  `-race` wurden in der Windows-Entwicklungsumgebung nicht nativ ausgeführt
  (Testbinärdateien werden für Linux kompiliert). Native Ausführung auf einem
  Linux-Host bleibt für die Abnahme erforderlich.
- Frühere Messung der Suche (Windows, i7-8750H, Go 1.27.5, warmer Cache):
  ca. 0,38 s für 300 Dateien (ca. 1,1 MB), ca. 1,28 s für 1000 Dateien
  (ca. 3,7 MB), ca. 0,05 s für das 28-Dateien-2Brain-Archiv; Laufzeit etwa
  linear, Speicher nur pro Datei/Ergebnis. Details in
  [`docs/developer/search.md`](docs/developer/search.md).

### Client-Beobachtungen (2026-12-19)

Geprüft mit OpenCode v2.6.4 und Codex CLI 0.167.0-alpha.3.2 gegen lokale
Testaufbauten (Codex mit lokalem OpenAI-kompatiblern Provider, nicht Desktop-UI):

- Tool-Fehler kamen als JSON-Text im Tool-Ergebnis an. OpenCode zeigte sie als
  JavaScript-`Error` mit JSON in `.message` ohne Zusatzeigenschaften; Codex
  zeigte `result.content`-Text mit `status: "failed"`,
  `structured_content: null`, `error: null`.
- Diese Beobachtungen sind historische Client-Snapshots, keine universalen
  Zusagen; clientabhängige Abweichungen sind in
  [`docs/clients.md`](docs/clients.md) dokumentiert.

### Nicht vollständig automatisierte Abnahmen

- Echter Windows-SCM- und Linux-systemd-Installationslauf (Administrator-/Root-
  Rechte und Zielhost nötig): Dienst installieren, Status, Start/Stopp, Logs,
  ungültige Konfiguration, Berechtigungsentzug und Deinstallation mit
  Datenerhalt prüfen.
- Echter Docker-Build-/Containerlauf (Docker/BuildKit, Netzwerk zu GitHub/GCR):
  Compose ohne `build:`, Volumes, Persistenz nach Neustart, Healthcheck bei
  HTTP-Ausfall, `degraded` bei entferntem Vault-Mount, Erholung ohne
  Containerneustart, Update/Rollback. In der bisherigen Umgebung war kein
  Docker-Daemon verfügbar; der Containerlauf bleibt offen.
- Langzeit-/Dauerlasttest und native Linux-Tests stehen aus.

## Bekannte technische Schulden und offene Fragen

1. **Release- und CI-Layout inkonsistent:** Im Repository fehlt
   `.github/workflows/release.yml`. Die Docker-/CI-Dateien liegen unter
   `docker/` (u. a. `docker/.gitlab-ci.yml`), während GitLab eine Pipeline-Datei
   üblicherweise im Wurzelverzeichnis erwartet. `build/test_build.sh` verweist
   weiterhin auf Wurzelpfade (`.github/workflows/release.yml`, `.gitlab-ci.yml`,
   `Dockerfile`, `docker-compose.yml`). Der vollständige Release-/CI-Ablauf ist
   daher nicht verifiziert.
2. **Docker-Verzeichnis nicht versioniert:** `docker/` ist in `.gitignore`
   ausgeschlossen und im aktuellen Git-Stand nicht eingecheckt; die Dateien
   existieren lokal. Vor Veröffentlichung ist zu klären, wie sie versioniert
   und in Build-/Release-Prozesse eingebunden werden.
3. **Docker-Containerlauf nicht verifiziert:** Siehe oben; zusätzlich ist die
   Verfügbarkeit eines fertigen Images in der GitLab Registry und eines
   öffentlichen GitHub-Releases vom Repository-Stand abhängig (Release-API
   lieferte am 2026-12-19 `404`).
4. **Native Dienstläufe nicht verifiziert:** Automatisierte Tests verwenden
   simulierte Manager; echte SCM-/systemd-Läufe stehen aus.
5. **Linux-native Tests und Race-Tests:** Werden auf Windows nur
   cross-kompiliert, nicht ausgeführt.
6. **Clientversionen:** OpenCode-/Codex-Konfigurationsformate und
   Fehlerdarstellung können sich zwischen Versionen ändern; die Beispiele sind
   auf dem Stand vom 2026-12-19 geprüft.
7. **Kleinere Implementierungsinkonsistenz:** `config.Validate` verlangt ein
   vorhandenes Elternverzeichnis für `storage.path`, während `storage.Open`
   selbst `os.MkdirAll` für das Elternverzeichnis aufruft. Die CLI-Validierung
   ist maßgeblich; die Anwenderdokumentation nennt daher die strengere Regel.
8. **Feedback-Wachstum:** Feedback-Ereignisse werden nie automatisch gelöscht;
   bei intensiver Nutzung wächst die SQLite-Datei durch Feedback weiter. Eine
   Aufbewahrungs-/Exportstrategie für Feedback existiert nicht.
9. **Kein Index/TLS/Dateisperre:** Bewusste Entscheidungen bzw. Grenzen (siehe
   oben); bei Bedarf später ergänzen, ohne bestehende APIs zu brechen.

## Änderungen gegenüber früheren Versionen

- Die Git-Historie enthält den Ausgangscommit `8e6645b` („Update 0.1.0“).
  Standardversion ist `0.1.0`; ein eigenes Versionsschema für Zwischenstände
  der Aufträge 2–9a wurde nicht eingeführt.
- Auftrag 10 ändert ausschließlich die Dokumentation: neue README, neue
  `CHANGE.md`, neue/verschobene/korrigierte `docs/`-Dateien. Programmcode, CLI,
  Konfigurationsformat, Datenbankstruktur und Architektur bleiben unverändert.
- Gegenüber älteren Dokumentationsständen korrigiert:
  - SQLite-Schemaversion ist **3** (nicht 2); Retention für Suchhistorie ist
    implementiert.
  - Ein nicht erreichbarer Vault ist kein Startfehler mehr, sondern führt zu
    `degraded` mit automatischer Erholung.
  - Die Tool-Liste umfasst **11 Tools** inklusive `vault_status`.
  - Docker-/CI-Dateien liegen unter `docker/`; `vault.md`, `search.md`,
    `feedback.md` liegen unter `docs/developer/`.
  - Client-Beispiele verwenden die am 2026-12-19 gültigen Formate
    (`mcp.servers` in OpenCode, `[mcp_servers.<name>]` in Codex).
  - `docker/Dockerfile` lädt die Release-Binärdatei inzwischen selbst in einer
    Fetch-Stage aus GitHub Releases und ermittelt ohne `VERSION`-Build-Argument
    automatisch das neueste Release; der GitLab-Job übergibt weiterhin die
    festgelegte `RELEASE_VERSION` als `VERSION`. `docker/.dockerignore`
    beschränkt den Build-Kontext auf das Dockerfile.

## Weiterführende Dokumentation

- Anwender: [`README.md`](README.md),
  [`docs/installation.md`](docs/installation.md),
  [`docs/configuration.md`](docs/configuration.md),
  [`docs/clients.md`](docs/clients.md),
  [`docs/http.md`](docs/http.md), [`docs/service.md`](docs/service.md),
  [`docs/docker.md`](docs/docker.md),
  [`docs/troubleshooting.md`](docs/troubleshooting.md)
- Entwickler: [`docs/developer/vault.md`](docs/developer/vault.md),
  [`docs/developer/search.md`](docs/developer/search.md),
  [`docs/developer/feedback.md`](docs/developer/feedback.md)
