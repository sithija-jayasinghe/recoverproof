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

## Threats and controls

**Done** means the control is built and has a test; **planned** means it
comes with a later feature.

| Threat | Control | State |
|---|---|---|
| A drill reaches production (wrong host, shared network) | Sandbox containers run on an internal Docker network with no external route; config refuses production-looking targets. | Planned (app drills) |
| A drill changes or deletes backups | The backup is only read and copied into a private 0700 sandbox; SQLite opens the copy, never the original. Tests check the backup's hash is unchanged and no files appear beside it. The delete-denied security check will use a separate test object. | Done (SQLite) |
| Custom SQL changes data, so later checks test something else than the backup | A SQLite authorizer vets every statement before it runs and allows reading only: no writes, no `ATTACH`, no pragma that changes a setting. Every connection is `query_only` as well. Tested, including attempts to switch `query_only` off. | Done |
| A hostile backup file attacks the drill | `trusted_schema=OFF`, `cell_size_check=ON`, memory-mapped I/O off; pure-Go SQLite (no C code). | Done |
| Secrets or personal data leak into reports, logs or Slack | Reports and Slack messages hold check names, counts, timestamps and hashes, not row data. Text results of custom queries are never shown (tested); integrity and foreign key failures name tables, not rows. | Done |
| A false PASS (skipped check, crashed step, no checks, typo in config) | Fail closed: any non-PASS status is FAIL; checks that could not run are recorded as failures; a config with no checks, unknown keys, unbuilt features or a second YAML document is rejected; NULL, unparseable or future timestamps fail. All tested. | Done |
| A silent stop (the drill stops running and nobody notices) | Report timestamps and a last-success metric for dead-man alerts. | Partly (timestamps) |
| A notification fails silently | Every notification's outcome (sent, skipped, failed) is recorded in the report; an unset variable, refused URL or delivery error makes the run exit 1 even when the drill passed. A report that cannot be written fails the run and is part of the alert. An interrupted drill and an invalid config (if its notify block is usable) are sent too; the latter without quoting the file. Tested. | Done |
| Text in a Slack message pings people or adds links (a check named `<!channel>`) | `&`, `<` and `>` in check names and details and the backup path are escaped (drill names are limited to letters, digits, `.`, `_` and `-`), so Slack shows them as text; only Recoverproof's own emoji and bold are markup. Tested. | Done |
| Webhook URLs leak (a Slack URL is enough to post to the channel) | The config holds only environment variable names, and a URL in the config is rejected. URLs never appear in errors, stderr or the report, and response bodies are never echoed. https only (http for localhost), no redirects. Tested with a secret in the URL path. | Done |
| Leftover sandboxes holding restored data | The sandbox is removed on every path, including failure, timeout and Ctrl-C, and the drill fails if it cannot be removed. A killed drill's sandbox carries an expiry time and is removed by a later drill; until then the restored data stays in the temp directory, readable only by the user who ran the drill. Tested. | Done (SQLite) |
| A malicious or corrupted backup attacks the host | Restores of server databases will run inside containers with resource limits and no host mounts beyond the backup file. | Planned |
| S3 credentials leak | Read only from environment variables, never from the config (an access key in the config is rejected). Never written to reports or errors; S3 error messages are not copied either. Tested. | Done |
| A drill writes to or deletes from the backup bucket | The S3 client has no upload or delete code at all: it only lists, sends HEAD and GET. Use a read-only key. Tested (only GET and HEAD are sent). | Done |
| Signed requests sent to the wrong host or in clear text | Plain http is refused except for localhost; redirects are refused; TLS 1.2+. Tested. | Done |
| The wrong object is tested (an old backup, a checksum file, a half-written upload) | With a prefix, only names matching the required pattern can be picked, newest first, and the report names the object. Downloads are pinned to the ETag, size-checked and capped by max_size. A -wal/-journal object fails the drill, and a 403 while checking for one is a failure, not a pass. Tested. | Done |
| Litestream (another program) reads or sends more than it should | Litestream runs with an allowlisted environment: a minimal PATH, a private HOME, cloud metadata lookups off, shared AWS config files disabled, and only the credentials Recoverproof read itself (LITESTREAM_* and other variables are not passed). The generated config holds no secrets. For s3:// replicas nothing runs without credentials. Tested with a fake litestream that records what it receives. Read-only access to the bucket depends on the key you give it. | Done |
| A Litestream restore reports success without a usable database | A missing output file, a non-zero exit, a timeout, a database over max_size or without the SQLite header all fail; the restored copy then gets the usual checks. Tested, including the real litestream against a live file replica. | Done |
| A tampered release binary | Releases are built only by the release workflow from a tag on main, with SHA-pinned actions and least-privilege permissions. Each release has SHA256SUMS and GitHub build provenance for every archive (`gh attestation verify`). Version tags are protected and signed. | Done |

## Out of scope

- Protecting backups that are already stolen (use encryption at rest).
- Proving the backup *process* is correct beyond what the restored data shows.
