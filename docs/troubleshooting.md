# Hilfe und Fehlerbehebung

Diese Seite sammelt häufige Probleme und Prüfschritte. Ergänzende technische
Details stehen in [`http.md`](http.md), [`service.md`](service.md),
[`docker.md`](docker.md), [`configuration.md`](configuration.md) und
[`clients.md`](clients.md).

## Erste Prüfung: Konfiguration

```powershell
# Windows
& "$env:LOCALAPPDATA\Programs\obsidian-mcp\obsidian-mcp.exe" config -config "$env:AppData\obsidian-mcp\config.json"
```

```bash
# Linux
~/.local/bin/obsidian-mcp config -config ~/.config/obsidian-mcp/config.json
```

`config` gibt die aufgelösten Einstellungen und die Vault-Wurzel aus. Bei
Fehlern alle Meldungen prüfen; die Validierung sammelt alle Probleme.

## Häufige Probleme

| Problem | Mögliche Ursache und Lösung |
|---|---|
| `configuration file ... invalid` oder `unknown field` | Pfad zur Konfigurationsdatei prüfen. Unbekannte Felder werden abgelehnt. Mit `obsidian-mcp config -config <pfad>` wirksame Werte und Fehler anzeigen. |
| Vault fehlt, Status `degraded` oder Fehler `VAULT_UNAVAILABLE` | Vault-Pfad, Laufwerk, NAS-Mount und Leseberechtigungen prüfen. Der Server läuft weiter und erholt sich nach Wiederkehr automatisch (Prüfintervall 30 s). `vault_status` bzw. `obsidian-mcp://status` zeigt Einzelheiten. Strukturell ungültige Pfade (z. B. Datei statt Verzeichnis) sind dagegen Konfigurationsfehler. |
| `parent directory ... does not exist` bei `storage.path` oder `logging.path` | Das übergeordnete Verzeichnis muss vor dem Start existieren. Verzeichnis anlegen; die SQLite-Datei selbst legt der Server an. |
| SQLite-Fehler beim Start | Beschädigte oder nicht zugängliche Datenbank wird nicht still überschrieben. Rechte, Speicherplatz und Dateisystemsperren prüfen; Backup einspielen. Datenbank nicht einfach löschen, wenn Feedback erhalten bleiben soll. |
| `401 Unauthorized` bei HTTP | Client muss `Authorization: Bearer <token>` senden. Prüfen: Ist `server.auth.token_env` konfiguriert? Ist die gleichnamige Umgebungsvariable bzw. `<NAME>_FILE` in der Umgebung des Servers **und** des Clients gesetzt und identisch? `healthcheck` liest dasselbe Token. |
| Server startet bei externer Bindung nicht | `server.address` ist nicht Loopback (`127.0.0.0/8`, `::1`, `localhost`), und `server.auth.token_env` fehlt oder die Token-Variable ist leer. Token konfigurieren oder Loopback verwenden. |
| `address already in use` / Port belegt | Anderen Prozess beenden oder `server.port` ändern. Bei Docker muss `OBSIDIAN_MCP_CONTAINER_PORT` zu `server.port` passen. |
| Client zeigt keine Werkzeuge | Absoluten Pfad zur Binärdatei und zur Konfigurationsdatei in der Client-Konfiguration prüfen. `opencode mcp list` bzw. `codex mcp list`; Client-Logs prüfen. Im STDIO-Betrieb darf STDOUT nicht durch eigene Umleitungen oder Logausgaben gestört werden (Logs gehören nach STDERR). |
| Tool-Aufruf liefert JSON-Fehlertext | Das ist das strukturierte Fehlerformat von `obsidian-mcp`. Feld `error.code` und `error.message` prüfen; z. B. `conflict` → Datei erneut lesen (`vault_read`) und `revision` als `expect_revision` übergeben; `VAULT_UNAVAILABLE` → Vault-Erreichbarkeit prüfen und später erneut versuchen. |
| Dienst startet nicht | Dienstkonto benötigt Zugriff auf Konfiguration, Daten, Logs und Vault. `logging.path` setzen und Logdatei prüfen; denselben Befehl im Vordergrund mit `serve -config ...` testen. Windows: `sc.exe queryex obsidian-mcp`; Linux: `journalctl -u obsidian-mcp.service`, `systemctl status obsidian-mcp.service`. |
| Docker-Container `unhealthy` oder startet nicht | `docker compose logs obsidian-mcp`, `docker compose config`, Volume-Rechte (`PUID`/`PGID`), Token und Portzuordnung prüfen. `/data` muss auf lokalem NAS-Dateisystem liegen, nicht auf SMB/NFS. Details in [`docker.md`](docker.md). |

## Vault nicht erreichbar (`degraded`)

- `vault_status` liefert getrennt `mcp`, `vault` und `storage`, z. B.
  `"status":"degraded"`, `"vault":"unavailable"`, `"storage":"available"`.
- Vault-Werkzeuge liefern den strukturierten Fehler
  `{"error":{"code":"VAULT_UNAVAILABLE","message":"The configured vault is
  currently unavailable.","retryable":true}}`.
- Der Server stürzt nicht ab und beendet sich nicht. Sobald der konfigurierte
  Pfad wieder erreichbar ist, funktionieren die Werkzeuge ohne Neustart wieder.
- Ein lokales Platzhalterverzeichnis an einem nicht eingebundenen
  NAS-Mountpoint wird nach einem erfolgreichen Erstzugriff anhand der
  Wurzelidentität erkannt und nicht beschrieben. Existiert ein solches
  Platzhalterverzeichnis bereits beim allerersten Start vor der ersten
  NAS-Verbindung, kann es nicht von einem echten leeren Vault unterschieden
  werden.
- Im Container bleibt `/healthz` erreichbar und `healthcheck` liefert
  `degraded (mcp=available, vault=unavailable, storage=available)` mit
  Exit-Code 0; Docker startet den Container deshalb nicht neu.

## HTTP-Server und Healthcheck

```bash
# Konfiguration prüfen
obsidian-mcp serve -config ./config/config.json

# In zweitem Terminal: lokaler Healthcheck
obsidian-mcp healthcheck -config ./config/config.json
```

- `healthcheck` ruft `/healthz` auf (GET/HEAD, JSON). Bei `status=ok` gibt es
  `healthy` aus, bei `degraded` eine Zeile wie
  `degraded (mcp=available, vault=unavailable, storage=available)`; beide mit
  Exit-Code 0.
- Exit-Code 1 bedeutet: Server nicht erreichbar, HTTP-Fehlerstatus oder
  Authentifizierungsproblem.
- `-url <url>` überschreibt die aus der Konfiguration abgeleitete URL;
  `-timeout <dauer>` (Vorgabe `5s`) begrenzt die HTTP-Anfrage.
- Gebundene Adresse und Port in der Startmeldung auf STDERR prüfen. Bei
  externer Bindung muss der Client den Bearer-Token senden; `/healthz` ist
  genauso geschützt wie `/mcp`.
- Der Server bietet kein TLS. Für verschlüsselten Zugriff einen Reverse Proxy
  verwenden; dieser muss den `Authorization`-Header durchreichen.

## STDIO und MCP-Clients

- Der Client startet `obsidian-mcp stdio -config <absoluter Pfad>`. Die
  Konfiguration wird auch im STDIO-Betrieb vollständig geladen und validiert.
- STDOUT ist ausschließlich dem MCP-Protokoll vorbehalten.
- In OpenCode `opencode mcp list` ausführen; in Codex `codex mcp list` bzw. in
  der TUI `/mcp`.
- Wenn der Client eine neuere/andere Konfigurationssyntax verlangt, die
  Beispiele aus [`clients.md`](clients.md) mit der Client-Dokumentation
  abgleichen.
- Ein Tool-Fehler wird als JSON-Text im Tool-Ergebnis transportiert. Wie der
  jeweilige Client ihn anzeigt, ist clientabhängig (bekannte Beobachtungen vom
  2026-12-19 siehe [`clients.md`](clients.md#bekannte-client-besonderheiten)).

## Dienstbetrieb

- Vor der Dienstinstallation denselben Befehl im Vordergrund testen:
  `obsidian-mcp serve -config <pfad>`.
- Windows: Installation/Deinstallation benötigt Administratorrechte;
  `obsidian-mcp service status` zeigt Dienstzustand, Starttyp, Binärdatei und
  Konfigurationspfad. Bei SCM-Start sind STDERR-Ausgaben nicht sichtbar –
  `logging.path` konfigurieren.
- Linux: `systemctl status obsidian-mcp.service`, `systemctl cat
  obsidian-mcp.service`, `journalctl -u obsidian-mcp.service`. Bei
  Token-Authentifizierung muss `-env-file` bei `service install` angegeben
  werden; die Datei muss Modus `0600` haben und die konfigurierte Variable
  oder `<NAME>_FILE` definieren.
- Konfigurationsänderungen werden erst nach einem Dienstneustart wirksam.
- `service uninstall` löscht weder Konfiguration noch SQLite-Datei, Vault oder
  Logs.

Details und Berechtigungstabellen: [`service.md`](service.md).

## Docker

- `docker compose config` prüft die aufgelöste Compose-Konfiguration;
  `docker compose logs obsidian-mcp` zeigt Start- und Laufzeitfehler.
- Image existiert nur für `linux/amd64`; kein `latest`-Tag.
- Häufige Ursachen: fehlendes/ungültiges Token, falsche Volume-Pfade oder
  Rechte für `PUID:PGID`, `server.port` ungleich
  `OBSIDIAN_MCP_CONTAINER_PORT`, `server.address` im Container nicht
  `0.0.0.0`, `/data` auf SMB/NFS.
- `docker compose exec obsidian-mcp /app/obsidian-mcp healthcheck -config /config/config.json`
  prüft den Healthcheck manuell; im `distroless`-Image gibt es keine Shell.
- Updates/Rollback und Datenbankmigrationen: [`docker.md`](docker.md#updates-und-rollback).

## Offene Fragen und bekannte Inkonsistenzen

- **Release- und CI-Layout:** Im aktuellen Repository ist keine
  `.github/workflows/release.yml` vorhanden; `docker/.gitlab-ci.yml` liegt
  unter `docker/` statt im Wurzelverzeichnis; `build/test_build.sh` verweist
  auf Wurzelpfade. Der vollständige Release-/CI-Ablauf und ein echter
  Docker-Containerlauf sind aus diesem Stand nicht verifiziert
  ([`docker.md`](docker.md), [`../CHANGE.md`](../CHANGE.md)).
- **Clientversionen:** Die Beispiele für OpenCode und Codex wurden gegen die
  am 2026-12-19 verfügbaren Dokumentationen geprüft. Andere Clientversionen
  können abweichende Formate verlangen ([`clients.md`](clients.md)).
