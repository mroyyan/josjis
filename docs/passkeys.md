# Passkeys

A passkey (WebAuthn) is a key pair kept by your device, a security key, a phone or a password manager. The panel stores only the public key. A passkey is checked with a PIN, fingerprint or face on your device ("user verification"), and it only answers to the address of the panel, so a look-alike site cannot use it.

Passkeys are an addition. The authenticator app (TOTP) and the recovery codes stay on every account, and they are the way back in if a device is lost.

## What you can do

- **Register up to five passkeys** on the Account page. Each has a name you choose.
- **Use a passkey instead of the authenticator code.** Sign in with the password as before; the second step then offers "Use a passkey". The passkey must have verified the user (PIN, biometric).
- **Optional, per user: sign in with a passkey alone.** When turned on, the sign-in page has "Sign in with a passkey". The passkey replaces the password and the code at once, because it proves possession of the device and the user verification on it. This is off until you turn it on, and it is only offered to passkeys that can be found by the browser without a user name (discoverable credentials; most phones, laptops and recent security keys qualify).

**Synced passkeys.** The panel records whether a passkey is backup eligible ("synced": the platform or password manager copies it to your other devices). The Account page marks such passkeys. When you turn passwordless sign-in on while you have a synced passkey, the dialog warns you in plain words: a synced passkey is only as safe as the account that syncs it, so anyone who gets into that cloud account can sign in as you without a password or code; a passkey that stays on one device (a hardware security key) is safer for this. An administrator can switch on **Refuse synced passkeys for passwordless sign-in** (Account page, passkeys card; off by default, audit entry `account.passkey.policy`). It is enforced in two places: turning passwordless sign-in on is refused (409) when every passkey of the account is synced, and the sign-in with a discoverable passkey refuses a synced credential (an uncounted refusal, with the reason in the audit log). A synced passkey still works as the second step after the password. Turning the policy on does not switch anyone's setting off; an account whose only passkeys are synced simply signs in with the password again.

Not built: a panel-wide policy that requires passkeys or two-factor settings. The panel has no such policy setting today (two-factor is simply always required, see [security.md](security.md)), so there was nothing to hook into.

## Adding and removing

Adding a passkey, removing one, and turning passwordless sign-in on all need a fresh proof:

1. a confirmation of the authenticator code within the last 5 minutes (the same "fresh 2FA" as other sensitive actions), and
2. the account password, typed again.

A wrong password counts as a failure towards the lock, like a wrong code at re-confirmation. Turning passwordless sign-in off needs only the session, because it only makes the account stricter. Removing the last passkey turns passwordless sign-in off. An administrator's "Reset sign-in" for a user also removes all their passkeys and turns the setting off.

A session that signed in with a passkey has not shown the authenticator code, so sensitive actions still ask for it (fresh 2FA works as before).

## Which address works

A passkey is bound to a *relying party id*, the host name of the panel, and to the full origin (scheme, host, port). Browsers refuse a bare IP address, and refuse passkeys on plain HTTP except at `localhost`. Therefore:

- Over the SSH tunnel, open `http://localhost:PORT`, not `http://127.0.0.1:PORT` (PORT is the one the installer printed, also in `/etc/josjis/panel.env`). Passkeys registered at `localhost` work only there.
- On a domain, the panel must be served over HTTPS (`--tls-cert`/`--tls-key`), or sit behind an HTTPS proxy.

The panel never trusts a request to say where it is. The origin and id come from its own configuration:

- With `--public-origin https://panel.example.com` the origin is exactly that (the host is added to the allowed hosts automatically). Requests for passkeys that arrive under another host are refused with a message naming the right address. Use this behind a proxy that ends TLS, where the panel itself speaks HTTP.
- Without it, the host is the `Host` header of the request, which the panel has already matched against the exact list it was started with (`--listen`, `localhost`, `--allow-host`), and the scheme is `https` if the panel serves TLS itself and `http` otherwise. A host that is an IP address, or plain HTTP on a name other than `localhost`, is refused.

A passkey records the id it was made for. At sign-in only the passkeys made for the current address are offered; the Account page marks the others "for another address".

## What the panel checks

Implemented in `internal/webauthn`, standard library only (no WebAuthn dependency: the panel is one static binary and asks for a small subset).

Registration:

- the challenge was issued by the panel for this session, is used once and is under two minutes old;
- `clientDataJSON` has type `webauthn.create`, the exact expected origin, and is not from a cross-origin frame;
- the relying party id hash in the authenticator data matches, user presence and **user verification** flags are set;
- attestation format is `none` (the panel asks for none and refuses any other: it does not care who made the device);
- the key is ES256 (P-256, COSE -7) or EdDSA (Ed25519, COSE -8), well formed, and a P-256 point is checked to be on the curve;
- the credential id is unique across the panel (a database constraint), and the account has fewer than five.

Sign-in:

- the challenge is unknown, used, expired or bound to another session: refused. A challenge is taken (removed) before anything else is looked at, so it can never be tried twice, whether the answer is right or wrong;
- type `webauthn.get`, exact origin, relying party id hash, user presence **and user verification** flags;
- the credential belongs to the user in the pending session (or, for passwordless sign-in, identifies the user, who must have the setting on, not be disabled or locked, and whose stored user handle must match the one the authenticator returns);
- the signature over `authenticatorData || SHA-256(clientDataJSON)` verifies with the stored key, with the algorithm stored at registration (no algorithm switching);
- the **sign counter**: if either the stored or the new value is non-zero, the new one must be higher. An authenticator that always reports 0 (many synced passkeys) is accepted. For a passkey that is **not synced**, a lower or equal counter is refused and noted in the audit log as a possible copied key. For a **synced** passkey several authenticators misreport the counter, so it is accepted, the stored value never moves backwards, and the sign-in writes `account.passkey.counter` to the audit log; the passkey is not removed automatically (that would let anyone lock you out), so remove it yourself if you suspect a copy. The new counter is stored with a compare-and-set, so two requests carrying the same answer cannot both pass.

Challenges are kept in memory. A restart only means a person starts the touch over.

## Limits and lockout

Passkey steps use the same rules as the authenticator code:

- the same per-address and per-account rate limits;
- a wrong passkey answer at the second step is a failed second factor: it adds to the account's failure count, locks it after five failures with a growing delay (up to an hour) and ends the half-finished sign-in at the fifth;
- a locked account refuses a right passkey, as it refuses a right code;
- passwordless sign-in is checked against the user the credential belongs to. A refusal that happens before the signature is examined (setting off, wrong user handle, account already locked) does not add to the count, so a stranger who knows a credential id cannot lock the account with requests that never proved anything; a bad signature, origin, user verification or counter does count;
- audit entries: `login` with `passkey` or `passkey-passwordless` (ok or denied, with the reason in the detail), `account.passkey.add`, `account.passkey.delete`, `account.passkey.login`.

## API

See [api.md](api.md). Registration and sign-in are two-step: an `options` call returns what the browser needs (including the challenge), and the second call carries the browser's answer. Everything is base64url.

## Trying it

Chrome and Edge have a virtual authenticator (DevTools, More tools, WebAuthn) that can stand in for a device while you try the pages at `http://localhost:PORT`. The unit tests use a software authenticator instead (`internal/webauthn/webauthntest`); a real device has not been tested in a browser by the author of this feature, so try one before you rely on it.

## Not covered

- Attestation (proving the make and model of a key), other algorithms (RS256), the `packed`, `tpm` and similar formats, and extensions.
- Resident-key-only policies: registration asks for a discoverable key when the device can ("preferred"). Passwordless sign-in works only with such keys.
- Per-passkey renaming; remove and add again.
- A panel-wide requirement to use passkeys.

**The synced flag is the authenticator's own word.** Whether a passkey counts as "synced" is read from its backup-eligible (BE) flag when it is added; the panel cannot check it any other way, so an authenticator that lies at registration is believed (a hostile authenticator could call itself device-bound, which only makes the panel stricter about its counter, or synced, which the policy then refuses for passwordless sign-in). The flag cannot change afterwards (WebAuthn): an assertion whose BE flag differs from the stored one is refused and counted as a failed attempt, and the counter rule uses the stored classification only. Before this was fixed a device-bound credential could set BE=1 to switch off clone detection. Turning off "Refuse synced passkeys" needs a fresh second factor.
