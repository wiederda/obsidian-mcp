# MCP über HTTP (Streamable HTTP)

`obsidian-mcp serve` stellt denselben MCP-Server zusätzlich über **MCP
Streamable HTTP** bereit. `obsidian-mcp stdio` bleibt unverändert bestehen.
Beide Transporte verwenden `mcp.NewServer` mit denselben Tools und dieselben
internen APIs (`internal/filesystem`, `internal/search`, `internal/feedback`,
`internal/storage`); im HTTP-Paket gibt es keine eigene Fachlogik.

## Bibliothek und Protokollversion

- MCP-Bibliothek: `github.com/modelcontextprotocol/go-sdk v1.9.1`
- Server-Handler: `mcp.NewStreamableHTTPHandler` aus dieser Bibliothek; die
  Protokollimplementierung (Sessions, Streams, SSE, GET/DELETE, Content
  Negotiation, JSON-RPC-Fehler) kommt vollständig aus dem SDK.
- Vom SDK unterstützte MCP-Protokollversionen (neueste zuerst):
  `2026-07-28`, `2025-11-25`, `2025-06-18`, `2025-03-26`, `2024-11-05`.
  Die Version wird beim `initialize`-Handshake mit dem Client ausgehandelt.
- Das SDK schützt den Server standardmäßig vor DNS-Rebinding: Bei einer
  Loopback-Verbindung werden Anfragen mit nicht-lokalem `Host`-Header mit
  `403 Forbidden` abgelehnt.

## CLI und Konfiguration

```bash
obsidian-mcp serve -config ./config/config.json
```

`serve` lädt die Konfiguration, öffnet den Vault über `OpenConfigured` und die
zentrale SQLite-Datenbank (`storage.path`), führt ausstehende Migrationen aus
und blockiert, solange der HTTP-Server läuft. Ein strukturell ungültiger
Vault-Pfad (z. B. leer, Datei statt Verzeichnis) ist ein Startfehler. Ein
fehlender oder vorübergehend nicht erreichbarer Vault ist dagegen kein
Startfehler: Der Server startet im Status `degraded` und stellt den Betrieb
nach Wiederkehr des Vaults automatisch wieder her (siehe
[`developer/vault.md`](developer/vault.md)). `Ctrl+C` bzw. `SIGTERM` beendet
den Server geordnet mit Exit-Code 0. Startfehler (ungültige Konfiguration,
beschädigte Datenbank, belegter Port, unzulässige Bindung) werden auf STDERR
gemeldet und mit Exit-Code 1 beendet. STDOUT bleibt leer; Diagnosen gehen
ausschließlich nach STDERR.

Beispiel:

```json
{
  "vault": {
    "path": "C:/2Brain/MyNote"
  },
  "storage": {
    "path": "./data/feedback.db"
  },
  "server": {
    "address": "127.0.0.1",
    "port": 49190,
    "path": "/mcp",
    "auth": {
      "token_env": "OBSIDIAN_MCP_TOKEN"
    }
  }
}
```

| Feld | Bedeutung | Vorgabe |
|---|---|---|
| `server.address` | Bind-Adresse (IP-Literal oder Hostname) | `127.0.0.1` |
| `server.port` | TCP-Port (1–65535) | `49190` |
| `server.path` | MCP-Endpunktpfad | `/mcp` |
| `server.auth.token_env` | Name der Umgebungsvariable mit dem Bearer-Token; leer/weggelassen bedeutet keine Authentifizierung (nur bei Loopback zulässig) | – |
| `server.shutdown_timeout` | Go-Dauer für den geordneten HTTP-Shutdown (muss positiv sein) | `"10s"` |
| `logging.path` | Optionale Logdatei für denselben `slog`-Logger (relativ zum Konfigurationsverzeichnis, nicht im Vault, nicht gleich `storage.path`) | – |

Der Endpunktpfad muss mit `/` beginnen, darf keine Abfrage, kein Fragment,
keine Leer-/Steuerzeichen, keine Backslashes oder `ServeMux`-Wildcard-Klammern
enthalten und keine doppelten oder abschließenden Schrägstriche haben
(`/mcp` ist gültig, `/mcp/`, `//mcp`, `/mcp?x=1`, `/mcp/../other` nicht).
Ungültige Pfade werden bereits von `config.Load`/`config.Validate` abgelehnt.
`/` ist technisch zulässig, `/mcp` ist die empfohlene und voreingestellte
Variante. `/healthz` ist für den Health-Endpunkt reserviert und wird als
`server.path` abgelehnt.

## HTTP-Endpunkt und Protokollverhalten

Der Endpunkt ist standardmäßig `http://127.0.0.1:49190/mcp` und über
`server.path` änderbar. Andere Pfade liefern `404 Not Found`.

Zusätzlich stellt der Server den lokalen Status-Endpunkt `/healthz` bereit
(GET/HEAD, `200` mit Komponentenstatus; andere Methoden `405`):

```json
{
  "status": "degraded",
  "components": {
    "mcp": "available",
    "vault": "unavailable",
    "storage": "available"
  },
  "vault": {
    "last_successful_check": "2026-12-18T21:30:00Z",
    "message": "Configured vault is currently unavailable.",
    "cause": "configured vault path does not exist"
  }
}
```

`status` ist `ok`, solange Vault und SQLite verfügbar sind, sonst `degraded`.
Der Endpunkt liefert den zwischengespeicherten Zustand ohne Dateisystem- oder
Datenbankzugriff pro Anfrage, öffnet keine Anwendungsdaten und gibt keine
absoluten Pfade oder rohen Betriebssystemfehler preis. Bei konfigurierter
Authentifizierung ist er durch dasselbe Bearer-Token geschützt wie `/mcp`.

Der Befehl `obsidian-mcp healthcheck -config <pfad>` (optional `-url`,
`-timeout`) nutzt ihn für Container-Healthchecks, benötigt keine
Internetverbindung und keine MCP-Funktion und liest das Token aus derselben
Umgebung bzw. Token-Datei wie `serve`. Bei `status=ok` gibt er `healthy` aus,
bei `status=degraded` eine explizite Zeile
`degraded (mcp=available, vault=unavailable, storage=available)` und jeweils
Exit-Code 0. Nur ein nicht erreichbarer Server, HTTP-Fehlerstatus oder ein
Authentifizierungsproblem liefern Exit-Code 1. Dadurch bleibt der Container bei
einem vorübergehenden Vault-Ausfall `healthy` und Docker startet ihn nicht neu.

Statusabruf und aktive Kommunikation über MCP:

- Tool `vault_status` (read-only, ohne Dateisystemzugriff) liefert dasselbe
  Statusobjekt wie `/healthz`; es funktioniert auch bei Clients ohne
  Notification-Unterstützung.
- Resource `obsidian-mcp://status` (`application/json`) liefert denselben
  Inhalt und kann über `resources/subscribe` abonniert werden. Bei Änderungen
  der Vault- oder SQLite-Verfügbarkeit sendet der Server
  `notifications/resources/updated` für diese URI. Clients, die keine
  Statusbenachrichtigungen verarbeiten, fragen den Status weiterhin über
  `vault_status`, die Resource oder Tool-Fehler ab.
- Vault-Tools liefern bei fehlendem Vault den strukturierten Fehler
  `{"error":{"code":"VAULT_UNAVAILABLE","message":"The configured vault is
  currently unavailable.","retryable":true}}` (SDK-kompatibles Tool-Error-
  Ergebnis). Die Suche bricht mit diesem Fehler ab, statt ein leeres Ergebnis
  zu melden.
- Die Verfügbarkeit wird getrennt für MCP, Vault und SQLite geführt. Der
  Hintergrundmonitor prüft den tatsächlichen konfigurierten Vault-Pfad und
  SQLite niederfrequent (Standard `30s`, konfigurierbar über
  `Options.MonitorInterval`), nicht pro Anfrage. Ein Vault-Ausfall lässt
  HTTP-Verbindungen und MCP-Sitzungen bestehen; nach Wiederkehr des Pfads
  werden die Tools automatisch wieder freigegeben.

Das SDK verarbeitet:

- **POST** mit `Content-Type: application/json` und `Accept`, das sowohl
  `application/json` als auch `text/event-stream` enthält. Standardantwort ist
  ein SSE-Stream (`text/event-stream`), der die JSON-RPC-Antworten liefert.
  `initialize` ohne `Mcp-Session-Id` legt eine neue Session an und gibt die
  Session-ID im Header `Mcp-Session-Id` zurück.
- **GET** mit `Accept: text/event-stream` und gültiger `Mcp-Session-Id` für den
  optionalen eigenständigen SSE-Stream des Servers. Ohne Session-ID antwortet
  der Server mit `400 Bad Request`.
- **DELETE** mit gültiger `Mcp-Session-Id` beendet die Session (`204 No
  Content`). Danach wird dieselbe Session-ID mit `404 Not Found` abgelehnt.
- Unbekannte Session-IDs liefern `404`, falsche Content-Types `415`,
  fehlende/inkompatible `Accept`-Header oder fehlerhaftes JSON `400`.
  Protokollfehler einzelner Anfragen beenden den Server nicht.

Der Server arbeitet zustandsbehaftet (stateful): Jede Session hat ihren
eigenen MCP-Session-Zustand. Standardmäßig werden inaktive Sessions nach
30 Minuten geschlossen (`DefaultHTTPSessionTimeout`). Die MCP-Tools und ihre
Antworten sind identisch mit dem STDIO-Betrieb:

`vault_list`, `vault_tree`, `vault_read`, `vault_create`, `vault_update`,
`vault_append`, `vault_move`, `vault_delete`, `vault_search`, `vault_feedback`,
`vault_status`. Zusätzlich wird die MCP-Resource `obsidian-mcp://status`
angeboten.

## Authentifizierung und Sicherheit

### Loopback als Standard

Die Vorgabe ist `server.address = "127.0.0.1"`. Der Server lauscht nicht
ungefragt auf allen Netzwerkschnittstellen; `0.0.0.0`, `::` oder eine konkrete
externe Adresse müssen ausdrücklich konfiguriert werden.

Als Loopback gelten `127.0.0.0/8`, `::1` und der Hostname `localhost`
(Groß-/Kleinschreibung egal). Andere Hostnamen gelten konservativ als
nicht-lokal, auch wenn sie auf Loopback auflösen könnten.

### Bearer-Token für nicht-lokale Bindungen

Für jede Bindung außerhalb von Loopback ist eine Authentifizierung
verpflichtend. Der Server verwendet ein statisches Bearer-Token:

1. In der Konfiguration wird nur der **Name** der Umgebungsvariable gesetzt:
   `server.auth.token_env`.
2. Der Token-Wert wird beim Start aus dieser Umgebungsvariable gelesen (oder
   aus der Datei, auf die `<NAME>_FILE` zeigt) und niemals in die
   Konfigurationsdatei geschrieben, nicht geloggt und nicht in Fehlermeldungen
   ausgegeben. Die Konvention `<NAME>_FILE` eignet sich für Docker-Secrets oder
   andere geschützte Dateien.
3. Jede HTTP-Anfrage (POST, GET und DELETE) muss
   `Authorization: Bearer <token>` enthalten. Der Vergleich erfolgt in
   konstanter Zeit. Fehlende oder falsche Tokens werden mit `401 Unauthorized`
   abgelehnt.
4. Das SDK bindet die authentifizierte Session an die Benutzer-ID aus dem
   Token; Anfragen mit einer fremden Session-ID und einem anderen Token werden
   abgelehnt.

Startregeln:

- Loopback ohne `token_env`: keine Authentifizierung (lokaler Zugriff).
- Loopback mit `token_env`: Bearer-Token wird verlangt; ist die
  Umgebungsvariable nicht gesetzt oder leer, schlägt der Start fehl.
- Nicht-Loopback ohne `token_env`: Start wird vor dem Öffnen des Listeners mit
  einer klaren Meldung abgelehnt.
- Nicht-Loopback mit `token_env`: Token wird verlangt; fehlt der Wert, schlägt
  der Start fehl.

Beispiel für einen externen Bind:

```json
{
  "server": {
    "address": "0.0.0.0",
    "port": 49190,
    "path": "/mcp",
    "auth": { "token_env": "OBSIDIAN_MCP_TOKEN" }
  }
}
```

```bash
export OBSIDIAN_MCP_TOKEN="$(openssl rand -hex 32)"   # nur als Beispiel
obsidian-mcp serve -config ./config/config.json
```

Die konkrete Authentifizierungslösung ist damit ein client-kompatibler
HTTP-Bearer-Header. MCP-Clients, die Streamable HTTP und benutzerdefinierte
HTTP-Header unterstützen (z. B. OpenCode oder ein SDK-Client mit
`Authorization`-Header), können ihn direkt verwenden. Ein Beispiel mit dem
Go-SDK:

```go
httpClient := &http.Client{Transport: &headerTransport{
    header: http.Header{"Authorization": {"Bearer " + os.Getenv("OBSIDIAN_MCP_TOKEN")}},
}}
session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
    Endpoint:   "http://127.0.0.1:49190/mcp",
    HTTPClient: httpClient,
}, nil)
```

### TLS und Reverse Proxy

Der Server implementiert kein eigenes TLS. Für verschlüsselten Zugriff wird
ein Reverse Proxy mit TLS-Terminierung empfohlen, der den Server auf Loopback
oder einer authentifizierten internen Adresse anspricht. Der Server bleibt
dabei standardmäßig auf Loopback; ein direkter ungeschützter externer Zugriff
entsteht nicht versehentlich. Der Proxy muss den `Authorization`-Header
durchreichen, wenn die Anwendung Authentifizierung verlangt.

### Vault-Grenzen

Sämtliche HTTP-Aufrufe laufen durch dieselben Tool-Handler und damit durch
dieselben Pfad- und Symlink-Regeln aus `internal/filesystem` wie im
STDIO-Betrieb. HTTP umgeht die Vault-Grenzen nicht; Tool-Fehler enthalten
keine absoluten Pfade.

### Protokollierung

- `serve` protokolliert Start (Konfigurationspfad, Adresse, Pfad, ob
  Authentifizierung aktiv ist), Stopp und Fehler nach STDERR. Der Token-Wert
  wird nicht protokolliert.
- Mit `logging.path` schreibt derselbe `slog`-Logger zusätzlich in eine
  Logdatei (relativ zum Konfigurationsverzeichnis aufgelöst). Es gibt keine
  zweite Logging-Implementierung. `stdio` nutzt denselben Logger auf
  Warn-Ebene; STDOUT bleibt dort ausschließlich dem MCP-Protokoll vorbehalten.
- Tool-Fehler und Protokollfehler werden nicht als vertrauliche Inhalte
  ausgegeben; unerwartete Handler-Panics werden wie im STDIO-Betrieb als
  `internal_error`-Tool-Ergebnis beantwortet.

## Mehrere Clients und parallele Zugriffe

Der HTTP-Server bedient mehrere MCP-Clients gleichzeitig. Jede Session wird vom
SDK getrennt verwaltet; Session-IDs verschiedener Clients werden nicht
vermischt. Alle Sessions verwenden denselben `sdk.Server`, dieselbe Vault-API,
dieselbe Such-API und dieselbe zentrale Storage-Schicht:

- Vault-Schreiboperationen werden innerhalb des Prozesses serialisiert und
  schützen sich über Revisionsprüfungen (`expect_revision`) vor stillen
  Überschreibungen.
- SQLite-Zugriffe laufen ausschließlich über `internal/storage` mit einer
  Verbindung pro Prozess, WAL und Busy-Timeout; parallele Schreib- und
  Lesezugriffe werden kontrolliert verarbeitet.
- Ein Fehler oder eine getrennte Session eines Clients beeinträchtigt andere
  Clients nicht; ein Tool-Fehler beendet den Server nicht.

## Shutdown

Bei `Ctrl+C`, `SIGTERM` oder Context-Abbruch:

1. Der Listener nimmt keine neuen Verbindungen mehr an.
2. Laufende Anfragen erhalten bis zu `server.shutdown_timeout` (Vorgabe 10
   Sekunden, `DefaultHTTPShutdownTimeout`), um geordnet abzuschließen.
3. Danach werden verbleibende Verbindungen (insbesondere langlaufende
   SSE-Streams) geschlossen, damit der Server nicht blockiert.
4. Die SQLite-Verbindung wird über `defer` sauber geschlossen; ein Fehler beim
   Schließen wird nur protokolliert.

Im Dienstbetrieb (Windows SCM bzw. systemd) wird derselbe Shutdown durch den
Stoppbefehl des Dienstmanagers ausgelöst; unter Linux muss
`TimeoutStopSec` der Unit größer als `server.shutdown_timeout` sein (die
erzeugte Unit setzt `shutdown_timeout + 10s`, mindestens 15 s).

## Tests

- `internal/mcp/http_test.go`: Tool-Liste und Aufruf aller elf Tools über
  Streamable HTTP, Vault-Grenzen, Authentifizierung (fehlend/falsch/gültig,
  kein Token-Leak), konfigurierbarer Pfad und 404, POST/GET/DELETE-Verhalten,
  Sessions, Streaming, Protokollfehler, mehrere gleichzeitige Clients,
  parallele Lese-/Schreibzugriffe, Fehlerisolierung, Loopback-Erkennung,
  Ablehnung nicht-lokaler Bindungen ohne Token, `/healthz` (GET/HEAD/405,
  Auth, Status-JSON) und Shutdown mit aktivem SSE-Stream sowie Ready-Callback.
- `internal/mcp/availability_test.go`: Status-Tool/-Resource, Start im
  `degraded`-Zustand und Wiederherstellung, Ausfall aller Vault-Tools während
  einer bestehenden Sitzung, kein Platzhalterschreiben, getrennte
  SQLite-Verfügbarkeit, Subscription-Benachrichtigungen und Unsubscribe,
  mehrere gleichzeitige HTTP-Clients sowie `/healthz` während Ausfall und
  Wiederherstellung.
- `cmd/obsidian-mcp/cli_test.go`: `serve` mit gültiger Konfiguration,
  belegter Port, nicht-lokale Bindung ohne Authentifizierung, fehlende
  Token-Umgebungsvariable, Token-Datei, gültige/ungültige Authentifizierung,
  eigener Endpunktpfad, sauberer Shutdown, Logdatei, Wiederöffnen der
  SQLite-Datei und `healthcheck` gegen den laufenden Server.
- `internal/config/config_test.go`: Vorgabewerte (inkl.
  `shutdown_timeout`), ungültige Pfade, `logging.path`-Regeln,
  Token-Umgebungsvariablen-Namen und Pfadauflösung unabhängig vom
  Arbeitsverzeichnis.
- `internal/service/*_test.go`: systemd-Unit und `systemctl`-Abläufe mit
  simuliertem Runner, Windows-Dienstkommandozeile und SCM-Namen.
