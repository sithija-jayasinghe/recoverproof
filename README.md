# Recoverproof

[![CI](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml/badge.svg)](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sithija-jayasinghe/recoverproof/badge)](https://scorecard.dev/viewer/?uri=github.com/sithija-jayasinghe/recoverproof)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Proof your app comes back.**

Recoverproof runs recovery drills. It restores your backup into a private
sandbox and checks that the data is intact, complete and recent, and that no
file the database knows about is missing. Then it can start your app on the
restored data, in a network with no way out, and check that its pages work. Every drill writes an evidence report.

> Status: **v0.4, early.** SQLite backups from a local file, S3-compatible
> storage or a Litestream replica, with Slack and webhook notifications.
> [App drills](#app-drills) work for apps that use SQLite and Docker Compose,
> on Linux. Backup security checks are on the [roadmap](#roadmap). Before
> 1.0, the config and report formats may change between minor versions; see
> the [changelog](CHANGELOG.md).

## The problem

A backup job that says "success" only proves the backup command ran. It
doesn't prove that:

- the file restores,
- the restored data is recent and complete,
- your **app** starts and works against it (env vars, uploaded files, roles,
  migrations all line up),
- an attacker with your backup credentials couldn't delete every copy,
- the encryption key you need is somewhere other than the server you lost.

Most teams find out during the outage. Recoverproof finds out on a schedule.

## How it's different

Tools such as [restoredrill](https://github.com/ahmadpiran/restoredrill) and
[Databasus](https://github.com/databasus/databasus) already restore a database
into a container and check it. Recoverproof aims to go past that:

| | Database restore check tools | Recoverproof |
|---|---|---|
| Restore the database and run checks | ✓ | ✓ SQLite; Postgres and MySQL planned |
| SQLite and Litestream as a first-class source | | ✓ |
| Start your app's own containers and check its pages | | ✓ SQLite apps, on Linux |
| Restore uploaded files too, and compare them with the database | | ✓ from a folder or an archive |
| Backup security checks (Object Lock, delete-denied, key off-server) | | planned (v0.5) |
| A recovery runbook written from the last passing drill | | planned |

## Principles

- **Fail closed.** A check that is skipped or can't run is a failure. A drill
  with no checks fails.
- **Isolated.** Your app runs in throwaway containers on a network of its
  own. Every drill proves that the network has no way out before the app
  starts.
- **Read-only to your backups.** Recoverproof reads backups; it never writes
  to or deletes them.
- **Evidence, not claims.** Every run writes a JSON report with real
  timestamps that you can hand to an auditor.
- **Small.** One static binary, few dependencies, no database, no telemetry.

## Install

Download the archive for your system from the
[latest release](https://github.com/sithija-jayasinghe/recoverproof/releases/latest),
check it, and put `recoverproof` on your `PATH`:

```sh
# Check the download against the published checksums
sha256sum --ignore-missing -c SHA256SUMS      # macOS: shasum -a 256 --ignore-missing -c SHA256SUMS

# Check it was built by this repository's release workflow (GitHub CLI)
gh attestation verify recoverproof_0.4.3_linux_amd64.tar.gz --repo sithija-jayasinghe/recoverproof
```

The signed provenance is also attached as
`recoverproof_<version>_provenance.sigstore.json`; add
`--bundle <that file>` to the `gh attestation verify` command to check
against it instead of fetching it from GitHub.

Or build it with Go 1.27+:

```sh
CGO_ENABLED=0 go install github.com/sithija-jayasinghe/recoverproof/cmd/recoverproof@latest
```

App drills need `CGO_ENABLED=0`, because Recoverproof also runs itself in an
empty container. The downloads are built that way.

## Quickstart: SQLite

Make a consistent backup of a SQLite database, then copy
[`examples/sqlite.yml`](examples/sqlite.yml) next to it and edit the checks:

```sh
sqlite3 app.db ".backup backup.db"
recoverproof drill --config sqlite.yml
```

```
recoverproof: PASS example-app, 11/11 checks passed, restore 0.00s, report: ./recoverproof-report.json
```

When a check fails, each failure is listed and the exit code is `1`:

```
recoverproof: FAIL example-app, 10/11 checks passed, restore 0.00s, report: ./recoverproof-report.json
  - data.sql.no leads without an email: got 1, want 0
```

Use `--trigger` to record what started the drill, such as `schedule` or `ci`.

### What a SQLite drill does

1. **Prechecks** the backup: it exists, starts with the SQLite header, and has
   no `-wal` or `-journal` file beside it (which would mean the file alone may
   be missing changes). If the path is a link, such as `latest.db`, the real
   file is checked too.
2. **Restores** it: copies the file into a private temporary directory,
   recording its SHA-256, and opens the copy. The original backup is never
   opened by SQLite and is never changed.
3. **Checks** the copy, read-only:
   - `integrity`: `PRAGMA integrity_check` must return exactly `ok`; this
     includes FTS5 and R-Tree indexes
   - `foreign_keys`: no row may break a foreign key
   - `min_rows`: each listed table has at least N rows (a whole number)
   - `freshness`: the newest timestamp is at most `max_age` old (RPO), and
     not in the future
   - `sql`: your own read-only queries, each returning exactly one expected
     value, compared as SQLite stores it (`1`, not `true`). To write a query
     on several lines with `--` comments, use `query: |`: with `>`, YAML joins
     the lines and the comment hides the rest
   - `restore_time_target`: copying and opening took at most this long (RTO)
4. **Removes** the sandbox, also on failure, timeout or Ctrl-C. If it can't
   be removed, the drill fails. A drill killed outright (`kill -9`, power
   loss) can't clean up: its restored copy stays in the temp directory, in
   `recoverproof-sandbox-*`, until the first drill that starts more than an
   hour after the killed drill's `timeout` would have passed.

Every configured check appears in the report. If an earlier step fails, the
checks that could not run are recorded as failures, not skipped.

### Backups in S3, R2, B2 or MinIO

Set `source.s3` instead of `source.path` (see
[`examples/sqlite-s3.yml`](examples/sqlite-s3.yml)):

```yaml
source:
  type: sqlite
  s3:
    endpoint: https://<account-id>.r2.cloudflarestorage.com   # leave out for AWS S3
    region: auto            # the bucket's region; "auto" for Cloudflare R2
    bucket: my-backups
    key: app/backup.db      # one exact object, or:
    # prefix: app/          # the newest object under this prefix...
    # pattern: "*.db"       # ...whose name matches this pattern
    max_size: 10GiB         # largest backup to download (default 10GiB)
```

Credentials come **only** from the environment, never from the config file:
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and, for temporary keys,
`AWS_SESSION_TOKEN`. Give Recoverproof a **read-only** key: it needs to read
objects, and to list the bucket when you use `prefix`.

What changes for an S3 source:

- The object must exist, be a plausible size and not be larger than
  `max_size`. With `prefix`, only names matching `pattern` can be picked, so
  a newer checksum or `-wal` file never wins. The report says which object
  was picked. If the storage's answer doesn't show which one is the newest,
  the drill fails.
- A `-wal` or `-journal` object next to the backup fails the drill. If the
  key isn't allowed to check (S3 answers 403 instead of 404), the drill fails
  too, rather than assuming there is none.
- The object is downloaded into the sandbox, pinned to its ETag so it can't
  change mid-download, and hashed. The restore time (RTO) includes the
  download.
- Recoverproof only lists, inspects and downloads. It contains no code that
  uploads or deletes. Plain `http` endpoints are refused except for
  `localhost`, and redirects are refused.

The client uses the standard S3 API and AWS Signature Version 4, tested
against AWS's published signing examples.

**Verified against Cloudflare R2** (December 2026), with a read-only API
token on a test bucket:

| Test | Result |
|---|---|
| Exact `key` | PASS; downloaded SHA-256 matched the uploaded file |
| `prefix` + `pattern` | PASS; picked the newest `.db`, ignored a newer `.sha256` |
| Wrong secret | FAIL at `precheck.object` with 403 |
| `-wal` object beside the backup | FAIL at `precheck.sidecar_files` |

CI also drills a backup from a real S3 server, VersityGW, with a key that can
only read.

Not yet verified against AWS S3, Backblaze B2 or MinIO; if you run it against
one of them, please open an issue with the result.

### Litestream replicas

If you back up SQLite with [Litestream](https://litestream.io), point the
drill at the replica (see
[`examples/sqlite-litestream.yml`](examples/sqlite-litestream.yml)):

```yaml
source:
  type: sqlite
  litestream:
    url: s3://my-backups/app          # or file:///var/backups/app
    endpoint: https://<account-id>.r2.cloudflarestorage.com   # S3-compatible only
    region: auto
    # binary: /usr/local/bin/litestream   # default: litestream from PATH
```

Recoverproof doesn't read Litestream's backup format itself; it runs the
`litestream` program you installed (0.5 or newer, which also restores 0.3
backups):

- `precheck.litestream` finds the program and records its version in the
  report's `restore_tool` field.
- Not on Windows: Litestream publishes no Windows build, so on Windows
  `precheck.litestream` fails and says so. Run Litestream drills on Linux
  or macOS, for example in WSL. Other sources are not affected.
- The URL is only the bucket and path (or folder). One with a `?` or a port is
  refused, because Litestream would take an endpoint from it unchecked. Write
  a `?` in a name as `%3F`.
- For `s3://` replicas, credentials come from `AWS_ACCESS_KEY_ID` /
  `AWS_SECRET_ACCESS_KEY` (and `AWS_SESSION_TOKEN`), checked before
  anything runs. Litestream gets only those, a private `HOME` and cloud
  metadata lookups switched off: no other variables, no `~/.aws` files.
  The generated Litestream config contains no secrets.
- `restore.litestream` restores into the sandbox; the restored database is
  size-checked against `max_size`, hashed (the report's `sha256` is the
  restored database's), and then checked like any other backup.

Verified with the real `litestream` 0.5.21 against a file replica that was
being written to while it replicated (this runs in CI).

**Verified against Cloudflare R2** (December 2026) with `litestream`
0.5.21: a synthetic database was replicated to an `s3://` replica with a
read-and-write token while rows were being written, and the drills ran
with a separate read-only token scoped to the test bucket:

| Test | Result |
|---|---|
| Drill on the `s3://` replica | PASS, 13/13 checks; the rows written during replication were restored |
| Wrong secret | FAIL at `restore.litestream` with 403 |
| Replica path with no backup | FAIL at `restore.litestream` |

Not yet verified against AWS S3 or other S3-compatible providers for
Litestream. Give Litestream a read-only key: unlike Recoverproof's own S3
client, a drill cannot guarantee what another program does with it.

### App drills

A database can be fine and the app still not come back: a missing variable, a
migration that fails, a login that breaks. Add `app` to a config, and the
drill starts your app on the restored data and looks at its pages:

```yaml
app:
  compose_file: ./docker-compose.yml   # read, never run
  services: [web, worker, redis]       # the ones to start
  env_file: ./drill.env                # made-up values, in place of your .env
  database: /app/data/app.db           # where the app expects its database
  start_empty: ["redis:/data"]         # mounts the app can do without
  ready_within: 2m                     # default 2m
  logs: ./app.log                      # optional: what the app printed
  pages:
    - name: health
      service: web
      port: 8000
      path: /health
    - name: a known customer
      service: web
      port: 8000
      path: /customers/42
      contains: Known Customer
```

Try it with the [Flask sample](examples/flask-app).

**You need** Linux with Docker Engine 28 or newer and its Compose plugin, and
the app's images already on the machine: a drill downloads nothing. Podman,
Docker Desktop, rootless Docker and a Docker on another machine are refused.

What happens, in order. Each step is a check in the report:

1. `precheck.docker`, `precheck.app`: Docker, your Compose file and the
   images are fine. This comes before the restore, so mistakes show up early.
2. The backup is restored and checked, as above.
3. `app.sealed`: the drill's network is proven to be closed. The app does not
   start otherwise.
4. `app.start`: the services start in order, on **a copy** of the restored
   database, until all are healthy. Your health checks are used.
5. `app.page.<name>`: each page has the right `status` (200 unless you say
   otherwise) and contains the text in `contains`. Redirects are not
   followed. Set `headers`, such as `Host`, if your app needs them.
6. `app.still_up`: nothing has stopped since.
7. The app and its data are removed. If that fails, so does the drill.

**Safe next to production.** A drill can run on the machine where the app is
live. It has its own names, network and data, and only ever removes what it
made itself. Your Compose file is checked field by field first:

- **Never used:** your `.env` and `env_file`, your folders and volumes, ports,
  restart rules and log settings.
- **Refused, with the reason:** anything that gives the app rights on the
  machine or a way out, and any setting Recoverproof does not know.
- **Every mount** must hold the database or be listed in `start_empty`, as
  `SERVICE:/path`, or get its files from a [files backup](#uploaded-files).
  As with Docker itself, an empty folder of the machine hides the files that
  the image has there, and an empty named volume gets a copy of them.

**What it can't do yet:** apps that use Postgres or MySQL, apps that need the
internet to start, `build:` without a ready-made image, `secrets`, `configs`
and `extends`, config files mounted from your project, and a database that is
mounted as a single file instead of its folder.

**When the app does not start,** set `logs` and look at that file. It can hold
personal data, so nothing is kept unless you ask. It is readable only by you
and never sent anywhere. In reports and alerts, page text, app logs and
values from your files never appear.

Running drills needs access to Docker, which amounts to full control of the
machine. Treat the account that runs them accordingly.

### Uploaded files

A database can be perfect while every document it knows about is gone, and the
app still starts and looks fine. Add `files` to a config to restore the files
together with the database and compare the two:

```yaml
files:
  - name: documents
    path: /backups/media.tar.gz       # a folder, .tar, .tar.gz or .zip
    # A path, then a size in bytes or a SHA-256 if the database has one.
    listed_by: >
      SELECT 'documents/originals/' || filename, checksum FROM documents_document
    min_files: 100                    # set listed_by, min_files or both
    max_size: 20GB                    # default 10GiB, for the archive and its content
    max_files: 200000                 # default 1000000
    restore_to: "webserver:/usr/src/paperless/media"  # only with app:
```

An archive can also be in S3-compatible storage. Use an `s3` block in place of
`path`, with the same keys as [`source.s3`](#backups-in-s3-r2-b2-or-minio)
except `max_size`.

This works without `app` too, on Linux, macOS and Windows. The checks are:

1. `precheck.files.<name>`: the backup is there. With `app`, it must not be a
   folder that the live app uses: that would prove that the app has its files,
   not that you have a backup. Without `app` a drill can't tell, so never name
   the live folder yourself.
2. `restore.files.<name>`: everything is read into the sandbox and hashed. A
   damaged or cut-off archive, a link, a path that leaves the folder or a file
   that changes while it is read fails the drill. Nothing is skipped.
3. `files.<name>.min_files` and `files.<name>.listed`: there are enough files,
   and each one the database lists is there, with the right size or SHA-256.
   Files that the database does not list are fine. The `._` files that a Mac
   adds to an archive do not count for `min_files`.
4. With `app`, the files go into the app's own copy at `restore_to`, which can
   also be in the folder of its database. Add a page that shows a known file.
   The app gets no old copy of its database from the files, and only files
   that it can see count.

Configs for real apps: [Paperless-ngx](examples/paperless.yml) and
[linkding](examples/linkding.yml).

**Back up the database first, then the files.** The other way round, files
added in between are in the database but not in the backup, and the drill
fails. That gap is real: a restore would lose them.

**When `listed` fails on a good backup,** the query usually needs a change:

- Paths must be as in the backup. Cut an absolute path with `substr()`.
- A size must be a number: use `CAST(size AS INTEGER)`.
- Only SHA-256 works, as text. Use `lower(hex(checksum))` if it is stored as a
  BLOB. For MD5 or SHA-1, leave that column out and use the size if there is
  one. Older Paperless-ngx versions stored MD5.
- With a second column, a row where it is empty fails, and so does a row
  without a path. Leave out rows that have no file with `WHERE`.
- With only a path, a file has to be there but may be damaged. The report then
  says "by name only".

**Good to know**

- The files are needed twice on disk while a drill runs: in the temp folder
  and, with `app`, where Docker keeps its data.
- They can hold secrets, such as an app's keys. They stay in the sandbox and
  the closed network, and are removed with them.
- In the app they are open to every user in the container. An app that insists
  on strict permissions may not start.
- Two files backups can go into the same folder of the app, but not if both
  have the same file.
- For restic, Borg or rclone, restore to a folder first and drill that folder.
  The same goes for encrypted archives, and for a bucket with one object for
  each uploaded file.

### The report

A JSON report is written for every drill, passed or failed. Every field is
always present; a value that does not apply is `null`. It holds the backup's
location, size and SHA-256 (and ETag for S3), the RPO and RTO evidence, and
each check with its result. For app drills, `app` has the Docker version, how
long the app took to start and the ID of each image that ran. `files` has the
number of files in each files backup, their size, and how many the app did not
get. File names are never in it.
It never holds row data: text results of your queries are not shown.

### Notifications

Send the result to Slack, to any webhook, or both:

```yaml
notify:
  on: failure                                   # or always (default: failure)
  slack_webhook_env: RECOVERPROOF_SLACK_WEBHOOK # Slack incoming webhook
  webhook_url_env: RECOVERPROOF_WEBHOOK_URL     # receives the full JSON report
```

Webhook URLs are secrets (anyone with a Slack webhook URL can post to the
channel), so the config only names the **environment variables** that hold
them; a URL written in the config is rejected. URLs must use `https` (plain
`http` only for `localhost`), and they never appear in errors or reports.

- Slack gets a short summary with the failed checks; the webhook gets
  the whole report as JSON in a `POST`. Text from your config is escaped,
  and check names are shown as code, so they can't mention a channel or
  turn into links. Checked with a real Slack incoming webhook
  (December 2026).
- With `on: failure`, a passing drill is recorded as `skipped`. The variable
  must still be set and hold a usable URL, or the run exits `1`.
- Each notification's outcome is in the report's `notifications` field.
- A notification that cannot be delivered (unset variable, refused URL,
  error after one retry) makes the run exit `1`, even if the drill passed,
  so a broken alert is never silent.
- A drill stopped by Ctrl-C or a shutdown, and a report that can't be
  written, are failures and are sent too. So is an invalid config, as long
  as its `notify` block itself is readable and valid; the message doesn't
  quote the file. If it isn't, or the config file is missing, only the exit
  code (`2`) tells you, so watch that as well in scheduled runs.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | The drill passed and the report was written |
| `1` | The drill failed, or its report or a notification could not be delivered |
| `2` | Bad arguments or an invalid config |

The config is checked strictly: unknown keys and features that are not built
yet are errors, and so is a second YAML document after a `---` line, so a
typo can never turn into a check that silently does not run.

## Roadmap

**v0.1: SQLite drill** (released)
- [x] Config loading and strict validation
- [x] SQLite source from a local file, with integrity and foreign key checks
- [x] Freshness check (RPO) and restore time (RTO) with targets
- [x] Custom SQL assertions
- [x] JSON evidence report
- [x] SQLite source from S3-compatible storage (S3, R2, B2, MinIO)

**v0.2: Litestream and notifications** (released)
- [x] Litestream source (`litestream restore` into the sandbox)
- [x] Slack and webhook notifications

**v0.3: app drill** (released)
- [x] Start the app's Docker Compose services on an isolated network
- [x] Page checks (status, body contains, known record visible)

**v0.4: the app's files** (released)
- [x] Restore files from a folder or an archive, on disk or in S3
- [x] Compare them with what the database lists, by SHA-256 or size
- [x] Give them to the app

**v0.5: backup security checks**
- [ ] Object Lock / versioning on, retention set on the newest object
- [ ] Delete-denied test with the backup writer's credential
- [ ] Encryption key reachable off-server, decryption works

**Later**
- [ ] Postgres and MySQL sources
- [ ] File backups: restic, borg, rclone
- [ ] `RECOVERY.md` runbook generated from the last passing drill
- [ ] Drift alerts across runs (smaller backup, fewer rows, slower restore)
- [ ] Remote drill host for databases too big for a CI runner

## Building

```sh
make build   # builds ./bin/recoverproof
make test    # runs the tests with the race detector
make check   # vet, lint and vulnerability scan
```

Requires Go 1.27 or later. Releases are cut from version tags; see
[docs/RELEASING.md](docs/RELEASING.md).

## Security

See [SECURITY.md](SECURITY.md) to report a vulnerability, and
[docs/THREAT-MODEL.md](docs/THREAT-MODEL.md) for what Recoverproof protects
against.

## License

[MIT](LICENSE)
