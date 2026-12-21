# Recoverproof

[![CI](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml/badge.svg)](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sithija-jayasinghe/recoverproof/badge)](https://scorecard.dev/viewer/?uri=github.com/sithija-jayasinghe/recoverproof)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Proof your app comes back.**

Recoverproof runs recovery drills. It restores your backups into an isolated
sandbox, starts your app against them, checks that the app really works, and
writes an evidence report. It also checks that your backups are safe from the
people and systems that write them.

> Status: **pre-alpha.** SQLite drills from a local backup file work today.
> App drills, other sources and notifications are on the [roadmap](#roadmap).
> The config and report formats may still change.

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
into a container and check it. Recoverproof goes past that:

| | Database restore check tools | Recoverproof (planned) |
|---|---|---|
| Restore the database and run checks | ✓ | ✓ (SQLite today) |
| Restore uploaded files and volumes too | | ✓ |
| Start your app's own containers and run smoke tests | | ✓ |
| SQLite and Litestream as a first-class source | | ✓ |
| Backup security checks (Object Lock, delete-denied, key off-server) | | ✓ |
| A recovery runbook written from the last passing drill | | ✓ |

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

## Quickstart: SQLite

Build it (Go 1.27+):

```sh
go install github.com/sithija-jayasinghe/recoverproof/cmd/recoverproof@latest
```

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
   - `integrity`: `PRAGMA integrity_check` must return exactly `ok`
   - `foreign_keys`: no row may break a foreign key
   - `min_rows`: each listed table has at least N rows
   - `freshness`: the newest timestamp is at most `max_age` old (RPO), and
     not in the future
   - `sql`: your own queries, each returning exactly one expected value
   - `restore_time_target`: copying and opening took at most this long (RTO)
4. **Removes** the sandbox, also on failure, timeout or Ctrl-C.

Every configured check appears in the report. If an earlier step fails, the
checks that could not run are recorded as failures, not skipped.

### The report

A JSON report is written for every drill, passed or failed. Every field is
always present; a value that does not apply is `null`. It holds the backup's
size and SHA-256, the RPO and RTO evidence, and each check with its result.
It never holds row data: text results of your queries are not shown.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | The drill passed and the report was written |
| `1` | The drill failed, or its report could not be written |
| `2` | Bad arguments or an invalid config |

The config is checked strictly: unknown keys and features that are not built
yet are errors, so a typo can never turn into a check that silently does not
run.

## Roadmap

**v0.1: SQLite drill**
- [x] Config loading and strict validation
- [x] SQLite source from a local file, with integrity and foreign key checks
- [x] Freshness check (RPO) and restore time (RTO) with targets
- [x] Custom SQL assertions
- [x] JSON evidence report
- [ ] SQLite source from S3-compatible storage
- [ ] Litestream source (`litestream restore` into the sandbox)
- [ ] Slack and webhook notifications

**v0.2: whole-app drill**
- [ ] Restore files and volumes alongside the database
- [ ] Start the app's Docker Compose services on an isolated network
- [ ] HTTP smoke tests (status, body contains, known record visible)

**v0.3: backup security checks**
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

Requires Go 1.27 or later.

## Security

See [SECURITY.md](SECURITY.md) to report a vulnerability, and
[docs/THREAT-MODEL.md](docs/THREAT-MODEL.md) for what Recoverproof protects
against.

## License

[MIT](LICENSE)
