"""A small lead tracker: Flask with SQLite, for trying out app drills."""

import os
import sqlite3

from flask import Flask, abort, g, render_template_string

app = Flask(__name__)
app.secret_key = os.environ["SECRET_KEY"]
DATABASE = os.environ.get("DATABASE", "/app/data/leads.db")

PAGE = """<!doctype html><title>Leads</title>
<h1>{{ title }}</h1>
<ul>{% for lead in leads %}<li>{{ lead.name }}, {{ lead.company }}</li>{% endfor %}</ul>"""


def db():
    if "db" not in g:
        g.db = sqlite3.connect(DATABASE)
        g.db.row_factory = sqlite3.Row
    return g.db


@app.teardown_appcontext
def close_db(_error):
    if "db" in g:
        g.pop("db").close()


def migrate():
    """Like many apps, change the database on start."""
    connection = sqlite3.connect(DATABASE)
    columns = [row[1] for row in connection.execute("PRAGMA table_info(leads)")]
    if "archived" not in columns:
        connection.execute("ALTER TABLE leads ADD COLUMN archived INTEGER NOT NULL DEFAULT 0")
        connection.commit()
    connection.close()


@app.get("/health")
def health():
    db().execute("SELECT 1 FROM leads LIMIT 1")
    return {"status": "ok"}


@app.get("/")
def index():
    leads = db().execute("SELECT * FROM leads WHERE archived = 0 ORDER BY name").fetchall()
    return render_template_string(PAGE, title=f"{len(leads)} leads", leads=leads)


@app.get("/leads/<int:lead_id>")
def lead(lead_id):
    row = db().execute("SELECT * FROM leads WHERE id = ?", (lead_id,)).fetchone()
    if row is None:
        abort(404)
    return render_template_string(PAGE, title=row["name"], leads=[row])


migrate()
