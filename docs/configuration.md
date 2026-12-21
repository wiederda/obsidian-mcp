# Konfiguration

`obsidian-mcp` verwendet eine einzelne JSON-Konfigurationsdatei. Sie enthält
keine Zugangsdaten; Tokens werden ausschließlich über Umgebungsvariablen oder
geschützte Token-Dateien bereitgestellt.

## Suche der Konfigurationsdatei

Die Konfiguration wird in dieser Reihenfolge gesucht:

1. Flag `-config <pfad>` beim Aufruf
2. Umgebungsvariable `OBSIDIAN_MCP_CONFIG`
3. Plattformabhängiger Standardpfad:
   - Windows: `%AppData%\obsidian-mcp\config.json`
   - Linux: `$XDG_CONFIG_HOME/obsidian-mcp/config.json`, andernfalls
     `~/.config/obsidian-mcp/config.json`

`-config` gilt für die Befehle `config`, `stdio`, `serve`, `healthcheck` und
`service install`. **Relative Pfade innerhalb der JSON-Datei** werden gegen das
Verzeichnis der Konfigurationsdatei aufgelöst, nicht gegen das aktuelle
Arbeitsverzeichnis.

Unbekannte JSON-Felder werden abgelehnt (`DisallowUnknownFields`), damit
Tippfehler auffallen. Zusätzliche Daten nach dem JSON-Objekt sind ebenfalls ein
Fehler. Alle Validierungsfehler werden gesammelt ausgegeben.

## Vollständiges Beispiel

```json
{
  "vault": {
    "path": "C:/Users/<Benutzername>/Documents/ObsidianVault"
  },
  "storage": {
    "path": "../data/feedback.db"
  },
  "server": {
    "address": "127.0.0.1",
    "port": 49190,
    "path": "/mcp",
    "shutdown_timeout": "10s"
  },
  "logging": {
    "path": "../data/obsidian-mcp.log"
  }
}
```

Ein Linux-Beispiel mit absoluten Pfaden:

```json
{
  "vault": {
    "path": "/home/<benutzer>/ObsidianVault"
  },
  "storage": {
    "path": "/home/<benutzer>/.local/share/obsidian-mcp/feedback.db"
  },
  "logging": {
    "path": "/home/<benutzer>/.local/share/obsidian-mcp/obsidian-mcp.log"
  },
  "server": {
    "address": "127.0.0.1",
    "port": 49190,
    "path": "/mcp",
    "shutdown_timeout": "10s"
  }
}
```

Weitere Vorlagen im Repository:

- [`../config/config.example.json`](../config/config.example.json) – lokale
  Konfiguration
- [`../config/config.docker.example.json`](../config/config.docker.example.json)
  – Container-Konfiguration (Details in [`docker.md`](docker.md))

## Felder

| Feld | Pflicht / Vorgabe | Bedeutung und Regeln |
|---|---|---|
| `vault.path` | Pflicht | Pfad zum Obsidian-Vault. Muss gesetzt und strukturell gültig sein (kein leerer Pfad, keine Datei statt Verzeichnis, kein Datei-Vorfahr). Fehlt das Verzeichnis oder ist ein NAS-Laufwerk vorübergehend nicht erreichbar, ist das **kein** Konfigurationsfehler: Der Server startet im Zustand `degraded`. |
| `storage.path` | Vorgabe `data/feedback.db` | Pfad zur SQLite-Datenbank. Darf nicht innerhalb von `vault.path` liegen. Das übergeordnete Verzeichnis muss existieren; ein vorhandenes Verzeichnis an dieser Stelle wird abgelehnt. Die Datenbankdatei selbst wird beim ersten Start automatisch angelegt und migriert. |
| `logging.path` | optional | Datei für zusätzliche Logausgaben desselben Loggers. Das übergeordnete Verzeichnis muss existieren. Darf weder im Vault liegen noch mit `storage.path` identisch sein. Wird die Datei neu angelegt, werden die Rechte `0640` verwendet; die Datei wird durch die Anwendung nicht rotiert. |
| `server.address` | Vorgabe `127.0.0.1` | Bind-Adresse des HTTP-Servers. IP-Adresse oder einfacher Hostname. Außerhalb von Loopback (`127.0.0.0/8`, `::1`, `localhost`) ist Authentifizierung Pflicht. |
| `server.port` | Vorgabe `49190` | TCP-Port von `1` bis `65535`. |
| `server.path` | Vorgabe `/mcp` | MCP-Endpunktpfad. Muss mit `/` beginnen, darf keine Abfrage, kein Fragment, keine Leer-/Steuerzeichen, keine Backslashes oder `ServeMux`-Wildcard-Klammern und keine doppelten oder abschließenden Schrägstriche enthalten. `/healthz` ist reserviert. `/` ist technisch zulässig, `/mcp` empfohlen. |
| `server.auth.token_env` | optional | **Name** einer Umgebungsvariable, die das Bearer-Token enthält (z. B. `OBSIDIAN_MCP_TOKEN`). Kein Token-Wert in der JSON-Datei. Gültige Namen entsprechen `^[A-Za-z_][A-Za-z0-9_]*$`. |
| `server.shutdown_timeout` | Vorgabe `10s` | Positive Go-Dauer (z. B. `5s`, `1m`), die den geordneten HTTP-Shutdown begrenzt. |
| `storage.path` und `logging.path` relativ | – | Werden wie alle Pfade gegen das Verzeichnis der Konfigurationsdatei aufgelöst. |

`server.*`-Felder werden nur für den HTTP-Betrieb (`serve`, Dienstbetrieb,
Docker) wirksam. Die Konfigurationsdatei wird aber auch von `stdio`
vollständig validiert.

## SQLite-Datenbank

- Die Datenbank wird beim Start geöffnet, migriert und einer
  Integritätsprüfung unterzogen. Aktuelle Schemaversion: **3**.
- Einstellungen: WAL-Journal, `busy_timeout = 5000`, `synchronous = NORMAL`,
  `foreign_keys = ON`, eine Verbindung pro Prozess.
- Ein beschädigter oder nicht zugänglicher Datenbankstand wird nicht still
  überschrieben oder neu erstellt.
- In der Datenbank stehen keine vollständigen Markdown-Inhalte. Gespeichert
  werden Anwendungsdaten zu Suchvorgängen und ausdrücklichem Feedback:
  Such-ID, Suchbegriff (maximal 2048 Bytes), Modus, Ordner, Zeitpunkt,
  Ergebnis-Identitäten (relativer Pfad, Dokument-ID, Inhalts-Revision) sowie
  Bewertung (`useful`, `not_useful`, `neutral`), optionale Begründung (maximal
  2000 Zeichen) und Zeitpunkt.
- Nicht durch Feedback referenzierte Suchvorgänge werden nach 30 Tagen bzw.
  oberhalb der neuesten 5000 Einträge bereinigt. Feedback-Ereignisse und die
  von ihnen referenzierten Suchvorgänge bleiben erhalten.
- Feedback entsteht ausschließlich durch einen ausdrücklichen
  `vault_feedback`-Aufruf, niemals automatisch durch Lesen einer Datei.

Details zur internen API und zum Schema:
[`developer/feedback.md`](developer/feedback.md).

## Logging

- Ohne `logging.path` gehen Diagnosen nach STDERR (im Dienstbetrieb unter
  systemd ins Journal, unter Docker in den Docker-Logtreiber).
- Mit `logging.path` schreibt derselbe Logger zusätzlich in die Datei
  (Anhängen, Rechte `0640`).
- `stdio` protokolliert auf Warn-Ebene; `serve` auf Info-Ebene. Im
  STDIO-Betrieb bleibt STDOUT ausschließlich dem MCP-Protokoll vorbehalten.
- Tokens und Passwörter werden nicht protokolliert.
- Für Rotation der Logdatei ist bei Bedarf ein externes Werkzeug
  (z. B. `logrotate`) zuständig.

## Authentifizierung für HTTP

1. In der Konfiguration wird nur der Name der Umgebungsvariable gesetzt:
   `"auth": { "token_env": "OBSIDIAN_MCP_TOKEN" }`.
2. Beim Start liest der Server den Token aus dieser Umgebungsvariable. Alternativ
   kann `<NAME>_FILE` (z. B. `OBSIDIAN_MCP_TOKEN_FILE`) auf eine geschützte
   Datei mit dem Token zeigen.
3. Ist `server.auth.token_env` gesetzt, wird ein Bearer-Token für alle
   HTTP-Anfragen einschließlich `/healthz` verlangt. Fehlt die Variable oder
   ist sie leer, verweigert der Server den Start.
4. Für eine Bindung außerhalb von Loopback ist `server.auth.token_env` Pflicht;
   ohne Authentifizierung verweigert der Server den Start.
5. Der Server implementiert kein eigenes TLS. Für verschlüsselten Zugriff wird
   ein Reverse Proxy empfohlen. Details:
   [`http.md`](http.md#authentifizierung-und-sicherheit).

## Konfiguration prüfen

```bash
obsidian-mcp config -config ./config/config.json
```

Der Befehl gibt die Konfigurationsdatei, die aufgelöste Vault-Wurzel und die
wirksamen Einstellungen mit absoluten Pfaden aus. Ein strukturell ungültiger
Vault-Pfad oder andere Konfigurationsfehler führen zu Exit-Code `1`. Ein
derzeit nicht erreichbarer Vault ist kein Konfigurationsfehler.

Exit-Codes der CLI:

| Code | Bedeutung |
|---|---|
| `0` | Erfolg (bei `healthcheck` auch bei `degraded`) |
| `1` | Laufzeit-, Konfigurations- oder Prüffehler |
| `2` | Aufruf- oder Syntaxfehler |

## Umgebungsvariablen im Überblick

| Variable | Bedeutung |
|---|---|
| `OBSIDIAN_MCP_CONFIG` | Alternativer Pfad zur Konfigurationsdatei, falls kein `-config` angegeben ist |
| `<TOKEN_ENV>` | Token-Wert für `server.auth.token_env` |
| `<TOKEN_ENV>_FILE` | Alternative: Pfad zu einer Datei mit dem Token-Wert |

Die Namen der Token-Variablen ergeben sich aus `server.auth.token_env`; in den
Beispielen ist das `OBSIDIAN_MCP_TOKEN` bzw. `OBSIDIAN_MCP_TOKEN_FILE`.
