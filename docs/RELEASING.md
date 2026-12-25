# Releasing

Versions follow [Semantic Versioning](https://semver.org/). Before 1.0.0, a
minor version (0.x.0) may change the config or report format; a patch
version (0.x.y) only fixes bugs.

## Steps

1. On a branch, move the `Unreleased` entries in `CHANGELOG.md` under a new
   `## [X.Y.Z] - YYYY-MM-DD` heading, update the compare links at the
   bottom, and merge the pull request into `main`.
2. Update your local `main`, then create a **signed** tag on it and push it:

   ```sh
   git switch main && git pull --ff-only
   git tag -s vX.Y.Z -m "vX.Y.Z"
   git push origin vX.Y.Z
   ```

3. The [release workflow](../.github/workflows/release.yml) then:
   - refuses the tag if its commit is not on `main`, or if `CHANGELOG.md`
     has no entry for the version,
   - runs the tests,
   - builds archives for Linux, macOS and Windows (amd64 and arm64) and a
     `SHA256SUMS` file,
   - records GitHub build provenance for every archive, and attaches the
     signed bundle as `recoverproof_X.Y.Z_provenance.sigstore.json`,
   - publishes the GitHub Release with the changelog entry as its notes.

4. Check the release page, and verify one archive:

   ```sh
   gh attestation verify recoverproof_X.Y.Z_linux_amd64.tar.gz --repo sithija-jayasinghe/recoverproof
   ```

## Rules

- Version tags (`v*`) are protected: only a maintainer can create them, and
  they cannot be moved or deleted. A bad release is fixed with a new patch
  version, never by moving a tag.
- CI and the release workflow test against a pinned Litestream and a pinned
  S3 server, VersityGW (versions and SHA-256 in
  [`scripts/install-litestream.sh`](../scripts/install-litestream.sh) and
  [`scripts/install-s3-server.sh`](../scripts/install-s3-server.sh)).
  Dependabot cannot update them, so the
  [Pinned test programs](../.github/workflows/litestream-version.yml)
  workflow runs every Monday and fails when a newer one is released. To
  update, take the new version and the checksum of
  `litestream-<version>-linux-x86_64.tar.gz` or
  `versitygw_v<version>_Linux_x86_64.tar.gz` from the release's
  `checksums.txt`, change both lines in the script, and open a pull
  request; CI then runs the real end-to-end test against it. GitHub turns
  scheduled workflows off after 60 days without activity in the
  repository; if that happens, turn it back on in the Actions tab.
- To try the build locally: `make dist VERSION=vX.Y.Z` (output in `dist/`).
