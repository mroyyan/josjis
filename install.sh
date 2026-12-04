#!/bin/sh
# JosJis installer. Downloads a release binary, verifies it, and runs `josjis setup`.
#
#   curl -fsSLO https://github.com/mroyyan/josjis/releases/latest/download/install.sh
#   less install.sh    # read it first
#   sudo sh install.sh [vX.Y.Z] [--access ssh|wireguard|tailscale|public]
#
# Nothing is started. After this, create the administrator and enable the services
# as printed at the end. The panel is private (loopback only) unless you opt in:
#
#   sudo sh install.sh --access public [--ip 15.232.145.55] [--email you@example.com]
#
# sets up the public mode as well: HTTPS with a Let's Encrypt certificate for the server's public
# IP address, on the panel's own port (a domain name can be set later, in Settings). On a terminal,
# without --access, a short menu asks. --access ssh (the default) keeps the panel private.
# Read docs/public-mode.md first. The private networks (--access wireguard [--client NAME],
# --access tailscale) are explained in docs/private-access.md; the panel stays unreachable from the
# internet in both.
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

# --- access begin (internal/installscript tests run this part)
# How the panel will be reached. One function per mode; a new mode is one more function and one
# more line in the `case` below. Arguments: an optional version, `--access MODE`, `--client NAME`
# (the first WireGuard device) and the options of the public mode. What is decided here is passed on
# to `josjis setup` as SETUP_MODE: public, wireguard, tailscale or nothing (ssh).
TAG=""
ACCESS=""
CLIENT=""
PUBLIC_OPTS=0
TTY="${JOSJIS_TTY:-/dev/tty}"
SETUP_MODE=""

# ssh: the panel stays private; `josjis setup` prints the tunnel instructions at the end.
access_ssh() { :; }

# public: the panel gets a certificate for the server's public IP address and listens on it.
access_public() { SETUP_MODE=public; }

# wireguard: a private network with the owner's devices; `josjis setup` makes the keys and the QR code.
access_wireguard() { SETUP_MODE=wireguard; }

# tailscale: the panel listens on the server's Tailscale address; `josjis setup` guides the sign-in.
access_tailscale() { SETUP_MODE=tailscale; }

# The questions are read from the terminal itself, because the script may be piped from curl.
access_prompt() {
  cat >&2 <<'MENU'

How do you want to reach the panel?

PRIVATE: nothing is open to the internet, only you can reach the panel.

  1) SSH tunnel (recommended if you are unsure)
     Nothing to install. You open a secure tunnel from your computer with one ssh command
     whenever you want to use the panel.

  2) WireGuard (private network)
     For you if you want to open the panel from your phone and laptop without typing a command.
     Installs the small WireGuard program from your system; you get a QR code to scan with the
     free WireGuard app.

  3) Tailscale (private network)
     For you if you already use Tailscale, or want the easiest sign-in. You need a free Tailscale
     account and the Tailscale program on this server (the installer shows how).

PUBLIC: anyone on the internet can see the sign-in page.

  4) Public address
     The panel is reachable from anywhere at https://SERVER-IP:PORT. You must open port 80 and the
     panel's port in your cloud firewall, and every account needs two-factor authentication.
     Read docs/public-mode.md first.

MENU
  tries=0
  while :; do
    printf 'Choose 1-4 [1]: ' >&2
    ans=""
    read -r ans <"$TTY" || ans=""
    case "$ans" in
      ""|1) ACCESS=ssh; return 0 ;;
      2) ACCESS=wireguard; return 0 ;;
      3) ACCESS=tailscale; return 0 ;;
      4) ACCESS=public; return 0 ;;
    esac
    tries=$((tries + 1))
    [ "$tries" -lt 3 ] || die "no valid choice after 3 tries. Run it again, or skip the menu with --access ssh|wireguard|tailscale|public"
    echo "Please type 1, 2, 3 or 4 (or press Enter for 1)." >&2
  done
}

n=$#
while [ "$n" -gt 0 ]; do
  a="$1"; shift; n=$((n - 1))
  case "$a" in
    v[0-9]*) [ -z "$TAG" ] || die "more than one version given"; TAG="$a" ;;
    --access)
      [ "$n" -gt 0 ] || die "--access needs a value"
      ACCESS="$1"; shift; n=$((n - 1)) ;;
    --access=*) ACCESS="${a#--access=}" ;;
    --client)
      [ "$n" -gt 0 ] || die "--client needs a value"
      CLIENT="$1"; shift; n=$((n - 1)) ;;
    --client=*) CLIENT="${a#--client=}" ;;
    --public) ACCESS=public ;;
    --ip|--public-ip|--email)
      [ "$n" -gt 0 ] || die "$a needs a value"
      v="$1"; shift; n=$((n - 1))
      PUBLIC_OPTS=1; set -- "$@" "$a" "$v" ;;
    --ip=*|--public-ip=*|--email=*|--allow-ip-lookup|--self-signed|--fallback-self-signed|--allow-stop-webserver)
      PUBLIC_OPTS=1; set -- "$@" "$a" ;;
    --domain|--domain=*) die "a domain name is set after the install: in Settings, or with 'sudo josjis public enable --domain NAME' (see docs/public-mode.md). The installer uses the server's public IP address." ;;
    *) die "unknown argument '$a' (usage: sh install.sh [vX.Y.Z] [--access ssh|wireguard|tailscale|public] [--client NAME] [--ip ADDRESS] [--email ADDRESS])" ;;
  esac
done
if [ -z "$ACCESS" ] && [ "$PUBLIC_OPTS" -eq 0 ] && [ -z "$CLIENT" ] && (: <"$TTY") 2>/dev/null; then
  access_prompt
fi
if [ -z "$ACCESS" ]; then
  if [ "$PUBLIC_OPTS" -eq 1 ]; then ACCESS=public
  elif [ -n "$CLIENT" ]; then ACCESS=wireguard
  else ACCESS=ssh; fi
fi
if [ -n "$CLIENT" ]; then
  [ "$ACCESS" = wireguard ] || die "--client NAME belongs to --access wireguard"
  case "$CLIENT" in
    *[!A-Za-z0-9_-]*|-*|"") die "a device name uses letters, digits, - and _ (for example: phone)" ;;
  esac
  [ "${#CLIENT}" -le 32 ] || die "a device name is at most 32 characters"
fi
case "$ACCESS" in
  public) access_public ;;
  ssh)
    [ "$PUBLIC_OPTS" -eq 0 ] || die "--ip, --email and the like belong to --access public"
    access_ssh ;;
  wireguard|tailscale)
    [ "$PUBLIC_OPTS" -eq 0 ] || die "--ip, --email and the like belong to --access public"
    "access_$ACCESS" ;;
  *) die "unknown access mode '$ACCESS' (ssh, wireguard, tailscale or public)" ;;
esac
# What is passed to `josjis setup`: --public and the options for the public mode, --access with the
# private network, or nothing (the SSH tunnel).
case "$SETUP_MODE" in
  public) set -- --public "$@" ;;
  wireguard) if [ -n "$CLIENT" ]; then set -- --access wireguard --client "$CLIENT"; else set -- --access wireguard; fi ;;
  tailscale) set -- --access tailscale ;;
  *) set -- ;;
esac
# --- access end
[ -n "$TAG" ] || TAG="$(latest)" || TAG=""
case "$TAG" in
  v[0-9]*) ;;
  *) die "could not find the latest release version: is the network up and github.com reachable? You can name a version yourself: sh install.sh vX.Y.Z" ;;
esac
case "$TAG" in *[!A-Za-z0-9._-]*) die "invalid version '$TAG'" ;; esac

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT INT TERM
NAME="josjis-linux-$ARCH"

echo "Installing Josjis $TAG ($ARCH)"
fetch "$BASE/download/$TAG/$NAME" "$TMP/$NAME" || die "could not download $NAME for $TAG: is $TAG a published release and is the network up? (https://github.com/$REPO/releases)"
fetch "$BASE/download/$TAG/SHA256SUMS" "$TMP/SHA256SUMS" || die "could not download SHA256SUMS for $TAG"

# The checksum file lists every binary; check only ours, and require exactly one match.
LINE="$(grep -E "^[0-9a-f]{64}  $NAME\$" "$TMP/SHA256SUMS" || true)"
[ "$(printf '%s\n' "$LINE" | grep -c .)" -eq 1 ] || die "no checksum for $NAME in SHA256SUMS"
(cd "$TMP" && printf '%s\n' "$LINE" | sha256sum -c - >/dev/null 2>&1) || die "checksum mismatch, refusing to install"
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
