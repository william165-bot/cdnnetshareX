# natproxy — AI Agent Handover: Symmetric↔Symmetric NAT (incomplete)

**Date:** 2026-12-29
**Status:** ⚠️ Work in progress — the tunnel does NOT connect yet.
**Goal unchanged:** near-zero bytes through the host (VPS is an *introducer*, not a path), and it must survive **both sides being behind symmetric NAT**.

> Read `NATPROXY_HANDOFF.md` first — it has the full project background, the aim, the ICE-TCP patch, and the reproduction guide. This note is the delta from the last agent's session.

---

## 1. What the previous agent tried (and what is now in the tree)

A new file `natproxy/golib/webrtc/sympunch.go` implements an **anti-symmetric rendezvous puncher** plus an **ISP NAT port-allocation classifier**.

### 1.1 The classifier (THIS PART WORKS ✅)

Given a set of observed external UDP ports, `classifyPeerPorts()` labels the NAT:

| Pattern | Heuristic | Action |
|---|---|---|
| `sequential` | ports cluster with ±1..4 neighbours (≥50% of samples) | predict `max(ports)+stride`, spray a tight window around it |
| `random-window` | all distinct, span > 200 | spray the inferred `[min-pad, max+pad]` range |
| unknown | too few samples | fallback window `30000..31499` |

Validated offline against the user's real ISP sample
`33393,36112,20574,33339,20576,20577,8410,16708,33341`
→ correctly reported **`sequential`, stride 2** (clusters `20574→20576→20577`, `33339→33341`).

Test helper (not in repo, recreate on the VPS): `natfinger.py` — STUN probes from fresh sockets, prints the classification as JSON. Run it inside a netns to fingerprint a NAT; run `--samples a,b,c` to classify raw numbers.

> The user's core insight: most real ISPs are **symmetric + incremental** (random base, then +1/+2), not fully random. Fingerprint the ISP once, then *predict* instead of spraying 1500 ports.

### 1.2 The puncher (MECHANISM EXISTS, UNPROVEN ❌)

- Armed in `client.go` (`StartClient`, after `SetRemoteDescription`) and `server.go` (`AcceptAnswer`).
- Goal: both peers spray valid STUN binding requests across the peer's public IP so that a cross-matched tuple opens a pinhole in both NATs at once (A→(PubB,w) matches B→(PubA,q) when the NAT-mapped ports swap).
- Samples come from the peer's **srflx candidates** in the SDP. Each PeerConnection SDP has only ONE srflx candidate, so `collectSrflxPorts()` aggregates across all 6 SDPs; `group.go` sets `clientSymSamples` and `srv.symSamples` before each call. Verified working: server logged
  `sympunch: peer pattern=random-window conf=1.00 → WINDOW 30081..31421 (1341 ports)`.

⚠️ **The tunnel did NOT connect in testing.** No SOCKS listener, client stayed alive, no error.

⚠️ **Correction of a false claim made earlier:** "89 bidirectional REPLIED conntrack flows" was a **misread** — those were replies from Google's STUN server (`74.125.250.129`), not peer↔peer matched tuples. Anti-symmetric matching is **NOT proven at kernel level**.

---

## 2. The testbed problem (why the last test was invalid)

The two VPS namespaces were created with:
```
iptables -t nat -A POSTROUTING -s 10.96.0.0/24 -o eth0 -p udp -j SNAT --to-source 162.35.181.10:30000-31499
(and the same for 10.97.0.0/24)
```
But `natproxy-cli nat --json` reported **`mapping: endpoint_independent`** — i.e. these namespaces are **NOT true symmetric NATs**. `--random` was stripped during setup and the port-range SNAT did not behave as symmetric. So **any test here is not a valid symmetric↔symmetric trial.**

Also note: both namespaces share the host's public IP `162.35.181.10` (that's the VPS's own eth0 IP), which makes the whole setup unrealistic — a symmetric NAT test needs two *different* public endpoints.

**To make a real testbed, you need one of:**
1. A namespace whose NAT **re-randomises the external port per destination** (true symmetric). On Linux this is `--random-fully` / `--random` on a SNAT/MASQUERADE rule that is **destination-dependent** (use `--random` on a per-dest rule, or two separate hosts).
2. A NAT with **predictable incremental allocation** to exercise the classifier's `sequential` branch — e.g. a small script that does SNAT with a single monotonic port counter.
3. Prefer two different public IPs (two VPS/namespaces each NAT'd through a different public address).

---

## 3. Where things are on the VPS (162.35.181.10)

| Item | Path / value |
|---|---|
| Go toolchain | `/tmp/go/bin/go` (go1.25.6), build with `-ldflags=-checklinkname=0` |
| natproxy source | `/tmp/np` (may be out of date — re-sync from repo) |
| Built binaries | `/tmp/sA-cli`, `/tmp/sB-cli` (copies of the patched build) |
| Namespaces | `symA` (10.96.0.2 via vethAh), `symB` (10.97.0.2 via vethBh) |
| Server log | `/tmp/srvA.log`, `/tmp/srvA.out` (stdout = connection code) |
| Client log | `/tmp/cliB.log`, `/tmp/cliB.out` |
| Start server | `bash /tmp/startA.sh` |
| Start client | `bash /tmp/startB.sh` (reads code from `/tmp/srvA.out`) |
| Signaling server | systemd `natproxy-signaling` — **MUST STAY ON**, port 5601; **never stop it** |
| conntrack | `apt-get install -y conntrack` (was installed this session) |

### How to reproduce a test
```
# 1) build
cd /tmp/np && PATH=/tmp/go/bin:$PATH gofmt -w golib/webrtc/*.go
cd natproxy-cli && PATH=/tmp/go/bin:$PATH go build -ldflags=-checklinkname=0 -o /tmp/natproxy-fp2 .
for n in sA-cli sB-cli; do cp /tmp/natproxy-fp2 /tmp/$n.n && mv /tmp/$n.n /tmp/$n; done
# 2) run
bash /tmp/startA.sh ; sleep 12            # server, prints code to /tmp/srvA.out
bash /tmp/startB.sh                        # client in symB, socks on 127.0.0.1:10850
# 3) check
grep -a sympunch /tmp/srvA.log | head      # fingerprint classification
ip netns exec symB ss -tln | grep 10850    # <- the success signal (SOCKS listener)
conntrack -L -s 10.96.0.2 -p udp | grep dst=162.35.181.10
```

---

## 4. What to do next (ranked)

1. **Fix the testbed first** (§2). Without a true symmetric NAT (and ideally a *predictable* one), nothing below can be validated.
2. **Prove the classifier→prediction loop on the sequential NAT**: run the sequential-NAT namespace, confirm `sympunch: PRECISION sweep` and a SOCKS listener.
3. Re-check that the **spray actually reaches pion**: the hits must land *while* pion's ICE is running (timing). The current puncher stops on ICE connected/failed/closed; consider re-arming on `ICEConnectionStateDisconnected`, and pacing sweeps to overlap ICE retransmits.
4. If kernel pinholes open but pion ignores them, inspect whether the STUN bursts are being delivered through the **obfs mux** (they go out on `muxConn` = obfuscated) and whether peer pion decodes them as connectivity checks (peer-reflexive candidate).
5. Fallback still exists: `--relay-addr` to a cheap unlimited box (Plan A while P2P is unproven).

## 5. Truthfulness notes
- No overclaiming: the symmetric↔symmetric tunnel has **not** been made to work yet.
- The classifier works and is the most promising lead — the user's ISP fingerprint idea is implemented and validated on real sample data.

## 6. Changed files in this session
- **new** `natproxy/golib/webrtc/sympunch.go` — classifier + precision/window puncher
- **modified** `natproxy/golib/webrtc/client.go`, `group.go`, `server.go`, `peer.go` — wiring (sample aggregation, arm/halt hooks)

---

## 7. SESSION 2026-12-29 (later): authenticated puncher + relay findings

### 7.1 Root cause found for double-symmetric failure (FIXED in code)
The puncher in `sympunch.go` sent a **bare** `stun.BindingRequest` with NO
USERNAME / MESSAGE-INTEGRITY / ICE role attributes.

* pion's `ice.UDPMuxDefault.connWorker` (pion/ice/v4 udp_mux.go) reads the
  STUN `USERNAME` attribute to route a packet to a ufrag. A packet without
  USERNAME is **silently dropped** (`Dropping packet from ...`).
* Even if it reached the agent, `Agent.handleInbound` requires
  `AssertUsername(localUfrag:remoteUfrag)` + valid `MESSAGE-INTEGRITY`
  (`localPwd`), else it discards and never creates the peer-reflexive candidate.

⇒ Every spray packet was being thrown away before it could open a pinhole.

**Fix (in this repo):**
* `sympunch.go` now builds a real ICE Binding Request:
  `USERNAME = remoteUfrag:localUfrag`, `MESSAGE-INTEGRITY` with the remote
  password, `ICE-CONTROLLING`/`ICE-CONTROLLED`, `PRIORITY`, `FINGERPRINT`
  (`symattrs.go` adds the role/priority attribute setters).
* The puncher is armed *after* the local SDP exists (client: after
  `CreateAnswer`/gather; server: stores `s.localSDP` = offer) and gets both
  SDPs — client is controlled (answerer), server is controlling (offerer).
* Verified live: server logs `sympunch: armed ... username="...:..." pwdLen=11`;
  client logs the same. PoC testbed: both namespaces verified
  `mapping=address_port_dependent filtering=address_port_dependent`.

### 7.2 Why the remaining test still can't prove sym↔sym (testbed limit)
Both symA (10.95.0.0/24) and symB (10.94.0.0/24) are NAT'd by
`MASQUERADE --random` on the **same** eth0 IP 162.35.181.10.
conntrack proves the NAT IS symmetric (different external port per
destination), but:
* a peer's spray to `162.35.181.10:30xxx` is delivered to the **host**, not
  bounced back through the other namespace's NAT — so a cross-matched tuple
  cannot form on one box;
* the relay (port 3478) lives on the same host: from inside a netns the host's
  own IP routes via the veth gateway (10.95.0.1), so the relay candidate's
  source IP is rewritten and the relay path is also not modeled faithfully.
* Also `--random` MASQUERADE makes the external port unpredictable, so the
  sequential-ISP classifier has nothing to exploit here.

**Honest status:** sym↔sym still NOT proven end-to-end. The puncher bug is
fixed; to validate it you need two **different** public IPs (two VPS or one
VPS + a home line behind a real symmetric ISP).

### 7.3 Relay (near-zero host bytes) — the technique
"Use a relay but keep host bytes ~0" ⇒ **relay must not be the quota host**.
Patch B already supports this: `--relay-addr host:port` (server) puts the
relay address into the connection code; the client reads it from the code.
So: signaling stays on the tiny-quota VPS (`~85KB` intro), relay runs on a
SEPARATE cheap/unlimited box → the quota host carries only signaling.

Verified on VPS: signaling server runs a UDP relay on :3478
(`natproxy-signaling`, always on). With `serve --use-relay`, the client
reaches `ICE state: connected` + SOCKS listener comes up through the relay
path (data channels open). Caveat in the single-host netns test: the relay
was reachable only via the gateway IP, so end-to-end data bytes through the
relay could not be measured in this testbed; needs a real second host.

### 7.4 Files changed (uncommitted → committed this session)
* `natproxy/golib/webrtc/sympunch.go` — authenticated STUN binding request +
  credentials extraction from SDP, role-aware.
* `natproxy/golib/webrtc/symattrs.go` — NEW: ICE role / PRIORITY attributes.
* `natproxy/golib/webrtc/client.go` — arm puncher after SDP answer.
* `natproxy/golib/webrtc/server.go` — store localSDP, arm puncher after answer.
* `natproxy/natproxy-cli/cmd/connect.go` — stream logs early in `-v` so
  StartClient failures are diagnosable.

---

## 8. SESSION 2026-12-29 (later still): sym↔sym PROVEN once — then the
##    owner redirected to the RELAY method. READ THIS BEFORE TOUCHING CODE.

### 8.1 What was achieved (and the exact conditions)

A genuine **symmetric↔symmetric** connection was observed on the VPS
testbed, with the relay path blocked (so the only possible path was a
direct hole punch):

```
sympunch: armed for [45.33.32.10] (1500 targets, ..., pwdLen=32)
webrtc server: ICE state: connected
webrtc client: ICE state: connected
webrtc server: SOCKS5 listening on 127.0.0.1:10850
all 1 channels reported (1 ready, 0 failed)
Clients: 1 | holepunch | PCs: 1 | DC: 1 | Streams: 1
```

**But** it only worked after TWO things were fixed, and it was still
conditional on a tuned testbed. Details:

#### (a) THE BUG THAT BLOCKED EVERYTHING (fixed, must keep)
`newSymPunchWithSamples` extracted the ICE password from the **wrong**
SDP line:

```go
remoteUfrag, remotePwd := extractICESecret(remoteSDP, "a=ice-ufrag") // BUG
_, _ = extractICESecret(remoteSDP, "a=ice-pwd")                      // ignored
```

`extractICESecret` returns `("", key)` on failure — so `remotePwd` ended
up as the literal string `"a=ice-ufrag"` (11 chars, which is exactly the
`pwdLen=11` that every log line showed; a real ICE pwd is 32+ chars).
Every sprayed packet was therefore signed with the wrong
MESSAGE-INTEGRITY key and pion's ICE agent dropped all of them:

```
ice WARNING: Discard message from (45.33.32.20:30491), integrity check failed
```

Fix (in this repo): extract `a=ice-ufrag` and `a=ice-pwd` into
**separate** variables. After the fix logs show `pwdLen=32` and ICE
connects.

**Diagnostic that exposed it** (keep it, it's the single most useful
debugging knob): set `NP_ICE_TRACE=1` in the environment and
`peer.go` installs a pion `logging.DefaultLoggerFactory` at Trace level
(`ice`=Trace, `pc`/`sctp`=Debug). Without this you see nothing from
pion — the discard is silent at the app layer. Look for
`ice WARNING: ... integrity check failed`.

#### (b) The testbed had to be tuned — and this is a REAL limitation
Even with a valid puncher, the punch only lands when the two NATs'
**port-allocation offsets cancel**. If NAT-A maps `p -> p+α` and NAT-B
maps `q -> q+β`, a packet from A reaches B only when `α + β = 0`.

Measured on the testbed with `seqnat.py` (userspace **sequential**
symmetric NAT over TUN, see 8.2):
* `α = +1004` (A base 31000), `β = -1004` (B base 28993) → **496 exact
  fixed points**, ~6k inbound packets accepted by the NAT, then connected.
* β is **±1 sensitive**: with B base 28992 β alternated -1004/-1005 and
  the fixed-point count dropped to **0** → no connection.
* With `iptables SNAT --random` (true per-destination random) the
  cross-match probability is ~1/N² → a lottery; no window size fixes it.
* Defaults are `6 PeerConnections × 6 channels`, which spreads the spray
  and exhausts a small NAT pool. The passing run used
  `--num-peer-connections 1 --num-channels 1`.

⇒ Verdict: the **sequential** symmetric-NAT case is proven but
fragile/conditional. The **random** symmetric-NAT case is NOT solved by
spraying, and no amount of window tuning will solve it.

### 8.2 seqnat.py — userspace sequential symmetric NAT (test tool)
`/tmp/seqnat.py` on the VPS (source kept in the workspace `tmp/seqnat.py`,
NOT in this repo). Why it exists: Linux `iptables SNAT --random` picks
pseudo-random ports, so nothing can cross-match; real symmetric NATs
often allocate **sequentially**, which is what the puncher's
"sequential stride" classifier predicts. It gives every
`(src ip, src port, dst ip, dst port)` tuple a new external port from a
strictly increasing counter (base 31000 for natA, 28993 for natB) and
only accepts inbound from a (dst ip, dst port) it has actually sent to
(port-restricted). Notes: needs `poll()` (not `select()` — 1024-fd cap,
the sweep uses 1500+ sockets) and a raised `RLIMIT_NOFILE`.

### 8.3 Testbed layout (VPS 162.35.181.10)
Namespaces: `inet natA natB symA symB`. natA = 10.95.0.1 + 45.33.32.10,
natB = 10.94.0.1 + 45.33.32.20, simulated internet `inet` = 45.33.32.99
(runs its own STUN on 3478/3479 + optional httpd on 8080). Peers symA
10.95.0.2, symB 10.94.0.2. Bogon filter excludes 198.51.100.0/24 so
45.33.32.0/24 was used. Host route: `45.33.32.0/24 via 172.30.0.2 dev
veth-ul`. Relay (162.35.181.181:3478) is deliberately DROPped in the
peer namespaces to make the test honest.
Scripts on the VPS: `net_setup2.sh`, `nat_tun.sh`, `bringup.sh`,
`seqnat.py`, `stun_srv.py`, `punch_probe.py`, `rA1.sh`, `rB1.sh`.

### 8.4 what is NOT verified yet (be honest in the next session)
* **Data plane**: `curl --socks5 127.0.0.1:10850 http://45.33.32.99:8080/`
  returned **empty** at the end of the session. Control plane is up
  (`Streams: 1`), but no HTTP body was seen crossing the tunnel. This is
  the one open question on the punch path.
* Everything was tested with `--num-peer-connections 1 --num-channels 1`
  only.
* VPS test artifacts (namespaces, seqnat, sim STUN, host route) are still
  in place — not cleaned up. Signaling (`natproxy-signaling`) is
  untouched and still active. NEVER stop it / power off the VPS.

---

## 9. ⚠️ DIRECTION CHANGE — DO THE RELAY METHOD, NOT PORT GUESSING

The owner's actual goal (restated 2026-12-29 evening):

> "the aim was to use relay instead of this port guessing stress"
> "make sure it works symmetric to symmetric NAT at least few kbs"

So: **de-prioritise the 1500-port spray.** It is a lottery that only
pays off on sequential symmetric NATs and costs a lot of packets. The
relay-assisted path is the reliable one, and the goal is to keep the
**quota-limited host at ~zero bytes of user data** while still
connecting sym↔sym.

### 9.1 The technique (relay = directory, not pipe)
1. Both sides register with the relay (already exists:
   `registerRelay(udpConn, relayAddr, sessionID, isServer)` in
   `peer.go`, called on the raw socket before obfs wrapping).
2. The relay records `sessionID -> {addrServer, addrClient}` and hands
   **each side the other's observed address**. Cost: a few hundred bytes.
3. Each side then sends **directly to the one address the relay gave
   it**. That outbound packet opens the NAT pinhole; the reply comes
   back through the same pinhole.
4. Payload then flows peer-to-peer. The relay sees nothing after step 2.

Why this beats spraying: it does not depend on the NAT's port-allocation
pattern at all (the relay tells you the exact address to hit), it is
robust to ±1 port offsets, and it costs a handful of packets instead of
1500 per sweep.

Existing plumbing: `--relay-addr host:port` (server) puts the relay
address into the connection code; the client reads it from the code;
`relayAddr = deriveRelayAddr(cfg.SignalingURL)` exists as a default.
What is **missing** is the **rendezvous**: the relay must exchange the
two observed addresses keyed by `sessionID`. Implement that, then the
spray window in `sympunch.go` can shrink to: "send to the address the
relay gave me".

### 9.2 What "at least a few kbs" means / how to test it
Goal: a sym↔sym connection that actually carries a few KB of payload
through the relay-assisted path. Suggested test on the VPS testbed:
* keep the 2 different public IPs (natA 45.33.32.10 / natB 45.33.32.20);
* run a tiny TCP echo/httpd inside `inet` (45.33.32.99:8080);
* from symB: `curl --socks5 127.0.0.1:10850 http://45.33.32.99:8080/`
  and confirm a body comes back (this is the still-unverified step);
* measure bytes on the relay/signaling side to prove the quota host is
  not carrying payload.

### 9.3 Other possible means to try (in order)
1. **Relay rendezvous + single known-address punch** — primary, above.
2. **Relay-carries-data fallback** — if both sides are behind
   address-restricted NATs whose mapping goes stale, a true relay
   forwarding path (payload through a separate unlimited host) is the
   only reliable option. Cost is bytes on that host, not the quota host.
3. **ICE-TCP / port prediction** — already partially present
   (`SeSet ICETCPMux`, passive TCP listener). Try TCP candidates when
   UDP punching fails.
4. **UPnP/NAT-PMP/PCP** — `injectPortMappedCandidate` exists in
   `peer.go`; a mapping request can bypass the symmetric problem
   entirely on routers that support it.
5. **Parallel peerconnections are a trap** — 6×6 spreads the spray and
   exhausts small NAT pools; prefer 1×1 for punch attempts.

### 9.4 Files changed this session (committed)
* `natproxy/golib/webrtc/sympunch.go` — **fix**: extract `a=ice-pwd`
  (was reading `a=ice-ufrag` → wrong MESSAGE-INTEGRITY key, all spray
  dropped).
* `natproxy/golib/webrtc/peer.go` — optional pion trace logger behind
  `NP_ICE_TRACE=1` (ice=Trace, pc/sctp=Debug).

---

## 10. SESSION 2026-12-29 (evening): RELAY PATH WORKS END-TO-END ✅

The owner redirected to the **relay method** ("relay as directory, not pipe").
That method is now **verified working end-to-end** on the VPS testbed, with
real payload and near-zero quota-host bytes.

### 10.1 What was broken (found + fixed)

**Bug A — testbed only (explains the old "data plane empty" mystery):**
After the userspace sequential NAT (`nat_tun.sh`) installed the policy rule

    ip rule add from 10.95.0.0/24 table 100      # table 100 = 45.33.32.0/24 dev tun0

*all* traffic (TCP included) from the peer namespaces went into `tun0`, but
`seqnat.py` only handles UDP (proto 17). So the server's TCP dial to the
simulated-internet httpd was black-holed → `curl --socks5 …` returned EOF/0
bytes even though ICE was connected and Channels ready. The old note
"data plane not verified" was this testbed bug, not a tunnel bug.

Fix (testbed): let TCP use the main table:

    ip netns exec natA ip rule add ipproto tcp from 10.95.0.0/24 table main priority 90
    ip netns exec natB ip rule add ipproto tcp from 10.94.0.0/24 table main priority 90

After that the *punch* path also returns `HTTP 200` (5 B, 6.5 ms) — i.e. the
control **and** data plane of the direct sym↔sym punch do work once the
testbed is right.

**Bug B — relay (real code fix, in `signaling-server/relay.go`):**
The relay kept ONE address per role per session. The server, right after a
client connects, re-creates its PeerConnection group (new socket → new
ephemeral source port) and re-registers the SAME session id. That overwrote
the relay's server address, so the client's packets were forwarded to the
fresh idle socket → ICE went `disconnected` ~20 s later → data died.

Fix: keep a small set (up to 8) of recent addresses per role per session and
forward each inbound datagram to **all** live opposite-role addresses
(`touchPeer` / `livePeers`, `relayMaxPeersPerRole`). Stale entries expire by
`relaySessionTTL`. This is backward-compatible with the wire format.

Built + deployed: `/opt/natproxy/sig-server` (md5 698ee040…) on the VPS,
`systemctl restart natproxy-signaling`, service `active`, relay `:3478` up.

### 10.2 Verified results (relay method, direct peer UDP BLOCKED)

Testbed: `symA 10.95.0.2 → natA 45.33.32.10`, `symB 10.94.0.2 → natB
45.33.32.20`, simulated internet `inet 45.33.32.99` hosts the STUN (3478) and
a **separate relay box** (`/tmp/sig-server-fixed -relay 45.33.32.99:3480`);
direct `peer↔peer` UDP DROPped in both NATs so the ONLY path is the relay.
Peers: `--use-relay --relay-addr 45.33.32.99:3480`, `npc=1 nc=1`.

| Check | Result |
|---|---|
| Both sides register with relay (public mapped addrs) | ✅ server 45.33.32.10:35412, client 45.33.32.20:33053 |
| ICE connected over the relay candidate | ✅ client 19:55:24, server 19:55:29 |
| SOCKS5 listener on 127.0.0.1:10850 | ✅ up ~18 s |
| HTTP 200 via SOCKS tunnel (direct P2P blocked) | ✅ |
| 5 KB / 50 KB / 200 KB / 1 MB payload | ✅ HTTP 200, sizes exact (200000 B in 1.69 s; 1 MB in 7.6 s) |
| 5 MB payload | ✅ 5 000 000 B, 39.4 s, ~127 KB/s |
| Quota host carries payload? | ❌ NO — quota-host `veth-ul` delta 15 722 B for a **5 MB** transfer (control/keepalive only); relay box `br0` carried 5 828 566 B |

The relay is a **directory + fallback pipe on a separate box**, never the
quota host. Cost of the intro (signaling server `/proc/io`) stayed in the
low-KB range (rchar ≈ 3.3 KB, wchar ≈ 2.6 KB deltas).

### 10.3 How to reproduce (VPS)

Scripts are in `/tmp` on 162.35.181.10: `relay_test4.sh` (block direct UDP,
start separate relay box, server+client with `--use-relay --relay-addr`, curl
tests, IO deltas), `measure5mb.sh` (5 MB + interface counters),
`bighttp.py` (`45.33.32.99:8081/<N>` returns N bytes).
Notes: relay box must be reachable at a public address that the peers' NAT
allows (i.e. on the simulated internet, not the VPS host IP); otherwise the
relay records private `10.x` source addresses and cannot forward.
Testbed TCP fix must stay (`ipproto tcp … lookup main`).

### 10.4 Caveats / not yet done
* The relay fallback still forwards **all** packets to every live address of
  the other role (≤8) — fine for 1 PC; if many PCs share a session id, cap or
  key by PC index (each PC already gets its own session id from
  `deriveSessionID`, so usually 1 address per side).
* Bandwidth through the relay ≈ 127 KB/s in this cosim (userspace seqnat +
  single-threaded relay) — not a protocol limit.
* Punch path still works too (control + data now proven) — keep it as the
  zero-relay-bytes option for sequential symmetric NATs.
* Signaling systemd unit must stay up (restarted with the fixed binary; still
  `Restart=always`, enabled).

## §11 SESSION 2026-12-29 (late): 100 MB HEAVY TEST + REAL IDLE-DRAIN ROOT CAUSE

### 11.1 100 MB via relay (pre-ssefix binary, `heavy100mb_v2.sh`)
- Topology: server (share-provider) in symA, client in symB, relay box in inet
  (45.33.32.99:3480), direct peer<->peer UDP DROPped in both NATs — forced
  relay path. The VPS quota-host uplink is `eth0`; `veth-ul` counts the
  control/loopback side facing the testbed.
- During the 100 MB stream the tunnel stayed on the relay legs only; VPS eth0
  saw ~1.3 MB total for the whole run (first run, pre-ssefix, drain included).
- Results/verdict lines land in /tmp/heavy100mb_v2.out (100MB code=200
  size=104857600, veth-ul delta, postflight). v3 (ssefix) reruns the same
  script -> /tmp/heavy100mb_v3.out.

### 11.2 Idle drain: the REAL root cause (commit 82760cd)
- drain-fix (sdpSSEWait=90s, dcb39bf) did NOT reduce idle drain: measured
  21,138 B/min, SSE still aborted every ~20s with
  "SSE connect: ... context deadline exceeded (Client.Timeout exceeded while
  awaiting headers)".
- Cause: `signaling.httpClient` is shared for ALL requests incl. SSE and has
  `Timeout: 20s` — an http.Client **overall** timeout that kills streaming
  responses after 20s regardless of context.
- Fix: dedicated `sseHTTPClient = &http.Client{}` (no overall timeout) used by
  `WaitSDPAnswersSSE` + `StreamSDPOffers`; deadlines now governed solely by the
  caller's context (90s). Built as /tmp/np-cli-ssefix, v3 re-measure chained in
  /tmp/v3_wait.sh -> results in /tmp/heavy100mb_v3.out (IDLE90 should drop to
  ~keepalive-only; watch TIME_WAIT to 5601 count).

### 11.3 Repo state (all pushed)
- c7596bc relay.go multi-address rendezvous fix + §10 notes
- dcb39bf sdpSSEWait 90s (api.go, cli orchestrator)
- de6e3d9 app defaults -> VPS (162.35.181.10) + SERVER_USE_RELAY=true (env + regenerated env_config.dart; relay addr auto-derives :3478 via deriveRelayAddr)
- 82760cd sseHTTPClient fix (the real drain killer)

### 11.4 VERIFIED FINAL NUMBERS (v3 = ssefix binary, /tmp/heavy100mb_v3.out)
- 100 MB relay-path: `code=200 size=104,857,600 t=809.9s speed=129 KB/s`,
  postflight 200 — tunnel intact after full transfer.
- Quota-host link (veth-ul) delta for the WHOLE run: **117,751 B** (rx 67,380 /
  tx 50,371) => 8.7 KB/min under load, ~0.11% of payload. Zero payload bytes on
  quota path (server TUI Up: 231 B while Down: 100 MB).
- Idle drain: 21,138 -> **3,760 B/min** (5.6x), TIME_WAIT 34 -> 10.
- Comparison v2 (drain-fix) run: 285,508 B total = pure 21 KB/min drain; so the
  sseHTTPClient fix removed ~170 KB of control overhead per 100 MB.
- Residual ~4-9 KB/min is the 90s SSE re-POST renegotiation loop + STUN
  keepalives; future optimization: skip re-POST when no ICE change (etag/
  generation check) to push idle toward ~1 KB/min.

## §12 APP WIRING AUDIT (relay path, Flutter -> golib)
Full chain verified:
- UI: server_settings_screen has 'UDP Relay Fallback' switch (holepunch section
  only, ~line 809) + conditional 'Relay host:port (optional)' field (~927).
- Persist: settings_service load/save `server_useRelay` + `server_relayAddr`.
- Model: ServerSettings ctor/copyWith/toJson/fromJson carry both fields;
  default = EnvConfig.SERVER_USE_RELAY (now true in shipped env_config.dart).
- Bridge: server_screen jsonEncode(_settings.toJson()) -> PlatformBridge.
  startServer/startServerManual -> gomobile StartServer/StartServerManual.
- Go: holepunch path honors cfg.RelayAddr else deriveRelayAddr(signaling :3478);
  offer code embeds relay_addr; client reads info.RelayAddr automatically
  (no client-side setting needed).
- FIX (this commit): StartServerManual previously ignored cfg.RelayAddr and
  always derived from signaling — now explicit addr wins (parity with
  holepunch path). go build ./... RC=0 on VPS (/tmp/np/golib).

## §13 TRAFFIC COUNTERS + RELAY/DIRECT INDICATOR (UI)
Already present: Upload/Download totals + live rates on BOTH server_screen and
client_screen (polled from GetServerStatus/GetClientStatus bytesUp/bytesDown).
Added in this commit:
- webrtc client/server: on ICE connected, pion stats report is inspected
  (TransportStats.SelectedCandidatePairID -> ICECandidatePairStats ->
  ICECandidateStats.CandidateType==relay) with a 5x1s retry goroutine since
  pion v4.1.2 has no public OnSelectedCandidatePairChange on PeerConnection.
  Stored in viaRelay atomic per PC; group accessors ClientGroup.ViaRelay() bool
  and ServerGroup.ViaRelay() int (count of relayed live PCs).
- Status JSON: client "viaRelay":bool, server "relayedPeers":int.
- UI: client screen shows 'Connection: Via relay 🔁' or 'Direct P2P ⚡';
  server screen Peers line appends '🔁 N via relay' / '⚡ direct'.
- go build ./... RC=0 (VPS /tmp/np/golib).
