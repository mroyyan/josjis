#!/bin/sh
# JosJis installer. Downloads a release binary, verifies it, and runs `josjis setup`.
#
#   curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
#   less install.sh    # read it first
#   sudo sh install.sh [vX.Y.Z]
#
# Nothing is started. After this, create the administrator and enable the services
# as printed at the end.
set -eu

REPO="mroyyan/josjis"
# JOSJIS_BASE lets you install from a mirror or a local copy of a release
# (same layout as GitHub: BASE/download/TAG/FILE). Checksums are still required.
BASE="${JOSJIS_BASE:-https://github.com/$REPO/releases}"

die() { echo "error: $*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required"; }

[ "$(id -u)" -eq 0 ] || die "run as root (sudo sh install.sh)"
[ "$(uname -s)" = "Linux" ] || die "Linux only"
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported CPU: $(uname -m)" ;;
esac
need sha256sum
if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https' --tlsv1.2 -o "$2" "$1"; }
  latest() { curl -fsSLI --proto '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' "$BASE/latest" | sed 's#.*/##'; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q --https-only -O "$2" "$1"; }
  latest() { wget -q --https-only --server-response --spider "$BASE/latest" 2>&1 | sed -n 's#.*[Ll]ocation: .*/tag/##p' | tail -n 1 | tr -d '\r'; }
else
  die "curl or wget is required"
fi

TAG="${1:-}"
[ -n "$TAG" ] || TAG="$(latest)"
case "$TAG" in
  v[0-9]*) ;;
  *) die "could not determine a release version (got '$TAG')" ;;
esac
case "$TAG" in *[!A-Za-z0-9._-]*) die "invalid version '$TAG'" ;; esac

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT INT TERM
NAME="josjis-linux-$ARCH"

echo "Installing Josjis $TAG ($ARCH)"
fetch "$BASE/download/$TAG/$NAME" "$TMP/$NAME"
fetch "$BASE/download/$TAG/SHA256SUMS" "$TMP/SHA256SUMS"

# The checksum file lists every binary; check only ours, and require exactly one match.
LINE="$(grep -E "^[0-9a-f]{64}  $NAME\$" "$TMP/SHA256SUMS" || true)"
[ "$(printf '%s\n' "$LINE" | grep -c .)" -eq 1 ] || die "no checksum for $NAME in SHA256SUMS"
(cd "$TMP" && printf '%s\n' "$LINE" | sha256sum -c - >/dev/null) || die "checksum mismatch, refusing to install"
echo "Checksum OK"

if command -v gh >/dev/null 2>&1; then
  gh attestation verify "$TMP/$NAME" --repo "$REPO" >/dev/null 2>&1 \
    && echo "Build provenance OK" \
    || die "build provenance verification failed"
else
  echo "Note: install the GitHub CLI to also verify build provenance (gh attestation verify)."
fi

chmod 0755 "$TMP/$NAME"
"$TMP/$NAME" version >/dev/null || die "the downloaded binary does not run on this system"
"$TMP/$NAME" setup
