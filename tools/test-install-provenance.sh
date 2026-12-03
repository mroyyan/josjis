#!/bin/sh
# Runs the provenance part of install.sh against fake `gh` programs and checks what it decides.
#   sh tools/test-install-provenance.sh
set -u
here="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM
fails=0

# The part of install.sh between its markers.
sed -n '/^# --- provenance begin/,/^# --- provenance end/p' "$here/install.sh" > "$tmp/prov.sh"
[ -s "$tmp/prov.sh" ] || { echo "FAIL: markers not found in install.sh"; exit 1; }

# run NAME EXPECTED-EXIT EXPECTED-TEXT  (the fake gh is in $tmp/bin/gh, written by the caller)
run() {
  name="$1"; want_rc="$2"; want_txt="$3"
  out="$(PATH="$tmp/bin" REPO=x/y /bin/sh -c '
    die() { echo "error: $*" >&2; exit 1; }
    . "$1"; provenance /dev/null' sh "$tmp/prov.sh" 2>&1)"; rc=$?
  if [ "$rc" = "$want_rc" ] && printf '%s' "$out" | grep -q "$want_txt"; then echo "ok   $name"
  else echo "FAIL $name: exit $rc (want $want_rc), output: $out"; fails=$((fails+1)); fi
}
fake() { mkdir -p "$tmp/bin"; printf '#!/bin/sh\n%s\n' "$1" > "$tmp/bin/gh"; chmod +x "$tmp/bin/gh"; }

rm -rf "$tmp/bin"; mkdir -p "$tmp/bin"
run "no gh installed"                      0 "install the GitHub CLI"
fake 'exit 1'
# an old gh answers every unknown subcommand with a failure
run "gh too old for attestation"           0 "too old"
fake 'case "$1 $2" in "attestation verify") exit 0;; "auth status") exit 1;; esac; exit 0'
run "gh new but not signed in"             0 "sign in"
fake 'case "$1 $2" in "attestation verify") exit 0;; "auth status") exit 0;; esac; exit 0'
run "gh new, signed in, verification ok"   0 "Build provenance OK"
fake 'case "$1 $2" in "attestation verify") [ "${3:-}" = "--help" ] && exit 0; exit 1;; "auth status") exit 0;; esac; exit 0'
run "gh new, signed in, verification FAILS" 1 "provenance verification failed"
[ "$fails" -eq 0 ] && echo "all provenance cases passed" || { echo "$fails case(s) failed"; exit 1; }
