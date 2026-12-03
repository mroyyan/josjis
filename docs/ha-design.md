# Keeping data in sync and a database without a single point of failure

Status: the **database part, stage 1, is built** for PostgreSQL and MariaDB ([replication.md](replication.md)), each with an assisted (not automatic) failover; for MariaDB the promote fences a running primary (read-only) first, and the **one-way file sync is built** ([multi-server.md](multi-server.md)). Automatic failover (stage 2) is **deliberately not built**; the reasons are in [replication.md](replication.md#why-there-is-no-automatic-mode). The rest of what exists is in [multi-server.md](multi-server.md): traffic sharing, failover of the entry address, and copying a site once.

## What is missing

1. **Files.** A balanced site assumes every backend has the same files. Nothing keeps them equal after a copy.
2. **The database.** One MariaDB or PostgreSQL server is still a single point of failure for every site that uses it.

## Principles

* Stay optional and small: nothing here runs unless the person turns it on, and the panel stays at its current weight.
* Use what the distribution packages. No cluster software from outside its repositories.
* Never promise more than the tool does. Replication is not a backup, and an automatic switch can lose the last writes.
* The agent's action list stays closed and typed; every new action is audited and needs a fresh second factor.

## Files: one-way copy, not a shared disk

For a site with several backends, one is the **source**. The others are **mirrors** that receive the source's site folder after a deploy or when asked.

* Transport: the existing relay and the site-transfer actions (pack, chunk with SHA-256, restore). A mirror update is a transfer to a fresh release folder and an atomic switch of the `current` link, so a mirror never serves a half-copied tree.
* Trigger: after a successful deploy or rollback on the source, and a manual "sync now". Not a continuous watcher; that would be a process that runs all the time.
* Uploads written on a mirror are not sent back. Sites that write files (WordPress media) need object storage or one writable backend; the panel shows this as a warning when a site with a writable uploads folder is added to a balance.
* Not built: bidirectional sync. Two writers need conflict rules, and a wrong guess loses data.

## Database: primary and replica with a manual switch first

Stage 1 (smallest useful step; built for PostgreSQL, see [replication.md](replication.md)):

* MariaDB or PostgreSQL **streaming replication** from a primary to one replica, using the engine's own tools: `pg_basebackup` and a replication slot for PostgreSQL, and `CHANGE MASTER` with GTIDs for MariaDB.
* The panel sets it up through typed actions: create the replication user (random password kept in the encrypted settings), write the tuning file for the primary and the replica, take the first copy, start replication.
* The link between the two is TLS (`sslmode=require`) over a private network, limited to the replica's address. The certificate is not pinned yet. The replica is read-only.
* The panel shows lag and replication state. Nothing switches by itself.
* "Promote replica" is a deliberate action with a fresh second factor. It stops replication, makes the replica writable, and shows the connection settings to change in the sites. The old primary is not started again until a person chooses to rebuild it as a replica.

Stage 2 (only if stage 1 is used and trusted):

* The floating address already exists (Keepalived). A second address for the database, held by whichever node is the primary, lets sites keep one connection string.
* Automatic promotion needs a third party to decide which node is alive (a witness), or two nodes can both believe they are primary and diverge. Until a witness exists, promotion stays manual. This is the main reason it is not automatic.

## Backups stay the safety net

Replication copies mistakes too: a dropped table is dropped on the replica a moment later. The encrypted backups and their restore check remain the way back, and the panel's wording must say so wherever replication is shown.

## Tests required before building

* Real VMs: three servers, kill the primary in the middle of writes, check what is lost, promote, check the sites reconnect.
* A malicious-input test for every new action, as for the others.
* A test that a half-finished sync never serves a partial tree.

## Open questions

* A witness without a third server: a small relay on the entry server, or a person's confirmation only.
* PostgreSQL and MariaDB differed enough that stage 1 shipped for PostgreSQL first; MariaDB followed with its own design (section "MariaDB replication" in [replication.md](replication.md)). The replication password is kept sealed in the panel's settings for MariaDB; for PostgreSQL it is stored nowhere.
