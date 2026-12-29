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
