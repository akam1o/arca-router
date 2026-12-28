# v1.0–v1.3 validation results

English | [日本語](readiness.ja.md)

**The nine-hour run showed no operational issues.** Based on those results, we consider nine hours of continuous testing sufficient for v1.0. For longer deployments, please report suspected growth with uptime, workload and time series for live heap after GC, RSS and SQLite history size.

Only Debian 12 and 13 (amd64) are supported for v1.0. AlmaLinux measurements below are historical.

## v1.3 development: HA and recovery

### v1.3.0~rc2 (`61baa21`) package regression

For each OS, we installed the candidate DEB in a disposable KVM guest for the upgrade test and extracted the same package into isolated namespaces for fault injection. These are not final release artifacts.

| Measurement | Debian 12 | Debian 13 |
|---|---:|---:|
| Official v1.2.1 → RC2 → v1.2.1 replies / maximum gap | 1,500 / 36.82 ms | 1,500 / 29.49 ms |
| VRRP master failure to standby delivery (IPv4 / IPv6, 100 ms advertisements, one trial each) | 447 / 292 ms | 358 / 308 ms |
| Maximum reply gap on standalone VPP restart | 696.08 ms | 752.00 ms |
| API availability to configuration restore upper bound after 60 s offline | 236.01 ms | 225.11 ms |
| Restore upper bound including LCP name conflict, rollback and retry | 354.32 ms | 339.81 ms |

Online backup, reloading the old configuration, adding and withdrawing 10,000 static routes and 25,000 BGP prefixes per family passed. There were no gaps between reply sequence numbers during separate routerd and FRR restarts or etcd quorum loss with delay and loss. One outbound request was outstanding at shutdown in the Debian 12 quorum test. Both OSes returned HTTP 504 for writes without quorum and reached configuration version 3 after recovery.

RC1 retried the stale socket during extended outages. On Debian 12, replay finished about 2.1 s after the CLI appeared. After detecting local exit, RC2 waits for socket replacement or an API response before deciding whether to reconnect. The extended outage test used `--cycles 1 --period 80 --downtime 60 --receive-buffer 4194304`. The one-second receive gap target excludes this intentional 60-second outage.

Each OS ran two ten-minute trials at about 93 Mbit/s, comparing the default receiver buffer (212,992 bytes) with `--receive-buffer 4194304` (8 MiB effective). Across 40 cycles, pause detection took 39.9–74.0 ms, restore upper bounds were 179.1–259.6 ms and the maximum receive gap was under 662 ms. The bound runs from the last observation without the new socket to observation of the restore log.

**Closed: sequence gaps outside fault windows.** The most likely cause of the earlier gaps was UDP socket drops when the test receiver's buffer filled. No gaps occurred outside fault windows in any of the four RC2 trials. Including faults, the default buffer recorded 1,163 socket drops on Debian 12 and 728 on Debian 13. With the larger buffer, both recorded zero socket drops. Sequence gaps during faults persisted even with the larger buffer.

### Earlier development measurements

Debian 12 and 13 amd64 VMs, private namespaces, VPP 26.10, extracted development packages. Measurements below are not release guarantees.

- `8df28f7`: with 100 ms VRRP advertisements, all six primary failures resumed forwarding within 382–443 ms (rounded, 50 ms UDP sampling, 7–8 missing packets). Status converged separately in 507–1,017 ms. With 100 ms BFD × 3, one of six BFD failures exceeded 500 ms (509.31 ms).
- `378566d`: polling BFD every 50 ms via vtysh still missed the 500 ms target in all three Debian 12 trials (548–662 ms), versus 391–430 ms on Debian 13. Across four VPP restarts the maximum reply gaps were 736–904.06 ms; separate routerd and FRR restarts lost no sequence numbers.
- `378566d`, separate forced restarts with `--recovery-neighbors=10.42.1.2,2001:db8:2::2`: all six **upper bounds** on API-ready to configuration restoration were 246.68–497.38 ms. We timed from the last observation without the replacement API socket to observing the restoration log. This includes time before readiness; it does not measure failure detection. Dynamic ARP and NDP entries appeared 253.09–512.37 ms after CLI observation. The optional probes use VPP ping for up to eight directly connected default-table neighbors on untagged unit 0.
- FRR alone on both OSes retained a stale BGP path in the Linux FIB during a peer bgpd crash and refreshed it after restart. IPv6 VRRP elected a new master and NDP resolved the virtual MAC again.
- `8df28f7`: both three-member etcd labs exercised 25 ms delay and 2% random loss on majority links, then quorum loss and rejoin. Separately, `ARCA_TEST_ETCD=/path/to/etcd go test -race ./pkg/datastore -run TestEtcdLeaderFailover -count=1` passed locally with etcd 3.6.7: actual leader paused, replacement elected, only the lock owner committed, minority commit failed and all three running configurations agreed after rejoin.

Follow-up trials used locally built binaries in the same VM labs:

- `d4d9368`: SIGKILL request to routerd detection log took 2.57–27.19 ms in six runs, including log sampling. Kernel exit took 187–265 ms. Linux task exit flags provide an early hint; pidfd, socket and API checks remain available. These results do not cover a hung process. API restoration upper bounds were 245.11–437.80 ms.
- `--rollback`: reserving the second LCP name forced a partial replay. Both OSes removed the first TAP, preserved the unrelated device and retried after the conflict cleared. Socket-to-restore upper bounds including the conflict were 459.12 ms (12) and 357.20 ms (13).
- `486c293`: before and after master failure on both OSes, the receiver got 49/50 IPv6 UDP probes per window via VPP with hop limit 63. Fresh multicast NDP, unicast reachability probes and withdrawal passed. These windows excluded the transition. IPv4 regression: 394 ms (12), 348 ms (13).

### Continuous IPv6 probes and repeated VPP failures

The `c0fb713` development work added 10 ms UDP probes throughout IPv6 takeover. With 100 ms VRRP advertisements, the time from killing the master to first delivery through the standby was 356, 340 and 368 ms on Debian 12 and 352, 368 and 292 ms on Debian 13 (rounded). All six passed the unrounded 500 ms check. Each transition lost 28–35 probes. This trial preceded the GoVPP retry change.

On each VM we ran two ten-minute trials with 1,200-byte IPv4 UDP payloads. Each minute we committed a description, paused VPP with SIGSTOP, resumed the same PID, then killed and replaced VPP and checked the LCP pairs and committed version. Before tuning, 9/20 restart windows exceeded one second. A diagnostic run showed a 502 ms connection step. We reduced GoVPP's retry interval from 500 to 25 ms within the same 1.5 s budget and let the socket watcher handle the first second after exit.

| After tuning | Debian 12 | Debian 13 |
|---|---:|---:|
| Received payload rate | 93.13 Mbit/s | 93.45 Mbit/s |
| Pause to API timeout log, 10 trials | 37.91–69.75 ms | 39.84–75.63 ms |
| Longest receive gap, before → after | 1,413.68 → 887.91 ms | 1,159.58 → 757.45 ms |
| Received / missing, including faults | 5,825,698 / 65,402 | 5,843,877 / 61,971 |
| Missing outside fault windows | 0 | 0 |

Normal samples exclude any one-second bucket overlapping the pause through one second after the restoration log. The monitor checks every 40 ms with a 35 ms deadline and skips probes while the plugin write lock is busy. A timeout alone does not authorize replay. SIGSTOP simulates API unresponsiveness, not a forwarding-only hang. These VM trials do not measure physical link capacity or day-long stability.

### Staged socket backoff (`033ca01`)

The fixed 25 ms setting above was an intermediate build. After a failed socket connection, GoVPP now retries at 25 ms × 10, 50 ms × 5, 100 ms × 5 and 500 ms × 1. Success resets the schedule. One connection loop allows 21 retries instead of 60; the scheduled waits total 1.5 s, excluding socket readiness, I/O and outer retries. A simulated unavailable listener verified all 22 dial times including the initial attempt.

Two more ten-minute runs per OS at 93.2–93.6 Mbit/s passed all 40 restart and stall timing checks. Maximum receive gaps were 690/822 ms on Debian 12 and 959/699 ms on Debian 13. Outside fault windows, the runs recorded 38/2 missing sequences on Debian 12 and 2/0 on Debian 13. Only the second run recorded receiver socket drops. Its two missing sequences coincided with two kernel socket drops in the same Debian 12 sample.

Run each lab inside a fresh `sudo unshare -nm --propagation private -pf --kill-child --mount-proc` using `python3 -u scripts/` followed by the script name and arguments below. Use a new private evidence directory for each run.

```text
ha-lab.py ROOT --etcd ETCD --interval-ms 100 --track-test 50 --evidence-dir DIR
ha-lab.py ROOT --etcd ETCD --quorum --impair --evidence-dir DIR
ha-lab.py ROOT --etcd ETCD --ipv6 --interval-ms 100 --evidence-dir DIR
neighbor-lab.py ROOT --evidence-dir DIR
neighbor-lab.py ROOT --rollback --evidence-dir DIR
recovery-load-lab.py ROOT --cycles 10 --period 60 --evidence-dir DIR
frr-ha-lab.py --evidence-dir DIR
```

Offline checks: `python3 scripts/ha-report.py DIR --ipv6 --package-dir ROOT --require-500ms` and `python3 scripts/recovery-load-lab.py --replay --evidence-dir DIR --require-targets`. The latter checks pause detection ≤100 ms, maximum UDP gap ≤1 s and zero missing sequence numbers outside fault windows.

Replay the first run with `python3 scripts/ha-report.py DIR --package-dir ROOT --track-test 50 --require-500ms`. The BFD interval is independent of the VRRP interval. For a primary crash omit `--track-test 50` from both commands.

## Post-release BGP trials: 100,000 prefixes per family

On 2026-12-15 we extracted the official v1.0.0 DEBs into isolated labs.
These are **forced socket sizes**, not package defaults or capacity guarantees.
The 8 MiB jump test (100 → 1,000 → 10,000 → 25,000 → 0) passed once on
each OS with 316/316 replies per family on Debian 12 and 274/274 on Debian 13.

The larger trial started at 1,000, then 10,000 and increments of 5,000 to
100,000 each for IPv4 and IPv6. Both sessions withdrew everything at once.
Times include reading and checking the three tables. RSS is the snapshot
at 100,000, in KiB, ordered VPP / routerd / zebra / bgpd.

| Debian | Effective buffer | Last increment / withdrawal (ms) | RSS (KiB) | Result |
| --- | --- | --- | --- | --- |
| 12 | 8 MiB | 11,695 / 6,562 | 570352 / 38512 / 678760 / 152176 | Pass: IPv4 4811/4811, IPv6 4810/4810 |
| 13 | 8 MiB | 19,460 / 6,547 | 570432 / 37704 / 150396 / 172200 | **Fail**: 10,326 sampled drops and socket replacement during withdrawal |
| 13 | 16 MiB | 16,928 / 4,848 | 583468 / 39344 / 149628 / 172052 | Pass: 3920/3920 in each family |

The failed run reconverged, but the replacement socket had only 425,984
bytes. One successful retry at 16 MiB does not establish a safe minimum.

### Packaged defaults on `a3cdf49`

Both initial disposable guest runs at 8 MiB failed. On Debian 12 the IPv6
output queue reached 356 at 95,000 prefixes per family and the session
dropped on the next increase. Debian 13 reached 384 queued messages at
100,000 and the connection reset on withdrawal. The test speaker did not
read FRR advertisements after establishment. `262ffc1` adds receive
handling. These failures do not establish a router capacity limit.

After fixing the speaker, Debian 13 passed addition and withdrawal at
100,000 per family with the same package and defaults. The last increment
took 28,248 ms and full withdrawal 10,869 ms. No Netlink drops or socket
replacement occurred. IPv4 received 6,969/6,970 replies and IPv6
6,972/6,973, each with one outstanding request at shutdown. On Debian 12
the IPv6 output queue was empty at 90,000 but retrieving the IPv6 zebra
table at 95,000 hit the 12-second command timeout. `8b27091` allows 45
seconds for full dumps and still includes collection time in the results.

### Debian 12: packaged defaults on `8b27091`

Upgrading v1.0.0 to `1.2.0~dev-1~debian12` and restoring v1.0.0 with
SQLite yielded 1,500/1,500 replies and a maximum gap of 48.32 ms.
Adding and withdrawing 10,000 static routes took 25,573 / 9,162 ms.
Candidate DEB SHA256: `bd797e1a063ecbca7712ff9486d9369f0dbe457d90962cc115e2cccf651424c6`.

With the default 8 MiB effective buffer, both sessions stayed established
through staged additions to 100,000 per family and full withdrawal.
Verification of the last increment and withdrawal took 43,046 / 9,153 ms.
RSS at 100,000 was 570860 / 36000 / 524632 / 150528 KiB for VPP / routerd /
zebra / bgpd.

IPv4 received 8,914/8,914 replies, IPv6 8,914/8,915 (one outstanding
at shutdown). There were no sequence gaps between replies, but maximum
reply gaps were 985.411 / 985.338 ms. No Netlink drops or socket changes
were observed. Samples were up to 4,551.784 ms apart, so these results
cannot exclude brief queue spikes or guarantee low latency.

Across all three Debian 12 guests (25,000 / 50,000 / 100,000 BGP prefixes
per family), upgrade and rollback delivered 1,500/1,500 replies each.
Maximum gaps were 54.84 / 53.43 / 48.32 ms. All three static runs passed.

In a separate isolated run with an 8 MiB forced socket, the same build
went from 10,000 to 25,000 per family, then withdrew and restored the
last 15,000 three times. Verification took 3,788 / 3,498 / 3,755 ms for
partial withdrawal and 6,365 / 6,258 / 6,519 ms for restoration.
Both sessions survived full withdrawal. IPv4 received 1,064/1,064 and
IPv6 1,063/1,063 replies. Netlink recorded no loss or socket change.

### Debian 12: HA regression on `8b27091`

At 200 ms advertisements and 60 seconds per hold window, the three
VRRP trials resumed forwarding after 688 / 693 / 748 ms with 13 / 13 / 14
missing UDP packets. HA status followed at 3,014 / 3,014 / 3,019 ms.
During the separate three-member etcd partition, the write without
quorum failed with HTTP 500: etcd returned gRPC `Unknown` with the
message `context deadline exceeded` on the legacy lock check. The
configuration stayed at version 2 until recovery and finished at version
3, revision 14. The forward probe received 245/246 replies (one outstanding
at shutdown) and the reverse probe received 241/241.

### Debian 13: packaged defaults and HA on `8b27091`

Candidate `1.2.0~dev-1~debian13` DEB SHA256:
`9b510652972c7d600d8ccc57b49e8326d2b95d4b21221c7b55764e4652005571`.
All three guests (25,000 / 50,000 / 100,000 BGP prefixes per family)
delivered 1,500/1,500 replies during upgrade from v1.0.0 and restoration
of the previous package and SQLite. Maximum gaps were 33.31 / 28.03 /
35.77 ms. Adding and removing 10,000 static routes took 33,686 / 10,948,
33,917 / 12,558 and 53,286 / 17,769 ms respectively.

With the default 8 MiB effective socket, verification of the last increment
to 100,000 per family and full withdrawal took 29,663 / 13,121 ms. Both
sessions stayed up. IPv4 delivered 8,717/8,717 and IPv6 8,714/8,714 replies,
with maximum gaps of 620.924 / 621.198 ms. No Netlink drops or socket
changes were observed; the longest sampling gap was 1,483.549 ms.
RSS at 100,000 was 577352 / 38388 / 152548 / 170280 KiB for VPP / routerd /
zebra / bgpd.

At 200 ms advertisements and 60 seconds per hold window, VRRP forwarding
resumed after 739 / 746 / 607 ms, missing 14 / 14 / 11 UDP packets. HA
status followed at 3,022 / 3,522 / 3,523 ms. Loss of etcd quorum returned
HTTP 504; recovery ended at version 3, revision 14 with 306/306 forward
and 302/302 reverse replies.

### Repeated updates and quorum loss

On `8b27091`, Debian 13 failed the same three 15,000-prefix cycles at
forced 8 MiB. Netlink drops peaked at 6,035 and the replacement socket
had 425,984 bytes. At forced 16 MiB both systems passed all three cycles,
including session continuity and full withdrawal. Debian 12 received
803/803 replies per family. Debian 13 received 688/689 IPv4 (one outstanding
at stop) and 689/689 IPv6. These socket overrides bypass the package floor.

The same burst on `681f797` with the **packaged 8 MiB effective buffer**
passed on Debian 12 (1,309/1,310 replies per family, one outstanding at
stop). Debian 13 failed despite matching final tables. Three socket
changes were observed; the per-socket drop counters peaked at 453, 502,
646 and 0. This accounts for at least 1,601 lost notifications, even
though the last socket still had 8 MiB and reported zero drops. The
forced 8 MiB run above had six changes and at least 10,684 drops.
These lower bounds sum each socket's highest sampled counter, subtracting
the initial count. Drops between the last sample and close can be missed.

On `681f797`, all three quorum-loss trials per OS returned HTTP 504 for
the failed write and reached revision 14 after recovery. Forward/reverse
replies totaled 678/666 on Debian 12 and 914/902 on Debian 13, with no
missing replies. The fix maps the exact datastore RPC deadline to a
timeout without exposing internal details.

### Debian 12: packaged 16 MiB target (`ffa3b8a`)

The service raised a 212,992-byte ceiling to 8 MiB and preserved a
16 MiB ceiling. The corresponding live sockets measured 16 and 32 MiB.
With the lower starting ceiling, three 15,000-prefix withdrawal and
restoration cycles passed (1,503/1,503 replies per family). Upgrade and
rollback delivered 1,500/1,500 replies, maximum gap 44.16 ms.

The first staged 100,000 run **failed**. At 75,000 per family both reply
streams paused for 1,120.089 ms, exceeding the one-second limit. IPv4
received 9,874/9,875 (one outstanding at stop), IPv6 9,872/9,872.
No Netlink drop or socket change was observed. The last increase and
withdrawal took 39,038 / 12,375 ms including verification. The trace
does not identify the cause of the pause. `c597277` timestamps each
table dump and skips downstream reads for already incomplete zebra
samples. Passing checkpoints still require all three tables.

The instrumented retry also failed. At 90,000 prefixes per family, the
longest IPv4 / IPv6 gaps were 2,497.912 / 2,460.260 ms. All gaps above
one second fell within IPv6 zebra JSON collection at 60,000 or 90,000.
This is a timing correlation, not proof of the cause. All 9,014 IPv4
and 9,009 IPv6 requests received replies. There were no observed Netlink
drops or socket changes.

Two separate 50,000-profile guests stopped during the v1.0.0 baseline:
three requests returned three replies plus two duplicates. No candidate
upgrade or BGP measurement took place. Disabling kernel IPv4 forwarding
and ARP on the underlying veth ports did not prevent the second failure.
After aligning CE transmit offload settings, another guest passed the
baseline but kernel forwarding was enabled again at the post-upgrade check.
Subsequent runs use guest-only routing rules to exclude the CE transit
flow from Linux forwarding across service reloads.

The two-vCPU placement comparison also **failed**. At 90,000 per family
during the IPv6 zebra dump, maximum IPv4 / IPv6 reply gaps reached
4,303.939 / 4,303.941 ms. All 7,690 / 7,688 probes returned. Maximum
RTTs were only 656.628 / 656.636 ms. The IPv4 replies bounding the longest
gap had RTTs of 14.9 and 22.2 ms. A pause in observed replies does not
establish a forwarding outage of that duration. The unchanged VPP service
invocation and the 49.48 ms maximum upgrade gap were verified separately;
the two replies bounding that gap were both during rollback.

### Debian 13: packaged 16 MiB target (`ffa3b8a`)

The three 15,000-prefix withdrawal and restoration cycles passed. IPv4
received 1,277/1,278 and IPv6 1,274/1,275 replies, each with one request
outstanding at shutdown. Neither this run nor the separate staged
100,000 run showed Netlink drops, socket replacement or a session reset.
The two upgrade and rollback windows each delivered 1,500/1,500 replies
(maximum gaps 31.98 and 50.85 ms).

The last increment to 100,000 per family and full withdrawal took
29,699 / 12,030 ms including verification. IPv4 received 8,767/8,767
and IPv6 8,765/8,765 replies; maximum gaps were 755.353 / 839.743 ms.
Netlink sampling gaps reached 1,821.185 ms. This run predates the table
collection change in `c597277`.

The third guest (50,000 per family) passed with maximum IPv4 / IPv6
reply gaps of 247.986 / 240.059 ms during BGP. The earlier upgrade and
rollback window recorded 1,500/1,500 replies but a **1,136.42 ms gap**
(maximum RTT 1,132.605 ms). This window checks sequence continuity;
the BGP one-second check applies separately. The console did not identify
the upgrade phase in which that delay occurred.

| `ffa3b8a` candidate DEB | SHA256 |
| --- | --- |
| Debian 12 | `7a08e5747e7d0a53b86223e524378b9adf4381c9a9d4a21cbb36eda365612b22` |
| Debian 13 | `cfa5d74c1c1c4c216b5eddfeb7243ac04059c37ee1fee50d5572a62f275874d6` |

## Debian 12: faster VRRP status refresh (`8729d56`)

All seven runs passed the one-second forwarding check and matched offline
replay. Times are in milliseconds, in trial order. Each hold applies both
during the outage and after rejoin.

| Advertisement (ms) | Hold (s) | Forwarding | Healthy master status | Missing UDP packets |
| --- | --- | --- | --- | --- |
| 200 | 60 | 606 / 793 / 802 | 1,009 / 1,010 / 1,012 | 12 / 15 / 15 |
| 100 | 60 | 442 / 371 / 356 | 1,008 / 1,017 / 508 | 8 / 7 / 7 |
| 200 | 600 | 747 | 1,512 | 14 |

The long run received 24,043 packets. All runs advanced from version 2,
revision 10 to version 3, revision 14. The one-second limit applies to
forwarding, not to observing a healthy master.

The same DEB (`a1af6ce50b9f0f114de57ef885428db20a39baeded1afb43748418eeee12be76`)
passed upgrade and rollback with 1,500/1,500 replies and an unchanged VPP
invocation. The maximum gap was 41.38 ms during rollback. Three 15k BGP
withdrawal and re-addition cycles at 16 MiB effective passed with no
Netlink drops. Each family received 1,602/1,603 replies with one pending
at shutdown. Maximum IPv4 / IPv6 gaps were 446.703 / 432.484 ms.

The separate Debian 12 100k run **failed** the one-second reply gap
check. At 90k per family, gaps reached 1,504.036 / 1,408.036 ms, both
after table collection for a family and outside the timed dump commands.
IPv4 received 8,848/8,848 and IPv6 8,865/8,866 with one pending at stop.
There were no internal sequence gaps, Netlink drops or socket changes.
The last increment and withdrawal took 42,931.529 / 10,033.956 ms including
compression. Later measurements time verification and compression separately
and escape raw output in 64 KiB chunks before gzip compression.

## Debian 13: faster VRRP status refresh (`8729d56`)

All seven runs passed the forwarding target and matched offline replay.
With 100 ms advertisements, healthy master status was observed in 1,015 ms
in all three trials, down from 3,028–3,530 ms on `ffa3b8a`. Forwarding
resumed earlier in both builds.

| Advertisement (ms) | Hold (s) | Forwarding (ms) | Healthy master status (ms) | Missing UDP packets |
| --- | --- | --- | --- | --- |
| 200 | 60 | 701 / 672 / 797 | 1,515 / 1,021 / 1,513 | 13 / 13 / 15 |
| 100 | 60 | 453 / 408 / 338 | 1,015 / 1,015 / 1,015 | 8 / 7 / 6 |
| 200 | 600 | 750 | 1,010 | 14 |

The long run received 24,038 packets. All seven ended at version 3,
revision 14. The same DEB (`835fb3560e6fdc01f7ec7c8f95c32aae4b689fa83302e0a631e5f3af0c9c8b9c`)
kept the VPP invocation through upgrade and rollback. All 1,500 probes
returned; the longest gap was 39.89 ms during rollback. Three 15k BGP
withdrawal and re-addition cycles at 16 MiB effective passed without
Netlink drops. All 1,351 IPv4 and 1,350 IPv6 probes returned, with
maximum gaps of 128.769 and 129.532 ms respectively.

Two more fresh Debian 13 guests passed staged BGP growth and full
withdrawal at 16 MiB effective. Neither showed Netlink loss, a socket
change or a BGP reconnect. Times include snapshot compression.

| Prefixes per family | Last increment / withdrawal (ms) | IPv4 / IPv6 maximum gap (ms) | Replies / sent (IPv4; IPv6) |
| --- | --- | --- | --- |
| 50,000 | 16,132.349 / 5,519.880 | 251.977 / 275.665 | 2,063/2,063; 2,062/2,063 |
| 100,000 | 33,920.443 / 13,509.410 | 852.222 / 855.561 | 7,537/7,538; 7,546/7,547 |

Each shortfall was one outstanding request at shutdown. Both upgrade
traces had 1,500/1,500 responses and unchanged VPP invocation IDs.
The maximum gaps were 28.14 ms during upgrade in the 50k guest and
36.40 ms during rollback in the 100k guest.

## Debian 12: packaged 16 MiB with bounded snapshot encoding (`fbdddd3`)

Three fresh guests passed upgrade from v1.0.0, online SQLite backup,
rollback, static 10k changes and BGP replay. The DEB SHA256 was
`b4203bb2d6916f59f001b03c2eea9719351ae8845c71688b5bdeb1fb8135c2fc`.
Each upgrade trace had 1,500/1,500 replies and an unchanged VPP invocation.
All three longest upgrade-window gaps occurred during upgrade.

| Profile per family | Upgrade gap (ms) | Static add / withdraw (ms) | BGP final increase / withdrawal (ms) | BGP maximum gap IPv4 / IPv6 (ms) |
| --- | --- | --- | --- | --- |
| 50,000 | 45.62 | 22,120 / 8,425 | 16,981.128 / 4,743.952 | 301.621 / 301.619 |
| 100,000 | 57.36 | 23,349 / 9,111 | 41,292.020 / 9,819.413 | 446.620 / 446.690 |
| 10,000–25,000, three cycles | 64.49 | 21,570 / 8,529 | 10,653.634 / 3,087.065 | 393.773 / 358.665 |

Both scale runs returned every probe: 2,199 per family at 50k and
8,069 IPv4 / 8,067 IPv6 at 100k. The repeated changes returned
1,533/1,534 and 1,532/1,533 respectively, with one outstanding request
per family at stop. No session resets, Netlink drops or socket changes
were observed. This is one passing 100k run with the revised collector;
it does not establish the cause of the earlier failures.

## Debian 13: packaged 16 MiB with bounded snapshot encoding (`fbdddd3`)

Three fresh guests passed the same upgrade, recovery and routing checks.
The DEB SHA256 was `6f7336d4aaf7935040082674fc0db416974eecbfed2dbb082eaf0b35eb7966e7`.
All three upgrade traces returned 1,500/1,500 replies without a change
of VPP invocation. The largest gap occurred after rollback in the 50k
guest and during rollback in the other two.

| Profile per family | Upgrade gap (ms) | Static add / withdraw (ms) | BGP final increase / withdrawal (ms) | BGP maximum gap IPv4 / IPv6 (ms) |
| --- | --- | --- | --- | --- |
| 50,000 | 28.30 | 37,926 / 14,088 | 17,851.981 / 6,069.459 | 209.280 / 206.796 |
| 100,000 | 27.94 | 47,106 / 17,891 | 30,998.526 / 11,038.024 | 560.044 / 559.935 |
| 10,000–25,000, three cycles | 31.58 | 34,001 / 11,958 | 8,073.370 / 2,899.616 | 123.327 / 137.331 |

Every BGP probe returned: 2,161 per family at 50k, 7,413 IPv4 / 7,416
IPv6 at 100k and 1,282 / 1,281 during repeated changes. No BGP reset,
Netlink drop or socket change was observed. The 100k test on each OS
used 5,000-prefix increments above 10k and a full withdrawal. It does
not establish a 100k single-burst capacity.

## Post-release VPP restart trials

`a3cdf49` checks the VPP process ID on API socket replacement without
waiting for the regular three-second reconciliation. Six isolated runs
per OS had no missing replies between successful probes when restarting
routerd or FRR. VPP results:

| OS | Maximum gap per trial (ms, rounded) | Missing replies |
| --- | --- | --- |
| Debian 12 | 744 / 688 / 684 / 852 / 720 / 680 | 30 / 28 / 28 / 35 / 29 / 27 |
| Debian 13 | 764 / 664 / 712 / 760 / 744 / 716 | 31 / 27 / 29 / 31 / 30 / 29 |

All missed the 500 ms target. The last three runs per OS measured
214–264 ms to observe shutdown, 201–301 ms from launch to CLI socket
detection, 172–206 ms to recreate the lab ports and 102–107 ms until
address restoration was observed. These measurements include polling time.

The normal `8b27091` run measured 696.04 ms (28 missing) on Debian 12
and 791.95 ms (32 missing) on Debian 13, with no gaps in reply sequences
for routerd or FRR. A separate `--restarts --batch-restart-links` trial
combined six lab commands into one `exec` and polled startup every 10 ms.
Maximum reply gaps were 720 / 668 / 764 ms on Debian 12 (`a3cdf49`) and
812 / 884 / 716 ms on Debian 13 (`8b27091`). All missed the target.

On Debian 12 `ffa3b8a`, routerd created both AF_PACKET ports from an
isolated PCI name fixture mapped to veth devices. The three graceful
restarts measured 836 / 764 / 840 ms. Abrupt process loss (SIGKILL)
measured 780 / 760 / 760 ms. All six failed the 500 ms check. Even
after SIGKILL, observed process exit took 214 ms, followed by 214–266 ms
to detect the CLI and 228–244 ms to observe the restored ports and addresses.

With the same fixture on Debian 13 `ffa3b8a`, the maximum gaps were
788 / 788 / 744 ms for graceful restarts and 760 / 716 / 816 ms for
abrupt exits. All six exceeded 500 ms. Routerd and FRR restarts had no
missing replies between successful probes.

With Linux pidfd exit notification on Debian 12 `8729d56`, graceful
restarts measured 784 / 748 / 748 ms; abrupt exits measured 708 / 796 /
736 ms. All six still failed. Stop took 185–222 ms, CLI detection another
203–212 ms and observing both restored addresses another 242–327 ms.

On Debian 13 `8729d56` with pidfd, graceful restarts measured 628 / 664 /
672 ms and abrupt exits 740 / 692 / 680 ms. Stop took 208–229 ms, CLI
detection 152–163 ms and observing the restored addresses 194–303 ms.
All 12 pidfd runs across both OSes missed 500 ms on offline replay.

On Debian 12 `fbdddd3` with the isolated ten-plugin allowlist,
CLI detection took 71–82 ms. End-to-end maximum reply gaps were still
628 / 568 / 572 ms for graceful restarts and 568 / 860 / 616 ms for
abrupt exits. The second abrupt exit took 558 ms from CLI detection to
observing the restored addresses. All six failed the 500 ms criterion.
These are lab-specific startup settings, not the packaged defaults.

With the standard lab plugin set on the same Debian 12 `fbdddd3` build,
the gaps were 788 / 784 / 724 ms for graceful restarts and 744 / 812 /
716 ms for abrupt exits. None met 500 ms. The fastest observed address
recovery (639 ms from stop) was already outside the forwarding budget.

On Debian 13 `fbdddd3`, the standard lab profile measured 748 / 640 /
720 ms for graceful restarts and 796 / 672 / 688 ms for abrupt exits.
The ten-plugin profile measured 524 / 544 / 596 ms and 604 / 596 /
636 ms respectively. In the best case, addresses were observed after
463 ms but the maximum reply gap was 523.989 ms. Across the two OSes
and both profiles, **0 of 24** trials met the 500 ms forwarding target.

## Debian 13: VRRP confirmation on `fbdddd3`

With 60-second holds at 100 / 200 ms advertisement intervals, forwarding
resumed in 399 / 647 ms, healthy master status appeared in 1,012 / 1,015 ms
and 7 / 12 UDP packets were missing. At 200 ms with two 600-second holds,
forwarding resumed in 735 ms and status recovered in 1,015 ms. The long
run received 24,042 packets and missed 14 at takeover. All three passed
the forwarding criterion and finished at revision 14.

In three separate three-member etcd tests on Debian 13 `fbdddd3`, all
commits without a majority returned HTTP 504. Version 2 survived the
partition; the next successful commit reached version 3, revision 14.
All 918 outbound and 906 return probes received replies, with maximum
gaps of 116.047 and 116.020 ms respectively.

Separate injections recorded a route mismatch, removal and recovery at
4, 9 and 14 seconds from watch start. The deliberately undersized Netlink
socket showed 1,864 drops; its replacement was observed 4 seconds later.
These whole-second monitoring timestamps do not measure forwarding gaps.

## Debian 12: VRRP confirmation on `fbdddd3`

With 60-second holds at 100 / 200 ms advertisement intervals, forwarding
resumed in 399 / 798 ms, healthy master status appeared in 1,009 / 1,008 ms,
and 7 / 15 UDP packets were missing. With 200 ms advertisements and two
600-second holds, forwarding resumed in 703 ms and status recovered in
1,510 ms. The long run received 24,045 packets and missed 14 at takeover.
All three passed the forwarding criterion and finished at revision 14.

In three separate three-member etcd tests on Debian 12 `fbdddd3`, every
commit without a majority returned HTTP 504. The configuration stayed at
version 2 through the partition and advanced to version 3, revision 14,
after healing and a new commit. Outbound and return probes received
684/685 and 672/673 replies, with maximum gaps of 116.076 / 116.690 ms.
Only run two had one outstanding probe per direction at shutdown.

In separate fault injections, the route watcher recorded a mismatch
5 seconds after starting, removal at 10 seconds and recovery at 15 seconds.
With an intentionally undersized Netlink socket, the observed drop count
was 1,830 and the replacement was observed 4 seconds later. These are
differences between recorded whole-second timestamps, not forwarding gaps.

## Debian 13 VRRP baseline before the faster status refresh

On `ffa3b8a`, 100 ms advertisements and 60-second observation windows
yielded forwarding recovery in 391 / 343 / 343 ms, with 7 / 6 / 6 missing
UDP packets. Healthy master status took 3,530 / 3,524 / 3,028 ms.
With 200 ms advertisements and 600 seconds each during outage and after
rejoin, forwarding resumed in 652 ms and status recovered in 3,529 ms.
The long run received 24,101 packets and missed 12 at takeover only.
All four runs ended at configuration version 3, revision 14.

## VRRPv3 with a 200 ms advertisement interval

Candidate `ebaa326` used the same 200 ms setting on both routers.
`ha-lab.py --interval-ms 200 --hold 15` and `ha-report.py` checked
the running FRR configuration on both peers and on rejoin, package
hashes, UDP sequence numbers and configuration convergence (version 2
to 3, revision 10 to 14). These are single trials with 15 seconds each
after takeover and rejoin, not a bound on failover time.

| Debian | Forwarding resumed | UDP received / missing | Healthy HA status |
| --- | --- | --- | --- |
| 12 | 702 ms | 838 / 14 | 5,039 ms |
| 13 | 640 ms | 788 / 12 | 3,523 ms |

## Debian 13: candidate `0931548` in disposable KVM guests

The `1.0.0~dev-1~debian13` DEB had SHA256
`34073952e4ffc8a147c602582f96e2ecfad6d89c0904577ed43bf02017dcf90e`.
Three fresh guests on `6.12.121+deb13-cloud-amd64` passed the v0.20.0
upgrade, online SQLite restore and rollback with **1,500/1,500 replies
each**. All three passed packaged IPv6 punt ordering, dual-stack CLI
and Prometheus checks, and VPP restarts with effective 8 and 16 MiB
sockets. Scale runs used the startup 8 MiB socket without forcing it.

| Run | Upgrade max gap (ms) | Static 10k add / withdraw (ms) | Static replies | Max gap (ms) |
| --- | ---: | ---: | ---: | ---: |
| 1 | 29.02 | 40,984 / 13,470 | 2,823/2,824 | 58.69 |
| 2 | 36.35 | 60,672 / 19,947 | 3,926/3,927 | 60.93 |
| 3 | 27.91 | 55,886 / 21,315 | 3,856/3,857 | 61.34 |

All six dynamic ARP warm-ups succeeded. Each single-burst change matched
zebra, Linux and VPP with clean Netlink evidence. The longest commit
acknowledgement took 59,612 ms. Each static run had one outstanding
request at stop; no reply sequence gaps occurred.

| eBGP per family | Last add / withdrawal verified (ms) | IPv4 replies | IPv6 replies | RSS KiB: VPP / routerd / zebra / bgpd |
| ---: | ---: | ---: | ---: | --- |
| 10,000 | 4,292 / 1,664 | 239/239 | 240/240 | 475272 / 102144 / 27252 / 34028 |
| 20,000 | 6,109 / 2,664 | 511/512 | 511/511 | 482032 / 100740 / 42816 / 49164 |
| 25,000 | 9,064 / 3,510 | 777/777 | 777/777 | 493820 / 103844 / 46088 / 56604 |

Both peers were Established at every checkpoint including full withdrawal.
The only unanswered ping in the BGP tests was at shutdown in run 2. At 25k the
maximum IPv4 / IPv6 reply gaps were 163.783 / 213.726 ms. Neither OS
showed Netlink drops in these staged runs. Both reached 25k per family
using 5k steps above 10k, two next hops on one CE and no ECMP. This
does not establish a production ceiling or validate a 15k jump.

### Debian 13: isolated faults and recovery with the same build

The following checks ran outside the KVM guests, in separate namespaces.
The on-VM and offline reports matched. AF_PACKET `Network is down`
messages appeared after the final test output during teardown.

| Check | Observed result |
| --- | --- |
| VPP-only `/32` | First differing sample 4 s after injection, recovery 5 s after removal. The learned neighbor stayed `ok`. |
| Netlink overflow | 1,864 drops, one socket replacement 4 s after detection. New socket: zero drops; 3/3 recovery probes. |
| routerd / FRR / VPP restart | Ready after 353 / 226 / 1,045 ms. Missing replies: 0 / 0 / 44. Maximum gap during VPP restart: 1,083.98 ms. |
| VRRP takeover and rejoin, single etcd member | One-way UDP resumed in 2,799 ms, HA status in 3,541 ms. 24,074 packets received, 55 missing at takeover only. Both 600 s holds passed with 121 status samples per active node per hold. |
| Three-member etcd partition | 306/306 outbound, 302/302 return. HTTP 504 without quorum; versions 1 → 2 → 2 → 2 → 3, final revision 14. |
| Forced 8 MiB socket, eBGP 20k per family | Last add / withdrawal verified in 3,406 / 1,322 ms. Both sessions Established at each checkpoint; 331/331 replies per family. VPP / routerd / zebra / bgpd RSS at 20k: 486724 / 102200 / 43460 / 49168 KiB. |

### Debian 13: 90 minutes of management changes after route recovery

With `0931548`, both destinations stayed `ok` at all 1,080 scrapes.
Incident times were preserved, neither drops nor replacements were
observed, and the oldest route and Netlink readings were one second old.
Offline replay verified both binaries, versions 2–1,081, NETCONF
descriptions and 1,081 daemon commits. Across 5,400 s of changes, the
maximum sample interval was 5.087 s and commit / management p99 was
7.861 / 165.040 ms. Ping received 270,100/270,100 replies over 5,654.735 s
(average / maximum RTT 17.899 / 25.609 ms). From quarter 2 to 4,
median RSS rose 2,630 KiB, live heap rose 4,588 bytes and SQLite grew
1,388,544 bytes. Median descriptors, sockets and goroutines were unchanged.

## Debian 12: candidate `0931548` in a disposable KVM guest

The `1.0.0~dev-1~debian12` DEB had SHA256
`201556b566155603e18e770fad4d11b9840e7d361e61faafcf4437c046149e3b`.
The v0.20.0 upgrade and SQLite rollback received 1,500/1,500 replies
(maximum gap 56.38 ms). Reinstalling the candidate passed the local
IPv6 punt, dual-stack route watch and Netlink checks. Restarting VPP
raised the 212,992-byte ceiling to 4 MiB and preserved an existing
8 MiB ceiling (effective sockets 8 and 16 MiB respectively).

Separate isolated runs inside the guest used the 4 MiB ceiling set by
the packaged service, with **no socket override**. Replay checked the
installed binaries against the unpacked DEB.

* Static 10,000-route burst: commit acknowledged after 34,548 ms;
  add / withdrawal verified after 37,398 / 13,151 ms. Both dynamic ARP
  warm-ups succeeded. All three tables matched, no Netlink loss or
  socket change, 2,760/2,760 replies with a maximum gap of 125.67 ms.
* eBGP 100 → 1,000 → 10,000 per family → 0: last add / withdrawal
  verified in 7,355 / 2,087 ms. Both peers were Established at all
  checkpoints, including withdrawal. Each family received 298/299
  replies, one outstanding at stop and no internal sequence gaps.
  VPP / routerd / zebra / bgpd RSS at 10k: 474784 / 97988 / 26940 /
  31728 KiB. These measurements describe this guest, not a capacity limit.

A second fresh guest passed the same checks. Upgrade and rollback:
1,500/1,500 replies, maximum gap 56.29 ms. Static add / withdrawal:
40,242 / 12,894 ms with both warm-ups successful, 2,869/2,870 replies,
one outstanding at stop and no internal gaps. The eBGP run continued
in 5k steps to **20,000 per family with the startup buffer**. Last add /
withdrawal took 15,895 / 3,191 ms including verification. IPv4 received
860/861 (one outstanding at stop), IPv6 858/858, maximum gaps 443.836 /
452.072 ms. Both peers stayed Established at the checkpoints. VPP /
routerd / zebra / bgpd RSS at 20k: 485340 / 100104 / 191464 / 45284 KiB.
No Netlink drops were observed; the longest sample gap was 979.728 ms.

The third guest passed **25,000 eBGP routes per family** with 5k steps
above 10k. Last add / withdrawal: 17,905 / 3,265 ms. IPv4 received
1,123/1,123; IPv6 1,123/1,124 (one outstanding at stop). Maximum gaps
were 515.711 / 528.012 ms; no intermediate losses or observed Netlink
drops. VPP / routerd / zebra / bgpd RSS at 25k: 494956 / 103428 / 41988 /
51860 KiB. This does not reproduce the earlier failed 10k → 25k jump.

The third upgrade received 1,500/1,500 replies (49.40 ms maximum gap).
Static add / withdrawal took 29,088 / 8,716 ms, with 2,087/2,088 replies
(one outstanding at stop, 475.15 ms maximum gap). Across all three
fresh guests the six ARP warm-ups passed, all static changes matched
across the three tables and no sequence gaps occurred between replies.
The three console logs and archives passed offline replay against the DEB.

### Debian 12: isolated faults and recovery with the same build

These checks used separate namespaces on the Debian VM, outside the
disposable guest. The BGP check forced the socket from 425,984 bytes
to 8 MiB. The VM's `rmem_max` was 212,992 bytes after the runs.

| Check | Observed result |
| --- | --- |
| VPP-only `/32` | First differing sample 5 s after injection; recovery 5 s after removal. The learned neighbor stayed `ok`. |
| Netlink overflow | 1,830 drops; one socket replacement 4 s after detection. New socket: zero drops; 3/3 recovery probes. |
| routerd / FRR / VPP restart | Ready after 628 / 167 / 1,107 ms. Missing replies: 0 / 0 / 47. Maximum gap during VPP restart: 1,151.36 ms. |
| VRRP takeover and rejoin, single etcd member | One-way UDP resumed in 3,049 ms, HA status in 3,522 ms. 24,046 packets received, 60 missing at takeover only. Both 600 s holds passed with 121 status samples per active node per hold. |
| Three-member etcd partition | 211/211 outbound, 207/207 return. HTTP 504 without quorum; versions 1 → 2 → 2 → 2 → 3, final revision 14. |
| Forced socket, eBGP 20k per family | Last add / withdrawal verified in 3,839 / 1,679 ms. Both sessions Established at each checkpoint; 343/343 replies per family. VPP / routerd / zebra / bgpd RSS at 20k: 484536 / 100652 / 37900 / 44988 KiB. |

### Debian 12: 90 minutes of management changes after route recovery

With `0931548`, all 1,080 cycles retained the original incident times
and showed both destinations `ok`, no Netlink drops and no replacements.
Both monitors' samples were at most one second old at scrape time.
Offline replay verified versions 2–1,081, NETCONF descriptions, 1,081
daemon commits and both binaries. The 5,400 s workload had a 5.095 s
maximum sample interval and commit / management p99 of 9.718 / 194.617 ms.
Ping received 270,100/270,100 replies over 5,572.473 s (average / maximum
RTT 16.845 / 25.026 ms). Between quarters 2 and 4, median RSS rose
1,030 KiB, live heap rose 3,284 bytes and SQLite grew 1,400,904 bytes.
Median descriptors, sockets and goroutines were unchanged.

## Debian 12: packaged diagnostics and a slow commit

In a disposable guest, `d4944a2` restored the v0.20.0 SQLite snapshot
and passed the packaged IPv6 output ACL punt-order check. The CLI and
Prometheus agreed on both connected routes and Netlink availability.
VPP started with an effective 8 MiB route socket. The subsequent 10,000
route run **failed**: FRR took about 31 seconds, the daemon recorded
version 2, but the HTTP write deadline expired before acknowledgement.
This run does not establish route convergence or lossless forwarding.
`0931548` extends the write deadline for authorized commits to 90 seconds.

## Development candidate `43c882a`

Compared with the nine-hour baseline `73daaf8`, this candidate changes
the Debian VPP startup policy, local upgrade checks, the VPP API client,
route monitoring and multi-endpoint etcd selection. The baseline is not a
soak test of these changes. The following rechecks used the Debian 12
build `1.0.0~dev-1~debian12`, SHA256
`78ef4babaf8f700f2ff42de1105de2970dc8a77517535b2ab49606bc05871f3f`.

| Debian 12 check | Result |
| --- | --- |
| v0.20.0 → candidate → v0.20.0 in KVM | 1,500/1,500 replies, maximum gap 56.29 ms. The online SQLite snapshot matched the original commit and restored digest. |
| routerd / FRR restart | Ready in 458 / 84 ms, no sequence gaps. |
| VPP restart | Ready in 992 ms, 39 missing replies, maximum gap 964.03 ms. |
| VRRP master failure and rejoin | First UDP packet via the survivor after 3,124 ms; HA status recovered after 3,519 ms. 24,006 packets received, 62 missing at takeover only. |
| Three-member etcd partition | 225 / 220 replies across both directions, HTTP 504 without quorum, version 2 on rejoin and 3 after the next commit. |
| eBGP, forced 8 MiB socket, 20,000 routes per family | Both sessions stayed Established at every checkpoint. Last add / withdrawal verified in 3,451 / 1,672 ms. 348/348 replies per family; VPP / routerd / zebra / bgpd RSS 484420 / 103504 / 37180 / 45000 KiB at 20k. |

The VRRP run used a single etcd member and one-way UDP. The survivor
remained master during both 600-second windows. Replay checked 121 status
samples per active node per window, both binaries and the change from
version 2 / revision 10 to version 3 / revision 14. The separate
three-member test kept both routers running.

The package test keeps VPP running during the upgrade. Schedule a
forwarding interruption for a separate VPP restart. For rollback, follow
the [SQLite restore procedure](maintenance.md) with the old package and
its matching snapshot.

### Debian 13 comparison on `43c882a`

The Debian 13 DEB had SHA256
`3dd13a4075c6f0714378fa16b6bacc0acd07045d700e142dd5612a7fb16b0a86`.
Offline replay confirmed 1,864 injected Netlink drops and a replacement
four seconds later. Routerd / FRR / VPP were ready in 438 / 206 / 1,294 ms
with 0 / 0 / 55 missing replies. During the three-member partition,
307/307 outbound and 302/302 return probes succeeded. Losing quorum
returned HTTP 504; the final revision was 14.

With the socket forced to 8 MiB, eBGP reached 20k per family. The last
add / full withdrawal took 3,481 / 1,578 ms including verification.
IPv4 received 342/343 (one outstanding at stop), IPv6 342/342.
VPP / routerd / zebra / bgpd RSS at 20k was 485348 / 100700 / 44584 /
49172 KiB. AF_PACKET `Network is down` messages followed the last
measurements during teardown.

## Debian 13: 90-minute management regression on `77058cc`

All 1,080 cycles matched versions 2–1,081 across management APIs,
NETCONF and Prometheus. Replay verified both package binaries and
1,081 daemon commits including bootstrap. The fixed-count ping received
270,100/270,100 replies in 5,513.876 s (average / maximum RTT 16.096 /
25.389 ms); configuration changes lasted 5,400 s. Commit / management
p99 was 8.992 / 199.102 ms. The longest sample interval was 5.213 s.

From quarter 2 to 4, median RSS rose 876 KiB and SQLite grew 1,384,544
bytes. Median live heap after GC fell 8,320 bytes; median descriptors,
sockets and goroutines remained at 20, 5 and 47. This run predates
destination watches and the change to the HTTP commit response deadline.

## Debian 13: nine hours of continuous configuration changes

The isolated `73daaf8` run completed on 2026-12-15 at 06:09 JST.
Configuration churn lasted 32,400 seconds. The fixed-count ping ran
for 33,720.079 seconds and received **1,620,100/1,620,100 replies**
(average / maximum RTT 17.658 / 25.121 ms). The extra ping time does
not extend the churn interval. One AF_PACKET `Network is down` message
followed the final PASS during lab teardown.

All 6,480 cycles matched consecutive versions 2–6,481 across management
APIs, NETCONF descriptions and Prometheus. Replay checked both package
binaries, 6,481 daemon commits including bootstrap, and seven overlapping
snapshots. The longest sample gap was 5.086 s. Commit / management p99
was 6.925 / 157.034 ms. The daemon uptime and scrape clock offset ranges
were 14.836 and 6.249 ms respectively.

| Median after warm-up | Quarter 2 | Quarter 3 | Quarter 4 | Q4 − Q2 |
|---|---:|---:|---:|---:|
| RSS (KiB) | 64,428 | 64,656 | 64,668 | +240 |
| Live heap after fresh GC (bytes) | 3,031,972 | 3,034,096 | 3,035,440 | +3,468 |
| SQLite including sidecars (bytes) | 10,543,328 | 14,733,584 | 18,968,848 | +8,425,520 |

Each quarter contained 1,620 samples. Quarters 2–4 had 532, 527 and
530 fresh heap readings. Median descriptors, sockets and goroutines
stayed at 20, 5 and 46. RSS, live heap and SQLite medians increased in
both intervals. This trend alone does not establish a leak or rule one
out. Replay passed `--min-seconds 32400` and correctly rejected
`--min-seconds 86400`.

## Scale and recovery

These measurements use `5bdc578`, VPP 26.10 and virtual AF_PACKET links.
Times are in milliseconds. Each column describes one lab platform.

| Measurement | Debian 12 | Debian 13 | AlmaLinux 10.3 |
| --- | ---: | ---: | ---: |
| FRR | 8.4.4 | 10.3 | 10.6.1 |
| 10,000 routes, pinned ARP: add / withdraw | 9,969 / 3,946 | 14,228 / 4,666 | 13,115 / 4,782 |
| 10,000 routes, dynamic ARP: add / withdraw | 9,655 / 3,456 | 13,479 / 4,604 | 14,713 / 4,801 |
| Restart readiness: routerd / FRR / VPP | 523 / 79 / 1,281 | 339 / 178 / 1,181 | 232 / 176 / 1,307 |
| VPP restart: maximum ICMP gap / missing probes | 1,263.96 / 52 | 1,220.00 / 50 | 1,277.94 / 60 |
| HA: forwarding / healthy master | 2,805 / 3,013 | 3,120 / 3,519 | 2,999 / 3,523 |
| HA: UDP received / missing at takeover | 24,041 / 55 | 24,055 / 62 | 24,076 / 59 |

- [Static routes](../development/scale-and-recovery-labs.md#test-static-route-scale): 10,000 IPv4 `/32`s via one next hop was the largest batch tested. Every zebra and VPP entry was checked. Nine probes across three destinations succeeded after convergence and none after withdrawal. Dynamic ARP cost two initial probes on every OS and two more during relearning on Debian 12. The pinned runs retained final neighbor tables only.
- [Independent restarts](../development/scale-and-recovery-labs.md#measure-recovery): each component must be ready in five seconds. Routerd and FRR lost no probes as required. The maximum VPP reply gap must stay within five seconds. These tests use connected networks; routing protocol convergence is separate.
- [IPv4 VRRP](../development/scale-and-recovery-labs.md#test-ipv4-gateway-failover): allow five seconds for forwarding and fifteen for healthy master status. No further sequence gaps, reversals or duplicates occurred during ten minutes of outage and ten minutes after rejoin. Tests use one etcd member and one-way UDP; quorum loss, partitions and the return path are outside scope.

## Dual-stack BGP scale on Debian 12

The [isolated eBGP test](../development/scale-and-recovery-labs.md#test-dual-stack-bgp-route-scale)
on `f0926cc` used two next-hop addresses per family on one CE. Counts
are per family. Times include table verification. RSS is shown at the
largest verified stage, in KiB (VPP / routerd / zebra / bgpd).

| Effective receive buffer | Stages | Final add / full withdrawal (ms) | RSS (KiB) | IPv4 / IPv6 replies |
| --- | --- | ---: | --- | --- |
| 8 MiB at startup | 100 → 1k → 10k | 2,375 / 956 | 475576 / 101600 / 28364 / 32788 | 174/174 · 174/174 |
| 8 MiB forced on socket | 100 → 1k → 10k → 15k → 20k | 4,676 / 1,708 | 484340 / 99572 / 38776 / 44808 | 401/402 · 402/403 |

Both runs passed replay with no sequence gaps; the forced run had one
unanswered final request per family. The startup run included snapshot
compression in its timing. A separate jump from 10k to 25k per family
with the startup buffer triggered a Netlink polling error and left an
unresolved adjacency. That run failed. Neither the 20k comparison nor
the failed 25k run establishes a deployment limit.

## Route diagnostics on Debian 12

With `f0926cc`, adding `10.42.2.99/32` only in VPP left zebra and Linux
on `10.42.2.0/24`. The first differing sample was at 23:41:48 UTC on
2026-12-14 and the match returned at 23:41:58. The socket did not change
and had no observed drops. The subsequent default 10,000-route run with
dynamic ARP passed the strict gate (9,311 ms add, 3,916 ms withdraw).

In a separate fault injection on `f0926cc-loss`, the kernel reported
1,830 drops while the disposable VPP was paused. The CLI and Prometheus
recorded the same count, one replacement and zero drops on the new socket.
The first two pings after replacement failed when the fixed neighbors
existed only in VPP. Socket replacement alone does not prove recovery.
With the same neighbors pinned on Linux LCP interfaces, all three probes
after replacement succeeded (drop sampled 23:48:32 UTC, replacement 23:48:36).

## Three-member etcd partition test

The [quorum lab](../development/scale-and-recovery-labs.md#test-etcd-partitions-with-bidirectional-traffic)
reproduced a lease timeout with one isolated but reachable member on
`c84d7bf`. After adding per-endpoint probes, `c84d7bf-ha1` passed on both
systems. Replay matched both package binaries and both nodes' status
records. The version sequence was 1 → 2 → 2 → 2 → 3, with HTTP 504 during
quorum loss and final running revision 14. The failed write did not appear
after rejoin. No ICMP sequence gaps were observed in either direction.

| OS | etcd | Outbound / reverse replies | Maximum gaps (ms) |
| --- | --- | ---: | ---: |
| Debian 12 | 3.4.23 | 227 / 223 | 119.737 / 115.989 |
| Debian 13 | 3.5.16 | 324 / 320 | 115.822 / 116.001 |

This measures writes after partition detection, not uninterrupted write
availability during an election. After any timeout, check the current
configuration before deciding whether to submit another commit.

## Management under load

Each 90-minute run used the extracted `7696e49` package with `--seconds 5400`.
Replay with `--min-seconds 5400`, `--evidence-dir` and `--package-dir`
verified the CLI and daemon SHA256, 1,080 commits, 1,080 matching sets of
configuration versions and 270,100/270,100 ICMP replies per OS. The versions
come from the commit response, telemetry, Web, NMS and Prometheus. These
runs checked NETCONF replies before per-commit descriptions were recorded
(`verified_netconf_cycles: 0`).

| Platform | RTT avg / max (ms) | Commit / management p99 (ms) | Longest sample gap (s) | RSS (KiB) | Live heap (bytes) |
| --- | ---: | ---: | ---: | ---: | ---: |
| Debian 12 | 17.237 / 24.864 | 7.838 / 161.512 | 5.061 | 68,300 → 68,544 | 2,978,288 → 2,993,520 |
| Debian 13 | 17.883 / 24.527 | 6.956 / 165.363 | 5.073 | 61,992 → 64,296 | 3,022,184 → 3,016,712 |
| AlmaLinux 10.3 | 4.121 / 6.411 | 5.485 / 153.522 | 5.057 | 63,364 → 64,064 | 3,039,872 → 3,039,424 |

Arrows compare medians in the second and final 22.5-minute windows.
Only samples following a new GC contribute to live heap. Median descriptor,
socket and goroutine counts stayed at 20, 5 and 46 respectively.
Debian 13 had the largest increase in median RSS (2,304 KiB) while
median live heap fell by 5,472 bytes. Track these separately when investigating growth.

All three 90-minute runs showed successive increases in median RSS
and SQLite size across quarters 2–4. Only Debian 12 also showed successive
increases in median live heap (+15,232 bytes). The older four-hour Debian 12
and AlmaLinux logs lack SQLite sizes: replay reports `sqlite_bytes: null`
under `post_warmup` and rejects those logs with `--require-resource-windows`.

## Restart and route replay on `7696e49`

After three independent restarts, the ten-minute test matched all 120
NETCONF descriptions to their commits and received 30,100/30,100 ICMP
replies. A separate 10,000-route test checked both Linux and VPP static
neighbors before and after each change. Both tests verified the CLI and
daemon hashes against the extracted package.

| Platform | Routerd / FRR / VPP ready (ms) | VPP gap (ms) / lost | Management p99 (ms) | Add / withdraw (ms) |
| --- | ---: | ---: | ---: | ---: |
| Debian 12 | 503 / 90 / 1,445 | 1,416.05 / 58 | 178.814 | 9,544 / 5,469 |
| Debian 13 | 352 / 185 / 1,024 | 1,072.12 / 44 | 150.177 | 13,587 / 4,639 |
| AlmaLinux 10.3 | 297 / 173 / 1,101 | 1,135.03 / 53 | 146.881 | 13,173 / 4,805 |

On Debian 12, VPP logged a Netlink socket error between the add and
withdrawal summaries. The withdrawal commit took 3,686 ms. Both tables
passed verification at 5,469 ms, with both CE neighbors still pinned.
Debian 13 and AlmaLinux logged no Netlink socket error. All three platforms retained
the two history entries and cleared one lock and one candidate at startup.

## Debian package and VPP restart checks on `c84d7bf`

Both disposable KVM guests upgraded from the published v0.20.0 packages
(`d4392ac`) and restored them with their verified SQLite snapshots. Each
received 1,500/1,500 replies. Maximum gaps were 722.52 ms on Debian 12
and 37.58 ms on Debian 13. After this window, reinstalling the candidate
and starting VPP with a new LCP pair gave the same results on both OSes:
212,992 → 4,194,304 ceiling → 8,388,608 effective bytes, and
8,388,608 → 8,388,608 ceiling → 16,777,216 effective bytes.
These are service restarts, not full guest reboots.

| Target | Development DEB SHA256 |
| --- | --- |
| Debian 12 | `95a7d5bc44d851d8938a8750ae74c008a8a6e7591994424836ecc59b877fc273` |
| Debian 13 | `34a09f51e2a0d8e442a132565eae34b33d9950b6d88ae4f8c73ba6c8e3e28578` |

## Debian 12 forwarding during route changes

**Raise the receive ceiling before starting VPP.** In the 2026-12-15
`af2e496-day1` development builds, setting `net.core.rmem_max=4194304`
before each isolated VPP start yielded 8 MiB effective on both OSes.
Each row covers three single-burst dynamic ARP runs with 10,000 routes.
All 12 passed the strict checks below. No socket was forced, no sequence
gaps occurred between replies and the unanswered probes were pending at
shutdown. These runs tested the runtime setting, not systemd installation.

| OS | VPP request | Median add / withdraw (ms) | ICMP replies / sent | Max gap (ms) |
| --- | --- | ---: | ---: | ---: |
| Debian 12 | default | 14,053 / 4,445 | 3,437 / 3,439 | 86.84 |
| Debian 12 | 4 MiB | 13,505 / 4,753 | 3,404 / 3,407 | 66.70 |
| Debian 13 | default | 18,281 / 6,257 | 4,426 / 4,428 | 55.77 |
| Debian 13 | 4 MiB | 20,817 / 6,967 | 4,671 / 4,674 | 47.94 |

With a 212,992-byte ceiling, a 4 MiB startup request alone left the
Debian 12 socket at 425,984 bytes. It was replaced during addition and
two replies went missing between responses. With `73daaf8` and the
default 425,984-byte receive buffer, all 12 continuous-traffic runs
converged in zebra, Linux and VPP, yet all logged Netlink errors.
Across six dynamic ARP runs, the existing CE path lost 22 ICMP replies
between responses. Six pinned runs had no sequence gaps despite nine
socket replacements. Post-convergence pings alone miss this failure.

An effective 8 MiB per-socket override passed both checks in 12 further
runs. This lab override is lost on socket replacement. Neither staged
commits nor a shorter notification delay reliably prevented loss.
Before sign-off, repeat the [route-scale tests](../development/scale-and-recovery-labs.md#test-static-route-scale)
with the packaged configuration, dynamic ARP and continuous traffic.
Run the isolated lab with `--routes 10000 --dynamic-arp --route-traffic
--sample-netlink --netlink-buffer default` and a fresh evidence directory.
Save both output streams to the same log. Replay with:

```bash
python3 scripts/route-scale-report.py "$lab/scale.log" \
  --evidence-dir "$lab/scale-01" --package-dir "$lab/dev" --require-default-10k
```

This requires matching package binaries, one commit per direction,
dynamic ARP, and no lab override of the receive buffer, batch size or
delay. It enables `--require-kernel-routes`, `--require-netlink-followup`,
`--require-clean-netlink` and `--require-lossless-traffic` together.
Check `verified_default_10k` in the final record. The gate checks the
workload; confirm the OS and VPP build separately in `environment.json`.

For a separate [startup buffer comparison](../getting-started/vpp-setup-debian.md#netlink-buffer-sizing),
repeat with `--netlink-buffer vpp-4m` and fresh evidence. Replace
`--require-default-10k` with `--require-startup-10k` on replay. This checks
the saved 4 MiB startup request and an effective 8 MiB before and after
both changes, in addition to the same traffic and route checks.
`verified_startup_10k` does not certify the default profile or persistence
after a host reboot. The forced `4m` mode cannot satisfy either profile.

With the same `73daaf8` binaries and 425,984-byte socket buffer, Debian 13
passed 3/3 runs and Debian 12 passed 0/6. On Debian 13 the median add /
withdraw times were 13,555 / 4,725 ms. No socket replacements, Netlink
drops or ARP warm-up losses were observed. Continuous CE traffic received
3,403/3,405 replies with two requests outstanding at shutdown and no
internal sequence gaps. The longest reply interval was 80.08 ms.
These results do not isolate the cause of the platform difference.

## Debian 12 restart regression on `73daaf8`

In a separate isolated run, routerd, FRR and VPP became ready in 390,
85 and 1,358 ms respectively. Only the VPP restart lost probes (55;
maximum reply gap 1,359.83 ms). SQLite cleanup passed replay.

After recovery, the 600-second test verified all 120 consecutive
versions (4–123), NETCONF markers, management responses and Prometheus
samples. Management p99 was 154.401 ms. The daemon uptime offset range
was 1.823 ms. The separate traffic measurement received 30,100/30,100
replies in 623.980 seconds, excluding the restart probes.

## Package rollback with an online SQLite backup

Each KVM guest upgraded from v0.20.0 to `73daaf8` (`1.0.0~dev`), then
returned to v0.20.0 and its database. Before restarting the old daemon,
`backup-sqlite.py --verify` matched the restored database to the SHA256,
schema 2 and commit ID recorded while the old daemon was running.
The first commit after rollback returned version 3 after the upgraded
database had reached version 5. SELinux stayed enforcing on AlmaLinux.

| Guest | ICMP replies / sent | Maximum reply gap (ms) |
| --- | ---: | ---: |
| Debian 12 | 1,500 / 1,500 | 64.14 |
| Debian 13 | 1,500 / 1,500 | 44.01 |
| AlmaLinux 10.3 | 4,500 / 4,500 | 144.91 |

## Upgrade decision

The [compatibility policy](compatibility.md#compatibility-guarantees)
covers documented `set` syntax and NETCONF configuration XML within v1.x.
Run `arca check upgrade` with the target CLI. Keep a matching package and
database backup. The [package rollback tests](../development/scale-and-recovery-labs.md#test-debian-package-scripts-and-systemd)
started from v0.20.0 on the three platforms above.

`arca check upgrade` lists logical interfaces with IPv6 output filters
in the running configuration. The same line labels additional units
from the latest validated rollback entry as `latest rollback archive`.
Check older entries separately if you plan to restore one. On the
router, inspect `vppctl show features` under `ip6-punt`: ACL must precede
policer, then redirect, with `error-punt` last in the standard profile.
For local connections the CLI runs `/usr/bin/vppctl -s /run/vpp/cli.sock show features`
with a two-second timeout. `invalid` indicates a nonstandard order or missing
nodes; `unavailable` means it could not read a unique, populated arc.
Both require manual review, as do TCP connections and custom VPP sockets.
Use the [physical NIC checklist](../development/physical-nic-lab.md) for IPFIX congestion and native traffic management.

For an optional longer run, use one candidate build and one
[isolated lab](../development/scale-and-recovery-labs.md#rehearse-a-binary-upgrade-under-traffic).
Save the console and evidence directory from `--seconds 86400`. Verify the
package independently, then replay with Python 3.11+:

```bash
sudo unshare -nm --propagation private -pf --kill-child --mount-proc \
  python3 -u scripts/readiness-lab.py "$lab/dev" --seconds 86400 \
  --evidence-dir "$lab/run-01" >"$lab/churn.log" 2>&1
sudo python3 scripts/churn-report.py "$lab/churn.log" --min-seconds 86400 \
  --evidence-dir "$lab/run-01" --package-dir "$lab/dev" --require-netconf \
  --require-resource-windows --require-uptime --require-scrape-clock \
  --require-commit-log
```

`--require-uptime` requires `arca_routerd_uptime_seconds` in every
churn scrape. The daemon must stay up throughout the measured cycles.
Planned restarts before churn are excluded. Check `daemon_uptime` for
the number of verified cycles and the first and last readings.

`--require-scrape-clock` checks the lab host's Unix timestamps in the
archived Prometheus records. The first churn scrape must not predate lab
startup. Timestamps must advance every cycle, and the difference between
each timestamp and monotonic elapsed time must vary by at most one second
over the run. `scrape_clock` reports the first and last Unix times and
`offset_range_ms`. A wall-clock adjustment can fail this check even if
daemon uptime is continuous. It does not verify absolute clock accuracy.

The isolated churn test has one writer. From `first_churn_version` to
`last_churn_version`, each commit must advance the configuration version
by exactly one, even if all management APIs agree on a skipped version.
The first commit establishes the baseline after setup. On all three
systems, archived 90-minute runs covered versions 2–1,081 and separate
10-minute runs after restart checks covered 4–123 without gaps.

`--require-commit-log` independently checks the `Configuration committed`
entries in `router.log`. `verified_daemon_commits` includes the initial
`system` commit at version 1, any setup writes and every `lab` churn
commit. With no setup writes, expect one more entry than `cycles`.
The lab's planned database restore can reuse a version before churn;
missing, duplicate or unexpected writes during churn fail replay.
For an interim check, capture `router.log` at the same cycle boundary
as the console and Prometheus records.

For comparisons between snapshots of the same run, use `hourly`. Hour 1
covers elapsed seconds `(0, 3600]`, hour 2 covers `(3600, 7200]`, and so
on. Only elapsed hours with samples appear. Check the hour numbers and
sample counts for gaps. A live heap median is `null` if no fresh GC
reading was recorded in that hour. These fixed windows exclude the
unfinished hour and any ping time after churn; they do not certify run
duration. Quarter boundaries move as a partial run grows.

To check that earlier snapshots are preserved in the current evidence,
add `--prior-snapshot "$old/soak.log" "$old/evidence"` to the replay
command with `--evidence-dir`. Repeat in increasing cycle order. Each
snapshot must have an identical `environment.json`, complete console
lines matching the start of the current log, and exactly the matching
decompressed Prometheus records for setup and the recorded cycles.
`verified_snapshot_cycles` lists the matched cycle counts. They overlap:
do not sum their durations or use them as separate runs.

`post_warmup` reports the fourth-quarter median minus the second-quarter
median in each metric's original units. `increased_each_quarter` means
the median rose from Q2 to Q3 and again from Q3 to Q4. The flag above
rejects missing medians in any of those quarters, including a quarter
without a fresh GC sample. SQLite growth includes retained commit history;
compare it separately from process memory.

Review the post-warm-up medians for RSS, live heap after GC, descriptors,
sockets and goroutines. Investigate persistent growth and missing GC samples
before sign-off. A successful replay verifies coverage and consistency;
it does not decide whether a leak exists.
