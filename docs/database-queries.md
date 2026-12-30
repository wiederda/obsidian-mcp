# SQLite mit VBXC abfragen

In `scripts/query-db.vb` den Wert `dbPath` auf `storage.path` der
Serverkonfiguration setzen. Das Skript zählt Feedback je Bewertung über das
VBX-Modul `db` mit einer SELECT-Abfrage.

```powershell
vbxc -dryrun scripts/query-db.vb
vbxc scripts/query-db.vb
vbxc build windows scripts/query-db.vb -o query-db.vbb -interactive
vbxr query-db.vbb
```

Die Syntaxprüfung wurde durchgeführt. Ein Lauf mit einer realen Datenbank
steht noch aus. VBXC stellt das SQLite-Modul selbst bereit.

Mögliche Erweiterungen sind Suchzeitmessungen, stabile Seitennavigation für
längere Historien und zusätzliche aggregierte Berichte.
