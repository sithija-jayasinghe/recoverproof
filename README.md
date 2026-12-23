# Recoverproof

[![CI](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml/badge.svg)](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sithija-jayasinghe/recoverproof/badge)](https://scorecard.dev/viewer/?uri=github.com/sithija-jayasinghe/recoverproof)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Proof your app comes back.**

Recoverproof runs recovery drills. It restores your backup into a private
sandbox, checks that the data is intact, complete and recent, and writes an
evidence report. The goal is to go further: start your app against the
restored data and prove it works, and check that your backups are safe from
the people and systems that write them.

> Status: **v0.2, early.** SQLite drills from a local file, S3-compatible
> storage or a Litestream replica work today, with Slack and webhook
> notifications. App drills and backup security checks are on the
> [roadmap](#roadmap). Before 1.0, the config and
> report formats may change between minor versions; see the
> [changelog](CHANGELOG.md).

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
| Restore uploaded files and volumes too | | planned (v0.3) |
| Start your app's own containers and run smoke tests | | planned (v0.3) |
| Backup security checks (Object Lock, delete-denied, key off-server) | | planned (v0.4) |
| A recovery runbook written from the last passing drill | | planned |

## Principles

- **Fail closed.** A check that is skipped or can't run is a failure. A drill
  with no checks fails.
- **Isolated.** Drills run in throwaway containers on their own network, with
  no route to production.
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
gh attestation verify recoverproof_0.2.2_linux_amd64.tar.gz --repo sithija-jayasinghe/recoverproof
```

From the next release on, the signed provenance is also attached as
`recoverproof_<version>_provenance.sigstore.json`; add
`--bundle <that file>` to the `gh attestation verify` command to check
against it instead of fetching it from GitHub.

Or build it with Go 1.27+:

```sh
go install github.com/sithija-jayasinghe/recoverproof/cmd/recoverproof@latest
```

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
   be missing changes).
2. **Restores** it: copies the file into a private temporary directory,
   recording its SHA-256, and opens the copy. The original backup is never
   opened by SQLite and is never changed.
3. **Checks** the copy, read-only:
   - `integrity`: `PRAGMA integrity_check` must return exactly `ok`; this
     includes FTS5 and R-Tree indexes
   - `foreign_keys`: no row may break a foreign key
   - `min_rows`: each listed table has at least N rows
   - `freshness`: the newest timestamp is at most `max_age` old (RPO), and
     not in the future
   - `sql`: your own read-only queries, each returning exactly one expected
     value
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
  was picked.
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

### The report

A JSON report is written for every drill, passed or failed. Every field is
always present; a value that does not apply is `null`. It holds the backup's
location, size and SHA-256 (and ETag for S3), the RPO and RTO evidence, and
each check with its result.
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
- With `on: failure`, a passing drill is recorded as `skipped`.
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

**v0.3: whole-app drill**
- [ ] Restore files and volumes alongside the database
- [ ] Start the app's Docker Compose services on an isolated network
- [ ] HTTP smoke tests (status, body contains, known record visible)

**v0.4: backup security checks**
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
