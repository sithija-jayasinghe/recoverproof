# Changelog

All notable changes to Recoverproof are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). Before 1.0.0, a minor version may
change the config or report format.

## [Unreleased]

## [0.4.4] - 2026-12-26

Fixes for an S3 drill that could pass on an older backup, a Litestream URL
that could use plain `http`, and an app drill that showed files the real app
would not have. Two configs may need a change: a Litestream URL can't have a
`?` or a port any more, and an app that needs the image's own files in a
`start_empty` folder now fails its drill.

### Fixed

- With `prefix`, a backup that the storage listed without a readable date, or
  on a page that was not a listing, was passed over, and the drill could pass
  on an older one. Both now fail the drill.
- A Litestream replica URL could carry its own endpoint, after a `?` or as a
  host with a port, and so use plain `http`. Such URLs are now refused; use
  the `endpoint` and `region` settings. A `?` in a name is written as `%3F`.
- In an app drill, a folder of the machine that starts empty showed the files
  the image has in its place. The real app would not see those, so the drill
  could pass without them. The folder is now empty.

## [0.4.3] - 2026-12-26

Fixes for a backup that could pass while missing recent changes, and for two
settings that failed without a word. Two configs may need a change: whole
numbers can't be written as `2.0` or `2e3` any more, and with `on: failure`
the webhook variable must be set on every run.

### Fixed

- A backup path that is a link, such as `latest.db`, passed even with a `-wal`
  or `-journal` file beside the real file, so a backup missing recent changes
  could pass. Both places are now checked, and the link is followed only once.
- `min_rows: 1.9` was read as 1, which made the check weaker than what was
  written. Decimals are now refused there and in `min_files`, `max_files`,
  `port` and `status`.
- With `on: failure`, an unset or refused webhook URL went unnoticed while
  drills passed. It now makes every run exit `1`, as the README says.

## [0.4.2] - 2026-12-26

Fixes for a crash that ended a drill without a report or an alert, and for
`expect` on some columns.

### Fixed

- A query that is empty or only a comment crashed the drill, without a report
  or an alert. It is now a failed check that says why. This was easy to hit
  with a `--` comment in a YAML `>` block, which joins the lines.
- If a bug does stop a drill, the report is still written, as a failure, and
  the alert is sent.
- `expect` failed for a right value in a column declared as `BOOLEAN`, `DATE`
  or `DATETIME`. Values are now compared as SQLite stores them.

## [0.4.1] - 2026-12-26

A fix for files backups in archives made on a Mac.

### Fixed

- `files`: `min_files` counted the hidden `._` files that a Mac's `tar` adds to
  an archive, one for each file and folder. They could make up for lost files,
  so a drill with only `min_files` could pass. `listed_by` was not affected.

## [0.4.0] - 2026-12-26

A drill can now restore an app's uploaded files with its database, and notice
when one is missing or damaged. Configs for 0.3 work unchanged.

### Added

- `files`: restore an app's uploaded files together with its database, from a
  folder, `.tar`, `.tar.gz` or `.zip`, on disk or in S3-compatible storage.
  With `listed_by`, a query on the restored database, the drill fails if a file
  that the database knows about is missing, or has another size or SHA-256.
  With `app`, the app gets the files too. A folder that the live app uses is
  refused as a backup.
- The report has a `files` list with counts, sizes and hashes, never names.

### Changed

- `restore_time_target` and the restore time in the report include the files.

### Fixed

- `report.path` and `app.logs` could be inside a Litestream `file://` replica
  if they led there through a link to a folder in it.

## [0.3.2] - 2026-12-24

A fix for app drills, found by drilling five open-source apps from their own
Compose files.

### Fixed

- `app.env_file` refused every variable starting with `LD_`, `DOCKER_` or
  `COMPOSE_`, so apps with such settings, linkding for one, could not be
  drilled. The app now gets them. The docker program on your machine still
  does not.
- A Compose file that needs the value of one that means something to Docker
  filled in, such as `${DOCKER_TAG}`, is refused with the reason. So is
  `${HOME:-/x}`, which was filled in with a folder of the drill's own.

## [0.3.1] - 2026-12-24

Bug fixes. Please update: in every earlier version, a drill could replace the
backup with its report if `report.path` named the same file.

### Fixed

- The report or the app's log could replace the backup, if `report.path` or
  `app.logs` named the same file by mistake. This is now refused before the
  drill starts, and so is naming the config, the Compose or variables file,
  another SQLite database, or a file in a `file://` replica.
- A check, `app` or `notify` with nothing after it, such as `freshness:` on
  its own, was ignored, and the drill passed without it. Every setting in
  `checks`, `app` and `notify` now needs a value. A config with such a line
  is refused until you fill it in or remove it.
- App drills on a server with one processor, where Docker refused to make the
  containers.
- An app that runs as an ordinary user could not write to a mount in
  `start_empty`.
- A `tmpfs` that hides the restored database from the app is now refused.
- `entrypoint: []` in a Compose file, and service names with capitals or dots
  or of more than 41 characters.

## [0.3.0] - 2026-12-23

App drills: start your app on the restored data and check that it works.

### Added

- App drills: with `app` in the config, a drill starts your app on the
  restored database, in a network that is proven to be closed, and checks its
  pages. For apps that use SQLite and Docker Compose, on Linux with Docker
  Engine 28 or newer. See "App drills" in the README.
- A Flask sample app to try it with, in `examples/flask-app`.
- `app` in the report: the Docker version, the time to ready and the image
  IDs, or `null` without an app.

### Changed

- The roadmap: restoring the app's files moves to v0.4 and backup security
  checks to v0.5.

## [0.2.2] - 2026-12-23

Bug fixes. Upgrade if a config has a `---` line, if you rely on alerts, or
if you run Recoverproof on Windows.

### Fixed

- A config with more than one YAML document (a `---` line) is refused.
  Everything after that line used to be ignored, so its checks did not run
  and the drill could pass without them.
- Drills work on Windows. Every one failed at `restore.open` before,
  because the path of the restored copy was not a valid file address.
- An alert is now sent when a drill is stopped by Ctrl-C or a shutdown,
  when its report cannot be written, and when the config is invalid but its
  `notify` block is usable.
- Custom SQL can no longer switch off the read-only guard and change the
  restored copy between checks. The backup itself was never at risk.
- FTS5 and R-Tree tables can be read, and `integrity` checks their indexes.
  Reading them failed before, and `integrity` passed over them.
- A sandbox left by a killed drill is removed by a later drill, and a
  sandbox that cannot be removed fails the drill.
- A duration so long it overflowed (such as `65535d2562047h`) is now
  refused as too long, instead of being rejected as negative.
- A backtick in a check's detail no longer breaks the Slack message.

### Changed

- Releases attach their signed build provenance as
  `recoverproof_<version>_provenance.sigstore.json`.
- CI runs the tests on macOS and Windows too.
- Fuzz tests for the config, timestamps and Slack message (`make fuzz`).
- The security policy gives the reporting link and disclosure timelines.

## [0.2.1] - 2026-12-22

Fixes found after 0.2.0, and the Litestream `s3://` source verified
against Cloudflare R2.

### Fixed

- On Windows, `precheck.litestream` now fails with a clear message:
  Litestream publishes no Windows build.
- The release workflow now runs the real Litestream end-to-end test (it
  was skipped before), with the same pinned Litestream as CI.
- Slack messages escape `&`, `<` and `>` in check names and details, so a
  check name can no longer mention a whole channel or add a link, and
  long lines are no longer cut in the middle of a character. Failed
  check names are shown as code, so Slack no longer turns a name such as
  `data.sql.no ...` into a link.

### Changed

- A weekly workflow fails when a newer Litestream than the pinned one
  used by CI is released.
- The README records the Litestream source verified against `s3://`
  replicas in Cloudflare R2 (Litestream 0.5.21, read-only token).

## [0.2.0] - 2026-12-22

Litestream replicas and notifications.

### Added

- Notifications: send the result to a Slack incoming webhook (a summary)
  and/or any webhook (the full JSON report), on failure or always. The
  config names environment variables that hold the URLs; URLs never appear
  in errors or reports. A failed notification makes the run exit 1.
- Litestream source: `source.litestream` restores an `s3://` or `file://`
  Litestream replica with the installed `litestream` program (0.5 or
  newer), with an allowlisted environment and no secrets on disk, then
  checks it like any other backup.

### Changed

- The report has a new `source.restore_tool` field (the program and
  version that restored the backup, for Litestream).
- The report has a new `notifications` field with each notification's
  outcome (sent, skipped or failed).
- CI cross-builds every release target on each pull request, and runs a
  real Litestream end-to-end test.

## [0.1.0] - 2026-12-21

First release: recovery drills for SQLite backups.

### Added

- `recoverproof drill --config <file>` runs a recovery drill and writes a
  JSON evidence report, for passing and failing drills.
- SQLite backups from a local file, or from S3-compatible storage (AWS S3,
  Cloudflare R2, Backblaze B2, MinIO): one exact key, or the newest object
  under a prefix whose name matches a pattern. Verified against Cloudflare
  R2.
- Prechecks: the backup exists, is a SQLite file, is within `max_size`, and
  has no `-wal` or `-journal` file beside it.
- The backup is copied or downloaded into a private sandbox, hashed with
  SHA-256 and opened there; the original is never opened or changed. The
  sandbox is removed on every path, including timeout and Ctrl-C.
- Checks: integrity, foreign keys, minimum rows per table, data freshness
  (RPO), custom SQL assertions and restore time (RTO).
- Exit codes: 0 passed, 1 failed (or report not written), 2 usage or config
  error.

### Security

- Fails closed: checks that could not run are failures, and a config with
  unknown keys, unbuilt features or no checks is rejected.
- Custom SQL runs read-only; text query results never appear in reports.
- S3 credentials come only from the environment and never appear in
  reports or errors. The S3 client can only list, HEAD and GET, uses https
  (http only for localhost), refuses redirects and pins downloads to the
  object's ETag.

[Unreleased]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.4.4...HEAD
[0.4.4]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.4.3...v0.4.4
[0.4.3]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.3.2...v0.4.0
[0.3.2]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/sithija-jayasinghe/recoverproof/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/sithija-jayasinghe/recoverproof/releases/tag/v0.1.0
