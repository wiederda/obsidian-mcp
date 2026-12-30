# obsidian-mcp

`obsidian-mcp` ist ein lokaler MCP-Server (Model Context Protocol), mit dem
KI-Agenten wie OpenCode oder Codex auf einen Obsidian-Vault zugreifen können.
Der Agent kann Notizen auflisten, lesen, durchsuchen und – wenn gewünscht –
auch erstellen, ändern, ergänzen, verschieben oder löschen.

Alle Zugriffe erfolgen ausschließlich auf den in der Konfiguration angegebenen
Vault. Es gibt keine Anbindung an Cloud-Dienste, KI-Dienste oder externe
Feedbackdienste. Unterstützt werden **Windows** und **Linux**; für Docker wird
ausschließlich **Linux AMD64** unterstützt.

## Funktionen

- **Vault auflisten und Baumansicht anzeigen** (`vault_list`, `vault_tree`):
  Dateien, Ordner und Symlinks innerhalb des Vaults anzeigen.
- **Markdown-Dateien lesen** (`vault_read`): UTF-8-Inhalt und eine
  Revisionskennung (SHA-256) abrufen.
- **Dateien erstellen und bearbeiten** (`vault_create`, `vault_update`,
  `vault_append`, `vault_move`, `vault_delete`): neue Dateien anlegen, Inhalte
  ersetzen oder ergänzen, Dateien und Ordner verschieben/umbenennen oder
  löschen. Bestehende Ziele werden ohne ausdrückliche Freigabe nicht
  überschrieben; die Vault-Wurzel kann nie gelöscht werden.
- **Lokale Volltextsuche** (`vault_search`): ausschließlich `.md`-Dateien,
  Suche in Dateinamen, Überschriften, Obsidian-Tags und Inhalt, mit
  AND/OR-Verknüpfung, Phrasen in Anführungszeichen, Ordnerfilter und
  Snippets. Die Suche arbeitet direkt auf den Dateien und benötigt keinen
  Suchindex.
- **Feedback zu Suchergebnissen** (`vault_feedback`): ein konkretes Ergebnis
  einer Suche als `useful`, `not_useful` oder `neutral` bewerten. Bewertungen
  sind unveränderliche Ereignisse und beeinflussen nur die Reihenfolge
  zukünftiger Suchen derselben Dateirevision.
- **Schutz vor unzulässigen Dateizugriffen**: alle Pfade sind relativ zum
  Vault; absolute Pfade, Laufwerke, UNC-Pfade, `..`-Segmente, Windows-
  Gerätenamen und Symlinks aus dem Vault heraus werden abgelehnt.
- **Konfliktschutz bei parallelen Änderungen**: `vault_read` liefert eine
  Revision; `vault_update` und `vault_append` können mit `expect_revision`
  prüfen, ob die Datei seitdem unverändert ist, und melden sonst `conflict`.
  Schreibvorgänge sind atomar.
- **Vault-Ausfall und Wiederherstellung**: fehlt der Vault vorübergehend
  (z. B. nicht eingebundenes NAS), läuft der Server weiter, meldet
  `degraded` und liefert für Vault-Aufrufe den wiederholbaren Fehler
  `VAULT_UNAVAILABLE`. Sobald der Vault wieder erreichbar ist, funktionieren
  die Werkzeuge ohne Neustart wieder.
- **Statusabfrage** (`vault_status` sowie die MCP-Resource
  `obsidian-mcp://status`): Verfügbarkeit von MCP-Server, Vault und
  SQLite-Datenbank getrennt abfragen.

## Voraussetzungen

- **Betriebssystem:** Windows oder Linux. Für Docker-Container wird nur
  `linux/amd64` angeboten.
- **Für die Nutzung eines fertigen Releases:** keine Go-Installation
  erforderlich. Die SQLite-Unterstützung ist in die Binärdatei integriert.
- **Nur zum Bauen aus dem Quellcode:** Go 1.25 oder neuer (getestet mit
  Go 1.27.5). Kein CGO, kein C-Compiler und keine separate SQLite-Installation
  nötig.
- **Obsidian-Vault:** ein lokal (oder als eingebundenes Dateisystem)
  erreichbarer Ordner mit den Markdown-Dateien. Obsidian selbst muss nicht
  gleichzeitig laufen; der Vault ist einfach ein Verzeichnis auf dem Datenträger.
- **MCP-Client:** z. B. OpenCode oder Codex. Der Client startet im lokalen
  STDIO-Betrieb `obsidian-mcp` selbst oder verbindet sich im HTTP-Betrieb mit
  einem laufenden Server.
- **Rechte:** Schreibrechte auf den Vault werden nur benötigt, wenn der Agent
  Dateien verändern darf. Für das Datenverzeichnis (SQLite) und optional das
  Logverzeichnis werden Schreibrechte benötigt.

## Installation und Schnellstart

Der einfachste lokale Betrieb ist **STDIO**: Der MCP-Client startet
`obsidian-mcp stdio` als Unterprozess und kommuniziert über STDIN/STDOUT.
Beim Schließen von STDIN endet der Server. Zusätzlich überwacht er den
unmittelbaren Elternprozess und beendet die Sitzung, sobald dieser endet.
Das gilt auch bei weiterhin offener Eingabepipe. Unter Windows muss der
Elternprozess dafür beim Start abfragbar sein. Kann er nicht geöffnet werden,
bleibt die Beendigung über STDIN oder ein Abbruchsignal möglich.
Der eigenständige HTTP-Server und Systemdienst bleiben unabhängig vom Client.
Zusätzlich wird beim Start eine SQLite-Datenbank für Suchhistorie und Feedback
angelegt und aktualisiert.

> **Hinweis zu Releases:** Die Release-Artefakte heißen
> `obsidian-mcp-windows-amd64.exe` bzw. `obsidian-mcp-linux-amd64` mit
> zugehöriger `.sha256`-Datei (Tag `v<Version>`). Ob bereits ein öffentliches
> Release veröffentlicht ist, prüfe auf der Releaseseite des Projekts. Wenn
> kein fertiges Release vorliegt, kann die Binärdatei mit Go aus dem
> Quellcode gebaut werden; siehe [`docs/installation.md`](docs/installation.md).

### Windows

1. **Programm und Prüfsumme herunterladen** (PowerShell; die aktuelle
   Release-Version wird automatisch ermittelt):

   ```powershell
   $release = Invoke-RestMethod -Uri "https://api.github.com/repos/wiederda/obsidian-mcp/releases/latest" -Headers @{ "User-Agent" = "obsidian-mcp-install" }
   $version = $release.tag_name -replace '^v', ''
   $base = "https://github.com/wiederda/obsidian-mcp/releases/download/v$version"
   $dir = "$env:LOCALAPPDATA\Programs\obsidian-mcp"
   New-Item -ItemType Directory -Force $dir | Out-Null

   Invoke-WebRequest -UseBasicParsing -Uri "$base/obsidian-mcp-windows-amd64.exe" -OutFile "$dir\obsidian-mcp.exe"
   Invoke-WebRequest -UseBasicParsing -Uri "$base/obsidian-mcp-windows-amd64.exe.sha256" -OutFile "$dir\obsidian-mcp.sha256"

   $expected = ((Get-Content "$dir\obsidian-mcp.sha256" -Raw).Trim() -split '\s+')[0].ToLower()
   $actual = (Get-FileHash "$dir\obsidian-mcp.exe" -Algorithm SHA256).Hash.ToLower()
   if ($actual -ne $expected) { throw "SHA-256 stimmt nicht überein" }
   ```

2. **Konfigurations- und Datenverzeichnis anlegen** und eine
   `config.json` erstellen (Pfade an die eigene Umgebung anpassen):

   ```powershell
   New-Item -ItemType Directory -Force "$env:AppData\obsidian-mcp\data", "$env:AppData\obsidian-mcp\logs" | Out-Null
   notepad "$env:AppData\obsidian-mcp\config.json"
   ```

   Inhalt der `config.json`:

   ```json
   {
     "vault": {
       "path": "C:/Users/<Benutzername>/Documents/ObsidianVault"
     },
     "storage": {
       "path": "C:/Users/<Benutzername>/AppData/Roaming/obsidian-mcp/data/feedback.db"
     },
     "logging": {
       "path": "C:/Users/<Benutzername>/AppData/Roaming/obsidian-mcp/logs/obsidian-mcp.log"
     },
     "server": {
       "address": "127.0.0.1",
       "port": 49190,
       "path": "/mcp",
       "shutdown_timeout": "10s"
     }
   }
   ```

   Das übergeordnete Verzeichnis von `storage.path` (hier `data`) und von
   `logging.path` (hier `logs`) muss vorhanden sein. Die SQLite-Datei selbst
   wird beim ersten Start automatisch angelegt und initialisiert.

3. **Installation prüfen:**

   ```powershell
   & "$dir\obsidian-mcp.exe" version
   & "$dir\obsidian-mcp.exe" config -config "$env:AppData\obsidian-mcp\config.json"
   ```

   `config` gibt die aufgelösten Einstellungen und die Vault-Wurzel aus. Ein
   strukturell ungültiger Vault-Pfad (z. B. eine Datei statt eines Ordners)
   führt zu Exit-Code 1. Ein derzeit nicht erreichbarer Vault ist kein
   Konfigurationsfehler; der Server startet dann im Status `degraded`.

4. **OpenCode oder Codex einrichten** und den ersten MCP-Aufruf ausführen –
   siehe [MCP-Clients einrichten](#mcp-clients-einrichten) und
   [`docs/clients.md`](docs/clients.md).

### Linux

1. **Programm und Prüfsumme herunterladen**:

   ```bash
   mkdir -p ~/.local/bin ~/.config/obsidian-mcp ~/.local/share/obsidian-mcp
   cd ~/.local/bin
   latest_url="$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/wiederda/obsidian-mcp/releases/latest)"
   version="${latest_url##*/tag/v}"
   base="https://github.com/wiederda/obsidian-mcp/releases/download/v${version}"
   curl -fL -O "${base}/obsidian-mcp-linux-amd64"
   curl -fL -O "${base}/obsidian-mcp-linux-amd64.sha256"
   sha256sum -c obsidian-mcp-linux-amd64.sha256
   mv obsidian-mcp-linux-amd64 obsidian-mcp
   chmod +x obsidian-mcp
   ```

   Falls `~/.local/bin` nicht im `PATH` liegt, das Programm mit vollem Pfad
   aufrufen oder `~/.local/bin` zum `PATH` hinzufügen.

2. **Konfigurationsdatei erstellen** (`~/.config/obsidian-mcp/config.json`;
   Pfade anpassen):

   ```bash
   cat > ~/.config/obsidian-mcp/config.json <<'EOF'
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
   EOF
   chmod 600 ~/.config/obsidian-mcp/config.json
   ```

   Die übergeordneten Verzeichnisse von `storage.path` und `logging.path`
   müssen vorhanden sein; die SQLite-Datei wird beim ersten Start automatisch
   angelegt.

3. **Installation prüfen:**

   ```bash
   ~/.local/bin/obsidian-mcp version
   ~/.local/bin/obsidian-mcp config -config ~/.config/obsidian-mcp/config.json
   ```

   Falls `$XDG_CONFIG_HOME` gesetzt ist, liegt der Standard-Konfigurationspfad
   unter `$XDG_CONFIG_HOME/obsidian-mcp/config.json`. Mit `-config` lässt sich
   der Pfad immer eindeutig angeben.

4. **OpenCode oder Codex einrichten** und den ersten MCP-Aufruf ausführen –
   siehe unten und [`docs/clients.md`](docs/clients.md).

### Erster erfolgreicher MCP-Aufruf

Nachdem der Client eingerichtet ist, in OpenCode bzw. Codex eine Sitzung
starten und den Agenten beispielsweise bitten:

> „Rufe `vault_status` auf und liste dann mit `vault_list` die Dateien im
> Obsidian-Vault auf.“

Bei funktionierender Einrichtung liefert `vault_status` einen Status mit
`"vault":"available"` und `vault_list` die Einträge im Vault-Wurzelverzeichnis.
Je nach Client kann der Tool-Name mit dem Namen des MCP-Servers präfixiert
angezeigt werden. In OpenCode zeigt `opencode mcp list`, in Codex
`codex mcp list` die konfigurierten Server; in der Codex-TUI zeigt `/mcp` den
Verbindungsstatus.

## Konfiguration

Die Konfiguration ist eine einzelne JSON-Datei ohne Zugangsdaten. Sie wird in
dieser Reihenfolge gesucht:

1. `-config <pfad>` beim Aufruf
2. Umgebungsvariable `OBSIDIAN_MCP_CONFIG`
3. Plattformabhängiger Standardpfad:
   - Windows: `%AppData%\obsidian-mcp\config.json`
   - Linux: `$XDG_CONFIG_HOME/obsidian-mcp/config.json`, ersatzweise
     `~/.config/obsidian-mcp/config.json`

Relative Pfade in der JSON-Datei werden gegen das Verzeichnis der
Konfigurationsdatei aufgelöst, nicht gegen das aktuelle Arbeitsverzeichnis.
So kann eine Konfiguration zusammen mit ihrem Datenverzeichnis verschoben
werden.

### Vollständiges Beispiel

```json
{
  "vault": {
    "path": "C:/2Brain/MyNote"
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
    "path": "../data/service.log"
  }
}
```

| Feld | Bedeutung | Vorgabe |
|---|---|---|
| `vault.path` | Pfad zum Obsidian-Vault (Pflichtfeld) | – |
| `storage.path` | Pfad zur SQLite-Datei; darf nicht innerhalb des Vaults liegen | `data/feedback.db` |
| `server.address` | Bind-Adresse des HTTP-Servers (nur für `serve`/Dienst/Docker relevant) | `127.0.0.1` |
| `server.port` | HTTP-Port (1–65535) | `49190` |
| `server.path` | MCP-Endpunktpfad (muss mit `/` beginnen, nicht `/healthz`) | `/mcp` |
| `server.auth.token_env` | Name der Umgebungsvariable mit dem Bearer-Token; für nicht-lokale Bindungen Pflicht | – |
| `server.shutdown_timeout` | maximale Dauer für den geordneten HTTP-Shutdown (Go-Dauer, z. B. `"10s"`) | `"10s"` |
| `logging.path` | optionale Logdatei (nicht im Vault, nicht identisch mit `storage.path`) | – |

Wichtige Regeln:

- Unbekannte Felder in der JSON-Datei werden abgelehnt, damit Tippfehler
  auffallen. Alle gefundenen Fehler werden gesammelt ausgegeben.
- `vault.path` muss gesetzt und strukturell gültig sein (kein leerer Pfad,
  kein Verzeichnis-Eintrag als Datei usw.). Fehlt das Verzeichnis vorübergehend
  oder ist ein NAS-Laufwerk nicht eingebunden, startet der Server trotzdem im
  Status `degraded` und erholt sich automatisch.
- Das übergeordnete Verzeichnis von `storage.path` muss vorhanden sein.
  Die SQLite-Datei wird beim ersten Start automatisch angelegt und migriert.
  Eine vorhandene beschädigte Datenbank wird nicht still überschrieben.
  In der Datenbank stehen keine vollständigen Markdown-Inhalte.
- Bei gesetztem `logging.path` schreibt derselbe Logger zusätzlich zu STDERR
  in die Datei (Anhängen, Rechte `0640`). Ohne `logging.path` gehen Diagnosen
  nur nach STDERR (bei systemd ins Journal, bei Docker in den Docker-Log).
- `server.auth.token_env` enthält nur den **Namen** einer Umgebungsvariable,
  nie das Token selbst. Alternativ kann `<NAME>_FILE` auf eine geschützte
  Datei mit dem Token zeigen.

Alle Details und Prüfregeln: [`docs/configuration.md`](docs/configuration.md).

## MCP-Clients einrichten

Die folgenden Beispiele verwenden den lokalen STDIO-Betrieb. Die Pfade müssen
an die eigene Installation angepasst werden. Vollständige Beispiele für
HTTP-Betrieb, Windows und Linux sowie bekannte Client-Besonderheiten stehen in
[`docs/clients.md`](docs/clients.md).

### OpenCode

Projektkonfiguration `opencode.json` bzw. `opencode.jsonc` im Projektordner
(oder global unter `~/.config/opencode/opencode.json` bzw.
`~/.config/opencode/opencode.jsonc`):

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

Linux: im `command`-Array
`"/home/<benutzer>/.local/bin/obsidian-mcp"`, `"stdio"`, `"-config"`,
`"/home/<benutzer>/.config/obsidian-mcp/config.json"` eintragen.

Alternativ über die OpenCode-CLI (Beispiel Windows):

```powershell
opencode mcp add obsidian -- "C:\Users\<Benutzername>\AppData\Local\Programs\obsidian-mcp\obsidian-mcp.exe" stdio -config "C:\Users\<Benutzername>\AppData\Roaming\obsidian-mcp\config.json"
opencode mcp list
```

### Codex

Konfigurationsdatei `~/.codex/config.toml` (oder projektbezogen
`.codex/config.toml` in einem vertrauenswürdigen Projekt):

```toml
[mcp_servers.obsidian]
command = "C:/Users/<Benutzername>/AppData/Local/Programs/obsidian-mcp/obsidian-mcp.exe"
args = ["stdio", "-config", "C:/Users/<Benutzername>/AppData/Roaming/obsidian-mcp/config.json"]
```

Linux: `command = "/home/<benutzer>/.local/bin/obsidian-mcp"` und
`args = ["stdio", "-config", "/home/<benutzer>/.config/obsidian-mcp/config.json"]`.

Alternativ über die Codex-CLI (Beispiel Windows):

```powershell
codex mcp add obsidian -- "C:\Users\<Benutzername>\AppData\Local\Programs\obsidian-mcp\obsidian-mcp.exe" stdio -config "C:\Users\<Benutzername>\AppData\Roaming\obsidian-mcp\config.json"
codex mcp list
```

### Optional: MCP über HTTP statt STDIO

Wenn der Server zentral im HTTP-Betrieb läuft (siehe
[Betriebsarten](#betriebsarten)), verbinden sich die Clients mit der URL
`http://127.0.0.1:49190/mcp`. Ist serverseitig Bearer-Authentifizierung
konfiguriert, muss der Token als Umgebungsvariable `OBSIDIAN_MCP_TOKEN`
verfügbar sein.

OpenCode (`opencode.jsonc`):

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

Ohne Token-Authentifizierung am Server `headers` weglassen, `"oauth": false`
beibehalten.

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.obsidian]
url = "http://127.0.0.1:49190/mcp"
bearer_token_env_var = "OBSIDIAN_MCP_TOKEN"
```

Ohne Token-Authentifizierung genügt die Zeile `url`.

Die Angaben zu OpenCode (V2-Format unter `mcp.servers`) und Codex
(`[mcp_servers.<name>]`) entsprechen den am 2026-12-19 geprüften
Dokumentations- und Clientständen (OpenCode v2.6.4, Codex CLI
0.167.0-alpha.3.2). Andere Clientversionen können abweichende Formate
verlangen.

## Betriebsarten

### Transportarten: STDIO und HTTP Streamable HTTP

| | STDIO (`obsidian-mcp stdio`) | HTTP Streamable HTTP (`obsidian-mcp serve`) |
|---|---|---|
| Start | MCP-Client startet den Prozess selbst | Server läuft als eigener Prozess/Dienst |
| Kommunikation | STDIN/STDOUT des Prozesses | HTTP unter `server.address:server.port/server.path` |
| Geeignet für | lokalen Einzelplatz, einfachsten Einstieg | mehrere Clients, zentrale Bereitstellung, Dienstbetrieb, Docker |
| Authentifizierung | keine (Prozess gehört dem Client) | standardmäßig Loopback; außerhalb Loopback ist Bearer-Token Pflicht |
| Status/Health | `vault_status`, MCP-Resource | zusätzlich `/healthz` und `healthcheck` |
| Werkzeuge | dieselben 11 Tools | dieselben 11 Tools |

Beide Transporte verwenden denselben MCP-Server und dieselbe Fachlogik. Im
STDIO-Betrieb ist STDOUT ausschließlich dem MCP-Protokoll vorbehalten;
Diagnosen gehen nach STDERR.

### Betriebsformen

| Betriebsform | Transport | Plattform | Beschreibung |
|---|---|---|---|
| Manuell (`serve`) | HTTP | Windows, Linux | Vordergrundprozess, z. B. für lokale Tests oder Reverse-Proxy-Betrieb. `Ctrl+C`/`SIGTERM` beendet geordnet. |
| Windows-Dienst (`service`) | HTTP | Windows | Registrierung im Windows Service Control Manager (SCM) mit automatischem Neustart bei Fehlern. Verwaltung über `service install\|uninstall\|status`. |
| Linux-Dienst (`service`) | HTTP | Linux (systemd) | systemd-Unit `/etc/systemd/system/obsidian-mcp.service` mit dediziertem Benutzer, `Restart=on-failure` und `NoNewPrivileges`. |
| Docker | HTTP | Linux AMD64 | Container startet `serve`; fertige Images aus der GitLab Container Registry, Compose für Synology/Portainer, unprivilegiert und mit persistenten Volumes. |

Beispiele für den manuellen HTTP-Betrieb:

```powershell
# Windows
& "$env:LOCALAPPDATA\Programs\obsidian-mcp\obsidian-mcp.exe" serve -config "$env:AppData\obsidian-mcp\config.json"
```

```bash
# Linux
~/.local/bin/obsidian-mcp serve -config ~/.config/obsidian-mcp/config.json
```

Ohne weitere Konfiguration lauscht `serve` nur auf `127.0.0.1:49190` und
stellt MCP unter `/mcp` bereit. Für eine Bindung außerhalb von Loopback
(z. B. `0.0.0.0`) muss `server.auth.token_env` konfiguriert und die
Token-Variable gesetzt sein; sonst verweigert der Server den Start. Der Server
terminiert selbst kein TLS – dafür wird ein Reverse Proxy empfohlen.

- HTTP, Authentifizierung, `/healthz`, Status und Shutdown:
  [`docs/http.md`](docs/http.md)
- Windows- und Linux-Dienst inklusive Konten und Rechten:
  [`docs/service.md`](docs/service.md)
- Docker, Compose, Synology DSM, Portainer, Updates/Rollback:
  [`docs/docker.md`](docs/docker.md)

## Sicherheit und Datenschutz

- **Nur lokaler Zugriff auf den konfigurierten Vault:** Alle Dateioperationen
  sind auf das konfigurierte Vault-Verzeichnis begrenzt. Pfade außerhalb des
  Vaults, Symlinks mit Ziel außerhalb des Vaults, Laufwerks- und UNC-Pfade
  werden abgelehnt. Die Anwendung ersetzt keine Betriebssystem-Rechte: Wer
  direkt Dateisystemzugriff auf den Vault hat, kann ihn unabhängig von
  `obsidian-mcp` lesen oder ändern. Der Schutz ist kein Sandboxing; bekannte
  Grenzen (z. B. TOCTOU-Fenster, keine prozessübergreifende Dateisperre) sind
  in [`docs/developer/vault.md`](docs/developer/vault.md) dokumentiert.
- **Keine Cloud- oder KI-Anbindung durch obsidian-mcp:** Der Server selbst
  baut keine Verbindungen zu KI-Diensten, Cloud-Diensten oder externen
  Feedbackdiensten auf. Inhalte, die ein KI-Agent über MCP liest, können
  jedoch vom jeweiligen Client bzw. Modell verarbeitet und an dessen Anbieter
  übertragen werden – darauf hat `obsidian-mcp` keinen Einfluss.
- **Vault-Ausfall:** Ein vorübergehend nicht erreichbarer Vault führt nicht
  zum Absturz oder Beenden des Servers. Vault-Aufrufe werden mit
  `VAULT_UNAVAILABLE` (`"retryable": true`) abgelehnt, statt fehlende Dateien
  vorzutäuschen oder leere Suchergebnisse zu liefern. Ein lokales
  Platzhalterverzeichnis an einem nicht eingebundenen NAS-Mountpoint wird nach
  einem erfolgreichen Erstzugriff anhand der Wurzelidentität erkannt und nicht
  beschrieben. Automatische Wiederherstellung ohne Neustart; die Prüfung
  erfolgt niederfrequent (Standard 30 s).
- **HTTP-Absicherung:** Standardbindung ist Loopback (`127.0.0.1`). Jede
  nicht-lokale Bindung erfordert ein Bearer-Token aus einer Umgebungsvariable
  oder einer Token-Datei (`<NAME>_FILE`); Tokens werden nie in die
  Konfiguration geschrieben oder protokolliert. `/mcp` und `/healthz` sind
  bei konfigurierter Authentifizierung gleichermaßen geschützt. Der Server
  bietet kein eigenes TLS; für verschlüsselten Zugriff ist ein Reverse Proxy
  vorgesehen.
- **SQLite enthält keine vollständigen Kopien der Markdown-Dateien:** Gespeichert
  werden nur Anwendungsdaten: Such-ID, Suchbegriff (maximal 2048 Bytes), Modus,
  Ordner, Zeitpunkt, Ergebnis-Identitäten (relativer Pfad, Dokument-ID,
  Inhalts-Revision) sowie ausdrücklich abgegebenes Feedback (Bewertung,
  optionale Begründung, Zeitpunkt). Suchvorgänge ohne Feedback werden nach 30
  Tagen bzw. oberhalb der neuesten 5000 Einträge bereinigt; Feedback und die
  dafür referenzierten Suchvorgänge bleiben erhalten. Feedback entsteht nur
  durch einen ausdrücklichen `vault_feedback`-Aufruf, niemals automatisch durch
  Lesen einer Datei.
- **Schreibende Werkzeuge:** `vault_create`, `vault_update`, `vault_append`,
  `vault_move` und `vault_delete` können Dateien im Vault verändern oder
  löschen. Für einen rein lesenden Betrieb können Schreibrechte auf
  Dateisystemebene entzogen werden (bzw. bei Docker `VAULT_READ_ONLY=true`).
  Regelmäßige Backups des Vaults werden empfohlen.

## Hilfe und Fehlerbehebung

| Problem | Mögliche Ursache und Lösung |
|---|---|
| `configuration file ... invalid` oder `unknown field` | Pfad zur Konfigurationsdatei prüfen; unbekannte Felder werden abgelehnt. Mit `obsidian-mcp config -config <pfad>` die wirksamen Werte und Fehler anzeigen. |
| Vault fehlt / Status `degraded` / `VAULT_UNAVAILABLE` | Vault-Pfad, Laufwerk, NAS-Mount und Leseberechtigungen prüfen. Der Server erholt sich nach Wiederkehr automatisch; `vault_status` zeigt Einzelheiten. Strukturell ungültige Pfade sind dagegen Konfigurationsfehler. |
| `parent directory ... does not exist` bei `storage.path` oder `logging.path` | Das übergeordnete Verzeichnis muss vor dem Start existieren. Verzeichnis anlegen; die SQLite-Datei selbst legt der Server an. |
| SQLite-Fehler beim Start | Beschädigte oder nicht zugängliche Datenbank wird nicht still überschrieben. Rechte prüfen, Backup einspielen; Datenbank nicht einfach löschen, wenn Feedback erhalten bleiben soll. |
| `401 Unauthorized` bei HTTP | Client muss `Authorization: Bearer <token>` senden; Token-Umgebungsvariable bzw. `<NAME>_FILE` muss gesetzt und mit der Serverkonfiguration identisch sein. |
| Server startet bei externer Bindung nicht | `server.address` ist nicht Loopback und `server.auth.token_env` fehlt oder die Token-Variable ist leer. Token konfigurieren oder Loopback verwenden. |
| `address already in use` / Port belegt | Anderen Prozess beenden oder `server.port` ändern. Bei Docker muss `OBSIDIAN_MCP_CONTAINER_PORT` zu `server.port` passen. |
| Client zeigt keine Werkzeuge | Absoluten Pfad zur Binärdatei und zur Konfiguration in der Client-Konfiguration prüfen; `opencode mcp list` bzw. `codex mcp list`; Client-Logs prüfen. STDIO-STDOUT darf nicht durch eigene Umleitungen gestört werden. |
| Dienst startet nicht | Dienstkonto benötigt Zugriff auf Konfiguration, Daten, Logs und Vault. `logging.path` setzen und Logdatei prüfen; denselben Befehl im Vordergrund mit `serve -config ...` testen. |
| Docker-Container `unhealthy` oder startet nicht | `docker compose logs`, `docker compose config`, Volume-Rechte (`PUID`/`PGID`), Token und Portzuordnung prüfen. `/data` muss auf lokalem NAS-Dateisystem liegen, nicht auf SMB/NFS. |

Ausführliche Diagnosehilfen:

- [`docs/troubleshooting.md`](docs/troubleshooting.md) – häufige Probleme und
  Prüfschritte für STDIO, HTTP, Dienst und Docker
- [`docs/http.md`](docs/http.md) – HTTP, Authentifizierung, `/healthz`,
  `healthcheck`, Status und Shutdown
- [`docs/service.md`](docs/service.md) – Windows SCM und Linux systemd
- [`docs/docker.md`](docs/docker.md) – Docker Compose, Synology, Portainer,
  Updates/Rollback

## Weitere Dokumentation

**Anwenderdokumentation**

- [`docs/installation.md`](docs/installation.md) – Installation unter Windows
  und Linux, Release-Prüfsummen, Bau aus dem Quellcode, erster Start
- [`docs/configuration.md`](docs/configuration.md) – vollständige
  Konfigurationsreferenz und Beispiele
- [`docs/clients.md`](docs/clients.md) – OpenCode und Codex einrichten
  (STDIO und HTTP), Werkzeugübersicht und bekannte Besonderheiten
- [`docs/http.md`](docs/http.md) – HTTP-Serverbetrieb, Authentifizierung,
  Healthcheck, Status und Shutdown
- [`docs/service.md`](docs/service.md) – nativer Dienstbetrieb unter Windows
  und Linux
- [`docs/docker.md`](docs/docker.md) – Docker-Betrieb, GitLab Registry,
  Compose, Synology DSM, Portainer, Updates und Rollback
- [`docs/troubleshooting.md`](docs/troubleshooting.md) – Fehlersuche

**Entwicklerdokumentation**

- [`CHANGE.md`](CHANGE.md) – Entwicklungsziele, Architektur,
  Implementierungsaufträge, technische Entscheidungen, Datenbankstruktur,
  Sicherheitsmaßnahmen, Einschränkungen, technische Schulden und Testergebnisse
- [`docs/developer/vault.md`](docs/developer/vault.md) – interne Vault-API und
  Sicherheitsregeln
- [`docs/developer/search.md`](docs/developer/search.md) – Suchlogik,
  Relevanzgewichtung, Grenzen und Messungen
- [`docs/developer/feedback.md`](docs/developer/feedback.md) – Feedback-API,
  Scoreformel und Datenhaltung
- [`config/config.example.json`](config/config.example.json) – Beispiel für
  lokale Konfiguration
- [`config/config.docker.example.json`](config/config.docker.example.json) –
  Beispiel für Container-Konfiguration
