# Automatic database failover (design)

Status: **design only, nothing is built.** This describes an optional automatic promote of a PostgreSQL or MariaDB replica. It is **off by default**, and the assisted, fenced, manual promote of [replication.md](replication.md) stays the default and stays available while the automatic mode is off, paused or held.

It was accepted only under three conditions: a real third vantage point, a long threshold, and no way for two primaries to take writes at once. Most of this document is about the third. The short version: vantage points can only prevent a **false alarm**; they can never prove the old primary is gone. What makes the design safe (as far as it is) is that the old primary **stops itself** when it loses its lease, and that the panel waits until that must have happened before it promotes. Where that cannot be proven, the system alerts and does nothing.

If you need automatic failover for something important and can run the extra pieces, a tool built for it (Patroni with etcd and a hardware watchdog, or repmgr with a witness and a power fence) is still the better choice. This design is for small setups that already use Josjis's replication and want the panel to act when no one is awake, with clear limits.

## 1. Why automatic mode was refused, and what still holds

[replication.md](replication.md#why-there-is-no-automatic-mode) gave two reasons and one remark.

| Reason given then | Does it still hold? |
|---|---|
| **No real third vote.** The only witness was the panel's server: on the primary it dies with it, on the replica the replica votes for itself. A partition that hides the primary from the replica and the panel while it keeps serving sites looks like a dead primary. | **Partly answered, not removed.** This design requires a witness on a separate managed server and refuses a panel on the primary or the replica, so a single machine or link can no longer cause a false "down". But the core of the objection stands: **no number of vantage points proves the primary is dead.** A primary cut off together with the sites that write to it looks dead from everywhere else. Vantage points reduce false alarms; only fencing (section 5) deals with that case. |
| **No certain fencing.** Josjis cannot power a machine off; a promote without that is a bet. | **Still holds for certainty.** The design replaces power fencing with **self-fencing by lease**: the old primary stops its own database when it has heard neither from the panel nor from its replica for a fixed time, and is configured so it cannot start again on its own. That is cooperative fencing: it relies on the old primary's kernel, clock and the small fence check still working. It is weaker than STONITH (a power switch or a cloud API that turns the machine off) and section 15 lists what it cannot cover. |
| **"A longer confirmation window does not fix either."** | **Still true on its own.** A long window only means something here because it is tied to the lease: the panel waits until the old primary **must** have stopped itself, plus a margin. A long window without the lease would still be a bet. |

What changed since the refusal: MariaDB now has a fence action (`mdbrepl.fence`, read-only through the agent) and a pure verdict function built so an automatic mode can reuse it (`assessMariaPromote`); PostgreSQL has `assessFailover` and the three-place watch. Neither changes the two points above; they make the panel side easier to build.

## 2. Machines and roles

| Role | What it is | Rule |
|---|---|---|
| **Primary** | The server whose database takes the writes. | Must have a Josjis agent and relay. |
| **Replica** | The managed server that follows it and may be promoted. | Must have a Josjis agent and relay. |
| **Panel's server** | Where the panel runs; the only coordinator. | **Must be neither the primary nor the replica.** Arming is refused otherwise (section 3, last rows). |
| **Witness** | A managed server (any Josjis agent with a relay) that is none of the above. Best: a server that runs the sites that write to this database. | **Required.** Must reach the primary's private address (the probes take private IPv4 only). |

So the minimum is **four machines**: two database servers, the panel's server (usually the web or app server) and a witness (a second app server, a backup box, a small server in another zone). The witness should be in a different failure domain from both database servers but on the same private network; those two wishes can conflict, and the admin chooses.

A witness that is not a Josjis agent (an outside host or URL) is not offered: it could not run the probe from its own side, and the answer would come over a channel the panel cannot authenticate. A Josjis install is already the small, closed thing a witness needs (agent, relay, closed action list); a "witness only" install profile is an open question (section 14).

## 3. Failure modes

What each case looks like and what the automatic mode does. "Lease" and "self-fence" are defined in section 5.

| Case | What the vantage points see | Automatic mode |
|---|---|---|
| **Primary's server dead** (power, kernel panic) | Primary's agent silent; database port silent from panel, replica and witness; replica not receiving. | The run of "down" starts. The old primary cannot renew anything. After the minimum duration **and** after the lease deadline plus margin, and if the loss bound is within the admin's limit (section 4.4): promote. |
| **Database crashed, host alive** | Primary's agent answers, says the database unit is **failed** (not cleanly stopped); ports silent. | Positive fence through the agent (stop, keep stopped, boot fence), then promote with a loss bound taken from the agent's own report. A **cleanly stopped** database (unit inactive, result success) is treated as maintenance: alert only, no promote. |
| **Partition between panel and primary** (primary and replica fine) | Panel probe and primary's agent silent; replica receiving; witness may see it. | Verdict is not "down" (the replica receives): nothing happens. The primary keeps running: its self-fence needs **both** the lease and a fresh replica to be gone (PostgreSQL). Alert after the confirmation window ("cannot see the primary"). |
| **Partition between primary and replica** (panel sees both) | Replica not receiving; panel probe and primary's agent answer. | Verdict "suspect": never promote. The primary keeps its lease from the panel, so it does not fence itself. Alert: replication is broken. |
| **Primary isolated with its writers** (for example the sites run on the primary's own host, or on another network) | Looks exactly like a dead primary from everywhere. | This is the split-brain case. The primary has lost the panel's lease and its replica, so it **stops its own database** within the lease time; the panel promotes only after that deadline plus a margin. The writes it took between the cut and the self-fence are lost (they are counted in the loss bound). |
| **Asymmetric partition** (the primary can reach the replica's port but not the other way round, or a one-way firewall rule) | Replica not receiving; replica probe silent. | The primary's "replica is fresh" signal is based on replies actually arriving on the replication connection, not on the primary reaching the replica's port, so a one-way path does not keep it from fencing. Same outcome as the row above. |
| **Panel itself down** | Nothing is looked at. | **Nothing happens; there is no automatic promote without the panel.** The primary keeps running while its replica is fresh (PostgreSQL). If the primary dies while the panel is down, the sites stay down until the panel is back or a person promotes by hand. |
| **Panel restarts in the middle of a run** | Gap in samples. | The run starts again from zero (monotonic clock, no carry-over). Restart in the middle of a **promote**: see section 7 (the persistent lock). |
| **Flapping** (the primary comes and goes) | Alternating "down" and "alive". | Any sample that sees the primary alive, any "suspect" or "unknown", and any gap of more than two ticks **resets the run**. More than 3 resets within an hour puts the mode in **hold** for 6 hours (alert): a flapping network is when a promote is most dangerous. |
| **Replica lagging** | Healthy, with backlog or `Seconds_Behind_Master` high. | Lag is recorded on every healthy sample. If the primary is then lost, the loss bound includes it; above the admin's limit, or unknown, the promote is refused and an alert says why. A replica whose SQL thread has an error (MariaDB) or whose receiver never streamed is refused, as in the manual flow. |
| **Replica's server unreachable** | "unknown". | Never promote (there is nothing to promote) and reset the run. |
| **Witness unreachable** | Witness probe could not run. | Counts as **not "down"**: the run is reset. A missing vote never counts as a "down" vote. Alert if it lasts more than the confirmation window, because auto mode is then silently unable to act. |
| **Old primary comes back after a promote** (both think they are primary) | The old primary's agent answers again. | The old primary cannot start its database: the boot fence (section 5.4) refuses to start it without a lease for the current epoch, and the panel never gives it one. Alert "the old primary is back and fenced". **It never rejoins by itself**; rebuilding it as a replica is the manual procedure of replication.md. |
| **The panel's server is the primary** | (Refused before it can happen.) | Arming is refused. If roles change later so that the panel ends up on the primary or replica (for example after a manual switch), the mode disarms itself and alerts. |
| **The panel's server is the replica** | (Refused.) | Refused because the replica would vote for itself and because losing that one machine would remove the lease and the fresh replica at once, so the primary would stop itself: a replica failure would become a full outage. |

## 4. The algorithm

### 4.1 Vantage points and what each checks

Every tick (15 seconds while armed; 30 seconds in the existing watch) the panel gathers:

| From | What | How |
|---|---|---|
| **Replica's agent** | Its role; receiver state (PostgreSQL `pg_stat_wal_receiver`, MariaDB I/O and SQL threads); backlog and lag; the time of the last message it received by its own clock; its own TCP probe of the primary's database port and relay port. | `dbha.tick` (new, see section 11), which also keeps the replica's **own** run of "not receiving" (section 9). |
| **Witness's agent** | TCP probe of the primary's database port and relay port. | `pgrepl.probe` / `mdbrepl.probe`, extended with a fixed choice of port (the database port or the relay port the panel has registered; nothing else). |
| **Panel's server** | TCP probe of the primary's database port; whether the primary's relay answers; the primary's agent's answer. | The existing `panelDial`; the relay connection. |
| **Primary's agent** (the subject, not a vote) | Database unit state (running, failed, cleanly stopped, fenced); its role; whether its lease is held; whether it sees a fresh replica; its self-fence state. | `dbha.tick` on the primary, which is also the lease renewal (section 5.3). |

A TCP answer is not proof that the database is writable, but the rule is one-sided: **any answer from anywhere blocks**. A port that answers for the wrong reason can only prevent a promote, never cause one.

### 4.2 One sample

The existing pure functions (`assessFailover` for PostgreSQL, `assessMariaPromote` for MariaDB) stay as they are. A new pure function, `autoSample(evidence) -> {down | alive | suspect | unknown, reasons}`, is stricter:

* **down** only if **all** of: the replica's agent answers and it is a replica; it is not receiving; no probe from the replica, the witness or the panel got an answer on either port; and either the primary's agent is silent, or it answers and reports the database unit **failed** or **fenced** (not cleanly stopped, not running).
* **alive** if anything answers as the primary or the replica is receiving.
* **unknown** if the replica's or the witness's agent cannot be asked, or a probe could not run.
* **suspect** for every other mix (the existing verdicts' "signs disagree").

### 4.3 The run

The panel keeps, in memory only, a run of consecutive "down" samples measured on its monotonic clock.

* The run is reset by any sample that is not "down" and by any gap between samples of more than two ticks (a slow or restarted panel never counts as "still down").
* **Required:** at least **20 consecutive "down" samples** and at least **the minimum duration**, default **10 minutes**, never less than **5 minutes**, and never less than the lease deadline plus margin (section 5.3). The longest of these wins.
* Flapping: more than 3 resets of a run that had reached at least 2 minutes, within one hour, puts the mode in **hold** for 6 hours.

### 4.4 Lag and the data-loss limit

When a primary vanishes, how much it wrote that the replica never received cannot be measured. What can be bounded is the **time window** in which such writes could have happened:

```
loss bound = (latest moment the old primary could still have been writable)
           - (latest moment the replica is known to have received everything up to)
           + (the replica's apply lag at that moment)
```

* *Latest moment writable* is the **fence deadline** of section 5.3 (when the primary must have stopped itself), or, when the primary's agent answered and reported the database failed or fenced, the panel's send time of the request that first got that report.
* *Known received* is the last sample in which the replica was receiving with a known lag.
* Every time in this formula is the panel's own clock; nothing compares two hosts' clocks.

The rule:

* If the lag before the loss is **unknown** (no healthy sample in the last 10 minutes before the run started, or the replica had an error), **refuse** and alert.
* The admin sets **"accept data loss up to N seconds"** when arming. There is no default: without N the mode can arm only in dry-run. If the loss bound is above N, **refuse** and alert with both numbers. The arming screen shows the smallest N that can ever pass with the chosen timings (with the defaults below, about 2 minutes for a dead host), so no one arms a limit that can never be met and believes they are protected.
* A **planned** switch (the primary's agent answers and its database runs) is never automatic; the manual fenced promote already loses nothing.

Honest note: the bound is a worst case. In a real host crash the actual loss is usually the replica's lag at the instant of the crash, often well under a second; the bound is larger because the panel cannot tell a crash from a partition. Synchronous replication would make the bound zero for committed transactions, at the cost of stalling writes when the replica is down; it is an open question, not part of this design.

### 4.5 The decision function

A pure function, `autoDecide(config, history, now) -> {promote | wait | refuse(reason) | hold(reason)}`, kept apart from the handlers like the existing verdicts:

```
if mode is not armed-live, or paused, or held, or locked (section 7):   wait
if the panel's server is the primary or the replica:                    hold "topology"
if run.samples < 20 or run.duration < minimum:                          wait
if now < fence_deadline + margin:                                       wait
if no fence proof (section 5.1):                                        refuse "no fence proof"
if lag unknown:                                                         refuse "lag unknown"
if loss_bound > accept_loss:                                            refuse "loss bound N > limit M"
otherwise:                                                              promote
```

A "refuse" is sent once per run as an alert and puts the mode in **hold**: the mode does not keep trying while the evidence slowly changes. A person looks.

### 4.6 The promote sequence

1. Take the **persistent lock** (section 7): write `{state: promoting, epoch: e -> e+1, started, evidence}` to the panel's database before anything else. If that write fails, stop.
2. Audit `started`; send the `replication.auto.promoting` alert (best effort; a webhook that is down does not stop it, see section 14).
3. Mark epoch `e` as finished in the panel: no lease for epoch `e` is ever sent again, to anyone.
4. If the primary's agent answers: `dbha.fence` on it (stop the database, keep it stopped, check the boot fence is in place). If that fails or does not confirm, **abort**, alert, hold.
5. Gather the evidence once more and run `autoDecide` again. It must still say promote.
6. `dbha.promote` on the replica, with the new epoch, the panel's run start, the last lease send time, the loss bound and the limit. The replica's agent checks its own side (section 9) and runs the same promote steps as today (`pg_promote`; for MariaDB the `mdbrepl.promote` steps).
7. **OK:** record, disarm the mode (one promote per arming), set the cool-down, alert `replication.auto.promoted` with what the sites must do (section 6). **Refused** (the agent changed nothing): alert, hold. **Failed or timed out:** alert loudly that the state is unknown, hold. **There are no automatic retries.**

## 5. Fencing

### 5.1 What counts as proof

There is no power switch. A hard rule: **if the panel cannot show one of the following proofs, it alerts and does not promote.**

1. **Positive fence through the agent.** The primary's agent answered, ran `dbha.fence`, and reported the database unit stopped, the boot fence in place, and its own epoch marked finished. Proof that the primary is fenced, from the primary itself, over the pinned relay.
2. **Lease expiry.** The primary's agent had **acknowledged** an armed self-fence for the current epoch (with the boot fence installed and the fence check running), the panel's last lease send to it was at time `t`, and `now >= fence_deadline + margin` (below). Proof that, **if** the primary's software and clock still work, it has stopped its database.
3. **(Not built, open question.)** An outside power or cloud fence the admin configures. Josjis does not hold cloud credentials today, and a webhook that answers "200" is not proof that a machine is off.

Proof 2 is conditional and the residual risks (section 15) are about that condition.

### 5.2 Positive fence through the agent

`dbha.fence` on the primary (and the new `pgrepl.fence` / `pgrepl.unfence` pair for the manual PostgreSQL flow, matching MariaDB's):

* **Stops** the database service. For MariaDB this is stronger than `mdbrepl.fence` (which only sets `read_only`, and `read_only` does not stop `root` or accounts with `READ_ONLY ADMIN`). For PostgreSQL there is no reliable read-only switch: `default_transaction_read_only` can be overridden by any client with `SET`.
* Writes the fence marker (epoch, time, reason) to the agent's state.
* Checks the boot fence (5.4) is in place.
* Answers with what it did and the unit's state afterwards.

### 5.3 The lease and self-fencing

When the mode is armed (dry-run or live), the primary holds a **lease** from the panel.

* **Renewal.** Every tick the panel calls `dbha.tick` on the primary with `{epoch, valid_for: 60s}`. The agent starts a deadline of 60 seconds **on its own `CLOCK_BOOTTIME`** from the moment it receives the call (boot time keeps counting while the machine is suspended). It also writes the deadline as wall-clock time to its state, for restarts.
* **The panel's side.** The panel never compares clocks. It records the **send time of every renewal attempt**, including attempts that failed or timed out, because the primary may have received a request whose answer was lost. The lease must be considered alive until `last attempt sent + 60s`.
* **Fresh replica** (PostgreSQL). The primary's agent records, each time it looks, whether the replica's reply on the replication connection changed (`pg_stat_replication.reply_time` and `flush_lsn`; the standby sends one at least every `wal_receiver_status_interval`, set to 10 seconds by the managed settings file). It compares only its own successive readings, never the standby's clock. The replica is **fresh** while a new reply arrived within the last 30 seconds. One-way reachability or a half-open TCP connection does not produce replies, so it does not count.
* **Self-fence rule.** The primary stops its own database when **the lease has expired and the replica has not been fresh for 60 seconds**. Requiring both means a panel outage alone does not stop a healthy primary (its replica stays fresh), and a replica outage alone does not either (the panel renews). Losing both at once means the primary cannot tell whether it is the one that is cut off, so it stops.
* **The fence deadline** the panel uses is therefore `max(last lease attempt sent, last sample in which the replica was receiving + 30s) + 60s`, plus a **margin of 60 seconds** for the fence check interval, a slow `systemctl stop`, and clock rate drift. With the default timings, about 2.5 to 3 minutes after the cut. The minimum run duration (5 minutes, default 10) is always longer.
* **Where the check runs.** Not only in the agent's main loop: a separate systemd timer (`josjis-dbha-fence.timer`, every 5 seconds) runs a oneshot from the agent binary that reads the lease state and the replica's freshness from local PostgreSQL and stops the database when the rule says so. A hung agent does not disable it. If local PostgreSQL does not answer the freshness query, the replica counts as not fresh (fail toward fencing). The agent's own loop does the same check as a second line.
* **Agent restart.** On start, an armed primary whose stored deadline has passed, or whose state cannot be read, treats the lease as expired.

**MariaDB is different.** In asynchronous replication the primary gets no replies from its replica, so there is no "fresh replica" signal. A binlog dump thread that still exists proves nothing (heartbeats can sit in the kernel's send buffer for many minutes). Two options, see section 14:

* **Lease only**: the primary stops when it loses the panel's lease, whatever the replica does. Simple and certain, but the panel becomes part of the database's availability: a panel outage longer than the lease stops the primary.
* **Semi-synchronous heartbeat**: turn on MariaDB's built-in semi-sync with a short timeout, and have the primary's agent write a tiny heartbeat row every 5 seconds; an acknowledged heartbeat (`Rpl_semi_sync_master_status` still on and the acknowledged count rising) is the fresh signal. It also makes the replica near-lossless while semi-sync is on, and adds one private-network round trip to every commit.

Until one is chosen and tested, **MariaDB stays dry-run only.**

### 5.4 Coming back: the boot fence, and no automatic rejoin

A fenced or dead primary that reboots would otherwise start its database before the agent can act, and accept writes from sites on the same host. So arming installs a systemd drop-in on the primary's database unit:

```
[Service]
ExecStartPre=/usr/local/bin/josjis-agent dbha-may-start <engine>
```

which exits non-zero (and the unit does not start) unless `/run/josjis-agent/dbha/<engine>.lease-ok` exists. That file lives in `/run`, so it disappears at every reboot, and the agent creates it only while it holds a valid lease **for the current epoch with the primary role**. The panel never sends a lease for a finished epoch, so an old primary stays stopped after a promote whether it was fenced, crashed or partitioned.

* `Restart=` in the unit, an admin's `systemctl start`, a package upgrade's restart and a reboot all go through `ExecStartPre`, so none of them bring it back.
* After a **self-fence with no promote** (the cut healed before the minimum duration), the agent does **not** restart the database by itself. It alerts, and an admin runs `dbha.unfence` (fresh second factor, typed server name) once they have looked. Restarting automatically would be safe only if the panel's epoch is certainly current, and a self-fence is exactly the moment the panel's view is least trusted.
* **The old primary never rejoins by itself.** Its data has writes the new primary never saw; rebuilding it as a replica (making it empty, running setup the other way round) is the manual, destructive procedure of [replication.md](replication.md#putting-the-old-primary-back-as-a-replica). Nothing in the automatic mode calls `pgrepl.replica` or `mdbrepl.replica`.
* An admin with root on that server can always remove the drop-in by hand; this is documented as the recovery step for "the panel is gone for good".

The cost, stated in the arming screen: **while armed, the primary's database cannot start after a reboot until the panel answers.** A primary that reboots while the panel is down stays down.

### 5.5 What fencing here cannot do

* It does not power anything off, and cannot reach a primary whose kernel is frozen.
* It cannot stop writes during the time between a frozen machine resuming and the next fence check (at most a few seconds) if the resume happens after the promote. Those writes go to a database whose epoch is finished and are lost.
* It relies on the old primary's clock moving forward at roughly the right rate. A clock that stops (a paused virtual machine whose boot clock does not advance) delays the self-fence until it resumes.
* It does not stop someone with root on the old primary from removing the drop-in and starting the database.

## 6. Who repoints the applications

Today nothing changes the sites' database settings after a promote, and the automatic mode keeps it that way at first.

What the system **will** do:

* Promote, then alert with the new primary's private address, which sites the panel knows use the old one (WordPress sites the panel made use `localhost`, so they are only affected if they run on a database server; apps with their own environment values are listed when an environment value contains the old address), and the instruction to point the sites at the new primary.
* Later phase, optional: a **database floating address** with Keepalived, whose track script follows the agent's role and fence state (held only by a node whose database runs as a primary with a valid lease for the current epoch). VRRP has its own split brain under partition, but here a node that wrongly keeps the address has a stopped database, so connections fail instead of writing to the wrong place. Only on one network segment that carries VRRP, as for the web floating address ([multi-server.md](multi-server.md)).

What it **will not** do:

* Rewrite `wp-config.php`, environment values or other site settings during an incident. Editing many sites at the worst moment, from partial knowledge of who writes where, is a second source of failure; and the panel does not know every writer (cron jobs, apps on other servers, outside tools).
* Change DNS records. Josjis has no DNS provider integration, and a DNS record is cached by clients for its lifetime anyway.

And the applications themselves must cope: a long-running app (Node, Go, Python workers, connection pools) has to reconnect after its connections drop, retry with a pause, and not cache the old server's address forever. PHP opens a new connection on each request and usually recovers once its settings point at the right server. An app that reads from the replica's address will, after a promote, be reading from (and could write to) the new primary. The documentation will say this plainly: **automatic promote moves the database, not the applications.**

## 7. Rate limits, cool-down and the lock

* **One automatic promote per arming.** A successful promote disarms the mode (the new primary has no replica until a person rebuilds one).
* **Cool-down:** re-arming is refused for **24 hours** after an automatic promote, a refusal, or a hold, and the dry-run trial (section 8) starts again with the new pair.
* **Persistent lock.** The state `promoting` (step 1 of section 4.6) is in the panel's database. If the panel starts and finds it, it does **not** continue, retry or roll back: it holds, alerts "an automatic promote was in progress when the panel stopped; check both servers", and shows the recorded evidence. Only an admin (fresh second factor) can clear it.
* **The replica's agent keeps its own record.** `dbha.promote` writes the epoch and time to the agent's state before it promotes, and refuses a second automatic promote within the cool-down and for any epoch it has already used, whatever the panel says.
* The manual promote takes the same lock and, when it succeeds, disarms the automatic mode.

## 8. Kill switch, pause and dry-run

* **Off in one click.** Turning the mode off, or pausing it, needs no second factor (it only makes things safer, the same rule as other settings in [security.md](security.md)). Turning it **on**, and moving from dry-run to live, needs a fresh second factor and the typed names (section 9). `josjis replication auto off` does the same from the command line.
* **Pause for maintenance:** "pause for N hours" (at most 24), with an alert when it pauses and when it resumes. Stopping the primary's database on purpose needs a pause first; the mode does not promote over a cleanly stopped unit anyway (section 3), but a reboot of the primary's server looks like a dead host.
* **Local kill switch on the replica.** If the file `/etc/josjis-agent/no-auto-promote` exists, `dbha.promote` refuses. `/etc/josjis-agent` is outside every root the agent's file actions can write, and no action will create or delete anything there, so it works against a confused or compromised panel and can only be set by someone with root on the replica (`touch` it). The same file on the primary disables the self-fence timer (with a loud warning in the next `dbha.tick`, which puts the mode in hold, because a primary that will not fence itself removes the proof).
* **Dry-run is mandatory first.** Arming always starts in dry-run. In dry-run everything runs (samples, runs, lease renewals, the decision function), but the lease is in **observe** mode on the primary (the fence check logs and reports "would have stopped the database" instead of stopping it; the boot fence is installed but `lease-ok` is always present) and `promote` becomes the `replication.auto.would_promote` alert with the full evidence and the loss bound. Moving to live is refused until **14 days** of dry-run with the same primary, replica and witness, and until every "would have promoted" and "would have self-fenced" event of the trial has been marked by an admin as right or wrong. A "wrong" one resets the trial.

## 9. Arming, the second factor, and the agent's own checks

An automatic action has no person. The existing rule is that sensitive agent actions need the panel's statement of a second factor in the last five minutes; an automatic promote at 3 a.m. cannot honestly make that statement, and **the panel must not fake one**. So:

* **Arming is the human step.** An admin, with a fresh second factor, types the names of the primary, the replica and the witness and the loss limit N in seconds, and sees the costs (four machines, the boot fence, the panel in the primary's start path, the smallest N that can pass). The panel then calls `dbha.arm` (admin, sensitive) on the primary and the replica. Each agent writes an **arming record** to its own root-only state: engine, role, the peer's address, epoch, mode (observe or live), the timings, N, the admin's name and the time. Going from dry-run to live repeats all of this.
* **The automatic actions are separate actions**, run as the fixed actor `failover-auto` with the operator role and no second factor: `dbha.tick`, `dbha.fence`, `dbha.promote`. Each refuses unless its own agent holds a matching arming record, so the automatic path cannot reach a server that an admin did not arm with a fresh code. The interactive `pgrepl.promote` and `mdbrepl.promote` keep their second-factor requirement unchanged.
* **The replica's agent re-checks its own side** before an automatic promote, using only what it knows itself:
  * it holds a live arming record for this epoch, the cool-down has passed, the local kill switch is absent;
  * **its own run**: from its own `dbha.tick` observations, on its own boot clock, it has not been receiving for at least the minimum duration, with no gap in observations longer than three ticks (so a panel bug cannot shorten the window);
  * its own probe of the primary's database and relay ports gets no answer **now**;
  * the panel's loss bound is at most N, and its own estimate (its own last received time to now, minus the time it has not been receiving) does not contradict it;
  * the existing promote checks (it is a replica; MariaDB: no SQL error, everything received applied).
* **Order.** Arm the primary's self-fence first and see it acknowledged on several ticks, then arm the replica. Disarm in reverse: the replica first, then the primary. The panel enforces this; the agents cannot see each other.
* **Honest limit.** By the threat model, a compromised panel is an administrator with a fresh code: it can arm, or simply call the interactive promote. The arming records protect against panel **bugs** and leave a trail on each agent; they do not protect against a compromised panel, and nothing in this design claims they do. The local kill switch is the one control the panel cannot undo.

## 10. Audit and alerts

Every state change is in the panel's audit log, and every `dbha.*` call in the agent's (as `failover-auto`, or as the admin for arming). The decision function's inputs are stored with each decision so a refused or performed promote can be explained afterwards.

| Alert (webhook event) | When |
|---|---|
| `replication.auto.armed` / `.disarmed` / `.live` | Mode changes, with who and the settings. |
| `replication.auto.paused` / `.resumed` / `.held` | Pause, end of pause, hold (with the reason: flapping, refusal, topology, kill switch, lock). |
| `replication.auto.would_promote` | Dry-run: the decision function said promote. |
| `replication.auto.would_self_fence` | Dry-run: the primary's check would have stopped the database. |
| `replication.auto.blind` | The witness or the replica cannot be asked for longer than the confirmation window: the mode cannot act. |
| `replication.auto.refused` | The run reached the threshold but a rule refused (no fence proof, lag unknown, loss bound over the limit). |
| `replication.auto.promoting` / `.promoted` / `.failed` | The promote sequence. `.promoted` carries the instructions of section 6. |
| `replication.auto.self_fenced` | The primary reports (on its next answer) that it stopped its database. |
| `replication.auto.old_primary_back` | A fenced or finished-epoch primary answers again; it stays stopped. |
| `replication.auto.lock` | The panel found a promote in progress at start. |

The existing `replication.primary_down` and `replication.primary_back` stay.

## 11. Agent actions

| Action | Role, factor | Where | What |
|---|---|---|---|
| `dbha.arm` | admin, fresh code | primary, replica | Writes the arming record. On the primary: installs the boot-fence drop-in and the fence timer, sets the PostgreSQL timeouts in the managed file (`wal_sender_timeout`, `wal_receiver_status_interval`). Typed fields only. |
| `dbha.disarm` | operator on the replica (safer direction); admin, fresh code, on the primary (removing the self-fence weakens) | both | Removes the record; on the primary, removes the timer and drop-in. |
| `dbha.tick` | operator (`failover-auto`) | primary, replica | Primary: renews the lease for the given epoch, reports database unit state, fresh-replica state, fence state. Replica: reports receiver state and lag, records its own observations for its own run. Refuses without an arming record. |
| `dbha.fence` | operator (`failover-auto`), only when armed; admin, fresh code, otherwise | primary | Stops the database, records the fence, checks the boot fence. Only fences; never starts anything. |
| `dbha.unfence` | admin, fresh code, typed server name | primary | Lets a self-fenced primary start again when no promote happened (current epoch only). |
| `dbha.promote` | operator (`failover-auto`), only when armed live | replica | The checks of section 9, then the existing promote steps, then the new epoch and the disarm. |
| `pgrepl.fence` / `pgrepl.unfence` | admin, fresh code | primary | The PostgreSQL counterpart of `mdbrepl.fence` for the manual flow (stop and keep stopped). |
| `pgrepl.probe` / `mdbrepl.probe` | operator (existing) | witness, replica | Gain a fixed `port` choice: the database port or the registered relay port. |

Plus the oneshot `josjis-agent dbha-check` (fence timer) and `josjis-agent dbha-may-start` (boot fence): no network input, read the agent's state and local database only. Every action gets a malicious-input test like the others, and the permissions page lists them.

## 12. Tests

* **The pure functions:** `autoSample`, the run, `autoDecide`, the loss bound, the self-fence rule and the replica's own run, table-tested over every combination, as `assessFailover` and `assessMariaPromote` are today.
* **A partition simulator** (deterministic, seeded, fake clocks per host with drift and pauses): nodes (primary, replica, panel, witness, app servers), their database and agent states, a directed reachability matrix between every pair, and the real decision code. Random event sequences: crash and restart of each process or host, directed partitions and heals, slow or lost replies, agent hang, fence timer missing, panel restart (including during a promote), a frozen VM resuming, clock drift, webhook down.
* **Properties** checked after every event:
  1. **Never two writable primaries in the simulator's ground truth** at the same instant, except inside the explicitly modelled frozen-VM-resume window, which must be shorter than the fence check interval and must only occur in sequences that contain a freeze.
  2. No promote before `run >= minimum`, before the fence deadline plus margin, without a fence proof, or with a loss bound over N.
  3. At most one automatic promote per arming, none during the cool-down, none while paused, held, locked or with the kill switch present.
  4. A panel restart never continues a promote, and a gap in samples never extends a run.
  5. An old primary never starts its database after a promote, through reboots, `Restart=`, and manual starts through the agent.
  6. A panel outage alone, or a replica outage alone, never stops a healthy PostgreSQL primary.
* **Model check** of short sequences exhaustively (every ordering of up to about eight events over the four nodes), in addition to long random runs.
* **Real servers before any live phase** (the manual flows are themselves still untested on real servers, see [todo.md](todo.md)): four virtual machines; kill the primary in the middle of writes; partition with `nft` rules (symmetric, one-way, panel only, replica only, primary with its local sites); suspend and resume the primary's VM; reboot a fenced primary; measure the real loss against the bound; check the sites reconnect.

## 13. Phases

Each phase is released and lived with before the next. Every phase can be stopped at.

1. **Dry-run detection, panel only.** The witness, the stricter sample, the run, the decision function and the loss bound, with `would_promote` and `blind` alerts. No agent changes except the probe's `port` choice. Both engines (this also gives MariaDB the background watch it lacks).
2. **The lease in observe mode.** `dbha.arm`, `dbha.tick`, the fence timer and the boot fence, with `lease-ok` always present and the fence check only reporting `would_self_fence`. `pgrepl.fence` for the manual flow. Measures how often the self-fence rule would fire in real life.
3. **Self-fencing for real, still no automatic promote.** The primary stops itself when it is cut off from both the panel and its replica, and stays stopped after a reboot until a lease or an admin allows it. This alone removes the worst manual-failover mistake (promoting while the old primary is secretly alive) and is useful without phase 4.
4. **Automatic promote, PostgreSQL only**, after real-server tests, behind the 14-day dry-run, the typed arming and the kill switch.
5. **MariaDB**, once the freshness signal (section 5.3) is chosen and tested.
6. **Optional:** the database floating address (section 6).

## 14. Open questions

Recommended answers in bold.

1. **Witness:** must it be a separate managed server, or may the panel's own server count as the third vantage point when it is neither database server? **A separate managed server; the panel's server is a fourth view, not the third vote.** That is what "a third vantage point" was asked to mean, and it costs one small machine.
2. **A "witness only" install profile** (agent and relay, no web server or databases)? **Yes, but later; any existing Josjis server works as a witness from phase 1.**
3. **Default minimum duration:** 5 minutes (the floor) or longer? **10 minutes by default, 5 minutes as the floor, never shorter.** A few extra minutes of downtime are cheap next to a split brain.
4. **Loss limit:** may the mode arm live without N? **No. N is required for live mode, has no default, and the screen shows the smallest N that can ever pass.**
5. **Synchronous replication** to make the loss bound zero? **Not in this design.** With one replica it stalls every write when the replica is down; offer it later as a separate, explicit choice.
6. **MariaDB freshness:** lease only (the panel in the primary's availability path) or semi-sync heartbeat? **Semi-sync heartbeat, built after PostgreSQL's automatic mode has been lived with; MariaDB stays dry-run until then.**
7. **Self-fence recovery:** should a self-fenced primary restart by itself when the cut heals and no promote happened? **No. A person unfences it.**
8. **Webhook down at promote time:** promote anyway or wait? **Promote anyway (the alert is best effort), but arming requires a webhook that delivered a test alert, and a failed delivery is retried and shown in the panel.**
9. **Outside power or cloud fencing** (a provider API with credentials the admin gives)? **Not now.** It would mean holding cloud credentials that can turn machines off; revisit only if users ask and the provider API can confirm the machine is off.
10. **Dry-run trial length:** 14 days, with every event classified? **Yes.**
11. **Repointing sites automatically:** **No.** Alert with the list; the floating database address is an optional later phase.
12. **Re-arming after a promote:** automatic once a new replica is built? **No. 24-hour cool-down, then a new dry-run trial, then a person arms it again.**

## 15. Residual risks no design removes

* **Writes in the gap are lost.** Between the moment a primary is cut off (or dies) and the moment it stops itself, it may accept writes that never reach the replica. The loss bound limits how long that gap can be; it does not make it zero. Without synchronous replication, an automatic promote can always lose the last writes.
* **Self-fencing is cooperative.** It needs the old primary's kernel, its clock, systemd and a small Josjis check to keep working. A frozen machine that resumes after the promote can take writes for a few seconds; a machine whose clock stops does not fence until it moves; root on the old primary can remove the boot fence. A power or cloud fence would close these; Josjis does not have one.
* **Vantage points can all be wrong together.** If the primary, its writers and nothing else are on one side of a cut, every view says "dead". The design does not try to see through that; it relies on the fence.
* **A compromised panel is an administrator.** It can arm the mode, fake evidence or call the interactive promote with a stated second factor. The local kill switch on the replica is the only control it cannot remove.
* **The panel becomes part of the primary's start path.** While armed, a primary whose server reboots while the panel is down stays down. For MariaDB with a lease-only fence, a long panel outage would stop the primary.
* **Applications decide whether they recover.** A promote moves the database; an app with cached connections, a hard-coded address or no retry stays broken until someone fixes it.
* **Replication copies mistakes.** A dropped table is dropped on the replica too. Backups remain the way back, automatic mode or not.
* **More moving parts.** Every piece added here (timers, drop-ins, leases, epochs) is something that can be misconfigured or fail in a way the tests did not foresee. That is the main argument for keeping the mode off by default, starting in dry-run, and for using a dedicated tool when the stakes are high.
