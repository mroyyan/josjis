# Database replication

PostgreSQL first; MariaDB is in [its own section](#mariadb-replication) further down.

## PostgreSQL replication

One PostgreSQL **primary** feeds one read-only **replica** on another server, using PostgreSQL's own streaming replication. Nothing switches by itself: you promote the replica yourself, by hand or with the assisted, fenced promote described below. The design and what is left for later are in [ha-design.md](ha-design.md).

Replication is not a backup. A dropped table is dropped on the replica a moment later. Keep the [encrypted backups](features.md) as well.

### What you need

* Two servers on a **private network** (replication refuses public addresses), each with PostgreSQL installed from the Components page, and the second one added as a managed server ([multi-server.md](multi-server.md)).
* The replica must be **empty**: no databases of its own. The setup refuses otherwise, because the copy replaces its data.
* The primary's address must be reachable from the replica on port 5432.

### Set it up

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

### Check it

`josjis replication` on the primary lists each replica with its state and how many bytes it is behind. On the replica it shows the receiver state, the **backlog** (data received but not applied yet) and the seconds since the last change was applied. That last number grows while the primary is idle; it is not lag by itself.

### Seeing it in the panel

The **Databases** page has a Replication card for the server you are managing: the role, whether PostgreSQL runs, for a replica the receiver state and the backlog, for a primary each replica and how many bytes it is behind. Below it the **Assisted failover** card (next section) shows the primary as seen from several places.

### Promote the replica by hand

If the primary is lost and you want to decide everything yourself:

```sh
josjis servers select db2
josjis replication promote --yes     # asks for a fresh code
```

The replica becomes writable. Point your sites at it. **The old primary must not come back as a primary**: two writers would diverge. Rebuild it as a replica (see below) before using it again. This raw promote does no checks; the assisted one below does.

### Assisted failover

Nothing switches by itself. What the panel adds is **detection**, a clear **alert** and a **promote that refuses to run while the old primary might still be writing**.

Set it up once (Databases page, or the command line), naming the primary, the replica and the primary's private address as the replica reaches it:

```sh
josjis replication failover set --primary local --replica db2 --primary-addr 10.0.0.2
josjis replication failover          # the state, with the evidence
```

Every 30 seconds the panel looks at the primary from three places and writes the answers down:

| Place | What it asks |
|---|---|
| The **replica's server** | its own receiver state (`pgrepl.status`) and a plain TCP connect to the primary's port 5432 (`pgrepl.probe`, which sends nothing and only takes a private IPv4 address; the connection is made by a throwaway unit that reaches only that address, because the agent itself may only use Unix sockets) |
| The **panel's server** | the same connect, from the panel process |
| The **primary's own agent**, through its relay | is the host up, is PostgreSQL running there, does it say it is a primary |

Those add up to one of four verdicts:

* **Healthy**: the replica is receiving from the primary.
* **Primary looks down**: nothing answers as the primary from any place, and the replica is not receiving.
* **Signs disagree**: for example the replica lost the primary but the primary still answers, or only one of the two probes gets through. This is a network or replication problem, not a lost primary; promoting here would create two primaries, so it is refused.
* **Cannot tell**: the replica's server itself does not answer, or the server you named as the replica is not a replica.

When the verdict has been "down" without a break for **two minutes**, one alert goes to your webhook (`replication.primary_down`). When the primary is healthy again afterwards, one more (`replication.primary_back`). The alert changes nothing.

#### Promoting

On the Databases page, **Promote the replica** is enabled only while the verdict is "down". From the command line:

```sh
josjis replication failover promote --confirm-primary-off     # asks for a fresh code
```

The panel then checks again, right now, and **refuses** (HTTP 409, with the full state shown) while any of these is true: the primary's port answers from the replica's server or from the panel's server; the primary's own agent answers and PostgreSQL there runs as a primary; the replica is still receiving; the replica is not a replica; the replica's server does not answer. If it passes, you must also have ticked (or passed) that **you made sure the old primary is switched off or cut off from everything that writes to it**: the panel cannot do that for you, and a primary that answers nobody the panel can see may still be serving your sites from a different network. Last, the replica's own agent checks again from its side (it reads the primary it follows and tries its port) and refuses if that still answers. Promotion needs a fresh second factor, on both the panel and the agent, and every step, refused or not, is in the audit log.

After a successful promote the watch is switched off (it was watching a primary that no longer is one).

#### Why there is no automatic mode

Automatic promotion was considered and **not built**. A safe automatic switch needs two things this design cannot provide:

1. **A real third vote.** The "witness" available here is the panel's own server. If the panel runs on the old primary, the witness dies with it; if it runs on the replica, the replica is voting for itself. Either way a partition that cuts the primary off from the replica and the panel, while the primary keeps serving your sites, looks identical to a dead primary. That is exactly the case that creates two writers.
2. **Fencing that is certain.** Safe automation has to switch the old primary off (power, a cloud API, a floating address) before promoting. Josjis's agent has a closed list of actions on one machine and no way to power another off. A promote without that is a bet that the old primary is really gone, and a lost bet means two diverged databases and lost writes.

A longer confirmation window does not fix either. If you have the third vote and a power or cloud fence, put them in a tool built for it (Patroni, repmgr with a witness) and use Josjis for the rest. The assisted flow above keeps the part a person is good at, "is it really off?", with a person.

An optional, off-by-default automatic mode was **designed and then not planned** (decided 2026-12-03): [failover-auto-design.md](failover-auto-design.md). It answers these two points only partly (a required witness server, and self-fencing by lease instead of a power fence) and says which risks remain.

#### Putting the old primary back as a replica

After a failover the old primary has data the new one never saw (its last writes). That data cannot be merged; it is discarded when the old primary becomes a replica. If you need it, copy what you can out of it first (`pg_dump` of what you care about, while it is up and cut off from the sites).

1. Keep the old primary off the network of your sites. Do not start your applications against it.
2. Make PostgreSQL there empty: no databases of its own (drop the ones the panel made, after taking what you need out of them). Setup refuses a replica that is not empty, because the copy replaces its data.
3. Run setup **the other way round**, with the new primary as `--primary` and the old one as `--replica`:

```sh
josjis replication setup --primary db2 --replica local --primary-addr 10.0.0.3 --replica-addr 10.0.0.2
```

4. When it streams, you have a replica again. Switching back to the original roles is the same procedure in reverse, at a time you choose, not an emergency.
5. Turn the failover watch on for the new pair on the Databases page.

### Turn it off

On the primary, `josjis replication disable --yes` removes the user, the slot, the address rule and the settings, and restarts PostgreSQL. Run it on a primary only; promote or rebuild a replica instead.

### Limits

* One replica per setup. MariaDB has its own section below, with its own limits.
* TLS uses `sslmode=require`: the link is encrypted, but the replica does not check the primary's certificate. The protection is the private network, the single allowed address, and the password. Do not run it across an untrusted network.
* There is no automatic failover, on purpose; see "Why there is no automatic mode". A floating address ([multi-server.md](multi-server.md)) moves the web entry point, not the database. Pointing the sites at the new primary after a promote is yours to do.
* The failover view needs the panel on a server that survives the primary's loss (the replica, or a third server). A panel on the primary cannot tell you the primary is gone, because it is gone with it.
* The probes need the panel's server and the replica to reach the primary's private address on port 5432. A panel outside that network sees "does not answer" for a healthy primary; the other places keep the verdict honest ("signs disagree"), but you lose one vantage point.
* Changing PostgreSQL's tuning file or its version on one side is not coordinated.
* Tested on two real servers on 2026-12-04 (setup, the watch, the refusals and one real promote; see [the last section](#tested-on-real-servers-2026-12-04)), which also found that the replica agent's probe never worked before. The alert, the two-minute rule and "signs disagree" ran in a second round the same day (see [the second round](#second-round-2026-12-04-later-the-planned-promote-the-alert-and-the-two-minute-rule)); the partition cases did not.

## MariaDB replication

One MariaDB **primary** feeds one read-only **replica** on another managed server, with MariaDB's own GTID replication. As for PostgreSQL, nothing switches by itself: the promote is **assisted, fenced and manual**, for the same reasons (see [Why there is no automatic mode](#why-there-is-no-automatic-mode)). Replication is not a backup.

This section is the design and what was built. It was tested against fake runners and fake agents, and on two real servers on 2026-12-04 except the fenced promote (see [Limits of MariaDB replication](#limits-of-mariadb-replication)).

### What you need

* Two servers on a **private network** (public addresses are refused), each with MariaDB **10.11 or newer** installed from the Components page (Debian 12 has 10.11, Debian 13 has 11.8), the second one added as a managed server.
* On the primary, **only databases the panel made** (plus MariaDB's own `mysql`, `information_schema`, `performance_schema` and `sys`). A database made by hand would not be copied, and its first write would stop the replica ("unknown database"), so setup refuses.
* The accounts of those databases must use `mysql_native_password` (what the panel makes). Another type (for example `ed25519`, set by hand) is refused: give the database a new password from the panel first.
* The replica must be **empty**: no databases of its own, none in the panel's list. Nothing is moved aside as for PostgreSQL, because the copy only adds databases; if setup fails, what it added is dropped again.
* The primary's address must be reachable from the replica on port 3306.

### Set it up

```sh
josjis replication mariadb setup --primary local --replica db2 \
  --primary-addr 10.0.0.2 --replica-addr 10.0.0.3
josjis servers select db2 && josjis replication mariadb   # threads, lag, GTID positions, errors
```

In the API it is `POST /api/v1/replication/mariadb` (a task; fresh second factor). The panel runs three closed actions, in this order, and stops at the first failure:

1. **`mdbrepl.primary`** on the primary:
   * checks the version, that it is not a replica, and that it holds only panel-made databases;
   * makes a TLS key and a self-signed certificate (ECDSA P-256, the primary's private address as its IP name) in `/etc/mysql/josjis-repl/` (key `0600`, owned by `mysql`);
   * writes `/etc/mysql/mariadb.conf.d/98-josjis-replication.cnf`: `server_id` (the address as a number, so the two servers differ), `log_bin = mariadb-bin` (in MariaDB's data folder: Debian 13 has no `/var/log/mysql`, MariaDB does not start with its binary log there, and the agent may not make folders in `/var/log`), `binlog_format = ROW`, `log_slave_updates`, `gtid_strict_mode`, seven days of binary logs, `log_bin_trust_function_creators = ON` (with a binary log MariaDB otherwise refuses `CREATE TRIGGER` and `CREATE FUNCTION` from accounts without `SUPER`: the sites' own accounts on the primary and the first copy's loader on the replica, which stopped at its first trigger on a real server; with ROW events the bodies are not replayed on the replica), `bind_address = 127.0.0.1,<primary address>` and the TLS files;
   * restarts MariaDB and waits until it answers (on failure the previous files are put back and it is restarted again);
   * with `sql_log_bin = 0` (so these account changes never reach the replica), drops any earlier `josjis_repl` and `josjis_copy` accounts and makes two new ones, both only from the replica's address and both `REQUIRE SSL`:
     * **`josjis_repl`**: `REPLICATION SLAVE` only, with a random 24-character password;
     * **`josjis_copy`**, for the first copy only: `SELECT, SHOW VIEW, TRIGGER, EVENT, LOCK TABLES` on each panel-made database, `SELECT` on `mysql.proc` (routine bodies), and the global `RELOAD` and `BINLOG MONITOR` that a consistent dump with its GTID position needs; at most two connections, another random password;
   * reads, for each panel-made database, its account's password **hash** (`mysql_native_password`, checked against `^\*[0-9A-F]{40}$`).

   It answers with the two passwords, the certificate (public) and the list of databases with their hashes. A hash is as good as a password to MariaDB, so the hashes are treated as passwords.
2. **`mdbrepl.replica`** on the replica, with exactly those fields, each validated again (addresses private IPv4, passwords from the panel's alphabet, names like the panel's database names, hashes by pattern, the certificate parsed and its IP name checked):
   * checks the version, that it is not a replica already, and that it is empty;
   * writes the primary's certificate as the only trusted one (`primary-ca.pem`) and its own `98-josjis-replication.cnf` (`server_id`, a binary log for a later promote, `log_slave_updates`, `gtid_strict_mode`), restarts and waits;
   * creates each database and its account with a **temporary random password** (what `db.create` does);
   * **the first copy**: `mariadb-dump --single-transaction --gtid --master-data=2 --routines --events --triggers --databases <the list>` runs on the replica, in a throwaway `systemd-run` unit with a dynamic user, no capabilities, the `josjis_copy` password in a root-only environment file that systemd reads, TLS with the primary's certificate pinned and checked (`--ssl-verify-server-cert`), and **only the primary's address reachable**. One dump of all the databases is one consistent snapshot with one GTID position, read from the dump's header (`-- SET GLOBAL gtid_slave_pos='…'`, checked by pattern; it is never run as SQL);
   * the dump is cut at mariadb-dump's own `-- Current Database:` lines, and each part (with the dump's header in front) goes through **the hardened loader** of `dbimport.go`: the `mariadb` client signs in as **that database's own account** (with the temporary password), with `--binary-mode`, `--local-infile=0` and `--sandbox` where available, and every statement passes the SQL guard (`sqlguard.go`), which refuses anything that reaches another database, an account, a server setting, a file or a client command. mariadb-dump writes every database once and, when any of them has a view, all of them a second time at the end ("Final view structure", seen on a real server); that second part is loaded the same way. A part for a database that is not in the list, a second part before every database had its first, a third part, a missing part, or a dump that does not end with mariadb-dump's completion line stops the setup. **Nothing from the primary is ever run with more rights than one database's own account**: not as `root`, with no `SUPER` and no global privilege;
   * gives each account the primary's password hash (`ALTER USER … IDENTIFIED BY PASSWORD '<hash>'`), so the sites' passwords work on the replica after a promote, and records the databases in the replica's panel list;
   * `RESET MASTER` (its own binary log only holds the setup), `SET GLOBAL gtid_slave_pos` to the dump's position, `CHANGE MASTER TO … MASTER_USE_GTID = slave_pos, MASTER_SSL = 1, MASTER_SSL_CA = primary-ca.pem, MASTER_SSL_VERIFY_SERVER_CERT = 1`, `read_only = ON` (live and in the settings file), `START SLAVE`, then waits up to 40 seconds for both threads to run.

   If anything fails before replication is configured, what it made is dropped (databases, accounts, list entries, settings file, certificate) and MariaDB is restarted.
3. **`mdbrepl.cleanup`** on the primary, **always**, even after a failure: drops `josjis_copy`. (`mdbrepl.disable` and the next setup drop it too if the panel stopped in between; the status shows when it is still there.)

**Users and grants.** Only the accounts of panel-made databases exist on the replica, each with the same password and its one-database grant. Nothing else of the `mysql` schema is copied (no `root` changes, no hand-made accounts, no other grants), because loading it would mean running the primary's data as a superuser. After setup, account statements on the primary replicate like everything else: a database or a password made from the panel on the primary appears on the replica. A statement about an account the replica does not have (for example dropping a hand-made one) stops the replica's SQL thread with an error the status shows. Databases made on the primary after setup exist on the replica but are not in its panel list.

**The replication password** is made on the primary and handed straight to the replica. The panel keeps it **sealed** in its settings with the pair (`secretbox`, like the webhook address and the environment variables); it is never in the audit log, the task, a log line or a command line (statements go to the client on standard input, the copy password through a root-only environment file). MariaDB itself keeps it in `master.info` in the replica's data folder, as it always does, until a promote removes it.

**TLS.** Replication and the first copy go straight between the two servers over the private network, not through the relay (the relay carries the panel's requests to agents, not database traffic). Both use TLS with the primary's own self-signed certificate, which the replica pins as its only trusted certificate and checks, address included. This is stronger than the PostgreSQL link (`sslmode=require`, no check).

**Read-only on the replica.** `read_only = ON` stops every account without the `READ_ONLY ADMIN` privilege, which includes every panel-made account. MariaDB has no `super_read_only`: `root` (which has `READ_ONLY ADMIN`) can still write, and so can the panel's own database actions, which sign in as root. Do not create databases on a replica.

**Trust.** A replica applies whatever its primary's binary log says, with the replication applier's rights: a compromised primary database can change anything on its replica, as with any replication. The hardened loader keeps the *first copy* to one database's rights; it is not a wall against a hostile primary afterwards.

### Check it

`josjis replication mariadb` (or the MariaDB card on the Databases page) shows the role and, on a replica: whether the I/O and SQL threads run, `Seconds_Behind_Master`, the last I/O and SQL errors, the GTID received (`Gtid_IO_Pos`) and applied (`gtid_slave_pos`), and whether everything received is applied. On a primary: its binary log position (`gtid_binlog_pos`), the connected replicas, `read_only` and whether the copy account is still there. `mdbrepl.probe` (operator, read) opens one TCP connection to port 3306 of one private IPv4 address and sends nothing.

### Promote: assisted, fenced, manual

```sh
josjis replication mariadb failover                    # the evidence, the verdict and the plan
josjis replication mariadb promote                     # the old primary answers: fence, wait, promote
josjis replication mariadb promote --confirm-primary-off --accept-lag db2   # the old primary is gone
```

`POST /api/v1/replication/mariadb/promote`, fresh second factor. The panel looks at the pair from the same places as for PostgreSQL (the replica's own status, a TCP probe from the replica's server and one from the panel's server, the primary's agent), and a **pure function** (`assessMariaPromote`, kept apart from the handlers so a later optional automatic mode can reuse it) turns that into a verdict and a **plan**:

* **Fence first** (the primary's agent answers, MariaDB runs there as a primary, and the replica is receiving): the panel makes the old primary **read-only** (`mdbrepl.fence`: `read_only = ON` live and in its settings file, so a restart keeps it), reads its final `gtid_binlog_pos`, and asks the replica to wait (`MASTER_GTID_WAIT`, 60 seconds) until it has applied exactly that position. The **lag is known** (zero) and nothing is lost. If the replica does not get there, it changes nothing and refuses, and the panel makes the old primary writable again (`mdbrepl.unfence`); it does that only when the replica refused, never when the promote failed half-way.
* **Primary down** (nothing answers on port 3306 from either place, the replica's I/O thread is not connected, and the primary's agent is silent or says MariaDB is stopped): there is no position to wait for, so the **lag is unknown**: the last writes on the old primary may never have reached the replica. This is **refused** unless you confirm that the old primary is off (`confirm_primary_off`) **and** type the replica's server name (`confirm_unknown_lag`). If the old primary's agent still answers, it is fenced first anyway (its settings file gets `read_only = ON`, so it cannot come back writable).
* **Refused** (HTTP 409, with the evidence): the signs disagree (the primary's port answers but it cannot be fenced through its agent, or the replica receives from something no probe sees); the replica's SQL thread has an error (promoting would drop what it could not apply); the replica's server does not answer or is not a replica; the primary answers but the replica is not receiving (fencing would stop the sites' writes with no replica able to catch up).

The replica's own agent checks again (`mdbrepl.promote`): it must be a replica; in the fenced mode it waits for the given position; in the unknown-lag mode it needs `accept_unknown_lag` and refuses while the primary it follows (`Master_Host`) answers on 3306 from its side. Then it stops the I/O thread, waits until everything received is applied, runs `STOP SLAVE` and `RESET SLAVE ALL` (which also forgets the stored password), and sets `read_only = OFF` live and in its settings file. Every step is in the audit logs of the panel and of each agent.

Afterwards, point the sites at the new primary. The old primary is read-only (fenced) or off; rebuild it as a replica of the new one (make it empty, then run setup the other way round) before using it again. There is no raw, unchecked promote for MariaDB.

### Turn it off

On the primary, `josjis replication mariadb disable --yes` (`mdbrepl.disable`) drops `josjis_repl` and `josjis_copy`, removes the settings file and the TLS files and restarts MariaDB (binary logging stops). It refuses on a replica: promote it or rebuild it.

### Abandon a replica

`josjis replication mariadb abandon --yes --confirm HOST-NAME` (`mdbrepl.abandon`, the "Abandon this replica…" button in the MariaDB card) is the way out of a replica that can be neither promoted nor disabled, for example after `root` wrote on it and `gtid_strict_mode` stopped its SQL thread. It is **destructive for the replica's role**: it runs `STOP SLAVE`, `RESET SLAVE ALL` and `read_only = OFF`, drops the replication accounts if there are any, removes the settings file and the TLS files and restarts MariaDB. The server stays a standalone, writable MariaDB with whatever data it has now (which may be incomplete or carry local changes) and is no longer a copy of anything. It never touches the primary (nothing is sent to it; the primary still allows the replication account until you run `disable` there), it is refused on a primary and on a server where replication is not set up, and the panel refuses it on the primary of the recorded pair. Administrator only, fresh second factor, and this server's own host name typed (`josjis replication mariadb` shows it as `Host`; the agent checks it against its own). When the server was the replica of the recorded pair, the panel forgets the pair. To have a replica again, make the server empty and run setup again.

### What is refused

* Public addresses, IPv6, host names, the same address twice; MariaDB older than 10.11; a primary with hand-made databases or with accounts that are not `mysql_native_password`; a replica that is not empty or is already a replica.
* Any free-text SQL from the panel: every action has typed fields, and every value that ends up in SQL is checked by pattern first (addresses, names, hashes, GTID lists, passwords from a fixed alphabet).
* Loading the copy as `root`, or as any account with more than one database's rights; a part of the dump for a database that is not in the list.
* A promote while anything still answers as the old primary and it cannot be fenced; a promote with unknown lag without both confirmations; a promote of a replica whose SQL thread has an error.

### Limits of MariaDB replication

* **Tested on two real servers** (MariaDB 11.8 on Debian 13, 2026-12-03 and 2026-12-04; see [the last section](#tested-on-real-servers-2026-12-04)): the whole first copy, the password hashes, `RESET MASTER` with `gtid_slave_pos`, TLS against an IP-only certificate, replication, the status and assisted view, the `down` plan executed, and `disable`. The fenced (planned) promote ran on 2026-12-04 in a second round (see [the second round](#second-round-2026-12-04-later-the-planned-promote-the-alert-and-the-two-minute-rule)). **Still not run:** MariaDB 10.11.
* A setup that fails on the replica leaves the primary prepared (its settings file with the binary log and the private address, and the `josjis_repl` account; the copy account is always dropped). Run setup again or `disable` on the primary. `disable` leaves the old binary log files (`mariadb-bin.*`) in MariaDB's data folder.
* One replica, one pair at a time. No background watch or webhook alert for MariaDB yet (the PostgreSQL watch covers PostgreSQL only); the verdict is computed when you look or promote.
* Only panel-made databases; a view, trigger or routine whose definer is not the database's own account is refused by the loader, so such a database cannot be copied.
* `read_only` is meant not to stop `root` or the panel's own database actions (MariaDB has no `super_read_only`); on MariaDB 11.8 the socket `root` was thought to be stopped too when tried by hand, but **the second round of 2026-12-04 showed that `root` can write on a read-only replica** (and that this breaks replication), the panel's own actions on a replica were not tried. Do not create databases on a replica.
* Account changes made by hand on the primary can stop the replica (see Users and grants).
* The panel's view needs the panel on a server that survives the primary's loss, as for PostgreSQL.

## Tested on real servers, 2026-12-04

Two Debian 13 servers on one private network (a 442 MB primary and a 939 MB replica), MariaDB 11.8.9 and PostgreSQL 17.12 from the Components page, driven through the panel's API. What ran and what was found:

**MariaDB replication, primary to replica**
* Setup with a full copy of the primary's four panel-made databases (about 8 MB, with a table, a view, a trigger, and 3000 rows of text): ran to the end in a few minutes. The replica server's memory stayed above 200 MB available the whole time (939 MB server).
* Rows written on the primary arrived on the replica within 3 seconds; the trigger and the view are there; the replica refuses a write by a site's account (`ERROR 1290`, read-only). `root` through the socket was reported unable to write on a read-only server either (not reproducible: see the second round, where it could) (so the "root can still write" limit below is wider than what was seen on 11.8; the panel's own actions on a replica were not tried).
* `ALTER USER ... IDENTIFIED BY PASSWORD`: the replica's hashes were identical to the primary's, and a password changed from the panel on the primary (a statement replicated like any other) arrived.
* TLS: the replica pins the primary's IP-only certificate (`Master_SSL_Verify_Server_Cert: Yes`), and `josjis_repl` requires SSL (`ssl_type` ANY). `RESET MASTER` followed by `gtid_slave_pos` worked; the replica showed both threads running and zero seconds behind.
* The status page, the assisted view (`plan: fence`, "healthy", the lag known) and the probe from the replica's server (after the fix below).
* The `down` plan: with MariaDB stopped on the primary the verdict was "down", plan `down`, the lag unknown; the promote was refused without the confirmation and with a wrong typed name, then **executed** with both: the replica became writable, the old primary's settings file got `read_only = ON`, and when MariaDB was started again there it was read-only.
* `disable` on the old primary and on the new one removed the accounts, the settings file and the certificate; neither server was left read-only, the binary log was off, no replication account remained, and data was intact.

**Found and fixed on these servers (all unit-tested, see the changelog)**
1. **Setup refused every real dump** ("it has no GTID position"). `mariadb-dump` writes the GTID position at the end of the dump and writes it empty when the primary has logged nothing since its binary log was switched on, which is the usual first setup. The tests had put the line in the header. It is now read from anywhere in the dump (the last one wins) and an empty position is accepted.
2. **A replica's agent could not probe the primary at all** (PostgreSQL and MariaDB). The agent's unit allows only Unix sockets, so every probe said "unreachable" even while the replica streamed from that address. The failover verdict never had the replica's view, and the agent's last check before a promote could never refuse. The connection is now made by a throwaway unit (dynamic user, no capabilities, IPv4 only, one reachable address) that runs `josjis probe-tcp`. Re-run on the servers: "answered" while the primary was up, "refused" when it was stopped.
3. The status of a MariaDB primary listed no replicas: MariaDB shows a replica by host name when it can resolve one.

**PostgreSQL replication and assisted failover**
* Setup with the second server as the empty replica: streaming over TLS (`pg_stat_ssl` true), rows written on the primary arrived, the three panel-made databases were copied.
* The watch verdict was "healthy" with all three views; with PostgreSQL stopped on the primary it turned "down" within 70 seconds with the evidence (both probes "refused"); a promote while healthy was refused with 409 and the evidence; without the confirmation it was refused (400); with it the replica was promoted and could be written to, and the watch switched itself off.
* `disable` on a primary that is stopped fails with a message that blames the replica ("is the replica still connected?"); start PostgreSQL there first, then it works. Both servers ended with no replication user, no slot and no settings file.

**Not run, and why**
* **The fenced MariaDB promote** (planned switch: `mdbrepl.fence`, `MASTER_GTID_WAIT`, `unfence`) was **not executed**: a second round needs an empty replica, which meant dropping the copied databases on the replica server first, and that was not done. Only its plan view was seen (healthy, `fence`, can promote). `MASTER_GTID_WAIT` timings, the unfence after a refusal, and putting the old primary back as a replica were not tried.
* **The webhook alerts** (`replication.primary_down` and `primary_back`) need an https webhook on a public host; no such address was available, so the alert was not sent (the two-minute rule itself was not observed either).
* The "signs disagree" refusals, a network partition, and a primary whose agent is silent while MariaDB or PostgreSQL still answers were not produced.
* MariaDB 10.11, a copy of hundreds of megabytes, the two MariaDB cards and the failover card in a real browser, and a replica with a hand-made account were not tried.

### Second round (2026-12-04, later): the planned promote, the alert and the two-minute rule

Same two servers (VM1 442 MB primary, VM2 939 MB replica), a build with the two fixes below. The user allowed dropping the leftover test copies on VM2 (MariaDB `livedb`, `sge6f41112`, `wp15931181`; PostgreSQL `pglive`, `sg3b7c5d47`, `sgba11334d`); each was checked first (same names and tables as on VM1, panel `created` time of the first setup) and dropped by name.

**MariaDB planned (fenced) promote: passed.**
* Setup on the now empty replica ran to the end with five databases (a WordPress copy and some small test tables). Rows written on the primary arrived within 3 seconds; the replica's GTID position equalled the primary's.
* **Promote with the replica in sync**: the plan said `fence`, the primary was made read-only (`read_only = ON` live and in the settings file; a site's account on it got `ERROR 1290`), the replica waited, was promoted (`read_only = 0`, no `read_only` line in its settings file, no slave status left) and accepted a write. Row counts of every table and a hash of the accounts' password hashes and of the WordPress user's password were identical on both servers; `gtid_binlog_pos` of the new primary equalled the old primary's last position. The whole call took under a second.
* **Promote with the replica behind** (the applier delayed by hand with `MASTER_DELAY = 300`, so the replica had received everything and applied nothing): the primary was fenced, `MASTER_GTID_WAIT` ran **its full 60 seconds**, the replica refused ("did not reach the old primary's last position within 60 seconds; nothing was changed"), the panel **unfenced the old primary** (read-only off live, the settings line removed, a site's account could write again) and the answer was a 409 with that message. The replica stayed a replica with its threads running. After the delay was removed the same promote succeeded.
* **`disable` after a promote**: on the old (fenced) primary it lifted the fence (`read_only` 0, the settings file and the TLS folder removed, the binary log off) and on the new one it removed the accounts and settings. Neither server was left read-only and no `josjis_*` account remained. Note that `disable` on the old primary **makes it writable again**, while the new primary has moved on: do not point sites at it before it has been rebuilt as an empty replica.
* **Found and fixed (commit `5c31483`): the 60-second wait could not be answered.** The panel's HTTP server closes a response at 60 seconds, and the fenced promote can wait 60 seconds on the replica before it even answers, so the caller saw "remote end closed the connection" and nothing about what happened (the unfence did run). The same limit would have cut a site removal with `delete_files` (up to six minutes), the PostgreSQL promote (three) and the sync copy drop (two). These handlers now extend their own write deadline; checked on the real servers (the refused promote above answered with its message after exactly 60 seconds).

**Seen while doing it, not fixed.**
* **`root` can write on a read-only replica.** `root` has `READ_ONLY ADMIN`, and a `CREATE DATABASE` through `sudo mysql` on the replica worked (the line above in this document that `root` was stopped too is wrong for this setup). With `gtid_strict_mode` such a write puts a local GTID in the replica's binary log and the next event from the primary is refused ("out-of-order sequence number"): the SQL thread stopped, the promote was refused ("the replica's SQL thread has an error", as designed) and **`disable` refused on a replica** ("promote it or rebuild it instead"). There was no panel action that took such a replica apart; the way out was by hand on the replica (`STOP SLAVE; RESET SLAVE ALL; RESET MASTER`, remove the settings file and the certificate folder, restart, drop the copied databases). `mdbrepl.abandon` (see "Abandon a replica") now closes the gap: it does the same without `RESET MASTER` and leaves the databases for you to drop. Not yet run on a real server.
* The old primary's `disable` has to be run on each server separately (`josjis servers select`, or each server's own panel); one call on the panel's server only changes that server.

**PostgreSQL: the alert, the two-minute rule and "signs disagree": passed.** The alert went to a real **https** address on a public host: a temporary PHP page on VM1's own `sslip.io` test site, which already had a valid Let's Encrypt certificate, logging each POST (the panel on VM1 called its own public address; no new account, name or DNS record). The test message arrived, then:
* **"Signs disagree"**: a reject line for the replica in the primary's `pg_hba.conf` (and one `pg_terminate_backend`) made the replica "not connected" while the primary's port answered from both places: verdict `suspect` ("looks like a replication or network problem, not a lost primary"), `can_promote` false with both blockers, for **3.5 minutes with no alert**; removing the line returned it to `healthy` within 10 seconds.
* **The two-minute rule**: PostgreSQL stopped on the primary at T; the verdict was `down` at the first look, `down_since` was T+15 s (the 30-second watch), and **the single `replication.primary_down` alert arrived at `down_since` + 120.5 s** (checked against the receiver's own clock; nothing earlier, nothing repeated in the next two minutes). The verdict then said `can_promote: true` with the note that PostgreSQL was stopped but its server was up.
* **`replication.primary_back`** arrived 24 seconds after PostgreSQL was started again, once, and the verdict went back to `healthy` with the state cleared.
* The alert text names the server and says nothing was changed.
* Cleanup: the raw promote on the replica, `disable` on both servers (no slot, no `josjis_repl`, no settings file, nothing in `pg_hba.conf`).

**Still not run.** A partition (only one probe gets through: it needs a firewall tool, and neither server has `nft` or `iptables`), a primary whose agent is silent while the database answers, MariaDB 10.11, a copy of hundreds of megabytes, an alert for MariaDB (there is no MariaDB watch), the cards in a browser. The two `main.josjis-old-*` folders left on VM2 by the two PostgreSQL setups (the old, empty cluster) were not removed: the removal was refused by the permission system and is left to the user.

