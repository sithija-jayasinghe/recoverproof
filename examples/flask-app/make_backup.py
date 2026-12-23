"""Writes backup.db with made-up leads, as a stand-in for a real backup."""

import datetime
import pathlib
import sqlite3

path = pathlib.Path(__file__).with_name("backup.db")
path.unlink(missing_ok=True)
connection = sqlite3.connect(path)
now = datetime.datetime.now(datetime.timezone.utc)
connection.execute("CREATE TABLE leads (id INTEGER PRIMARY KEY, name TEXT NOT NULL, company TEXT NOT NULL, created_at TEXT NOT NULL)")
connection.executemany(
    "INSERT INTO leads (name, company, created_at) VALUES (?, ?, ?)",
    [
        (name, company, (now - datetime.timedelta(hours=hours)).strftime("%Y-%m-%d %H:%M:%S"))
        for name, company, hours in [
            ("Ada Example", "Difference Engines", 72),
            ("Grace O'Sample", "Compilers & Co", 26),
            ("Linus Placeholder", "Kernel Works", 2),
        ]
    ],
)
connection.commit()
connection.close()
print(f"wrote {path.name} with 3 made-up leads")
