#use db

' Pfad aus storage.path der obsidian-mcp-Konfiguration eintragen.
dbPath = "C:/Pfad/feedback.db"
db.Open("sqlite", dbPath, "obsidian")

rows = db.Query("obsidian", "SELECT rating, COUNT(*) FROM feedback GROUP BY rating ORDER BY rating")
For Each row In rows
    Print row(0), row(1)
Next

db.Close("obsidian")
