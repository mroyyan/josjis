#!/bin/sh
# JosJis installer. Downloads a release binary, verifies it, and runs `josjis setup`.
#
#   curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
#   less install.sh    # read it first
#   sudo sh install.sh [vX.Y.Z]
#
# Nothing is started. After this, create the administrator and enable the services
# as printed at the end. The panel is private (loopback only) unless you opt in:
#
#   sudo sh install.sh --public --domain panel.example.com [--email you@example.com]
#
# sets up the public mode as well (HTTPS with Let's Encrypt on the panel's own port; the name must
# already point to this server). Other options for it: --skip-dns-check, --public-ip ADDRESS.
# Read docs/public-mode.md first.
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

# Arguments: an optional version, then the options of the public mode, passed on to `josjis setup`.
TAG=""
PUBLIC=0
DOMAIN=""
n=$#
while [ "$n" -gt 0 ]; do
  a="$1"; shift; n=$((n - 1))
  case "$a" in
    v[0-9]*) [ -z "$TAG" ] || die "more than one version given"; TAG="$a" ;;
    --public) PUBLIC=1; set -- "$@" "$a" ;;
    --domain|--email|--public-ip)
      [ "$n" -gt 0 ] || die "$a needs a value"
      v="$1"; shift; n=$((n - 1))
      [ "$a" != "--domain" ] || DOMAIN="$v"
      set -- "$@" "$a" "$v" ;;
    --domain=*) DOMAIN="${a#--domain=}"; set -- "$@" "$a" ;;
    --email=*|--public-ip=*|--skip-dns-check) set -- "$@" "$a" ;;
    *) die "unknown argument '$a' (usage: sh install.sh [vX.Y.Z] [--public --domain NAME [--email ADDRESS]])" ;;
  esac
done
if [ "$PUBLIC" -eq 1 ]; then
  [ -n "$DOMAIN" ] || die "--public needs --domain NAME (a name that points to this server)"
elif [ $# -gt 0 ]; then
  die "$1 belongs to --public (see the top of this script)"
fi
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

# --- provenance begin (tools/test-install-provenance.sh runs this part with a fake gh)
# The build provenance is checked only when this machine's GitHub CLI can do it: `gh attestation`
# came with gh 2.49, and the check needs a signed-in gh. A gh that cannot is never a reason to refuse
# a download whose checksum is right; a check that runs and fails is.
provenance() {
  if ! command -v gh >/dev/null 2>&1; then
    echo "Note: install the GitHub CLI to also verify build provenance (gh attestation verify)."
    return 0
  fi
  if ! gh attestation verify --help >/dev/null 2>&1; then
    echo "Note: this GitHub CLI is too old to verify build provenance (gh 2.49 or newer can); skipped."
    return 0
  fi
  if ! gh auth status >/dev/null 2>&1; then
    echo "Note: sign in with 'gh auth login' to also verify build provenance; skipped."
    return 0
  fi
  if gh attestation verify "$1" --repo "$REPO" >/dev/null 2>&1; then
    echo "Build provenance OK"
  else
    die "build provenance verification failed"
  fi
}
# --- provenance end
provenance "$TMP/$NAME"

chmod 0755 "$TMP/$NAME"
"$TMP/$NAME" version >/dev/null || die "the downloaded binary does not run on this system"
"$TMP/$NAME" setup "$@"
