# Threat model (draft)

This is a living document. It will grow with each feature, and every rule here
should have a test.

## What Recoverproof touches

- **Backups** (read): database dumps, SQLite files, Litestream replicas, file
  archives, on disk or in S3-compatible storage.
- **Credentials** (read): storage keys, decryption keys, app env files for the
  sandbox.
- **Docker** (control): starts and removes sandbox containers and networks.
- **Reports and notifications** (write): JSON reports on disk, Slack and
  webhook messages.

## Assets to protect

1. Production systems: a drill must never touch them.
2. Backup data: often contains personal data.
3. Credentials passed to the drill.
4. The honesty of the report: a PASS must mean the checks really passed.

## Threats and planned controls

| Threat | Control |
|---|---|
| A drill reaches production (wrong host, shared network) | Sandbox containers run on an internal Docker network with no external route; config refuses production-looking targets. |
| A drill changes or deletes backups | Backup access is read-only by design; the delete-denied security check uses a separate test object, never real backups. |
| Secrets or personal data leak into reports, logs or Slack | Reports hold check names, counts and timings, not row data; secret-looking values are redacted; query results are not echoed. |
| A false PASS (skipped check, crashed step, no checks) | Fail closed: any non-PASS status is FAIL, and a drill with no checks fails (tested in `internal/report`). |
| A silent stop (the drill stops running and nobody notices) | Report timestamps and a last-success metric for dead-man alerts. |
| A notification fails silently | A failed notification is recorded and makes the run exit non-zero. |
| Leftover sandboxes holding restored data | Sandboxes are labelled and removed at the end, including after failures and timeouts. |
| A malicious or corrupted backup attacks the host | Restores run inside containers with resource limits and no host mounts beyond the backup file. |
| A tampered release binary | Pinned CI actions, signed checksums and build provenance on releases. |

## Out of scope

- Protecting backups that are already stolen (use encryption at rest).
- Proving the backup *process* is correct beyond what the restored data shows.
