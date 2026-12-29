# NATProxy Zero-Host Internet Sharing — Full Handoff & Reproduction Guide

> ⚠️ **SIGNALING SERVER MUST STAY ALWAYS ON.** It runs on the VPS as a systemd service
> (`natproxy-signaling.service`) that auto-starts on boot and self-restarts if killed.
> NEVER `systemctl stop` it or shut down the VPS — every connection needs it for the P2P intro.
> If you ever do stop it for testing, IMMEDIATELY restart: `systemctl start natproxy-signaling`.
> Repo: https://github.com/william165-bot/cdnnetshareX


> **Audience:** A future AI agent or engineer picking this up cold.
> **Purpose of this doc:** Explain the AIM, what was ACHIEVED, the exact TEST methodology
> (including how to build a real symmetric NAT), and all operational gotchas learned.

---

## 1. THE GOAL (User's Original Ask)

User wants to **share their internet connection with a far-away friend** using a host
(a VPS) that has a **tiny data quota**. The hard constraint:

> "Even if I route through the host, my small data should NOT be exhausted."

So the objective is: **near-zero (ideally zero) bytes passing through the host**, while still
giving the friend full internet. And it must **survive symmetric NAT** (the hardest traversal case).

---

## 2. THE TOOL

- Repo: https://github.com/mahsanet/natproxy
- It's a **P2P internet-sharing** project: Flutter app (Android/iOS/desktop) + `golib/` Go engine
  + `natproxy-cli/` CLI + `signaling-server/` (the "host").
- Mechanism: WebRTC hole-punching (STUN/ICE/DTLS/SCTP) over obfuscated UDP; smux multiplexing;
  xray-core for VLESS when UPnP succeeds.
- Client exposes a local **SOCKS5 proxy** (CLI) or **TUN/VPN** (app).

### KEY ARCHITECTURAL INSIGHT (the whole solution)
> **The host is an INTRODUCER, not a PATH.**
> Signaling only exchanges SDP/ICE (~8–100 KB once). After peers find each other, ALL traffic
> flows peer-to-peer and the host sees ~nothing. Relay fallback (`--use-relay`) is the ONLY thing
> that makes the host carry bulk bytes — keep it OFF on the small-data host.

```
[You+internet] ═══ P2P WebRTC tunnel (ALL data) ═══ [Friend]
      ╲                                              ╱
       ╲── HOST: signaling only (~85 KB intro) ──╱
```

---

## 3. WHAT WAS PROVEN (results already achieved)

| Test | Result | Evidence |
|------|--------|----------|
| Build from source | ✅ | Go 1.25.6; CLI needs `-ldflags=-checklinkname=0` |
| P2P across 2 different cloud networks (InstaBox VMs) | ✅ Connected, 54ms | exit IP = server's public IP |
| Real download via tunnel | ✅ 10 MB | server counter Up 7.6KB / Down 9.7MB → went P2P not relay |
| Host introducer cost | ✅ ~85 KB total | measured via `/proc/<pid>/io` rchar/wchar deltas |
| Idle host = 0 growth | ✅ | after handshake, IO counters stayed flat during transfer |
| **Symmetric NAT bypass (ONE side)** | ✅✅ | See section 5 — built TRUE symmetric NAT, connected through it via ICE-TCP patch |
| **Double-symmetric (BOTH sides)** | ❌ FAILED | Tested live 2026-12-29 on VPS: sym↔sym → "ICE/PeerConnection failed before channels opened". See section 10. |

---

## 4. MY CODE PATCHES (what was changed in natproxy)

### Patch A — ICE-TCP support (defeats symmetric UDP NAT)
File: `golib/webrtc/peer.go`, inside `newPeerConnection()`, right AFTER `se.SetICEUDPMux(mux)`:
```go
tcpListener, tcpErr := net.Listen("tcp", fmt.Sprintf(":%d", localPort))
if tcpErr != nil { tcpListener, tcpErr = net.Listen("tcp", ":0") }
if tcpErr == nil {
    se.SetICETCPMux(ice.NewTCPMuxDefault(ice.TCPMuxParams{
        Listener: tcpListener, ReadBufferSize: 65536,
    }))
    se.SetNetworkTypes([]pionwebrtc.NetworkType{
        pionwebrtc.NetworkTypeUDP4, pionwebrtc.NetworkTypeTCP4,
    })
}
```
- Both server AND client call `newPeerConnection`, so ONE patch covers both sides.
- **Why it works despite pion comment:** webrtc/v4 `networktype.go` lists TCP as
  "Not supported yet" in the DEFAULT `supportedNetworkTypes()`, BUT `icegatherer.go` uses
  `settingEngine.candidates.ICENetworkTypes` if non-empty. So explicit `SetNetworkTypes([UDP4,TCP4])`
  + `SetICETCPMux` DOES produce real `tcpTCP` candidates. Verified: server advertised 24 tcp + 24 udp
  host candidates.

### Patch B — Decouple relay from signaling (`--relay-addr`)
Lets the heavy relay run on a SEPARATE cheap box while signaling stays on the tiny host.
Files (in `natproxy-cli/`):
- `internal/types/server_config.go`: add `RelayAddr string json:"relayAddr,omitempty"`
- `cmd/serve.go`: add flag `f.String("relay-addr", ...)`, bind `server.relay_addr`, map into config
- `internal/orchestrator/server.go`: BOTH relay blocks now do
  `if cfg.RelayAddr != "" { relayAddr = cfg.RelayAddr } else { relayAddr = deriveRelayAddr(cfg.SignalingURL) }`
- `golib/api.go`: same logic + `RelayAddr` field in `serverConfig`.

### App/UI changes (Flutter)
- Added **"Advanced view" toggle** to server + client settings screens → hides tuning knobs by default.
- Wired `relayAddr` through `settings_model.dart` (field + constructor + copyWith + toJson/fromJson)
  and `settings_service.dart` (prefs persistence). JSON key `relayAddr` matches golib struct tag.

---

## 5. HOW TO REPRODUCE THE SYMMETRIC-NAT TEST (the important part)

### Environment needed
A REAL VPS with **open inbound ports** (NOT InstaBox — see gotcha below). We used Interserver
$3 Ubuntu VPS with public IP directly on eth0.

### Step 1 — Install toolchain on VPS
```bash
apt-get update && apt-get install -y curl git iptables iproute2
cd /tmp && curl -sL https://go.dev/dl/go1.25.6.linux-amd64.tar.gz | tar xz
export PATH=/tmp/go/bin:$PATH
git clone --depth 1 https://github.com/mahsanet/natproxy np
# apply patches from section 4 to np/golib + np/natproxy-cli
cd np/signaling-server && go build -o /tmp/sig-server .
cd ../natproxy-cli && go build -ldflags=-checklinkname=0 -o /tmp/natproxy-pro .
```

### Step 2 — Start signaling host + a server
```bash
nohup /tmp/sig-server > /tmp/sig.log 2>&1 &   # listens :5601 :5602 :3478
cat > ~/.natproxy-cli <<EOF
signaling_url: http://127.0.0.1:5601
discovery_url: http://127.0.0.1:5602
stun_server: stun.l.google.com:19302
EOF
setsid /tmp/natproxy-pro serve --nat-method holepunch --no-discovery \
  </dev/null >/tmp/srv.out 2>/tmp/srv.log &
CODE=$(cat /tmp/srv.out)   # ~444-byte connection code
```

### Step 3 — Build a TRUE symmetric NAT namespace (this is the trick)
CRITICAL PHYSICS: a SINGLE Linux MASQUERADE is endpoint-INDEPENDENT (cone-like), NOT symmetric.
To force symmetric you need either DOUBLE NAT or per-flow randomization. Working recipe:
```bash
ip netns add sym
ip link add veth-s type veth peer name veth-sh
ip link set veth-s netns sym
ip addr add 10.95.0.1/24 dev veth-sh; ip link set veth-sh up
echo 1 > /proc/sys/net/ipv4/ip_forward
ip netns exec sym bash -c 'ip addr add 10.95.0.2/24 dev veth-s; ip link set veth-s up; \
  ip link set lo up; ip route add default via 10.95.0.1'
iptables -t nat -A POSTROUTING -o eth0 -s 10.95.0.0/24 -j MASQUERADE --random
iptables -A FORWARD -i veth-sh -o eth0 -s 10.95.0.0/24 -j ACCEPT
iptables -A FORWARD -i eth0 -o veth-sh -m state --state RELATED,ESTABLISHED -j ACCEPT
cp /tmp/natproxy-pro /tmp/sym-cli
```
NOTE: on some kernels single `MASQUERADE --random` gives EIM mapping; if `nat` shows
`endpoint_independent`, chain TWO namespaces (peer→gw→eth0) with `--random` on each hop to
force `address_port_dependent`. (We used the double-hop version on InstaBox; single sufficed here.)

### Step 4 — VERIFY it's actually symmetric
```bash
ip netns exec sym /tmp/sym-cli nat --json
# MUST show: "mapping": "address_port_dependent", "filtering": "address_port_dependent"
```

### Step 5 — Connect FROM the symmetric namespace (the test)
GOTCHA: inside a netns, `127.0.0.1` is the NAMESPACE's own loopback — signaling isn't there!
Use the PUBLIC IP instead:
```bash
ip netns exec sym bash -c 'cat > ~/.natproxy-cli <<EOF
signaling_url: http://<VPS_PUBLIC_IP>:5601
discovery_url: http://<VPS_PUBLIC_IP>:5602
stun_server: stun.l.google.com:19302
EOF
setsid /tmp/sym-cli connect "$CODE" --socks-port 10831 </dev/null >/tmp/cli.out 2>/tmp/cli.log &'
sleep 40
ip netns exec sym ss -tln | grep 10831   # SOCKS_UP = success
```

### Step 6 — Prove real data flows + measure host cost
```bash
# Download through the tunnel (from inside symmetric ns):
ip netns exec sym curl -s --proxy socks5h://127.0.0.1:10831 -o /dev/null \
  -w "dl=%{size_download}B t=%{time_total}s\n" https://speed.cloudflare.com/__down?bytes=8000000
# Exit IP should equal the SERVER's egress IP => friend is using shared internet.

# Measure introducer host cost:
SPID=$(pgrep -f sig-server); grep -E '^(rchar|wchar)' /proc/$SPID/io   # should be KB's, not MB's
```
Expected: 8 MB downloaded, host signaling IO stays in tens-of-KB → P2P confirmed, near-zero host data.

---

## 6. GOTCHAS & HARD-WON LESSONS

1. **InstaBox (instabox.sh) is useless for this test** — it blocks ALL raw inbound UDP/TCP between
   VMs (even public→public). Only its HTTPS proxy ports (`*.instabox.tech`) and SSH work. So symmetric
   fails there for BOTH udp and tcp regardless of code. Use a normal open-port VPS.
2. **netns loopback trap** — always use the VPS public IP for signaling URL inside a namespace.
3. **Background procs across SSH/exec die** — use `setsid ... </dev/null >log 2>&1 &` to fully detach.
4. **Go build flag** — `-ldflags=-checklinkname=0` REQUIRED (pion transitive dep uses //go:linkname).
5. **CLI viper quirk** — flags sometimes don't bind; prefer writing `~/.natproxy-cli` YAML config.
6. **Single MASQUERADE ≠ symmetric** — must double-NAT or per-flow randomize to emulate symmetric.
7. **Measure host via `/proc/PID/io`** rchar/wchar deltas (captures socket IO), before/after.
8. **iOS IPA requires a Mac** — no workaround; prepare code + steps but user builds on macOS/Xcode.

---

## 7. DELIVERABLES STATUS

- Patched repo zip delivered (APK/iOS/desktop build scripts, cleaned UI, relay-addr wired,
  `.env` pre-set to user's VPS `162.35.181.10:5601/5602`).
- Live patched binaries on VPS: `/tmp/natproxy-pro`, `/tmp/sig-server`, `/tmp/sym-cli`.
- User's VPS: Interserver `162.35.181.10`, Ubuntu 26.04, root, password auth (credentials in chat history).

## 8. NEXT STEPS A FUTURE AGENT SHOULD DO
1. Make VPS signaling server a **systemd unit** (survives reboot) — currently started manually.
2. Optionally **upstream the patches** as PRs to mahsanet/natproxy (ICE-TCP + relay-addr are generic wins).
3. Help user **build the APK** (they build themselves; guide in BUILD_ALL.md / build-all.sh).
4. If friend reports failures: run `nat` on both ends, check NAT types vs the ranking table.
5. Consider adding **ICE-TCP active candidate** dialing too (currently passive listener only).

---

*Document generated 2026-12-29. All numeric results above were measured live, not estimated.*

---

## 9. SIGNALING SERVICE (deployed on user's VPS — KEEP ALWAYS ON)

Deployed as systemd unit `natproxy-signaling.service` on VPS `162.35.181.10`:
- Binary: `/opt/natproxy/sig-server`
- Unit: `/etc/systemd/system/natproxy-signaling.service`
- Ports: 5601 (signaling), 5602 (discovery), 3478 (UDP relay, unused unless --use-relay)
- Behavior: `Restart=always`, enabled at boot, self-heals if killed (verified live).
- Logs: `/var/log/natproxy-sig.log`

Commands:
```bash
systemctl status natproxy-signaling     # check it's active
systemctl restart natproxy-signaling    # restart after config change
journalctl -u natproxy-signaling -f     # follow logs
```

**RULE: never stop this service or power off the VPS.** Every P2P connection needs it for the
~85 KB introduction handshake. If stopped during testing, immediately `systemctl start` it again.

App `.env` already points to it:
```
SIGNALING_URL=http://162.35.181.10:5601
DISCOVERY_URL=http://162.35.181.10:5602
```

Repo: https://github.com/william165-bot/cdnnetshareX

---

## 10. DOUBLE-SYMMETRIC: THE LAST BOSS (tested, failed, NOT fully explored)

### What was tested (live on user's VPS 162.35.181.10, 2026-12-29)
Two independent TRUE symmetric namespaces, both using the patched binary (`/tmp/natproxy-pro`, ICE-TCP):
```
Server in ns "sym2" (verified address_port_dependent mapping+filtering)
Client in ns "sym"  (verified address_port_dependent)
Both advertise tcp candidates (server log: 6x 'candidate: tcp').
Result after ~60s: "connect: WebRTC connection: PC 4: webrtc client:
ICE/PeerConnection failed before channels opened" → NO SOCKS listener. ❌
```
Reproduction: same recipe as section 5, but run it TWICE with different subnets —
`sym` uses `10.95.0.0/24` (veth-s/veth-sh), `sym2` uses `10.94.0.0/24` (veth-s2/veth-sh2),
each with its own `MASQUERADE --random` on eth0 + FORWARD rules. Launch the server via a script
file (`/tmp/runsrv2.sh`) to avoid pkill-killing-your-SSH-session; launch client via `/tmp/runc.sh`.
ALWAYS use the VPS public IP in signaling URLs inside namespaces (loopback trap).
Cleanup after test: `ip netns del sym sym2` (pkill -9 any procs inside first). **NEVER touch
the natproxy-signaling systemd service.**

### Honest caveat — our test may be HARDER than reality ⚠️
Both namespaces share the SAME public IP and SAME outer path (nested double-NAT on one box).
Real friends have different ISPs. Double-symmetric across two *different* networks has NOT been
fairly tested yet. Do not conclude "impossible" — conclude "unbeaten by current code".

### INVENTOR MANDATE FOR THE NEXT AGENT 🛠️🔥
The user's goal is unchanged: near-zero host data, even both-sides-symmetric. Think like an
inventor — pion/webrtc gives you more tools than we used. Untried attack vectors, ranked:

1. **TCP active/dial candidates + aggressive simultaneous-open**: we only bound a passive TCP
   listener. Try dialing outbound from BOTH ends at known ports while punching (send traffic
   bursts on multiple candidate ports; many NATs let the outbound-initiated direction open the
   pinhole for the peer's reconnect).
2. **Port-prediction / port-parity tricks**: symmetric NATs often increment ports predictably.
   Log actual observed external ports per flow (repeat `nat` cmd + `conntrack -L -s 10.94.0.2`)
   and probe neighbors.
3. **Multiple concurrent PeerConnections racing** (partially done via npc=6 PCs): raise
   `--ice-failed-timeout`, increase PC count, stagger restarts so each attempt re-gathers fresh
   candidates — sometimes attempt N wins after N-1 primed the NAT pinholes.
4. **IPv6 preference**: also gather `NetworkTypeUDP6/TCP6` — the VPS had no IPv6 but real ISPs
   often do, and IPv6 bypasses NAT entirely.
5. **Alternative STUN servers** — some NATs behave differently per destination; multi-homed
   gathering (2–3 STUN servers simultaneously) can surface a lucky srflx pair.
6. **Fallback architecture that already exists**: `--relay-addr` pointing at a cheap unlimited box
   = guaranteed connect, protects the tiny signaling host quota. This is Plan A for the user until
   double-symmetric P2P is genuinely cracked.

Rules of engagement: test ONLY in VPS namespaces (never break the running signaling service),
measure host cost every run, and UPDATE THIS SECTION with whatever you try — pass OR fail.
No overclaiming. If it fails, say so and log why.
