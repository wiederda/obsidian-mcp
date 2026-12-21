# Docker-Betrieb (Linux AMD64, GitLab Container Registry, Synology/Portainer)

`obsidian-mcp` kann als Container betrieben werden. Der Container startet
denselben HTTP-Server wie der manuelle Befehl:

```text
obsidian-mcp serve -config /config/config.json
```

Die Anwendung läuft im Vordergrund. Docker übernimmt Prozessüberwachung,
Neustartverhalten und Containerverwaltung; im Container gibt es keine eigene
Serviceintegration und keine zweite Server- oder MCP-Implementierung.

Unterstützt wird ausschließlich **Linux AMD64 (`linux/amd64`)**. Es wird kein
ARM64-Image gebaut oder veröffentlicht. Die Trennung von Build und Laufzeit ist
so aufgebaut, dass ARM64 später ergänzt werden kann, ohne den bestehenden
Docker-Betrieb umzubauen.

## Aufgabenverteilung: GitHub Releases und GitLab CI/CD

Die Docker- und CI-Dateien liegen im Repository-Verzeichnis `docker/`:
`docker/Dockerfile`, `docker/.dockerignore`, `docker/.gitlab-ci.yml`,
`docker/.env.example`, `docker/docker-compose.yml` und
`docker/docker-compose.static-ip.yml`.

> **Offene Frage (Stand 2026-12-20):** Im Repository ist derzeit keine Datei
> `.github/workflows/release.yml` vorhanden. `docker/.gitlab-ci.yml` liegt
> außerdem unter `docker/` statt im Repository-Wurzelverzeichnis, und
> `build/test_build.sh` verweist weiterhin auf Wurzelpfade
> (`.github/workflows/release.yml`, `.gitlab-ci.yml`, `Dockerfile`,
> `docker-compose.yml`). Der vollständige Release- und CI-Ablauf lässt sich
> aus diesem Repository-Stand daher nicht verifizieren und muss vor einem
> produktiven Einsatz geklärt werden.

| Stelle | Aufgabe |
|---|---|
| GitHub Releases | Veröffentlicht versionierte, kompilierte Binärdateien mit Prüfsummen (Tag `vX.Y.Z`). |
| GitLab CI/CD | Baut mit `docker/Dockerfile` ein Image aus einem festgelegten GitHub-Release; die Fetch-Stage lädt die Binärdatei und prüft die Prüfsumme, die Runtime-Stage enthält nur das schlanke Laufzeit-Image für `linux/amd64`. Veröffentlichung in der GitLab Container Registry. |
| Synology / Docker Compose | Lädt ausschließlich das fertige Image aus der Registry, konfiguriert den Container und startet ihn. Kein Build auf der Synology. |

### GitHub-Release

Der vorgesehene Release-Workflow (`.github/workflows/release.yml`, im aktuellen
Repository-Stand nicht vorhanden; siehe offene Frage oben) wird durch Tags `v*`
ausgelöst und veröffentlicht:

- `obsidian-mcp-linux-amd64`
- `obsidian-mcp-linux-amd64.sha256`
- `obsidian-mcp-windows-amd64.exe`
- `obsidian-mcp-windows-amd64.exe.sha256`
- `SHA256SUMS`

Die Version wird beim Build über
`-ldflags "-X obsidian-mcp/internal/core.Version=<version>"` gesetzt. Die
`.sha256`-Dateien haben das Format `<sha256>  <dateiname>` und sind mit
`sha256sum -c` prüfbar. Die Version des GitHub-Releases ist die einzige Quelle
für das Image; ein ungeprüfter Download eines beliebigen aktuellen Builds
findet nicht statt.

### GitLab CI/CD

`docker/.gitlab-ci.yml` enthält den Job `build-and-publish-image` und benötigt
in den CI/CD-Einstellungen des GitLab-Projekts:

| Variable | Pflicht | Bedeutung |
|---|---|---|
| `GITHUB_RELEASE_REPOSITORY` | ja | GitHub-Repository, z. B. `owner/obsidian-mcp` |
| `RELEASE_VERSION` | ja | Release-Version ohne führendes `v`, z. B. `1.0.0`; der Job läuft nur, wenn diese Variable gesetzt ist. `latest` und ungültige Zeichen werden abgelehnt. |
| `RELEASE_SHA256` | nein | Zusätzlich erwarteter SHA-256-Hash der Linux-AMD64-Binärdatei; wird gegen die heruntergeladene Datei geprüft. |

Der Job führt aus:

1. `docker build --platform linux/amd64 --pull -f docker/Dockerfile docker`
   mit den Build-Argumenten `REPOSITORY`, `VERSION` und optional
   `EXPECTED_SHA256`.
2. Die Fetch-Stage des Dockerfiles lädt
   `https://github.com/<GITHUB_RELEASE_REPOSITORY>/releases/download/v<RELEASE_VERSION>/obsidian-mcp-linux-amd64`
   und die zugehörige `.sha256`-Datei aus dem GitHub-Release und prüft sie
   mit `sha256sum -c` (sowie optional gegen `RELEASE_SHA256`). Der
   Build-Kontext enthält über `docker/.dockerignore` nur das `Dockerfile`;
   die Runtime-Stage kopiert ausschließlich die geprüfte Binärdatei.
3. Prüfung, dass das Image `linux/amd64` ist und einen unprivilegierten
   Benutzer konfiguriert hat.
4. Startprüfung: `docker run --rm <image> version` muss die zur
   Release-Version passende Version ausgeben.
5. Login an der GitLab Container Registry und Push unter
   `$CI_REGISTRY_IMAGE/obsidian-mcp:<RELEASE_VERSION>`.

Es werden ausschließlich Versions-Tags veröffentlicht; es gibt keinen
`latest`-Tag und kein ARM64-Image. Die Job-Artefakte `version-output.txt` und
`push-output.txt` dokumentieren die geprüfte Version und den Push.

### GitLab Container Registry

- Image-Referenz: `registry.gitlab.com/<gruppe>/<projekt>/obsidian-mcp:<version>`
  (in GitLab entspricht das `$CI_REGISTRY_IMAGE/obsidian-mcp:<version>`).
- Tags sind die Release-Versionen, z. B. `1.0.0`, `1.0.1`. Die Zuordnung ist
  eindeutig: GitHub-Release `v1.0.0` → Image-Tag `1.0.0`.
- Für den Pull auf NAS/Portainer genügt ein Registry-Lesetoken (Deploy Token
  mit `read_registry` oder ein Token mit entsprechender Berechtigung):

  ```bash
  docker login registry.gitlab.com -u <benutzer-oder-deploy-token-name>
  # Passwort/Token interaktiv eingeben; nicht in Skripte oder Images schreiben.
  ```

- Ein Rollback erfolgt durch Auswahl eines früheren Versions-Tags (siehe
  Updates und Rollback).

## Dockerfile und Laufzeit-Image

`docker/Dockerfile` wird ausschließlich im GitLab-Buildprozess verwendet. Es
besteht aus zwei Stages:

- **Fetch-Stage (`alpine:3`):** Ermittelt bei leerem `VERSION` automatisch
  das neueste GitHub-Release (`/releases/latest`), lädt die vorgebaute
  Linux-AMD64-Binärdatei und die zugehörige `.sha256`-Datei aus dem
  GitHub-Release (`v<VERSION>`, Repository über `REPOSITORY`), prüft das
  Prüfsummenformat und die Datei mit `sha256sum -c` (optional zusätzlich gegen
  `EXPECTED_SHA256`) und setzt Ausführungsrechte. Das Dockerfile kompiliert
  nicht aus Quellcode.
- **Runtime-Stage `gcr.io/distroless/static-debian12:nonroot`:**
  - Kein Go-Compiler, keine Go-Toolchain, keine Shell, kein Paketmanager.
  - Nur die vorgebaute, geprüfte Binärdatei unter `/app/obsidian-mcp`.
  - Keine Zugangsdaten, keine NAS-Pfade, keine Abhängigkeit von einem lokalen
    Repository.
  - Unprivilegierter Benutzer (`USER nonroot:nonroot`); Docker Compose kann
    zusätzlich eine numerische UID/GID (PUID/PGID) setzen.
  - `ENTRYPOINT ["/app/obsidian-mcp"]`,
    `CMD ["serve", "-config", "/config/config.json"]`, `EXPOSE 49190`.

Die Build-Argumente des Dockerfiles:

| Argument | Vorgabe | Bedeutung |
|---|---|---|
| `REPOSITORY` | `wiederda/obsidian-mcp` | GitHub-Repository (`owner/repository`) für das Release |
| `VERSION` | leer | Release-Version ohne führendes `v`. Ist das Argument leer, wird automatisch das neueste GitHub-Release (`/releases/latest`) ermittelt. `latest` und ungültige Zeichen werden abgelehnt. |
| `EXPECTED_SHA256` | leer | Optionaler zusätzlich erwarteter SHA-256-Hash der Binärdatei |

Beispiel für einen lokalen Build aus dem Repository-Wurzelverzeichnis (lädt
die Binärdatei aus dem neuesten GitHub-Release; Voraussetzung:
Netzwerkzugriff und vorhandenes Release):

```bash
docker build --platform linux/amd64 --pull \
  --build-arg REPOSITORY=wiederda/obsidian-mcp \
  -f docker/Dockerfile -t obsidian-mcp:local docker
```

Eine bestimmte Version lässt sich weiterhin explizit festlegen, z. B. mit
`--build-arg VERSION=0.1.0`. Die GitLab-Pipeline übergibt `VERSION` immer aus
`RELEASE_VERSION`, damit Images reproduzierbar an ein festgelegtes Release
gebunden bleiben.

Es wird keine Kompilierung beim Containerstart und kein Image-Build auf der
Synology durchgeführt.

## Docker Compose

`docker/docker-compose.yml` verwendet ausschließlich ein fertiges Image aus der
Registry und enthält **keinen `build:`-Abschnitt**. Voraussetzungen:

- Docker Engine mit Compose v2 (Synology Container Manager bzw. `docker compose`).
- Ein Linux-AMD64-Host bzw. ein NAS, das `linux/amd64` ausführt.
- Ein GitLab-Registry-Lesetoken.
- Vorbereitete Host-Verzeichnisse für Vault, Daten, Konfiguration und Logs.

### Schnellstart

Die folgenden Befehle gehen davon aus, dass die Dateien aus `docker/`
(`docker-compose.yml`, `docker-compose.static-ip.yml`, `.env.example`) im
Projektverzeichnis liegen bzw. dorthin kopiert wurden; `config.json` wird aus
`config/config.docker.example.json` erstellt.

```bash
cp .env.example .env
chmod 600 .env
# .env bearbeiten: OBSIDIAN_MCP_IMAGE, OBSIDIAN_MCP_VERSION, VAULT_PATH,
# DATA_PATH, CONFIG_PATH, LOG_PATH, PUID, PGID, OBSIDIAN_MCP_TOKEN usw.

# Konfigurationsdatei aus der Vorlage anlegen:
cp config/config.docker.example.json <CONFIG_PATH>/config.json
# Token in .env setzen (oder OBSIDIAN_MCP_TOKEN_FILE auf eine geschützte Datei
# im Container zeigen lassen). Das Token muss zu server.auth.token_env passen.

docker compose pull
docker compose up -d
docker compose ps
docker compose logs -f obsidian-mcp
```

`docker compose config` prüft die aufgelöste Konfiguration, ohne einen Container
zu starten.

### Compose-Parameter

Alle Parameter werden über `.env` bzw. Umgebungsvariablen gesetzt; das
Dockerfile muss dafür nicht geändert werden.

| Variable | Vorgabe | Bedeutung |
|---|---|---|
| `OBSIDIAN_MCP_IMAGE` | Pflicht | Vollständiger Image-Name inkl. Registry, z. B. `registry.gitlab.com/your-group/your-project/obsidian-mcp` |
| `OBSIDIAN_MCP_VERSION` | Pflicht | Image-Version/Tag, z. B. `1.0.0`; kein `latest` als Standard |
| `OBSIDIAN_MCP_CONTAINER_NAME` | `obsidian-mcp` | Containername |
| `VAULT_PATH` | Pflicht | Host-Pfad zum Vault, gemountet auf `/vault` |
| `DATA_PATH` | Pflicht | Host-Pfad für SQLite, gemountet auf `/data`; **lokales Dateisystem, kein SMB/NFS** |
| `CONFIG_PATH` | Pflicht | Host-Pfad mit der JSON-Konfiguration, gemountet auf `/config` |
| `LOG_PATH` | Pflicht | Host-Pfad für Logdateien, gemountet auf `/logs` |
| `VAULT_READ_ONLY` | `false` | `true` für schreibgeschützten Vault-Mount; Vault-Tools, die ändern, schlagen dann mit Berechtigungsfehler fehl |
| `CONFIG_READ_ONLY` | `true` | Konfigurationsverzeichnis schreibgeschützt einbinden |
| `OBSIDIAN_MCP_CONFIG_PATH` | `/config/config.json` | Pfad der JSON-Konfiguration im Container (auch für Healthcheck) |
| `PUID` | `1000` | Numerische UID des Containerprozesses (`user:`) |
| `PGID` | `1000` | Numerische GID des Containerprozesses (`user:`) |
| `OBSIDIAN_MCP_BIND_ADDRESS` | `127.0.0.1` | Host-Bind-Adresse der Portfreigabe; `0.0.0.0` nur bei konfiguriertem Token und vertrauenswürdigem Netz |
| `OBSIDIAN_MCP_HOST_PORT` | `49190` | Host-Port |
| `OBSIDIAN_MCP_CONTAINER_PORT` | `49190` | Container-Port der Portfreigabe; muss zu `server.port` in der JSON passen |
| `OBSIDIAN_MCP_NETWORK` | `obsidian-mcp` | Name des Docker-Netzwerks |
| `OBSIDIAN_MCP_NETWORK_DRIVER` | `bridge` | Netzwerktreiber |
| `OBSIDIAN_MCP_NETWORK_ALIAS` | `obsidian-mcp` | Netzwerk-Alias des Containers |
| `OBSIDIAN_MCP_NETWORK_SUBNET` | – | Subnetz für optionale feste IP (`docker-compose.static-ip.yml`) |
| `OBSIDIAN_MCP_STATIC_IP` | – | Optionale feste Container-IP (`docker-compose.static-ip.yml`) |
| `OBSIDIAN_MCP_TOKEN` | leer | Bearer-Token für `server.auth.token_env` (Standard `OBSIDIAN_MCP_TOKEN`); muss gesetzt sein, wenn die JSON-Konfiguration diesen Token verlangt |
| `OBSIDIAN_MCP_TOKEN_FILE` | leer | Alternative: Pfad zu einer geschützten Datei im Container, die den Token enthält (Konvention `<TOKEN_ENV>_FILE`) |
| `TZ` | `Europe/Berlin` | Zeitzone des Containers |
| `OBSIDIAN_MCP_RESTART_POLICY` | `unless-stopped` | Docker-Restart-Policy |
| `OBSIDIAN_MCP_STOP_GRACE_PERIOD` | `30s` | Zeit zwischen SIGTERM und SIGKILL; muss größer als `server.shutdown_timeout` in der JSON sein |
| `OBSIDIAN_MCP_HEALTHCHECK_INTERVAL` | `30s` | Healthcheck-Intervall |
| `OBSIDIAN_MCP_HEALTHCHECK_TIMEOUT` | `5s` | Healthcheck-Timeout |
| `OBSIDIAN_MCP_HEALTHCHECK_START_PERIOD` | `15s` | Startperiode vor ersten Fehlwertungen |
| `OBSIDIAN_MCP_HEALTHCHECK_RETRIES` | `3` | Wiederholungen bis `unhealthy` |
| `OBSIDIAN_MCP_HEALTHCHECK_REQUEST_TIMEOUT` | `3s` | HTTP-Timeout des `healthcheck`-Befehls |
| `OBSIDIAN_MCP_MEMORY_LIMIT` | `512m` | Speicherlimit (`mem_limit`) |
| `OBSIDIAN_MCP_CPU_LIMIT` | `1.0` | CPU-Limit (`cpus`) |
| `OBSIDIAN_MCP_PIDS_LIMIT` | `128` | Prozesslimit |
| `OBSIDIAN_MCP_LOG_DRIVER` | `json-file` | Docker-Logging-Treiber |
| `OBSIDIAN_MCP_LOG_MAX_SIZE` | `10m` | Maximale Größe einer Docker-Logdatei (bei `json-file`) |
| `OBSIDIAN_MCP_LOG_MAX_FILE` | `3` | Anzahl rotierter Docker-Logdateien (bei `json-file`) |

Zusätzlich setzt Compose feste Sicherheitsoptionen: `read_only: true` für das
Container-Root-Dateisystem, `tmpfs` für `/tmp`, `cap_drop: [ALL]`,
`no-new-privileges:true`, kein privilegierter Modus, kein Docker-Socket,
kein Host-Netzwerk.

Eine optionale feste Container-IP wird über eine Override-Datei ergänzt
(user-definiertes Netzwerk vorausgesetzt):

```bash
OBSIDIAN_MCP_NETWORK_SUBNET=172.30.0.0/24
OBSIDIAN_MCP_STATIC_IP=172.30.0.10
docker compose -f docker-compose.yml -f docker-compose.static-ip.yml up -d   # Dateien aus docker/
```

### Zusammenspiel von Compose und JSON: eindeutige Priorität

- **Docker Compose** steuert Container, Image/Version, Netzwerk, Portfreigabe
  und Host-Bind-Adresse, Volumes und Mount-Modi, UID/GID, Prozessumgebung und
  Secrets, Restart-Policy, Stop-Grace-Period, Ressourcenlimits,
  Docker-Logging/Rotation und die Healthcheck-Zeitparameter.
- **Die JSON-Konfiguration bleibt die einzige maßgebliche Quelle für die
  Anwendungseinstellungen:** `vault.path`, `storage.path`, `logging.path`,
  `server.address`, `server.port`, `server.path`, `server.auth.token_env` und
  `server.shutdown_timeout`. Der Container liest keine Anwendungseinstellungen
  aus Compose-Environment-Variablen.
- Es gibt keine widersprüchliche Doppelpflege: Compose setzt keine
  `vault.path`-/`server.port`-Overrides. Die wenigen Berührungspunkte sind
  eindeutig geregelt:
  - `OBSIDIAN_MCP_CONTAINER_PORT` ist nur das Ziel der Portfreigabe und muss
    mit `server.port` in der JSON übereinstimmen (Standard `49190`).
  - `OBSIDIAN_MCP_STOP_GRACE_PERIOD` muss größer als
    `server.shutdown_timeout` sein, damit der geordnete Shutdown vor SIGKILL
    abgeschlossen werden kann.
  - `OBSIDIAN_MCP_BIND_ADDRESS` ist die Host-seitige Bind-Adresse; die
    Bind-Adresse im Container steht in `server.address` (für Portfreigaben
    `0.0.0.0`).
  - Der Token-Wert wird ausschließlich über `OBSIDIAN_MCP_TOKEN` bzw.
    `OBSIDIAN_MCP_TOKEN_FILE` bereitgestellt; die JSON nennt nur den Namen
    `server.auth.token_env`.
- Änderungen an der JSON-Konfiguration werden nach einem Containerneustart
  wirksam (`docker compose restart obsidian-mcp` bzw. `up -d --force-recreate`).
  Ein automatisches Neuladen gibt es nicht.

### Container-Konfiguration

`config/config.docker.example.json` ist die Vorlage für `/config/config.json`:

```json
{
  "vault": { "path": "/vault" },
  "storage": { "path": "/data/feedback.db" },
  "logging": { "path": "/logs/obsidian-mcp.log" },
  "server": {
    "address": "0.0.0.0",
    "port": 49190,
    "path": "/mcp",
    "shutdown_timeout": "10s",
    "auth": { "token_env": "OBSIDIAN_MCP_TOKEN" }
  }
}
```

- `server.address = "0.0.0.0"` ist im Container nötig, damit die
  Portfreigabe den Server erreicht. Damit ist die Bindung nicht mehr Loopback;
  `server.auth.token_env` und ein gültiger Token sind daher **zwingend**.
  Fehlt der Token, verweigert `serve` den Start und der Container wird nicht
  gesund.
- Der Container ist damit standardmäßig nur über die Host-Bind-Adresse
  `127.0.0.1` erreichbar. Für Zugriff aus dem LAN `OBSIDIAN_MCP_BIND_ADDRESS`
  auf eine passende Adresse setzen und ein Reverse-Proxy mit TLS oder ein
  vertrauenswürdiges Netz verwenden; die Anwendung terminiert kein TLS.
- `server.path` ist der MCP-Endpunkt (Standard `/mcp`). Der Healthcheck nutzt
  unabhängig davon `/healthz`.

### Persistente Volumes

| Containerpfad | Host-Quelle | Inhalt | Standardmodus |
|---|---|---|---|
| `/vault` | `${VAULT_PATH}` | Gemeinsamer Vault mit Markdown-Dateien | lesen/schreiben (`VAULT_READ_ONLY=false`) |
| `/data` | `${DATA_PATH}` | SQLite-Datenbank (`feedback.db`, WAL-Dateien) | lesen/schreiben |
| `/config` | `${CONFIG_PATH}` | JSON-Konfiguration | schreibgeschützt (`CONFIG_READ_ONLY=true`) |
| `/logs` | `${LOG_PATH}` | Anwendungslogdatei (`logging.path`) | lesen/schreiben |

- Alle vier Verzeichnisse sind getrennt und persistent eingebunden. Ein
  Neustart, Update oder Rollback des Containers löscht oder überschreibt sie
  nicht.
- **SQLite muss auf dem lokalen Dateisystem des NAS liegen** (`DATA_PATH`).
  SMB/NFS-Mounts sind für SQLite nicht zulässig (Locking/Integritätsrisiko).
- Der Vault darf auf einem NAS-Dateisystem liegen und wird als Volume
  bereitgestellt.
- `CONFIG_PATH` enthält `config.json`; das Verzeichnis wird standardmäßig
  schreibgeschützt gemountet. Die Anwendung schreibt die Konfiguration nie.

### Benutzer, Gruppen und Volume-Rechte

- Der Container läuft nicht als Root. Das Image ist auf `nonroot` gebaut;
  Compose setzt zusätzlich `user: "${PUID}:${PGID}"`.
- Die Anwendung führt kein `chown` aus und vergibt keine Rechte. Die
  Host-Verzeichnisse müssen für die gewählte UID/GID lesbar bzw. beschreibbar
  sein:

  | Pfad | Rechte für `PUID:PGID` |
  |---|---|
  | `VAULT_PATH` | Lesen; Schreiben, wenn Vault-Tools ändern dürfen (bei `VAULT_READ_ONLY=false` auch Schreiben auf Verzeichnisebene für atomare Updates/Anlegen) |
  | `DATA_PATH` | Lesen, Schreiben, Anlegen/Löschen von Dateien (SQLite inkl. `-wal`/`-shm`) |
  | `CONFIG_PATH` | Verzeichnis durchsuchen, `config.json` lesen |
  | `LOG_PATH` | Lesen, Schreiben, Anlegen von Dateien |

- Beispiel (UID/GID an das NAS anpassen; keine pauschalen `chmod 777`-Rechte):

  ```bash
  sudo mkdir -p /volume1/docker/obsidian-mcp/{vault,data,config,logs}
  sudo chown -R 1026:100 /volume1/docker/obsidian-mcp/data
  sudo chown -R 1026:100 /volume1/docker/obsidian-mcp/logs
  sudo chown -R 1026:100 /volume1/docker/obsidian-mcp/config
  sudo chown -R 1026:100 /volume1/docker/obsidian-mcp/vault
  sudo chmod 600 /volume1/docker/obsidian-mcp/config/config.json
  ```

  Auf Synology DSM kann die UID/GID eines DSM-Benutzers über SSH mit `id <user>`
  ermittelt werden; alternativ die numerischen IDs passend zu den
  DSM-Berechtigungen setzen.
- Für einen schreibgeschützten Vault `VAULT_READ_ONLY=true` setzen und die
  Dateien nur lesbar für `PUID:PGID` halten. Tools wie `vault_create`,
  `vault_update`, `vault_append`, `vault_move` und `vault_delete` schlagen dann
  mit einem Berechtigungsfehler fehl; lesende Tools und Suche funktionieren.
- Zugangsdaten: `.env` mit `chmod 600` schützen und nicht einchecken. Alternativ
  `OBSIDIAN_MCP_TOKEN_FILE` auf eine geschützte Datei im Container zeigen
  lassen (z. B. ein Docker-Secret unter `/run/secrets/obsidian_mcp_token`,
  gemountet mit restriktiven Rechten). Der Token-Wert steht nie in
  `config.json` und wird nie geloggt.

### Healthcheck

Compose verwendet den integrierten Befehl des Programms:

```yaml
healthcheck:
  test: ["CMD", "/app/obsidian-mcp", "healthcheck", "-config", "/config/config.json", "-timeout", "3s"]
```

- Der Befehl ruft den lokalen HTTP-Endpunkt `/healthz` auf. Er benötigt keine
  Internetverbindung und keine neue MCP-Funktion.
- `/healthz` liefert `200` mit dem zwischengespeicherten Komponentenstatus,
  z. B. `{"status":"ok","components":{"mcp":"available","vault":"available",
  "storage":"available"},...}` oder `"status":"degraded"` mit
  `"vault":"unavailable"`/`"storage":"unavailable"`. Er öffnet weder Vault
  noch Datenbank pro Anfrage und gibt keine absoluten Pfade oder
  Anwendungsdaten preis.
- Ist Bearer-Authentifizierung konfiguriert, ist auch `/healthz` geschützt.
  Der `healthcheck`-Befehl liest das Token aus derselben Umgebung bzw.
  Token-Datei wie `serve` (`<TOKEN_ENV>` oder `<TOKEN_ENV>_FILE`).
- `status=ok` gibt `healthy` aus, `status=degraded` eine explizite Zeile wie
  `degraded (mcp=available, vault=unavailable, storage=available)` – beide mit
  Exit-Code 0. Ist der HTTP-Server selbst nicht erreichbar, der Token falsch
  oder ein anderer HTTP-Fehlerstatus vorhanden, liefert der Befehl Exit-Code 1;
  Docker markiert den Container nach Ablauf der Wiederholungen als `unhealthy`.
- Ein vorübergehender Vault-Ausfall (z. B. nicht eingebundenes NAS) lässt den
  Server weiterlaufen und `/healthz` bleibt erreichbar (`degraded`), sodass
  Docker den Container nicht in einer Neustartschleife neu startet. Der
  Server prüft den konfigurierten Vault-Pfad niederfrequent (Standard 30 s)
  und nimmt den Betrieb nach Wiederkehr automatisch wieder auf. Der
  Vault-Pfad muss dafür als eigenes Bind-Volume gemountet sein; fehlt das
  Mount komplett, kann der Container den Pfad nicht von einem leeren lokalen
  Verzeichnis unterscheiden (siehe [`developer/vault.md`](developer/vault.md)).
- Intervall, Timeout, Startperiode, Wiederholungen und HTTP-Timeout sind über
  die `OBSIDIAN_MCP_HEALTHCHECK_*`-Variablen konfigurierbar.
- Im `distroless`-Image gibt es keine Shell; der Healthcheck nutzt deshalb
  direkt die Binärdatei. Zur manuellen Prüfung:

  ```bash
  docker compose exec obsidian-mcp /app/obsidian-mcp healthcheck -config /config/config.json
  docker inspect --format '{{json .State.Health}}' obsidian-mcp
  ```

### Synology DSM

1. Container Manager (DSM 7.2+) bzw. Docker installieren; SSH-Zugang oder
   Container-Manager-Oberfläche mit Administratorrechten verwenden.
2. In einem lokalen Shared Folder (z. B. `/volume1/docker/obsidian-mcp`) die
   Verzeichnisse `config`, `data`, `logs` anlegen und den Vault-Pfad
   bereitstellen. `data` muss auf dem lokalen NAS-Dateisystem liegen, nicht auf
   einem SMB/NFS-Mount.
3. `config/config.docker.example.json` als `config/config.json` kopieren und
   anpassen; Token generieren (z. B. `openssl rand -hex 32`) und in `.env`
   unter `OBSIDIAN_MCP_TOKEN` eintragen (oder als geschützte Datei mounten und
   `OBSIDIAN_MCP_TOKEN_FILE` setzen).
4. `.env` mit `chmod 600` schützen; `PUID`/`PGID` auf die numerischen IDs des
   DSM-Benutzers setzen und die Verzeichnisse entsprechend berechtigen.
5. Registry-Zugang hinterlegen: In Container Manager unter
   „Registry → Einstellungen“ die GitLab-Registry mit Benutzername und
   Read-Token anmelden (oder vorher per SSH `docker login registry.gitlab.com`).
6. Projekt anlegen: Container Manager → Projekt → Erstellen; `docker-compose.yml`
   (aus `docker/`) und `.env` verwenden (Projektpfad z. B.
   `/volume1/docker/obsidian-mcp`).
   Alternativ per SSH:

   ```bash
   cd /volume1/docker/obsidian-mcp
   docker compose pull
   docker compose up -d
   docker compose ps
   ```

7. Prüfen: Containerstatus `healthy`, Logdatei unter `LOG_PATH`, MCP-Endpunkt
   über die Host-Bind-Adresse/Portfreigabe. Firewall-Regeln werden von der
   Anwendung nicht geändert; Freigaben im NAS nur bewusst und minimal setzen.

Hinweis: Die GitLab-Registry-URL und das Image sind im `.env` frei
konfigurierbar; die Anwendung ist nicht an NAS-Pfade gebunden. Die Pfade in
`.env` sind Host-Pfade, die Pfade in `config.json` sind Container-Pfade
(`/vault`, `/data`, `/logs`).

### Portainer

1. Portainer mit Zugriff auf den Docker-Host (Synology oder Linux) verwenden.
2. Unter „Registries“ die GitLab Container Registry mit einem Read-Token
   hinterlegen.
3. Unter "Stacks" einen neuen Stack anlegen und den Inhalt von
   `docker/docker-compose.yml` einfügen. Die Variablen aus
   `docker/.env.example` als Stack-Umgebungsvariablen setzen (insbesondere `OBSIDIAN_MCP_IMAGE`,
   `OBSIDIAN_MCP_VERSION`, die vier Host-Pfade, `PUID`, `PGID` und
   `OBSIDIAN_MCP_TOKEN`).
4. Die JSON-Konfiguration unter `CONFIG_PATH/config.json` bereitstellen und die
   Host-Verzeichnisse für `PUID:PGID` berechtigen.
5. Stack deployen. Portainer führt ausschließlich das fertige Image aus; es
   wird nichts gebaut.
6. Für eine feste IP die Override-Datei `docker/docker-compose.static-ip.yml`
   zusätzlich einbinden oder die `ipv4_address`/Subnetz-Parameter im Stack
   ergänzen.

### Updates und Rollback

Aktualisierung:

1. Neues GitHub-Release `v<neue Version>` veröffentlichen (Release-Workflow).
2. GitLab-Pipeline mit `RELEASE_VERSION=<neue Version>` starten; sie lädt das
   geprüfte Release, baut das neue `linux/amd64`-Image und veröffentlicht den
   neuen Versions-Tag.
3. In `.env` (bzw. Portainer-Stack-Umgebung) `OBSIDIAN_MCP_VERSION` auf die
   neue Version setzen.
4. `docker compose pull` und `docker compose up -d` ausführen.
5. Funktion prüfen: `docker compose ps` (healthy), Healthcheck, MCP-Aufruf,
   Logdatei. Vault, SQLite-Datenbank, Konfiguration und Logs bleiben in den
   persistenten Volumes erhalten.

Rollback:

1. `OBSIDIAN_MCP_VERSION` auf die vorherige, noch in der Registry vorhandene
   Version setzen.
2. `docker compose pull` und `docker compose up -d` ausführen; die persistenten
   Volumes bleiben unverändert.
3. Datenbankmigrationen: Die aktuelle Anwendung migriert die SQLite-Datenbank
   beim Start vorwärts und prüft die Schemaversion. Ein älteres Image, das eine
   bereits auf eine neuere Schemaversion migrierte Datenbank vorfindet,
   verweigert den Start mit einer klaren Fehlermeldung, statt die Datenbank
   stillschweigend zu beschädigen. Vor einem Rollback über inkompatible
   Schemaversionen hinweg daher den Container stoppen, `/data` (inkl.
   `feedback.db`, `-wal`, `-shm`) sichern und bei Bedarf das Backup
   zurückkopieren. Ein reiner Image-Rollback ohne Schemaänderung funktioniert
   ohne Datenverlust.

### Fehlerdiagnose

| Symptom | Prüfung / Ursache |
|---|---|
| Container startet nicht oder `Restarting` | `docker compose logs obsidian-mcp`; meist fehlendes/ungültiges Token, ungültige JSON-Konfiguration, fehlende Pfade oder falsche Volume-Rechte |
| `unhealthy` | `docker inspect --format '{{json .State.Health}}' obsidian-mcp`; `docker compose exec obsidian-mcp /app/obsidian-mcp healthcheck -config /config/config.json`; prüfen, ob Token in der Containerumgebung bzw. Token-Datei vorhanden ist und `server.port` mit `OBSIDIAN_MCP_CONTAINER_PORT` übereinstimmt |
| Healthcheck `degraded (mcp=available, vault=unavailable, …)` | Server läuft, aber der konfigurierte Vault-Pfad ist nicht erreichbar. NAS-/Bind-Mount und Berechtigungen prüfen; MCP-Status über `vault_status` bzw. `obsidian-mcp://status`. Der Container bleibt `healthy` und wird nicht neu gestartet; die Wiederherstellung erfolgt automatisch ohne Neustart |
| Port nicht erreichbar | `OBSIDIAN_MCP_BIND_ADDRESS` (Host-seitig), `server.address` (im Container `0.0.0.0`), `server.port` und Portfreigabe prüfen |
| `401 Unauthorized` | Bearer-Token des Clients muss zu `OBSIDIAN_MCP_TOKEN` passen; `/healthz` ist bei konfigurierter Authentifizierung ebenfalls geschützt |
| Schreibfehler im Vault oder bei SQLite | `PUID`/`PGID` und Host-Verzeichnisrechte prüfen; `/data` darf nicht auf SMB/NFS liegen; bei schreibgeschütztem Vault sind schreibende Tools erwartungsgemäß nicht verfügbar |
| Konfigurationsfehler | `docker compose config` und `docker compose run --rm obsidian-mcp config -config /config/config.json` (bzw. `serve -config ...` im Vordergrund) zeigen die Ursache auf STDERR |
| Logdatei fehlt | `LOG_PATH` und `logging.path` in der JSON prüfen; Schreibrechte für `PUID:PGID`; ohne `logging.path` schreibt die Anwendung nur nach STDERR (Docker-Logging) |
| Falsche Architektur | Das Image existiert nur für `linux/amd64`; auf ARM64-Hosts wird kein Image veröffentlicht |

### Tests und Grenzen

Automatisiert geprüft werden die Anwendungslogik, der Healthcheck-Befehl und
`/healthz` sowie die Service- und Konfigurationslogik. Der Docker-Build und der
Containerlauf benötigen Docker/BuildKit und Netzwerkzugriff auf GitHub/GCR und
sind nicht Teil der lokalen Windows-Tests (außer dem Cross-Build für
`linux/amd64`). Die GitLab-Pipeline prüft vor dem Push Architektur
(`linux/amd64`), unprivilegierten Benutzer und die Versionsausgabe der
Binärdatei. Für die Abnahme auf einem Docker-Host: Compose ohne `build:`
starten, alle vier Volumes prüfen, Container neu starten und Datenpersistenz
kontrollieren, Healthcheck bei nicht erreichbarem HTTP-Server (z. B. während
der Startphase oder bei belegtem Port) als `unhealthy` erkennen sowie bei
entferntem Vault-Bind-Mount `degraded` mit Exit-Code 0 und ohne
Neustartschleife beobachten; danach Mount wiederherstellen und die automatische
Erholung ohne Containerneustart prüfen. Update und Rollback mit zwei Versionen
durchführen und sicherstellen, dass kein ARM64-Image existiert.
