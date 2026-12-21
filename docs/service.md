# Nativer Dienstbetrieb (Windows SCM und Linux systemd)

`obsidian-mcp` kann dauerhaft als nativer Betriebssystemdienst betrieben werden.
Der Dienst startet **denselben** HTTP-Server wie der manuelle Befehl
`obsidian-mcp serve`; es gibt keine zweite Serverlaufzeit, keine eigene
Service-Engine und keine abweichende MCP- oder Tool-Logik. Der Dienstprozess
führt intern `serve -config <absolute Konfigurationsdatei>` aus.

Die drei Betriebsarten bleiben getrennt:

| Betriebsart | Plattform | Verwaltung |
|---|---|---|
| `stdio` | Windows / Linux | MCP-Client |
| `serve` | Windows / Linux | manueller Prozess |
| `service` | Windows | Windows Service Control Manager (SCM) |
| `service` | Linux | systemd |
| Docker | Linux AMD64 | Docker / Docker Compose (siehe [`docker.md`](docker.md)) |

Andere Plattformen können weiterhin `stdio` und `serve` verwenden;
`service` meldet dort eine verständliche Fehlermeldung.

## Gemeinsames Verhalten

### Befehle

```text
obsidian-mcp service install   -config <pfad> [weitere Flags]
obsidian-mcp service uninstall
obsidian-mcp service status
obsidian-mcp service -h
```

- Der Dienstname ist auf beiden Plattformen stabil `obsidian-mcp`
  (Linux-Unit: `/etc/systemd/system/obsidian-mcp.service`).
- `install` validiert die Konfiguration vollständig, bevor der Dienst
  registriert wird. Die Konfigurationsdatei wird als **absoluter Pfad** in der
  Dienstdefinition gespeichert; ein späterer Start fällt nicht auf eine andere
  Datei zurück.
- Die ausführbare Datei wird ebenfalls als absoluter Pfad registriert. Relative
  Pfade **innerhalb** der JSON-Konfiguration werden wie bei `serve` gegen das
  Verzeichnis der Konfigurationsdatei aufgelöst, unabhängig vom
  Arbeitsverzeichnis des Dienstprozesses.
- Änderungen an der Konfiguration werden erst nach einem Dienstneustart
  wirksam. Ein automatisches Neuladen im laufenden Betrieb gibt es nicht.
- `status` fragt den tatsächlichen Zustand beim Betriebssystemdienstmanager ab
  (Windows SCM bzw. `systemctl show`). Es gibt keine lokale Statusdatei.
- `uninstall` beendet einen laufenden Dienst zuerst kontrolliert und entfernt
  erst nach erfolgreicher Beendigung die Registrierung. Konfigurationsdatei,
  SQLite-Datenbank, Vault und Logdateien werden **nie** gelöscht.
- Die Installation ändert keine Firewall-Regeln, vergibt keine pauschalen
  Dateisystemrechte und installiert den Dienst nicht automatisch mit
  Administrator- oder Root-Rechten. Die Registrierung erfolgt nur durch einen
  ausdrücklichen Aufruf von `service install`.
- Fehlende Berechtigungen für Konfiguration, Datenbank, Vault oder Logs werden
  als konkrete Fehlermeldung gemeldet.

### Dienstkonto und Dateiberechtigungen

Der Dienst läuft mit den Rechten eines eingeschränkten Dienstkontos. Es werden
keine weitreichenden Rechte vergeben. Das Konto benötigt:

| Pfad | Benötigte Rechte |
|---|---|
| Konfigurationsdatei (`-config`) | Lesen |
| Umgebungsdatei (`-env-file`), falls verwendet | Lesen (nur durch den Dienstmanager bzw. das Dienstkonto) |
| SQLite-Verzeichnis (`storage.path`) | Lesen, Schreiben, Anlegen/Löschen von Journaldateien (`-wal`, `-shm`) |
| Vault-Verzeichnis (`vault.path`) | Lesen; Schreiben, wenn Vault-Tools genutzt werden, die ändern/erstellen/löschen |
| Logverzeichnis (`logging.path`), falls verwendet | Lesen, Schreiben, Anlegen |
| Ausführbare Datei | Lesen und Ausführen |

Die Anwendung legt keine Rechte selbst an. Richte die Rechte passend zum
gewählten Dienstkonto ein (Windows: NTFS-ACLs, Linux: `chown`/`chmod` oder
ACLs). Keine `chmod 777`- oder „Jeder“-Freigaben auf ganze Laufwerke.

### Konfiguration

Es gilt dieselbe JSON-Konfiguration wie für `serve` (siehe
[`http.md`](http.md)). Für den Dienstbetrieb sind zusätzlich relevant:

| Feld | Bedeutung | Vorgabe |
|---|---|---|
| `logging.path` | Optionaler Pfad zu einer Logdatei; derselbe `slog`-Logger schreibt zusätzlich zu STDERR in diese Datei. Relativ zum Konfigurationsverzeichnis. Darf nicht im Vault liegen und nicht mit `storage.path` identisch sein. | – |
| `server.shutdown_timeout` | Go-Dauer (z. B. `"10s"`), die den geordneten HTTP-Shutdown begrenzt. | `"10s"` |

Beispiel für einen Dienst mit Token-Authentifizierung:

```json
{
  "vault": { "path": "/srv/vault" },
  "storage": { "path": "/var/lib/obsidian-mcp/feedback.db" },
  "logging": { "path": "/var/log/obsidian-mcp/obsidian-mcp.log" },
  "server": {
    "address": "127.0.0.1",
    "port": 49190,
    "path": "/mcp",
    "shutdown_timeout": "10s",
    "auth": { "token_env": "OBSIDIAN_MCP_TOKEN" }
  }
}
```

### Tokens und Umgebungsdateien

- Der Token-Wert steht nie in der JSON-Konfiguration und wird nie
  protokolliert. Konfiguriert wird nur der Name der Umgebungsvariable
  (`server.auth.token_env`).
- Der Dienstprozess liest das Token aus seiner Prozessumgebung oder über die
  Konvention `<TOKEN_ENV>_FILE`: Zeigt `OBSIDIAN_MCP_TOKEN_FILE` auf eine
  geschützte Datei, wird der Token aus dieser Datei gelesen.
- Ist `server.auth.token_env` gesetzt, verlangt `service install` eine
  geschützte Umgebungsdatei über `-env-file`. Sie enthält `KEY=VALUE`-Zeilen
  (Kommentare mit `#` und Leerzeilen erlaubt) und muss die konfigurierte
  Variable `OBSIDIAN_MCP_TOKEN` oder `OBSIDIAN_MCP_TOKEN_FILE` definieren.
- Die Umgebungsdatei darf keine Welt-/Gruppenrechte haben (Linux: Modus
  `0600`); auf Windows muss ihre NTFS-ACL den Zugriff auf Administratoren und
  das Dienstkonto beschränken.
- Bei einer Bindung außerhalb von Loopback ist Authentifizierung Pflicht;
  `service install` verweigert die Registrierung einer nicht-lokalen Bindung
  ohne `server.auth.token_env`. Eine externe Bindung wird auch im Dienstbetrieb
  nie an den Sicherheitsprüfungen von `serve` vorbei aktiviert.

### Protokollierung und Ereignisse

Das vorhandene `slog`-Logging bleibt maßgeblich; es gibt keine zweite
Logging-Implementierung. Diagnosen gehen nach STDERR (unter systemd ins
Journal, unter Windows je nach Start) und – wenn `logging.path` gesetzt ist –
zusätzlich in dieselbe Logdatei.

Nachvollziehbare Ereignisse:

- `service installed` / `service uninstalled` (durch `service install` bzw.
  `service uninstall`, auch in der konfigurierten Logdatei)
- `service starting` (Dienststart nach erfolgreicher Konfigurationsprüfung)
- `service started` (HTTP-Listener ist bereit)
- `service stopped` (regulärer Stopp)
- `service stopped unexpectedly` (unerwarteter Abbruch des HTTP-Servers)
- `start failed` (fehlgeschlagener Start, z. B. ungültige Konfiguration,
  strukturell ungültiger Vault-Pfad, fehlende Token-Variable, beschädigte
  Datenbank, belegter Port, fehlende Dateiberechtigungen). Ein fehlender oder
  vorübergehend nicht erreichbarer Vault ist kein Startfehler; der Dienst
  startet dann im Status `degraded`.
- Konfigurationsfehler vor dem Öffnen der Logdatei werden auf STDERR
  ausgegeben (unter Linux im Journal) und über einen Fehlerexit an den
  Dienstmanager gemeldet.

Passwörter, Tokens und andere Geheimnisse werden weder geloggt noch in
Fehlermeldungen ausgegeben.

### Start, Stopp und Fehlerverhalten

1. Konfiguration laden und validieren.
2. Vault-Handle öffnen (`OpenConfigured`): strukturelle Konfigurationsfehler
   beenden den Start; ein fehlender oder vorübergehend nicht erreichbarer
   Vault wird als `degraded` akzeptiert.
3. SQLite-Datenbank öffnen, migrieren und Integrität prüfen.
4. HTTP-Server mit derselben Implementierung wie `serve` starten.
5. Erst wenn der Listener bereit ist, wird der Start dem Dienstmanager als
   erfolgreich gemeldet.
6. Bei einem regulären Stopp wird der geordnete Shutdown aus Auftrag 7
   ausgeführt: keine neuen Verbindungen, laufende Anfragen bis
   `server.shutdown_timeout`, danach Schließen verbleibender Verbindungen,
   Schließen der SQLite-Verbindung.
7. Ein fehlgeschlagener Start wird als Fehler gemeldet, nie als erfolgreicher
   Start. Ein unerwarteter Abbruch wird entsprechend der Wiederherstellungs-
   bzw. Restart-Konfiguration des Dienstmanagers behandelt.

## Windows – Service Control Manager (SCM)

### Voraussetzungen

- Windows mit PowerShell oder Eingabeaufforderung **als Administrator** für
  `install` und `uninstall`.
- `obsidian-mcp.exe` an einem stabilen Ort, z. B.
  `C:\Program Files\obsidian-mcp\obsidian-mcp.exe`. Der Dienst speichert den
  absoluten Pfad; wird die Datei verschoben, muss der Dienst neu installiert
  werden.
- Konfigurationsdatei an einem stabilen Ort, z. B.
  `C:\ProgramData\obsidian-mcp\config.json`.
- Dienstkonto mit Zugriff auf Konfiguration, Datenbankverzeichnis, Logs und
  Vault (siehe Berechtigungen oben).

### Installation

```powershell
obsidian-mcp.exe service install `
  -config C:\ProgramData\obsidian-mcp\config.json `
  -user "NT AUTHORITY\LocalService" `
  -start auto
```

Flags von `service install`:

| Flag | Bedeutung | Vorgabe |
|---|---|---|
| `-config <pfad>` | JSON-Konfigurationsdatei; wird absolut gespeichert | Standardpfad bzw. `OBSIDIAN_MCP_CONFIG` |
| `-user <konto>` | Dienstkonto | `NT AUTHORITY\LocalService` |
| `-password-env <var>` | Name der Umgebungsvariable mit dem Passwort für ein eigenes Dienstkonto; das Passwort wird nicht geloggt | – |
| `-start auto\|manual\|delayed` | Starttyp: automatisch, manuell oder automatisch (verzögert) | `auto` |
| `-env-file <pfad>` | Geschützte `KEY=VALUE`-Datei für Dienstumgebung/Token; erforderlich, wenn `server.auth.token_env` gesetzt ist | – |

- Standardkonto ist `NT AUTHORITY\LocalService` (geringe Rechte, kein
  Passwort nötig). `LocalSystem` ist technisch möglich, läuft aber mit weit
  reichenden Rechten und wird nicht empfohlen.
- Ein eigenes Domänen- oder lokales Dienstkonto wird mit `-user` und
  `-password-env` gewählt:

  ```powershell
  $env:OBSIDIAN_MCP_SERVICE_PASSWORD = Read-Host -AsSecureString | ConvertFrom-SecureString -AsPlainText
  obsidian-mcp.exe service install `
    -config C:\ProgramData\obsidian-mcp\config.json `
    -user "DOMAIN\svc-obsidian-mcp" `
    -password-env OBSIDIAN_MCP_SERVICE_PASSWORD `
    -start delayed
  Remove-Item Env:OBSIDIAN_MCP_SERVICE_PASSWORD
  ```

- Bei gesetztem `server.auth.token_env` wird `-env-file` benötigt. Die Datei
  wird von `service install` validiert; ihre Einträge werden in der
  Dienstumgebung (`HKLM\SYSTEM\CurrentControlSet\Services\obsidian-mcp`,
  Wert `Environment`) hinterlegt. Die Datei selbst wird nicht in die
  Kommandozeile des Dienstes geschrieben.
- `install` prüft, ob der Dienst bereits existiert. Ein zweiter Aufruf wird
  kontrolliert mit „already installed“ abgelehnt.

### Registrierung und Startverhalten

- Dienstname: `obsidian-mcp`
- Anzeigename: `Obsidian MCP Server`
- Beschreibung: `Provides MCP access to an Obsidian vault over Streamable HTTP.`
- Kommandozeile: `"<exe>" serve -config "<absolute Konfigurationsdatei>"`
- Starttyp: automatisch, manuell oder automatisch (verzögert)
- Wiederherstellung (Recovery Actions): Neustart nach 5 s, 10 s und 30 s bei
  Fehlern; der Zähler wird nach 86400 s zurückgesetzt. Die Wiederherstellung
  gilt auch für fehlgeschlagene Starts (Non-Crash-Failures).
- Der Prozess erkennt über `svc.IsWindowsService()`, dass er vom SCM gestartet
  wurde, meldet sich beim SCM an und meldet `StartPending`, `Running` und
  `StopPending`. Der Status `Running` wird erst gesetzt, nachdem der
  HTTP-Listener erfolgreich geöffnet wurde.
- SCM-`Stop`/`Shutdown` bricht den Kontext ab und löst damit denselben
  geordneten HTTP-Shutdown wie `serve` aus.
- Schlägt der Start fehl (ungültige Konfiguration, fehlende Rechte, belegter
  Port usw.), beendet sich der Dienst mit Fehlercode; der SCM behandelt den
  Start als fehlgeschlagen und wendet die Wiederherstellungsregeln an.

### Start, Stopp, Status

```powershell
sc.exe start obsidian-mcp
sc.exe stop obsidian-mcp
sc.exe queryex obsidian-mcp
obsidian-mcp.exe service status
```

`service status` liefert stabile Schlüssel/Wert-Zeilen:

```text
service: obsidian-mcp
installed: yes
running: yes
state: running
start_type: automatic
executable: C:\Program Files\obsidian-mcp\obsidian-mcp.exe
config: C:\ProgramData\obsidian-mcp\config.json
```

Die Statusabfrage nutzt minimale SCM-Zugriffsrechte
(`SERVICE_QUERY_CONFIG | SERVICE_QUERY_STATUS`) und funktioniert daher in der
Regel auch ohne Administratorrechte. Der Status wird direkt beim SCM abgefragt;
`BinaryPathName` wird geparst, um ausführbare Datei und `-config`-Pfad
anzuzeigen.

### Deinstallation

```powershell
obsidian-mcp.exe service uninstall
```

- Läuft der Dienst, wird er über den SCM gestoppt und der Status bis `Stopped`
  abgewartet (Timeout 30 s).
- Schlägt das Stoppen fehl oder wird der Dienst nicht rechtzeitig gestoppt,
  bleibt die Registrierung erhalten und der Fehler wird mit dem tatsächlichen
  Zustand gemeldet.
- Erst nach erfolgreichem Stopp wird der Dienst aus dem SCM gelöscht.
- Konfiguration, SQLite-Datenbank, Vault und Logdateien werden nicht gelöscht.

### Speicherorte und Diagnose

- Dienstdefinition: Windows SCM, Registry-Zweig
  `HKLM\SYSTEM\CurrentControlSet\Services\obsidian-mcp` (kein Unit-File).
- Protokolle: STDERR ist beim SCM-Start nicht sichtbar. Setze deshalb für den
  Dienstbetrieb `logging.path` in der JSON-Konfiguration, um Start, Stopp,
  Fehler und unerwartete Abbrüche in einer Datei nachvollziehen zu können.
- Konfigurationsfehler vor dem Öffnen der Logdatei: Der Dienst beendet sich mit
  Fehlercode; die Ursache lässt sich mit demselben Befehl im Vordergrund
  sichtbar machen:

  ```powershell
  obsidian-mcp.exe serve -config C:\ProgramData\obsidian-mcp\config.json
  ```

- Häufige Ursachen: Dienstkonto darf `config.json`, Datenverzeichnis, Logs oder
  Vault nicht lesen/schreiben; Token-Umgebungsdatei fehlt oder definiert die
  konfigurierte Variable nicht; Port ist belegt; strukturell ungültiger
  Vault-Pfad. Ist der Vault nur vorübergehend nicht erreichbar, startet der
  Dienst im Status `degraded`; Status über `vault_status` bzw. `/healthz`
  prüfen.
- `sc.exe qc obsidian-mcp` zeigt Starttyp und Kommandozeile;
  `sc.exe queryex obsidian-mcp` zeigt den aktuellen SCM-Zustand.

## Linux – systemd

### Voraussetzungen

- Linux mit systemd, `systemctl` und Root-Rechten (`sudo`) für `install` und
  `uninstall`.
- `obsidian-mcp` an einem stabilen Ort, z. B.
  `/usr/local/bin/obsidian-mcp`.
- Ein dediziertes Systemkonto ohne interaktive Anmeldung, z. B.:

  ```bash
  sudo useradd --system --no-create-home --shell /usr/sbin/nologin obsidian-mcp
  ```

- Verzeichnisse und Rechte, z. B.:

  ```bash
  sudo install -d -o root -g obsidian-mcp -m 0750 /etc/obsidian-mcp
  sudo install -d -o obsidian-mcp -g obsidian-mcp -m 0750 /var/lib/obsidian-mcp
  sudo install -d -o obsidian-mcp -g obsidian-mcp -m 0750 /var/log/obsidian-mcp
  sudo touch /etc/obsidian-mcp/config.json
  sudo chown root:obsidian-mcp /etc/obsidian-mcp/config.json
  sudo chmod 0640 /etc/obsidian-mcp/config.json
  # config.json mit Editor befüllen; Vault-Rechte passend setzen:
  sudo chown -R obsidian-mcp:obsidian-mcp /srv/vault   # oder lesend belassen
  ```

- Umgebungsdatei für das Token (falls `server.auth.token_env` gesetzt ist):
  nur für Root lesbar, z. B. `chown root:root`, `chmod 0600`. systemd liest
  `EnvironmentFile=` vor dem Wechsel auf das Dienstkonto.

### Installation

```bash
sudo obsidian-mcp service install \
  -config /etc/obsidian-mcp/config.json \
  -user obsidian-mcp \
  -start auto
```

Flags von `service install`:

| Flag | Bedeutung | Vorgabe |
|---|---|---|
| `-config <pfad>` | JSON-Konfigurationsdatei; wird absolut gespeichert | Standardpfad bzw. `OBSIDIAN_MCP_CONFIG` |
| `-user <benutzer>` | Dienstbenutzer; `root` und UID `0` werden abgelehnt | `obsidian-mcp` |
| `-group <gruppe>` | Optionale Dienstgruppe; muss existieren | Primärgruppe des Benutzers |
| `-start auto\|manual` | `auto` aktiviert Autostart (`systemctl enable`), `manual` nicht | `auto` |
| `-env-file <pfad>` | Geschützte `KEY=VALUE`-Datei; erforderlich, wenn `server.auth.token_env` gesetzt ist; Modus `0600` (keine Gruppen-/Sonstigenschreib- oder -leserechte) | – |

Ablauf von `install`:

1. Konfiguration validieren, Dienstbenutzer/-gruppe prüfen (Benutzer muss
   existieren; Root wird abgelehnt), Pfade absolut prüfen, optionale
   Umgebungsdatei prüfen.
2. Unit-Datei `/etc/systemd/system/obsidian-mcp.service` mit `O_EXCL` anlegen
   (ein paralleler oder wiederholter Installationsversuch wird kontrolliert
   abgelehnt).
3. `systemctl daemon-reload`.
4. Bei `-start auto`: `systemctl enable obsidian-mcp.service`.
5. `systemctl start obsidian-mcp.service`. Schlägt der Start fehl, bleibt die
   Unit installiert und der Fehler wird mit Hinweis auf `systemctl status` und
   `journalctl` gemeldet (Exit-Code 1).

Erzeugte Unit (Beispiel, `server.shutdown_timeout = "10s"`):

```ini
[Unit]
Description=Obsidian MCP Server
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User=obsidian-mcp
ExecStart=/usr/local/bin/obsidian-mcp serve -config /etc/obsidian-mcp/config.json
EnvironmentFile=/etc/obsidian-mcp/service.env
Restart=on-failure
RestartSec=5s
TimeoutStopSec=20s
KillSignal=SIGTERM
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

- `ExecStart` und `EnvironmentFile` werden korrekt gequotet (Pfade mit
  Leerzeichen und systemd-Sonderzeichen werden escaped).
- `TimeoutStopSec` ist `server.shutdown_timeout` plus 10 s (mindestens 15 s),
  damit der geordnete Shutdown vor dem harten Kill abgeschlossen werden kann.
- `Restart=on-failure` mit `RestartSec=5s`: Ein fehlgeschlagener Start oder
  unerwarteter Abbruch wird nach 5 s neu gestartet; `StartLimitBurst=5` in
  `StartLimitIntervalSec=60` begrenzt eine dauerhafte Fehlerschleife.
- Es werden keine weitreichenden Rechte vergeben: kein Root-Benutzer, kein
  `ProtectSystem`, das konfigurierbare Vault-/Datenpfade unzugänglich machen
  würde, keine Firewall-Änderungen. `NoNewPrivileges` und `PrivateTmp` sind
  gesetzt.

### Start, Stopp, Status

```bash
sudo systemctl start obsidian-mcp.service
sudo systemctl stop obsidian-mcp.service
sudo systemctl restart obsidian-mcp.service
systemctl status obsidian-mcp.service
journalctl -u obsidian-mcp.service
obsidian-mcp service status
```

`service status` fragt `systemctl show` nach `LoadState`, `ActiveState`,
`SubState` und `UnitFileState` und liest zur Anzeige die `ExecStart`-Zeile der
Unit-Datei. Beispiel:

```text
service: obsidian-mcp.service
installed: yes
running: yes
state: active (running)
start_type: enabled
executable: /usr/local/bin/obsidian-mcp
config: /etc/obsidian-mcp/config.json
```

SIGTERM (durch `systemctl stop` oder `systemctl restart`) löst denselben
geordneten HTTP-Shutdown wie `serve` aus; anschließend wird die
SQLite-Verbindung geschlossen. Startfehler erkennt systemd am Fehlerexit des
Prozesses und wendet die Restart-Konfiguration an.

### Deinstallation

```bash
sudo obsidian-mcp service uninstall
```

- Prüft, ob die Unit-Datei existiert.
- Ist der Dienst aktiv/startend/stoppend, wird `systemctl stop` ausgeführt und
  der Zustand erneut abgefragt. Bleibt der Dienst aktiv oder schlägt der Stopp
  fehl, wird die Unit-Datei **nicht** entfernt und der Fehler gemeldet.
- Ist der Dienst aktiviert, wird er vor dem Entfernen deaktiviert.
- Entfernt ausschließlich `/etc/systemd/system/obsidian-mcp.service` und führt
  `systemctl daemon-reload` aus.
- Konfiguration, SQLite-Datenbank, Vault und Logdateien werden nicht gelöscht.

### Speicherorte und Diagnose

- Unit-Datei: `/etc/systemd/system/obsidian-mcp.service`
- Logs: STDERR geht an systemd/journald (`journalctl -u obsidian-mcp.service`);
  mit `logging.path` schreibt derselbe Logger zusätzlich in die Logdatei.
- Konfigurations- oder Berechtigungsfehler: `journalctl -u obsidian-mcp.service`
  prüfen oder denselben Befehl als Dienstbenutzer im Vordergrund starten:

  ```bash
  sudo -u obsidian-mcp /usr/local/bin/obsidian-mcp serve -config /etc/obsidian-mcp/config.json
  ```

- `systemctl cat obsidian-mcp.service` zeigt die Unit-Datei;
  `systemctl show obsidian-mcp.service` zeigt den tatsächlichen Zustand.
- Bei fehlenden Rechten prüfen: Darf `obsidian-mcp` die Konfiguration lesen,
  das Datenverzeichnis und das Logverzeichnis beschreiben und den Vault lesen
  (und ggf. schreiben)? Ist die Umgebungsdatei für Root lesbar und im Modus
  `0600`? Ist der konfigurierte Port frei?

## Tests und Grenzen

Automatisiert geprüft werden:

- Unit-Rendering und Parsing der `ExecStart`-Zeile, Quoting von Pfaden,
  Startmodi, Ablehnung von Root und fehlenden Benutzern/Gruppen.
- Linux-Installation, Status, Start, Stopp, Deinstallation, fehlgeschlagener
  Start, fehlgeschlagener Stopp, parallele Installationsversuche und
  Nicht-Löschung von Konfiguration/Umgebungsdatei mit einem simulierten
  `systemctl`.
- Windows-Parsing der Dienst-Kommandozeile, Zustands- und Starttypnamen,
  SCM-Handler-Anbindung über `golang.org/x/sys/windows/svc`.
- `service install|uninstall|status` in der CLI mit einem Fake-Manager:
  Konfigurationsvalidierung, absoluter Pfad, `-env-file`-Pflicht bei Token,
  keine Token-/Passwortausgabe, Logdatei, Fehlerfälle.

Ein echter Installationslauf mit Windows SCM bzw. systemd benötigt
Administrator-/Root-Rechte und einen entsprechenden Host und ist nicht Teil
der automatisierten Windows-Build-Tests. Für die Abnahme auf einem echten
System: Dienst installieren, Status prüfen, Start/Stopp und Logdatei prüfen,
ungültige Konfiguration testen (Dienststart muss fehlschlagen), Berechtigungen
entziehen und konkrete Fehlermeldung prüfen, deinstallieren und kontrollieren,
dass Konfiguration, Datenbank, Vault und Logs erhalten geblieben sind.
