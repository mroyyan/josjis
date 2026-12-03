# End-to-end tests (opt-in)

Browser and API tests that sign in to a running panel. They are not part of `make test` and never run in CI unless you start the `e2e` workflow. Node 20+, no dependencies; the browser tests need `google-chrome` on the PATH (set `JJ_E2E_CHROME` for another binary) and talk to it over the Chrome DevTools Protocol.

## Settings (environment variables)

| Variable | Meaning |
|---|---|
| `PANEL_URL` | Where the panel is. Default `http://127.0.0.1:8888`. |
| `JJ_USER` | Administrator user name. |
| `JJ_PASSWORD` | Its password. |
| `JJ_TOTP_SECRET` | The base32 key of its authenticator (the `key:` that `init-admin` printed). |
| `JJ_E2E_ALLOW_REMOTE` | Set to `1` to run against an address that is not loopback. Without it the tests refuse. |
| `JJ_E2E_OUT` | Where screenshots go. Default `tools/e2e/out` (ignored by git). |
| `JJ_E2E_NO_SANDBOX` | `1` adds `--no-sandbox` to Chrome (done automatically when running as root). |
| `JJ_E2E_DEBUG` | `1` prints which TOTP step is used (never the code). |

The password and the secret are never printed. They only go to the panel and, for the passkey test, into the page that signs in.

```sh
export JJ_USER=owner JJ_PASSWORD=... JJ_TOTP_SECRET=...
make e2e                              # everything
node tools/e2e/run.mjs api            # no browser
node tools/e2e/run.mjs dialogs mobile
```

**Use a test panel.** The tests sign in, add and remove one passkey of that account, and open (and cancel) confirmation dialogs. They never confirm a deletion. Still, point them at a development or throwaway panel, not at one you care about: they also sign in many times and the panel counts that.

## The tests

* `api.mjs` signs in over the API (password, then code), checks the session is bound to the User-Agent and needs the CSRF token, that pages load and that sign-out ends the session. No browser.
* `passkey.mjs` turns on a WebAuthn virtual authenticator (`WebAuthn.addVirtualAuthenticator`: ctap2, internal, resident key, user verification), registers a passkey, signs in with password + passkey and with the passkey alone through the real sign-in page, and removes the passkey again (and turns passwordless sign-in back to what it was). A `127.0.0.1` URL is changed to `localhost`, because browsers refuse passkeys on an IP address.
* `dialogs.mjs` opens every confirmation it can find (monitor delete, component remove, PHP extension remove, sign out other sessions, site remove with typed name, staging push with typed name), checks the title, the typed-text rule and the danger button, and cancels. Dialogs whose data does not exist on the panel are skipped and listed as `skip`.
* `mobile.mjs` loads every main page (and the pages of the first site) at 375x800 and checks `scrollWidth == clientWidth`, with a screenshot of each.

`lib.mjs` has the shared parts: the loopback guard, TOTP, an API client, and a small WebSocket + DevTools client.

## How sign-in works here

The session is bound to the User-Agent, so the API client and the browser use the same one (`Network.setUserAgentOverride`), and the session cookie from the API sign-in is put into the browser (`Network.setCookie`); the browser itself never types the password except in the passkey test.

The panel refuses an authenticator code at or before the last one it accepted, and limits sign-in calls to about six a minute per user. So the helper remembers the last step it used (a small file in the temporary directory, shared by the test processes) and waits for the next 30 second window when none is left, and retries after `Retry-After`. A run can therefore pause for up to half a minute. Do not run two test runs at the same time against one account, and do not sign in by hand with the same account while they run.

## Without a terminal: creating the administrator

`josjis init-admin` only reads a password from a terminal. `init-admin.py` gives it a pseudo-terminal, types `$JJ_PASSWORD` at the two prompts and appends `JJ_TOTP_SECRET=...` to a file (in GitHub Actions the `$GITHUB_ENV` file), so the secret is not printed. For test machines only.

```sh
JJ_PASSWORD=... python3 tools/e2e/init-admin.py --josjis ./josjis --data ./.dev-data --user owner --env-file ./.e2e-env
```

The `e2e` workflow (started by hand) uses it: it installs the released binary with `install.sh`, creates `ci-admin`, starts the services and runs `api.mjs`, and with the `browser` input also the three browser tests.
