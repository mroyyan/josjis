# PostgreSQL replication

One PostgreSQL **primary** feeds one read-only **replica** on another server, using PostgreSQL's own streaming replication. Nothing switches by itself: you promote the replica yourself, by hand or with the assisted, fenced promote described below. The design and what is left for later are in [ha-design.md](ha-design.md).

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

## Seeing it in the panel

The **Databases** page has a Replication card for the server you are managing: the role, whether PostgreSQL runs, for a replica the receiver state and the backlog, for a primary each replica and how many bytes it is behind. Below it the **Assisted failover** card (next section) shows the primary as seen from several places.

## Promote the replica by hand

If the primary is lost and you want to decide everything yourself:

```sh
josjis servers select db2
josjis replication promote --yes     # asks for a fresh code
```

The replica becomes writable. Point your sites at it. **The old primary must not come back as a primary**: two writers would diverge. Rebuild it as a replica (see below) before using it again. This raw promote does no checks; the assisted one below does.

## Assisted failover

Nothing switches by itself. What the panel adds is **detection**, a clear **alert** and a **promote that refuses to run while the old primary might still be writing**.

Set it up once (Databases page, or the command line), naming the primary, the replica and the primary's private address as the replica reaches it:

```sh
josjis replication failover set --primary local --replica db2 --primary-addr 10.0.0.2
josjis replication failover          # the state, with the evidence
```

Every 30 seconds the panel looks at the primary from three places and writes the answers down:

| Place | What it asks |
|---|---|
| The **replica's server** | its own receiver state (`pgrepl.status`) and a plain TCP connect to the primary's port 5432 (`pgrepl.probe`, which sends nothing and only takes a private IPv4 address) |
| The **panel's server** | the same connect, from the panel process |
| The **primary's own agent**, through its relay | is the host up, is PostgreSQL running there, does it say it is a primary |

Those add up to one of four verdicts:

* **Healthy**: the replica is receiving from the primary.
* **Primary looks down**: nothing answers as the primary from any place, and the replica is not receiving.
* **Signs disagree**: for example the replica lost the primary but the primary still answers, or only one of the two probes gets through. This is a network or replication problem, not a lost primary; promoting here would create two primaries, so it is refused.
* **Cannot tell**: the replica's server itself does not answer, or the server you named as the replica is not a replica.

When the verdict has been "down" without a break for **two minutes**, one alert goes to your webhook (`replication.primary_down`). When the primary is healthy again afterwards, one more (`replication.primary_back`). The alert changes nothing.

### Promoting

On the Databases page, **Promote the replica** is enabled only while the verdict is "down". From the command line:

```sh
josjis replication failover promote --confirm-primary-off     # asks for a fresh code
```

The panel then checks again, right now, and **refuses** (HTTP 409, with the full state shown) while any of these is true: the primary's port answers from the replica's server or from the panel's server; the primary's own agent answers and PostgreSQL there runs as a primary; the replica is still receiving; the replica is not a replica; the replica's server does not answer. If it passes, you must also have ticked (or passed) that **you made sure the old primary is switched off or cut off from everything that writes to it**: the panel cannot do that for you, and a primary that answers nobody the panel can see may still be serving your sites from a different network. Last, the replica's own agent checks again from its side (it reads the primary it follows and tries its port) and refuses if that still answers. Promotion needs a fresh second factor, on both the panel and the agent, and every step, refused or not, is in the audit log.

After a successful promote the watch is switched off (it was watching a primary that no longer is one).

### Why there is no automatic mode

Automatic promotion was considered and **not built**. A safe automatic switch needs two things this design cannot provide:

1. **A real third vote.** The "witness" available here is the panel's own server. If the panel runs on the old primary, the witness dies with it; if it runs on the replica, the replica is voting for itself. Either way a partition that cuts the primary off from the replica and the panel, while the primary keeps serving your sites, looks identical to a dead primary. That is exactly the case that creates two writers.
2. **Fencing that is certain.** Safe automation has to switch the old primary off (power, a cloud API, a floating address) before promoting. Josjis's agent has a closed list of actions on one machine and no way to power another off. A promote without that is a bet that the old primary is really gone, and a lost bet means two diverged databases and lost writes.

A longer confirmation window does not fix either. If you have the third vote and a power or cloud fence, put them in a tool built for it (Patroni, repmgr with a witness) and use Josjis for the rest. The assisted flow above keeps the part a person is good at, "is it really off?", with a person.

### Putting the old primary back as a replica

After a failover the old primary has data the new one never saw (its last writes). That data cannot be merged; it is discarded when the old primary becomes a replica. If you need it, copy what you can out of it first (`pg_dump` of what you care about, while it is up and cut off from the sites).

1. Keep the old primary off the network of your sites. Do not start your applications against it.
2. Make PostgreSQL there empty: no databases of its own (drop the ones the panel made, after taking what you need out of them). Setup refuses a replica that is not empty, because the copy replaces its data.
3. Run setup **the other way round**, with the new primary as `--primary` and the old one as `--replica`:

```sh
josjis replication setup --primary db2 --replica local --primary-addr 10.0.0.3 --replica-addr 10.0.0.2
```

4. When it streams, you have a replica again. Switching back to the original roles is the same procedure in reverse, at a time you choose, not an emergency.
5. Turn the failover watch on for the new pair on the Databases page.

## Turn it off

On the primary, `josjis replication disable --yes` removes the user, the slot, the address rule and the settings, and restarts PostgreSQL. Run it on a primary only; promote or rebuild a replica instead.

## Limits

* One replica per setup, PostgreSQL only. MariaDB is not covered.
* TLS uses `sslmode=require`: the link is encrypted, but the replica does not check the primary's certificate. The protection is the private network, the single allowed address, and the password. Do not run it across an untrusted network.
* There is no automatic failover, on purpose; see "Why there is no automatic mode". A floating address ([multi-server.md](multi-server.md)) moves the web entry point, not the database. Pointing the sites at the new primary after a promote is yours to do.
* The failover view needs the panel on a server that survives the primary's loss (the replica, or a third server). A panel on the primary cannot tell you the primary is gone, because it is gone with it.
* The probes need the panel's server and the replica to reach the primary's private address on port 5432. A panel outside that network sees "does not answer" for a healthy primary; the other places keep the verdict honest ("signs disagree"), but you lose one vantage point.
* Changing PostgreSQL's tuning file or its version on one side is not coordinated.
* Not tested against two real servers: the detection, the fencing checks and the promote were tested against fake agents and fake probes (see [testing.md](testing.md)); the real PostgreSQL side of `pgrepl.promote` and `pgrepl.probe` has only been run through the same fakes.
