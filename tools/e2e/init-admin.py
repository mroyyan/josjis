#!/usr/bin/env python3
"""Creates the first administrator non-interactively.

`josjis init-admin` refuses to read a password unless stdin is a terminal (on
purpose: passwords are never taken from arguments, files or pipes). This helper
gives it a pseudo-terminal, types the password from $JJ_PASSWORD at the two
prompts, and writes the authenticator secret to a file instead of the log.

  JJ_PASSWORD=... python3 tools/e2e/init-admin.py --josjis ./josjis \
      --data /var/lib/josjis --user ci-admin --env-file "$GITHUB_ENV"

The env file receives a line JJ_TOTP_SECRET=<base32> (in GitHub Actions, the
file named by $GITHUB_ENV, so later steps see it). The secret and the password are never printed.
For a test machine only: do not use it on a real server.
"""
import argparse
import os
import pty
import re
import select
import sys
import time


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--josjis', default='josjis')
    ap.add_argument('--data', required=True)
    ap.add_argument('--user', default='owner')
    ap.add_argument('--env-file', required=True)
    ap.add_argument('--run-as', default='', help='run as this system user (needs sudo)')
    a = ap.parse_args()
    password = os.environ.get('JJ_PASSWORD', '')
    if len(password) < 12:
        sys.exit('init-admin.py: set JJ_PASSWORD (at least 12 characters)')

    cmd = [a.josjis, 'init-admin', '--data', a.data, '--user', a.user]
    if a.run_as:
        cmd = ['sudo', '-u', a.run_as] + cmd
    pid, fd = pty.fork()
    if pid == 0:
        os.execvp(cmd[0], cmd)
    out = b''
    sent = 0
    deadline = time.time() + 60
    while time.time() < deadline:
        r, _, _ = select.select([fd], [], [], 1)
        if not r:
            continue
        try:
            chunk = os.read(fd, 4096)
        except OSError:
            break
        if not chunk:
            break
        out += chunk
        # One prompt per password; count them so a prompt is answered once.
        want = len(re.findall(rb'(?:Password[^:\n]*|Repeat password):', out))
        while sent < want:
            os.write(fd, password.encode() + b'\n')
            sent += 1
    _, status = os.waitpid(pid, 0)
    text = out.decode('utf-8', 'replace')
    if os.waitstatus_to_exitcode(status) != 0:
        # Show the program's own message, with the password removed.
        sys.exit('init-admin.py: josjis init-admin failed:\n' + text.replace(password, '***')[-600:])
    m = re.search(r'key:\s*([A-Z2-7]{16,})', text)
    if not m:
        sys.exit('init-admin.py: no authenticator key in the output')
    with open(a.env_file, 'a') as f:
        f.write('JJ_TOTP_SECRET=%s\n' % m.group(1))
    print('administrator %s created; the authenticator secret was written to %s' % (a.user, a.env_file))


if __name__ == '__main__':
    main()
