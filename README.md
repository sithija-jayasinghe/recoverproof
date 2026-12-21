# Recoverproof

[![CI](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml/badge.svg)](https://github.com/sithija-jayasinghe/recoverproof/actions/workflows/ci.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/sithija-jayasinghe/recoverproof/badge)](https://scorecard.dev/viewer/?uri=github.com/sithija-jayasinghe/recoverproof)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Proof your app comes back.**

Recoverproof runs recovery drills. It restores your backups into an isolated
sandbox, starts your app against them, checks that the app really works, and
writes an evidence report. It also checks that your backups are safe from the
people and systems that write them.

> Status: **pre-alpha.** The CLI and report format are being built. Nothing
> here runs a drill yet. See the [roadmap](#roadmap).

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
| Restore the database and run checks | ✓ | ✓ |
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

## Planned usage

```sh
recoverproof drill --config recoverproof.yml
```

See [`examples/recoverproof.example.yml`](examples/recoverproof.example.yml)
for the planned config. The format will change before v0.1.

Exit codes: `0` passed, `1` drill failed, `2` usage error, `3` not implemented.

## Roadmap

**v0.1: SQLite app drill**
- [ ] Config loading and validation
- [ ] SQLite source (file on disk or S3-compatible) with `PRAGMA integrity_check`
- [ ] Litestream source (`litestream restore` into the sandbox)
- [ ] Freshness check (RPO) and restore time (RTO) with targets
- [ ] Custom SQL assertions
- [ ] JSON report, Slack and webhook notifications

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
