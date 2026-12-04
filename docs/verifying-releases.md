# Verifying a release

Every release has the same four files: `josjis-linux-amd64`, `josjis-linux-arm64`, `SHA256SUMS` and `install.sh`. Check what you downloaded before you run it.

## 1. Checksum (always)

```sh
V=v0.14.2
curl -fsSLO https://github.com/mroyyan/josjis/releases/download/$V/josjis-linux-amd64
curl -fsSLO https://github.com/mroyyan/josjis/releases/download/$V/SHA256SUMS
grep ' josjis-linux-amd64$' SHA256SUMS | sha256sum -c -
```

This catches a damaged or swapped download. It does not prove who built the file, because `SHA256SUMS` comes from the same place.

## 2. Build provenance (releases from v0.25.0)

Releases are built by the release workflow on GitHub, which signs an attestation that ties each file to the exact commit and workflow that produced it.

```sh
gh attestation verify josjis-linux-amd64 --repo mroyyan/josjis
```

A pass means the file was built by this repository's workflow from the tagged commit, not uploaded by hand. `install.sh` runs this check for you when `gh` is installed, and refuses to continue if it fails.

## 3. Read the installer

```sh
curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
less install.sh
```

It is short. It only accepts https, requires a checksum, test-runs the binary, and then runs `josjis setup`, which installs files and units and starts nothing.

## Updates

The panel's own updater applies the same rule: it downloads over https, compares the file with the release's `SHA256SUMS` (exactly one matching line is required), starts the new program once in a sandbox, and only then replaces the old one, which stays available for `josjis rollback`. It does not check build provenance yet; verify a release by hand if you need that. The download is made by an unprivileged user in a folder that user owns, so the program is hashed and copied in one pass into a folder only root can write (`/var/www/.josjis-verified`), and only that copy is test-started, run as root for `setup --refresh-units`, and installed: the downloader cannot swap the file between the check and its use.

**Future step: release signing.** The checksum list comes from the same place as the program, so anyone who can publish to the release (or the account that does) controls both, and the updater runs the result as root. The next step is a signature the updater checks against a public key built into the running program (for example a minisign or Sigstore signature made in the release workflow, with the key kept off the release page). It is not implemented; until then the updater trusts the release page over https, and a careful operator verifies the attestation (section 2) by hand.

## Reproducing the build

Release binaries are built with `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"` using the Go version in `go.mod`. Two builds on one machine give identical bytes. A build on a different machine has not been compared with the release yet, so a difference there is not by itself a sign of tampering.
