# Installation

Diese Seite beschreibt die Installation von `obsidian-mcp` unter Windows und
Linux – sowohl mit einem fertigen Release als auch durch Bauen aus dem
Quellcode. Der schnellste Weg zum ersten MCP-Aufruf ist im
[README-Schnellstart](../README.md#installation-und-schnellstart) beschrieben.

## Unterstützte Plattformen

| Plattform | Unterstützung |
|---|---|
| Windows (amd64) | `stdio`, `serve`, nativer Dienst über Windows SCM |
| Linux (amd64) | `stdio`, `serve`, nativer Dienst über systemd |
| Linux amd64 in Docker | nur `serve`; Containerbetrieb siehe [`docker.md`](docker.md) |
| Linux arm64 / andere Architekturen | kein veröffentlichtes Docker-Image; siehe offene Frage unten |

Die Anwendung ist in Go geschrieben und benötigt zur Laufzeit keine
Go-Installation. Die SQLite-Unterstützung ist über `modernc.org/sqlite` in die
Binärdatei eingebaut; CGO und ein C-Compiler sind nicht erforderlich.

## Voraussetzungen für ein fertiges Release

- Windows oder Linux auf `amd64`.
- Ein lokaler oder als Dateisystem eingebundener Ordner für den
  Obsidian-Vault. Obsidian selbst muss nicht laufen.
- Ein MCP-Client wie OpenCode oder Codex (siehe [`clients.md`](clients.md)).
- Schreibrechte auf das Datenverzeichnis für die SQLite-Datenbank und
  optional auf ein Logverzeichnis.
- Schreibrechte auf den Vault nur, wenn der Agent Dateien ändern, erstellen,
  verschieben oder löschen dürfen soll. Für rein lesenden Betrieb genügen
  Leserechte.

## Fertiges Release installieren

Die vorgesehenen Release-Artefakte heißen:

- `obsidian-mcp-windows-amd64.exe` und
  `obsidian-mcp-windows-amd64.exe.sha256`
- `obsidian-mcp-linux-amd64` und `obsidian-mcp-linux-amd64.sha256`
- `SHA256SUMS`

Die `.sha256`-Dateien haben das Format `<sha256>  <dateiname>`.

> **Offene Frage (Stand 2026-12-20):** Ob und wo ein öffentliches Release
> veröffentlicht ist, lässt sich nicht aus dem Repository allein ableiten. Die
> vorgesehene Release-Datei `.github/workflows/release.yml` ist im aktuellen
> Repository-Stand nicht vorhanden (siehe auch die offene Frage in
> [`docker.md`](docker.md)). Prüfe die Releaseseite des jeweiligen Repositorys;
> alternativ kann die Binärdatei aus dem Quellcode gebaut werden (siehe unten).

### Windows

1. Programm und Prüfsumme in ein dauerhaftes Verzeichnis herunterladen und die
   Prüfsumme kontrollieren (PowerShell; die aktuelle Release-Version wird
   automatisch ermittelt):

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

2. Verzeichnisse für Konfiguration, Daten und Logs anlegen:

   ```powershell
   New-Item -ItemType Directory -Force "$env:AppData\obsidian-mcp\data", "$env:AppData\obsidian-mcp\logs" | Out-Null
   ```

3. `config.json` unter `%AppData%\obsidian-mcp\config.json` anlegen. Ein
   vollständiges Beispiel und alle Felder stehen in
   [`configuration.md`](configuration.md).
4. Installation prüfen:

   ```powershell
   & "$env:LOCALAPPDATA\Programs\obsidian-mcp\obsidian-mcp.exe" version
   & "$env:LOCALAPPDATA\Programs\obsidian-mcp\obsidian-mcp.exe" config -config "$env:AppData\obsidian-mcp\config.json"
   ```

### Linux

1. Programm und Prüfsumme herunterladen und die Prüfsumme kontrollieren (die
   aktuelle Release-Version wird automatisch ermittelt):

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

   Liegt `~/.local/bin` nicht im `PATH`, das Programm mit vollem Pfad aufrufen
   oder den Ordner zum `PATH` hinzufügen.

2. `config.json` unter `~/.config/obsidian-mcp/config.json` anlegen (bzw.
   unter `$XDG_CONFIG_HOME/obsidian-mcp/config.json`, falls gesetzt) und die
   übergeordneten Verzeichnisse von `storage.path` und `logging.path`
   vorbereiten:

   ```bash
   mkdir -p ~/.local/share/obsidian-mcp
   chmod 700 ~/.config/obsidian-mcp
   ```

   Vollständiges Beispiel: [`configuration.md`](configuration.md).
3. Installation prüfen:

   ```bash
   ~/.local/bin/obsidian-mcp version
   ~/.local/bin/obsidian-mcp config -config ~/.config/obsidian-mcp/config.json
   ```

Die SQLite-Datei wird beim ersten Start automatisch angelegt und auf
Schemaversion 3 migriert. Das übergeordnete Verzeichnis von `storage.path` und
– falls verwendet – von `logging.path` muss bereits existieren.

## Aus dem Quellcode bauen

Voraussetzungen:

- Go 1.25 oder neuer (modulare Mindestversion laut `go.mod`; getestet mit
  Go 1.27.5).
- Git zum Auschecken des Repositorys.
- Kein C-Compiler und kein CGO erforderlich.

```bash
git clone https://github.com/wiederda/obsidian-mcp.git
cd obsidian-mcp
go build -trimpath -ldflags "-s -w" -o obsidian-mcp ./cmd/obsidian-mcp
```

Unter Windows entsteht daraus `obsidian-mcp.exe` (z. B. in PowerShell mit
`-o obsidian-mcp.exe`). Die Version stammt automatisch aus dem aktuellen
Quellstand (`internal/core.Version`, derzeit `0.1.0`). Release-Builds können
sie bei Bedarf über
`-X obsidian-mcp/internal/core.Version=<version>` überschreiben.

Tests und statische Prüfung:

```bash
go test ./...
go vet ./...
```

Cross-Builds für Windows und Linux/amd64:

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o obsidian-mcp-linux-amd64 ./cmd/obsidian-mcp
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o obsidian-mcp-windows-amd64.exe ./cmd/obsidian-mcp
```

Zum Cross-Build gehört die passende Zielversion über
`-X obsidian-mcp/internal/core.Version=<version>`.

### Hinweis zum Build-Skript

`build/test_build.sh` baut Linux- und Windows-Binärdateien, führt die
Go-Tests aus und prüft Docker-/CI-Invarianten. Das Skript verweist dabei auf
Dateien im Repository-Wurzelverzeichnis (`.github/workflows/release.yml`,
`.gitlab-ci.yml`, `Dockerfile`, `docker-compose.yml`), die im aktuellen Stand
unter `docker/` liegen bzw. nicht vorhanden sind. Das ist eine bekannte
Inkonsistenz und in [`../CHANGE.md`](../CHANGE.md) als technische Schuld
dokumentiert.

## Erster Start und erster MCP-Aufruf

- **STDIO:** Der MCP-Client startet `obsidian-mcp stdio -config <pfad>`. Es
  muss kein Server manuell gestartet werden. Einrichtung für OpenCode und
  Codex: [`clients.md`](clients.md).
- **HTTP:** `obsidian-mcp serve -config <pfad>` startet den Server im
  Vordergrund. Details, Authentifizierung und Healthcheck:
  [`http.md`](http.md). Dienstbetrieb: [`service.md`](service.md).
- **Docker:** Voraussetzungen und Compose-Konfiguration:
  [`docker.md`](docker.md).

Nach erfolgreicher Einrichtung im Client eine Sitzung starten und den Agenten
z. B. bitten:

> „Rufe `vault_status` auf und liste dann mit `vault_list` die Dateien im
> Obsidian-Vault auf.“

`vault_status` meldet die Verfügbarkeit von MCP-Server, Vault und SQLite
getrennt. Ist der Vault vorübergehend nicht erreichbar, startet der Server
trotzdem im Zustand `degraded` und erholt sich nach Wiederkehr automatisch
(siehe [`troubleshooting.md`](troubleshooting.md)).
