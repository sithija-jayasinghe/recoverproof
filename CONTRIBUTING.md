# Contributing

Thanks for helping make recovery drills normal.

## Before you start

- For anything bigger than a small fix, open an issue first so we can agree on
  the approach.
- Security issues: don't open an issue; see [SECURITY.md](SECURITY.md).

## Development

Requires Go 1.27+ and Docker (for drill integration tests, later).

```sh
make test    # tests with the race detector
make check   # vet, golangci-lint, govulncheck
make fmt     # format
make fuzz    # run every fuzz test for 30s each (FUZZTIME=5m for longer)
```

Parsers and anything that turns untrusted text into output (configs,
timestamps, Slack messages) have Go fuzz tests. If fuzzing finds a
failing input, keep the file it writes under `testdata/fuzz/` as a
regression seed.

## Rules for changes

- **Fail closed.** A check that is skipped or errors is a failure. Add a test
  for the failure case, not only the passing one.
- **Never touch real backups** beyond reading them, and never put secrets or
  row data in reports, logs or notifications.
- **Few dependencies.** Prefer the standard library; explain any new module in
  the PR.
- Update [docs/THREAT-MODEL.md](docs/THREAT-MODEL.md) when a change affects
  what Recoverproof can reach or what a report claims.

## Pull requests

- `main` is protected: all changes go through a pull request with passing CI,
  and commits must be signed.
- Keep PRs focused, and split them into small commits that each do one thing
  and build and pass tests on their own. PRs are merged with a merge commit,
  so every commit is kept.
- Write commit messages in the imperative ("Add SQLite source").
- Add a line to the `Unreleased` section of [CHANGELOG.md](CHANGELOG.md) for
  any change a user would notice.

By contributing you agree that your contribution is licensed under the
[MIT License](LICENSE), and to follow the [Code of Conduct](CODE_OF_CONDUCT.md).
