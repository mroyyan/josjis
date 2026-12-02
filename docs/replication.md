# PostgreSQL replication

One PostgreSQL **primary** feeds one read-only **replica** on another server, using PostgreSQL's own streaming replication. Nothing switches by itself: you promote the replica yourself. The design and what is left for later are in [ha-design.md](ha-design.md).

Replication is not a backup. A dropped table is dropped on the replica a moment later. Keep the [encrypted backups](features.md) as well.

## What you need

* Two servers on a **private network** (replication refuses public addresses), each with PostgreSQL installed from the Components page, and the second one added as a managed server ([multi-server.md](multi-server.md)).
* The replica must be **empty**: no databases of its own. The setup refuses otherwise, because the copy replaces its data.
* The primary's address must be reachable from the replica on port 5432.

## Set it up

From the panel's server, signed in with `josjis login`:

```sh
josjis servers                       # the names of your servers
josjis replication setup --primary local --replica db2 \
  --primary-addr 10.0.0.2 --replica-addr 10.0.0.3
josjis servers select db2 && josjis replication   # on the replica: role, receiver, backlog
```

Setup asks for a fresh authenticator code and follows the task to the end. In the API it is `POST /api/v1/replication` ([api.md](api.md)).

On the **primary** it:

1. writes `conf.d/98-josjis-replication.conf` (`wal_level = replica`, sender and slot limits, `listen_addresses` = localhost plus the primary's private address);
2. adds one line to `pg_hba.conf`, inside a marked block: `hostssl replication josjis_repl <replica>/32 scram-sha-256`. Only that user, only for replication, only from that address, only over TLS;
3. restarts PostgreSQL, waits until it answers, then creates the `josjis_repl` user with a random password and a replication slot.

On the **replica** it stops PostgreSQL, moves the old data folder aside (`main.josjis-old-<time>`; it is kept, delete it yourself when you are sure), copies the primary with `pg_basebackup` from a sandboxed unit that may only reach the primary's address, writes the standby settings and starts it. If the copy or the start fails, the old data folder is put back.

The password is made on the primary and handed straight to the replica. It is never stored by the panel, never in the audit log or the task result, and never in a command line (it goes through standard input and a `0600` password file owned by the postgres user; the standby's connection settings point at that file instead of holding the password).

## Check it

`josjis replication` on the primary lists each replica with its state and how many bytes it is behind. On the replica it shows the receiver state, the **backlog** (data received but not applied yet) and the seconds since the last change was applied. That last number grows while the primary is idle; it is not lag by itself.

## Promote the replica

If the primary is lost:

```sh
josjis servers select db2
josjis replication promote --yes     # asks for a fresh code
```

The replica becomes writable. Point your sites at it. **The old primary must not come back as a primary**: two writers would diverge. Rebuild it as a replica of the new primary (set up replication the other way round on an empty PostgreSQL) before using it again.

## Turn it off

On the primary, `josjis replication disable --yes` removes the user, the slot, the address rule and the settings, and restarts PostgreSQL. Run it on a primary only; promote or rebuild a replica instead.

## Limits

* One replica per setup, PostgreSQL only. MariaDB is not covered.
* TLS uses `sslmode=require`: the link is encrypted, but the replica does not check the primary's certificate. The protection is the private network, the single allowed address, and the password. Do not run it across an untrusted network.
* There is no automatic failover. Without a third server to decide which node is alive, an automatic switch could leave two primaries. A floating address ([multi-server.md](multi-server.md)) moves the web entry point, not the database.
* Changing PostgreSQL's tuning file or its version on one side is not coordinated.
* The panel's web pages do not show replication yet; use the command line or the API.
