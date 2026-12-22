# Security policy

Recoverproof handles backups and credentials, so security reports are taken
seriously.

## Reporting a vulnerability

Please **don't** open a public issue, pull request or discussion for a
security problem.

Report it privately through GitHub's private vulnerability reporting:
<https://github.com/sithija-jayasinghe/recoverproof/security/advisories/new>
(or the **Security** tab of this repository → **Report a vulnerability**).

Please include:

- what you found and which version or commit it affects,
- how to reproduce it (a config, commands, a small sample backup with
  synthetic data; never real data or real keys),
- the impact: what an attacker could read, change or make the drill
  wrongly report.

## What happens next

- You'll get a reply within **7 days**, confirming whether it is a
  vulnerability.
- Confirmed issues are fixed in a patch release, normally within **30
  days**, sooner for serious issues. You'll be kept up to date on progress.
- Disclosure is coordinated: a GitHub security advisory is published with
  the fixed release, and you'll be credited unless you'd rather not be.
  Please keep the details private until then, or for 90 days after your
  report, whichever comes first.

## What counts

See [docs/THREAT-MODEL.md](docs/THREAT-MODEL.md). In particular: a drill
that changes or deletes backups, leaks credentials, webhook URLs or row
data into reports, logs or notifications, reaches beyond its sandbox, or
reports PASS for work that did not happen.

## Supported versions

Recoverproof is before 1.0. Security fixes go into the latest release (and
`main`); older releases are not patched. Release tags are signed, and every
archive comes with build provenance; see [README.md](README.md#install) to
verify a download.
