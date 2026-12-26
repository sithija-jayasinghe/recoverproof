# Threat model (draft)

This is a living document. It will grow with each feature, and every rule here
should have a test.

## What Recoverproof touches

- **Backups** (read): database dumps, SQLite files, Litestream replicas, file
  archives, on disk or in S3-compatible storage.
- **Credentials** (read): storage keys, decryption keys, app env files for the
  sandbox.
- **Docker** (control): starts and removes a drill's containers, networks,
  volumes and two small images.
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
| The restored app reaches production, email, payments or this machine | Containers are only on the drill's own network: `internal`, in Docker's `isolated` gateway mode. Before the app starts, every drill proves from inside that there is no gateway, second network, IPv6 address or answer from the internet, the cloud metadata service or outside names, and that this machine has no address there. If it can't tell, the drill fails. The proof is tested on open networks, where it must fail. If Recoverproof itself runs in a container, it can't see the real machine's addresses, and only Docker's own isolation covers that part. | Done |
| A drill replaces, changes or deletes the live app on the same Docker | Random names, never the app's; everything carries the drill's label, and only labelled things are started or removed. Tested beside a live copy of the same app: its container, network, volume and data stay identical. | Done |
| The restored app gets live data, real secrets or rights on this machine | The Compose file is checked against a list of known fields before Docker sees it, and the original is never run. `.env` and `env_file` are not read, the app's variables that could steer the docker program (`DOCKER_HOST`, `LD_PRELOAD`) are never passed to it, the user's folders and volumes are never mounted, and privileges, devices, host namespaces, the Docker socket and unknown fields are refused. Tested field by field, with fuzzing, and against the real docker compose. | Done |
| A drill runs on the wrong Docker | Only a local engine, 28 or newer, on Linux; its address is in the report. Remote engines, Podman, Docker Desktop and rootless Docker are refused. The user's Docker settings are read only for the address. Tested. | Done |
| The app is tested on other data than the drill checked | The app's copy is compared with the hash from the restore while it is copied. What the app writes stays in its copy. Tested. | Done |
| Page text or app logs leak | The expected text goes in through standard input, not arguments, and what was found is reported without it. Health check output is dropped. App logs stay on this machine, go away with the container, and are only kept in a file (mode 0600) if the user names one. Tested. | Done |
| A drill changes or deletes backups | The backup, and any files backup, is only read and copied into a private 0700 sandbox; SQLite opens the copy, never the original. Tests check the backup's hash is unchanged and no files appear beside it. The delete-denied security check will use a separate test object. | Done |
| The report or the app's log replaces the backup, because the config names the same file | Refused before the drill starts: neither may be the backup, the config, the Compose file, the variables file, any other SQLite database, or in a `file://` replica or a files backup, also through a link. Tested; the backup stays identical. | Done |
| Custom SQL changes data, so later checks test something else than the backup | A SQLite authorizer vets every statement before it runs and allows reading only: no writes, no `ATTACH`, no pragma that changes a setting. Every connection is `query_only` as well. Tested, including attempts to switch `query_only` off. | Done |
| A hostile archive writes outside its folder, or attacks through a file's name | Files are stored under numbers, and their names are only compared, never used as a path on this machine. Absolute paths, `..`, links, devices and two files with one name fail the drill. Paths that the database lists are only looked up in what was read. Tested, with fuzzing. | Done |
| An archive or folder fills the disk or the memory | `max_size` and `max_files` are counted while reading, not taken from the archive's own list. The archive itself may not be larger than `max_size` either. Tested with a zip bomb. | Done |
| The live app's own files are tested and called a backup | A folder is refused if it is, holds or is inside a folder that the Compose file mounts, or Docker's data folder. Tested, also through links. Without `app` there is nothing to compare with. A `~` in the Compose file stands for the home of whoever runs the drill. | Done (with `app`) |
| Lost or damaged files go unnoticed | Every file that the database lists must be there, with the right size or SHA-256 if the query returns one. No rows, a row without a path, an empty size or checksum, and an unknown checksum all fail. A query that returns only paths can't notice damage, and the report says "by name only". Files hidden by another mount do not count. A files backup without any check is refused. Each file is hashed again on its way into the app. Tested, and by hand with real Paperless-ngx and linkding. | Done |
| An old copy of the database in the files replaces the restored one | The database's path and its `-wal`, `-shm` and `-journal` files are left out, and the report has the number. Tested in real Docker. | Done |
| A hostile backup file attacks the drill | `trusted_schema=OFF`, `cell_size_check=ON`, memory-mapped I/O off; pure-Go SQLite (no C code). | Done |
| Secrets or personal data leak into reports, logs or Slack | Reports and Slack messages hold check names, counts, timestamps and hashes, not row data or the names of files. Text results of custom queries are never shown (tested); integrity and foreign key failures name tables, not rows. | Done |
| A false PASS (skipped check, crashed step, no checks, typo in config) | Fail closed: any non-PASS status is FAIL; checks that could not run are recorded as failures; a config with no checks, unknown keys, unbuilt features or a second YAML document is rejected; NULL, unparseable or future timestamps fail. All tested. | Done |
| A silent stop (the drill stops running and nobody notices) | Report timestamps and a last-success metric for dead-man alerts. | Partly (timestamps) |
| A notification fails silently | Every notification's outcome (sent, skipped, failed) is recorded in the report; an unset variable, refused URL or delivery error makes the run exit 1 even when the drill passed. The variable and its URL are checked on every run, also when there is nothing to send. A report that cannot be written fails the run and is part of the alert. An interrupted drill and an invalid config (if its notify block is usable) are sent too; the latter without quoting the file. Tested. | Done |
| Text in a Slack message pings people or adds links (a check named `<!channel>`) | `&`, `<` and `>` in check names and details and the backup path are escaped (drill names are limited to letters, digits, `.`, `_` and `-`), so Slack shows them as text; only Recoverproof's own emoji and bold are markup. Tested. | Done |
| Webhook URLs leak (a Slack URL is enough to post to the channel) | The config holds only environment variable names, and a URL in the config is rejected. URLs never appear in errors, stderr or the report, and response bodies are never echoed. https only (http for localhost), no redirects. Tested with a secret in the URL path. | Done |
| Leftover sandboxes holding restored data | The sandbox is removed on every path, including failure, timeout and Ctrl-C, and the drill fails if it cannot be removed. A killed drill's sandbox carries an expiry time and is removed by a later drill; until then the restored data stays in the temp directory, readable only by the user who ran the drill. An app drill's containers, volumes, networks and images carry the same expiry time in a label and are swept the same way. Tested. | Done |
| A malicious or corrupted backup attacks the host | SQLite is pure Go, with limits as above. The app that reads the data runs in a container with no host mounts, no new privileges, and limits on memory, CPU and processes. Restores of server databases will run in containers too. | Partly (server databases planned) |
| S3 credentials leak | Read only from environment variables, never from the config (an access key in the config is rejected). Never written to reports or errors; S3 error messages are not copied either. Tested. | Done |
| A drill writes to or deletes from the backup bucket | The S3 client has no upload or delete code at all: it only lists, sends HEAD and GET. Use a read-only key. Tested (only GET and HEAD are sent). | Done |
| Signed requests sent to the wrong host or in clear text | Plain http is refused except for localhost, also inside a Litestream replica URL, which may not carry an endpoint of its own; redirects are refused; TLS 1.2+. Tested. | Done |
| The wrong object is tested (an old backup, a checksum file, a half-written upload) | With a prefix, only names matching the required pattern can be picked, newest first, and the report names the object. A listing with an unreadable date for one of them, or a page that is not a listing, fails the drill instead of picking an older one. Downloads are pinned to the ETag, size-checked and capped by max_size. A local path that is a link is followed once, so every step reads the same file. A -wal/-journal file or object (for a link, beside the link or the real file) fails the drill, and a 403 while checking for one is a failure, not a pass. Tested. | Done |
| Litestream (another program) reads or sends more than it should | Litestream runs with an allowlisted environment: a minimal PATH, a private HOME, cloud metadata lookups off, shared AWS config files disabled, and only the credentials Recoverproof read itself (LITESTREAM_* and other variables are not passed). The generated config holds no secrets. For s3:// replicas nothing runs without credentials. Tested with a fake litestream that records what it receives. Read-only access to the bucket depends on the key you give it. | Done |
| A Litestream restore reports success without a usable database | A missing output file, a non-zero exit, a timeout, a database over max_size or without the SQLite header all fail; the restored copy then gets the usual checks. Tested, including the real litestream against a live file replica. | Done |
| A tampered release binary | Releases are built only by the release workflow from a tag on main, with SHA-pinned actions and least-privilege permissions. Each release has SHA256SUMS and GitHub build provenance for every archive (`gh attestation verify`). Version tags are protected and signed. | Done |

## Out of scope

- An attacker who can already use Docker on this machine. That amounts to full
  control of it, and app drills need the same access.
- Bugs in Docker or the kernel that let a container break out.
- Protecting backups that are already stolen (use encryption at rest).
- Proving the backup *process* is correct beyond what the restored data shows.
