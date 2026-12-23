# Flask sample

A small lead tracker (Flask and SQLite, in Docker Compose) for trying out an
app drill. All its data is made up.

You need Linux, Docker Engine 28 or newer with the Compose plugin, Python 3,
and [Recoverproof](../../README.md#install).

```sh
docker build --tag recoverproof-example-flask .   # a drill needs the image to exist
python3 make_backup.py                            # stands in for your real backup
recoverproof drill --config drill.yml
```

```
recoverproof: PASS example-flask-app, 15/15 checks passed, ...
```

Now lose a record, as a bad backup might, and run it again:

```sh
python3 -c 'import sqlite3; c = sqlite3.connect("backup.db"); c.execute("DELETE FROM leads WHERE id = 2"); c.commit()'
recoverproof drill --config drill.yml
```

```
recoverproof: FAIL example-flask-app, 14/15 checks passed, ...
  - app.page.a known lead: got status 404, want 200
```

The database itself is still fine, so only the app drill notices.

## What to look at

- `drill.yml`: the drill. The `app` part is what starts the app.
- `docker-compose.yml`: written for production, with a port, a data folder and
  an `.env` with real secrets. The drill uses none of those.
- `drill.env`: the made-up values that the drill uses in place of `.env`.
- `app.py`: changes its database on start, as many apps do. The drill gives it
  a copy, so `backup.db` stays as it was.
- `app.log`: what the app printed during the last drill.
