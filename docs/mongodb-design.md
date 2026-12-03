# MongoDB

> Status: built, **not tested on a real system**. Everything below is covered by unit tests with a fake system (`internal/actions/mongodb_test.go`); no MongoDB was installed, started, backed up or restored on a server while it was written. Test it on a throwaway Debian 13 amd64 and an Ubuntu 24.04 arm64 server before relying on it (see "What still has to be checked").

MongoDB is not packaged by Debian or Ubuntu, so it is the second component (after extra PHP versions from Sury) that needs a third-party repository. It follows the same rules: an explicit step an administrator confirms with a fresh code, a signing key built into the program, trust for that one source only, a low priority.

## What the vendor supports (researched 2026-12-03)

Sources:

- Supported platforms: https://www.mongodb.com/docs/community-platform-support/ (Markdown copy: `.../community-platform-support.md`)
- Installation on Linux (APT steps for Debian and Ubuntu): https://www.mongodb.com/docs/manual/administration/install-community-linux/ (Markdown copy with `?tabs=ubuntu24`)
- Configuration file options (journal, WiredTiger cache, unix socket, JavaScript): https://www.mongodb.com/docs/manual/reference/configuration-options/
- The repository itself: https://repo.mongodb.org/apt/debian/dists/ and https://repo.mongodb.org/apt/ubuntu/dists/
- The signing key: https://pgp.mongodb.com/server-9.asc

**Current community server: 9.0** (the documentation marks 9.0 as current and 9.1 as upcoming; the 9.0 repository for trixie held `mongodb-org-server` 9.0.1 when this was checked, the documentation's examples show 9.0.4). 8.0 and 7.0 are still listed; 6.0 reached end of life on 2025-07-31.

Supported platforms for 9.x, from the vendor's table, checked against the repository's package lists:

| Release | amd64 | arm64 | Josjis |
|---|---|---|---|
| Debian 13 (trixie) | yes (9.x only; 8.x and 7.x are **not** supported on Debian 13) | **no** | amd64 only |
| Debian 12 (bookworm) | yes (9.x, 8.x, 7.x) | **no** | amd64 only |
| Ubuntu 24.04 (noble) | yes (9.x, 8.x) | yes (9.x, 8.x) | amd64 and arm64 |
| Ubuntu 22.04, 26.04 | yes | yes | not a Josjis release |

Debian on arm64: the platform table lists Debian only for x86_64. The repository does publish `binary-arm64` lists for trixie, but they hold only `mongodb-mongosh`, `mongodb-atlas-cli` and related tools: no `mongodb-org-server`. Josjis therefore refuses Debian on arm64 with a plain message ("MongoDB publishes its 9.0 server for this release only on amd64, not on arm64. Ubuntu 24.04 has it for arm64") instead of writing a repository line that cannot install the server. Any release that is not in the table is refused the same way, before anything is written.

The vendor's own instructions write the line without `arch=` for Debian and with `arch=amd64,arm64` for Ubuntu. Josjis writes only the machine's own architecture.

### How the repository is signed

- Key: **"MongoDB 9 Release Signing Key <packaging@mongodb.com>"**, RSA 4096, created 2026-03-20, no expiry, one encryption subkey.
- Fingerprint: **B3B4 2B6C 39E5 CDDE C0A2 7E3C F366 D55B 602E 502D** (long key id F366D55B602E502D).
- Published at https://pgp.mongodb.com/server-9.asc. One key for the whole 9.x series (the older series have their own keys, for example `server-8.0.asc`, fingerprint 4B07 52C1 BCA2 38C0 B4EE 14DC 41DE 058A 4E7D CA05).
- Checked while writing this: the key fetched from pgp.mongodb.com is byte-for-byte the same key (same fingerprint) as the copy on keyserver.ubuntu.com, and it verifies the `InRelease` signatures of `debian/dists/trixie/mongodb-org/9.0`, `debian/dists/bookworm/mongodb-org/9.0` and `ubuntu/dists/noble/mongodb-org/9.0` ("Good signature from MongoDB 9 Release Signing Key").

## What is pinned and what is not

**Pinned (compiled in):**

- The key file itself, dearmored: `internal/actions/keys/mongodb-server-9.gpg` (SHA-256 `8930ec715acb4ad06d5340da370ca0652e8a0d35204f67483c94c03b8ed52701`). A test fails if the file changes.
- The fingerprint, `mongoKeyFingerprint` in `internal/actions/mongorepo.go`. Before installing the key the agent parses the file itself (a small OpenPGP packet reader, `pgpkey.go`) and refuses unless it holds exactly one primary key with that fingerprint, so a second key slipped into the file is refused too. The parser is checked against Sury's key, whose fingerprint is known from Debian.
- The series (`9.0`), the repository URL, and the table of releases and architectures.

Nothing is downloaded and trusted at run time: the agent never fetches a key. There is no TODO-PIN guard because the key could be fetched and cross-checked while writing this. **The lead should still compare the fingerprint above with a source of their own** (for example `curl -fsSL https://pgp.mongodb.com/server-9.asc | gpg --show-keys`, and the MongoDB security page or a second keyserver) before release. Moving to MongoDB 10 means a new key and a code change, on purpose.

## The steps

1. **Components, MongoDB, Install.** The agent first checks the release and the machine (table above) and refuses with the reason. Without the repository, it answers "Add the MongoDB repository first", and the page shows a dialog that says what the repository is, who runs it, the fingerprint, and that MongoDB is heavy. The setup wizard asks the same question before it adds the repository.
2. **`repo.mongodb.enable`** (admin, fresh code, a job): writes `/usr/share/keyrings/josjis-mongodb-9.gpg` (the built-in key), `/etc/apt/preferences.d/josjis-mongodb` (priority 100 for everything from `repo.mongodb.org`: installed only when asked for, never replacing a system package) and `/etc/apt/sources.list.d/josjis-mongodb.list`:
   `deb [arch=amd64 signed-by=/usr/share/keyrings/josjis-mongodb-9.gpg] https://repo.mongodb.org/apt/debian trixie/mongodb-org/9.0 main`
   then `apt-get update`; if apt cannot read or verify the lists, everything is removed again. `repo.mongodb.disable` removes the three files.
3. **The memory check.** MongoDB's estimate is its WiredTiger cache plus 180 MB (about 450 MB on the tiny and small profiles). Under the existing rule (installed components plus this one must fit in the RAM less 130 MB) it is refused on a 512 MB server unless forced. Auto-heal does not restart it: on a small server the usual reason it stops is the out-of-memory killer.
4. **Install** `mongodb-org-server`, `mongodb-mongosh` and `mongodb-database-tools` (not the `mongodb-org` meta package, which also pulls `mongos`, not needed on one server).
5. **Setup** (part of the install, also safe to run again):
   - The whole configuration, written by Josjis to `/etc/josjis-mongodb/mongod.conf` (the package's `/etc/mongod.conf` is not used; a file there that Josjis did not write is never overwritten). A closed set of settings: `bindIp: 127.0.0.1`, `ipv6: false`, a unix socket in `/run/mongodb` with mode 0700, `authorization: enabled`, `javascriptEnabled: false` (no `$where`, `mapReduce`, `$function`), the WiredTiger cache from the tuning profile (tiny 0.26 GB, the minimum MongoDB accepts; small RAM/6 up to 512 MB; medium RAM/4 up to 2 GB; large 35%), and the journal written every 100 ms (`storage.journal.commitIntervalMs: 100`; the journal is always on since MongoDB 6.1, which removed `storage.journal.enabled`, so that option must not be written: mongod would not start).
   - A systemd drop-in, `/etc/systemd/system/mongod.service.d/99-josjis.conf`: the configuration file above, `NoNewPrivileges`, no capabilities, `ProtectSystem=strict` with only `/var/lib/mongodb` and `/var/log/mongodb` writable, private `/tmp` and devices, kernel and control group protections, `RestrictAddressFamilies`, and `IPAddressDeny=any` with `IPAddressAllow=localhost`: even a changed configuration cannot make mongod reachable from another machine. Left out because they may not be compatible with mongod: `MemoryDenyWriteExecute` (its JavaScript engine) and a system call filter.
   - **The first user without a window.** MongoDB lets the first user be created by any local client while it has no users (the "localhost exception"). Josjis starts mongod first with `IPAddressAllow` left out, so not even 127.0.0.1 is reachable, and creates `josjis-admin` (role `root`) over the unix socket, which only the `mongodb` user can open, from a unit running as `mongodb`. Only then is the loopback address opened and mongod restarted. If the user cannot be made (a data folder from an earlier installation that already has users), setup stops with MongoDB still closed to the network.
   - Finally the agent checks that the admin login works over 127.0.0.1 and that a client without a login is refused; if it is not, MongoDB is stopped.
6. **Settings** (Components, MongoDB, Settings): the recommended configuration for this server, applied through `tune.apply` with a restart; if mongod does not come back with the admin login working, the previous file is restored.

## Databases

`db.create` with engine `mongodb` makes a user of the same name in that database with `readWrite` and `dbAdmin` on it and nothing else, with a random 24-character password that is shown once and stored nowhere (like PostgreSQL and MariaDB). `db.password` sets a new one, `db.drop` (typed confirmation) removes the database's users and drops it, `db.list` shows the size on disk. `local`, `config` and `admin` are reserved. The connection string the Databases page shows is `mongodb://shop:PASSWORD@127.0.0.1:27017/shop?authSource=shop`.

MongoDB databases are refused by everything written for SQL: the SQL loader, Adminer (not offered on the page) and staging copies.

## Backups and restores

- **Backup**: `mongodump --db=<name> --archive` to standard output, compressed and encrypted into the usual format: `db-mongodb-<name>-<stamp>.archive.gz.jjbk`. It reads as the admin.
- **Restore**: the whole file is verified first, as for every restore. Then a throwaway user (`jjimp_…`) with only `readWrite` and `dbAdmin` on that database runs `mongorestore --archive --drop --stopOnError --nsInclude=<name>.*`: a forged archive can neither sign in as the admin nor touch another database. The user is dropped afterwards. An archive is only ever given to mongorestore, and SQL never is.

## How passwords travel

Never on a command line. Every client runs in a throwaway `systemd-run` unit with a dynamic user, no capabilities, a read-only system, no view of `/var/www` or of the agent's and panel's folders, and only the loopback address (the bootstrap unit runs as `mongodb` with only unix sockets). `mongosh` gets its script with `--eval` (fixed text; database names are validated identifiers and are quoted as JSON on top) and passwords as environment variables from root-only files that systemd reads (`/var/lib/josjis-agent/mongodb-admin.env`, and a one-off file per new password, removed afterwards). `mongodump` and `mongorestore` get the password in a YAML `--config` file passed as a systemd credential (`LoadCredential`), which only that unit can read.

## What still has to be checked on a real system

- That `mongosh --nodb --eval` with `connect()` and `process.env` works as written in mongosh 2.x, and that `HOME=/tmp` with a private `/tmp` is enough for it.
- That `IPAddressDeny=any` without `IPAddressAllow` really keeps 127.0.0.1 closed during the bootstrap, and that the localhost exception works over the unix socket.
- That mongod starts under the drop-in (in particular `ProtectClock`, `ProtectKernelTunables` and `RestrictNamespaces`, and the transparent huge pages warning MongoDB 8+ prints).
- `LoadCredential` with `--unit` and `DynamicUser` (systemd 252 on Debian 12, 257 on Debian 13, 255 on Ubuntu 24.04) and the credential path `/run/credentials/<unit>.service/mongo`.
- A backup and a restore of a real database, and a restore of a database with indexes and validators (`dbAdmin` is expected to be enough).
- The memory estimate against a measured idle mongod on a 1 GB and a 2 GB server.
