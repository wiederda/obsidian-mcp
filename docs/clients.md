# MCP-Clients einrichten

`obsidian-mcp` kann von jedem MCP-Client genutzt werden, der STDIO oder
MCP Streamable HTTP unterstützt. Die folgenden Beispiele sind für **OpenCode**
und **Codex** ausgearbeitet. Die Pfade müssen an die eigene Installation
angepasst werden.

## STDIO oder HTTP?

| | STDIO (`obsidian-mcp stdio`) | HTTP (`obsidian-mcp serve`) |
|---|---|---|
| Start | Client startet den Prozess selbst | Server läuft separat (manuell, Dienst oder Docker) |
| Kommunikation | STDIN/STDOUT | HTTP unter `server.address:server.port/server.path` |
| Authentifizierung | keine (Prozess gehört dem Client) | Loopback standardmäßig ohne Token; außerhalb Loopback Bearer-Token Pflicht |
| Typischer Einsatz | lokaler Einzelplatz, einfachster Einstieg | mehrere Clients, zentrale Bereitstellung, Dienst/Docker |

Beide Transporte stellen dieselben **11 Werkzeuge** und dieselbe
Status-Resource bereit:

- Lesen: `vault_list`, `vault_tree`, `vault_read`, `vault_search`
- Schreiben/Verwalten: `vault_create`, `vault_update`, `vault_append`,
  `vault_move`, `vault_delete`
- Feedback: `vault_feedback`
- Status: `vault_status` sowie die MCP-Resource `obsidian-mcp://status`

Die Parameterübersicht steht unten unter [Werkzeugreferenz](#werkzeugreferenz).

## OpenCode

OpenCode verwendet Konfiguration im JSON- bzw. JSONC-Format. Global liegt sie
unter `~/.config/opencode/opencode.json` bzw. `opencode.jsonc`, projektbezogen
im Projektordner unter `opencode.json`/`opencode.jsonc` oder
`.opencode/opencode.json(c)`.

### STDIO (lokal, empfohlen für den Einstieg)

Projektkonfiguration `opencode.json` bzw. `opencode.jsonc`:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "obsidian": {
        "type": "local",
        "command": [
          "C:/Users/<Benutzername>/AppData/Local/Programs/obsidian-mcp/obsidian-mcp.exe",
          "stdio",
          "-config",
          "C:/Users/<Benutzername>/AppData/Roaming/obsidian-mcp/config.json"
        ]
      }
    }
  }
}
```

Linux:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "obsidian": {
        "type": "local",
        "command": [
          "/home/<benutzer>/.local/bin/obsidian-mcp",
          "stdio",
          "-config",
          "/home/<benutzer>/.config/obsidian-mcp/config.json"
        ]
      }
    }
  }
}
```

Alternativ über die CLI:

```powershell
# Windows
opencode mcp add obsidian -- "C:\Users\<Benutzername>\AppData\Local\Programs\obsidian-mcp\obsidian-mcp.exe" stdio -config "C:\Users\<Benutzername>\AppData\Roaming\obsidian-mcp\config.json"
opencode mcp list
```

```bash
# Linux
opencode mcp add obsidian -- /home/<benutzer>/.local/bin/obsidian-mcp stdio -config /home/<benutzer>/.config/obsidian-mcp/config.json
opencode mcp list
```

Weitere Prozessoptionen (z. B. `cwd` oder `environment`) werden in der
JSON-Konfiguration gesetzt; `environment` kann Werte wie `"{env:NAME}"`
referenzieren.

### HTTP (laufender Server)

Zuerst den Server starten, z. B. `obsidian-mcp serve -config <pfad>` (siehe
[`http.md`](http.md)).

Ohne Authentifizierung (nur Loopback):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "obsidian": {
        "type": "remote",
        "url": "http://127.0.0.1:49190/mcp",
        "oauth": false
      }
    }
  }
}
```

Mit Bearer-Token (`server.auth.token_env` muss konfiguriert sein; der
Token-Wert muss in der Umgebung von OpenCode als `OBSIDIAN_MCP_TOKEN`
verfügbar sein):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "obsidian": {
        "type": "remote",
        "url": "http://127.0.0.1:49190/mcp",
        "oauth": false,
        "headers": {
          "Authorization": "Bearer {env:OBSIDIAN_MCP_TOKEN}"
        }
      }
    }
  }
}
```

CLI-Alternative für HTTP:

```bash
opencode mcp add obsidian --url http://127.0.0.1:49190/mcp --header 'Authorization: Bearer {env:OBSIDIAN_MCP_TOKEN}'
opencode mcp list
```

## Codex

Codex speichert MCP-Server in `~/.codex/config.toml` oder projektbezogen in
`.codex/config.toml` (nur in vertrauenswürdigen Projekten). Konfiguration und
CLI werden von Codex CLI, IDE-Erweiterung und Desktop-App gemeinsam genutzt.

### STDIO (lokal)

`~/.codex/config.toml` (Windows; im TOML-String sind Vorwärtsschrägstrich oder
einfache Anführungszeichen verwenden):

```toml
[mcp_servers.obsidian]
command = "C:/Users/<Benutzername>/AppData/Local/Programs/obsidian-mcp/obsidian-mcp.exe"
args = ["stdio", "-config", "C:/Users/<Benutzername>/AppData/Roaming/obsidian-mcp/config.json"]
```

Linux:

```toml
[mcp_servers.obsidian]
command = "/home/<benutzer>/.local/bin/obsidian-mcp"
args = ["stdio", "-config", "/home/<benutzer>/.config/obsidian-mcp/config.json"]
```

Optional können Umgebungsvariablen mit `env` (statische Werte) bzw. `env_vars`
(Namen von Variablen, die aus der Umgebung übernommen werden) gesetzt werden.

Alternativ über die CLI:

```powershell
# Windows
codex mcp add obsidian -- "C:\Users\<Benutzername>\AppData\Local\Programs\obsidian-mcp\obsidian-mcp.exe" stdio -config "C:\Users\<Benutzername>\AppData\Roaming\obsidian-mcp\config.json"
codex mcp list
```

```bash
# Linux
codex mcp add obsidian -- /home/<benutzer>/.local/bin/obsidian-mcp stdio -config /home/<benutzer>/.config/obsidian-mcp/config.json
codex mcp list
```

### HTTP (laufender Server)

Ohne Authentifizierung:

```toml
[mcp_servers.obsidian]
url = "http://127.0.0.1:49190/mcp"
```

Mit Bearer-Token:

```toml
[mcp_servers.obsidian]
url = "http://127.0.0.1:49190/mcp"
bearer_token_env_var = "OBSIDIAN_MCP_TOKEN"
```

Für statische Header stehen außerdem `http_headers` und für Header aus
Umgebungsvariablen `env_http_headers` zur Verfügung.

## Bekannte Client-Besonderheiten

Die folgenden Beobachtungen stammen aus Tests am **2026-12-19** mit
OpenCode v2.6.4 und Codex CLI 0.167.0-alpha.3.2 und sind keine allgemeinen
Zusagen für alle Clientversionen:

- Tool-Fehler werden von `obsidian-mcp` als strukturierter JSON-Text im
  Tool-Ergebnis geliefert, z. B.
  `{"error":{"code":"VAULT_UNAVAILABLE",...,"retryable":true}}`.
  OpenCode v2.6.4 zeigte solche Fehler als JavaScript-`Error`, dessen
  `.message` das JSON enthielt (ohne eigene Zusatzeigenschaften).
  Codex CLI 0.167.0-alpha.3.2 zeigte das JSON als `result.content`-Text mit
  `status: "failed"`, `structured_content: null` und `error: null`.
- Die Codex-Beobachtung stammt aus einem Test mit einem lokalen
  OpenAI-kompatiblen Provider, nicht aus der Desktop-Oberfläche.
- Die Config-Formate beider Clients können sich zwischen Versionen ändern.
  Die hier gezeigten Formate entsprechen den am 2026-12-19 geprüften
  Dokumentationen (OpenCode V2: `mcp.servers`; Codex:
  `[mcp_servers.<name>]`).
- Andere Clientversionen können abweichende Formate verlangen; im Zweifel die
  jeweilige Client-Dokumentation und `opencode mcp list` bzw.
  `codex mcp list` prüfen.

## Werkzeugreferenz

Alle Pfade sind vault-relativ; `/` und `\` sind als Trennzeichen zulässig.
Absolute Pfade, Laufwerke, UNC-Pfade, `..`-Segmente, NUL, `:`,
Windows-Gerätenamen und Symlinks aus dem Vault heraus werden abgelehnt.

| Werkzeug | Zweck | Wichtige Parameter (Auszug) |
|---|---|---|
| `vault_list` | Direkte Kinder eines Verzeichnisses auflisten | `path` (leer = Wurzel) |
| `vault_tree` | Verzeichnis rekursiv auflisten | `path`, `max_depth` (Vorgabe 8), `max_entries` (Vorgabe 10000) |
| `vault_read` | UTF-8-Textdatei lesen, liefert Inhalt und SHA-256-`revision` | `path`, `max_bytes` (Vorgabe 8 MiB) |
| `vault_create` | Neue Datei anlegen | `path`, `content`, `create_parents`, `overwrite` |
| `vault_update` | Vorhandene Datei atomar ersetzen | `path`, `content`, `expect_revision` (bei Abweichung `conflict`) |
| `vault_append` | Text atomar anhängen | `path`, `content`, `expect_revision`, `ensure_newline` (Vorgabe `true`) |
| `vault_move` | Datei/Ordner/Symlink verschieben oder umbenennen | `from`, `to`, `overwrite` |
| `vault_delete` | Datei/Symlink/Ordner löschen | `path`, `recursive` (für Ordner erforderlich); Vault-Wurzel nie löschbar |
| `vault_search` | Lokale Volltextsuche in `.md`-Dateien | `query`, `mode` (`AND`/`OR`, Vorgabe `AND`), `folder`, `limit` (20), `match_types`, `max_matches_per_file` (10), `snippet_length` (160), `case_sensitive`, `max_file_bytes` (8 MiB) |
| `vault_feedback` | Ein Suchergebnis bewerten | `search_id`, `result_id`, `rating` (`useful`/`not_useful`/`neutral`), `reason` (optional, max. 2000 Zeichen) |
| `vault_status` | Verfügbarkeit von MCP, Vault und SQLite abfragen | keine |

Die vollständigen Schemas liefert der MCP-Server über `tools/list`; die Suche
und ihre Query-Syntax sind fachlich in
[`developer/search.md`](developer/search.md) beschrieben, das Feedback in
[`developer/feedback.md`](developer/feedback.md).

Wichtige Fehlercodes: `invalid_input`, `invalid_search`, `invalid_path`,
`not_found`, `access_denied`, `already_exists`, `conflict`,
`is_directory`, `not_directory`, `not_regular_file`, `binary_file`,
`not_text`, `too_large`, `too_many_entries`, `operation_failed`,
`internal_error`, `VAULT_UNAVAILABLE` (wiederholbar, `retryable: true`),
`invalid_feedback`, `unknown_search`, `unknown_result`, `result_mismatch`,
`document_changed`, `document_missing`, `storage_error`.
