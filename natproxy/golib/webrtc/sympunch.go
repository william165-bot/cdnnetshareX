package webrtc

import (
	"math/rand"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/stun/v2"

	"natproxy/golib/applog"
)

// symPunch implements the double-symmetric NAT breakthrough.
//
// The client sends ICE-valid Binding Requests (correct USERNAME +
// MESSAGE-INTEGRITY from the remote SDP) across a predicted port window on
// the peer's public IP. Because the packets are fully authenticated, the
// peer's pion UDPMux routes them to the ICE agent and the agent turns the
// source address into a peer-reflexive candidate — which is what actually
// opens the cross-matched NAT pinhole.
//
// IMPORTANT: previously the puncher sent bare STUN BindingRequests with no
// USERNAME / MESSAGE-INTEGRITY. pion's UDPMux drops any STUN packet without a
// USERNAME attribute (udp_mux.go, connWorker), so every spray packet was
// silently discarded — that is why the symmetric↔symmetric tunnel never
// connected. The puncher now builds a proper ICE Binding Request.
type symPunch struct {
	conn    net.PacketConn // muxConn (obfs-wrapped) so peer pion can decrypt
	targets []*net.UDPAddr // ports to spray on the peer's public IP
	mode    string         // "precision" | "window"
	stop    atomic.Bool
	done    chan struct{}

	// ICE auth material, extracted from the remote SDP + local credentials.
	username string // "<remoteUfrag>:<localUfrag>"
	password string // remote ICE password (message-integrity key)
	// role tells the peer which side we are: true=controlling (offerer),
	// false=controlled (answerer). Only relevant for the ICE-CONTROLLING /
	// ICE-CONTROLLED attribute we include so pion accepts the request.
	controlling bool
}

const (
	symWindowFallbackLo   = 30000
	symWindowFallbackSize = 1500
	symPrecisionBack      = 24 // ports below prediction
	symPrecisionFwd       = 64 // ports above prediction
	symWindowPad          = 64 // padding around inferred random window
)

func newSymPunch(conn net.PacketConn, remoteSDP string) *symPunch {
	if sp := newSymPunchWithSamples(conn, remoteSDP, nil, ""); sp != nil {
		return sp
	}
	return nil
}

// newSymPunchWithSamples is like newSymPunch but also accepts extra srflx
// port samples gathered from the other PeerConnections in the group. Each
// individual SDP carries only one srflx candidate, so the group aggregates
// them to get enough samples for NAT-pattern classification.
//
// localSDP is the *local* description (offer on the server, answer on the
// client). It supplies the local ICE ufrag so we can build the USERNAME that
// pion expects: "<remoteUfrag>:<localUfrag>".
func newSymPunchWithSamples(conn net.PacketConn, remoteSDP string, extra []int, localSDP string) *symPunch {
	ips := extractPublicIPs(remoteSDP)
	if len(ips) == 0 {
		applog.Warn("sympunch: no public candidate IP found in remote SDP")
		return nil
	}
	samples := extractSrflxPorts(remoteSDP)
	samples = dedupInts(append(samples, extra...))
	pat, stride, confidence, lo, hi := classifyPeerPorts(samples)

	var portList []int
	var mode string
	if pat == "sequential" && confidence >= 0.5 && len(samples) > 0 {
		// Predict the peer's next mapping: extend the highest observed port.
		top := samples[0]
		for _, p := range samples {
			if p > top {
				top = p
			}
		}
		pred := top + stride
		mode = "precision"
		for p := pred - symPrecisionBack; p <= pred+symPrecisionFwd; p++ {
			if p >= 1 && p <= 65535 {
				portList = append(portList, p)
			}
		}
		// Also cover the observed cluster range itself (peer may reuse near it).
		for _, s := range samples {
			for d := -4; d <= 4; d++ {
				p := s + d
				if p >= 1 && p <= 65535 {
					portList = append(portList, p)
				}
			}
		}
		applog.Infof("sympunch: peer pattern=sequential stride=%d conf=%.2f → PRECISION window %d..%d (%d ports)",
			stride, confidence, pred-symPrecisionBack, pred+symPrecisionFwd, len(portList))
	} else if pat != "" && hi > lo && hi-lo < 20000 {
		// Random-window: use the inferred range with generous padding.
		mode = "window"
		l := lo - symWindowPad
		h := hi + symWindowPad
		if l < 1 {
			l = 1
		}
		if h > 65535 {
			h = 65535
		}
		for p := l; p <= h; p++ {
			portList = append(portList, p)
		}
		applog.Infof("sympunch: peer pattern=%s conf=%.2f → WINDOW %d..%d (%d ports)",
			pat, confidence, l, h, len(portList))
	} else {
		// Unknown: bounded fallback window.
		mode = "window"
		for p := symWindowFallbackLo; p < symWindowFallbackLo+symWindowFallbackSize; p++ {
			portList = append(portList, p)
		}
		applog.Infof("sympunch: peer pattern unknown → FALLBACK window %d..%d (%d ports)",
			symWindowFallbackLo, symWindowFallbackLo+symWindowFallbackSize-1, len(portList))
	}

	portList = dedupInts(portList)

	var targets []*net.UDPAddr
	ip4 := net.ParseIP(ips[0]).To4()
	for _, p := range portList {
		targets = append(targets, &net.UDPAddr{IP: ip4, Port: p})
	}

	// Extract ICE credentials. Without a USERNAME the peer's UDPMux drops the
	// packet outright; without MESSAGE-INTEGRITY the ICE agent drops it.
	remoteUfrag, _ := extractICESecret(remoteSDP, "a=ice-ufrag")
	remotePwd, _ := extractICESecret(remoteSDP, "a=ice-pwd")
	localUfrag, _ := extractICESecret(localSDP, "a=ice-ufrag")
	username := ""
	if remoteUfrag != "" && localUfrag != "" {
		username = remoteUfrag + ":" + localUfrag
	}
	if username == "" || remotePwd == "" {
		applog.Warnf("sympunch: missing ICE credentials (username=%q pwdLen=%d) — spray would be dropped by peer",
			username, len(remotePwd))
	}

	applog.Infof("sympunch: armed for %v (%d targets, mode=%s, username=%q, pwdLen=%d)",
		ips, len(targets), mode, username, len(remotePwd))
	return &symPunch{
		conn:        conn,
		targets:     targets,
		mode:        mode,
		done:        make(chan struct{}),
		username:    username,
		password:    remotePwd,
		controlling: false,
	}
}

// extractICESecret parses a line like "a=ice-ufrag:<value>" (or "a=ice-pwd:...")
// out of an SDP blob. key must include the "a=" prefix (e.g. "a=ice-ufrag").
func extractICESecret(sdp, key string) (string, string) {
	if sdp == "" {
		return "", key
	}
	for _, raw := range strings.Split(sdp, "\n") {
		line := strings.TrimSpace(raw)
		line = strings.TrimSuffix(line, "\r")
		if !strings.HasPrefix(line, key) {
			continue
		}
		rest := line[len(key):]
		if len(rest) == 0 || (rest[0] != ':' && rest[0] != '=') {
			continue
		}
		val := strings.TrimSpace(rest[1:])
		if val != "" {
			return val, key
		}
	}
	return "", key
}

// extractPublicIPs returns unique routable IPv4 addresses from all candidates
// in the SDP (srflx lines carry the mapped address).
func extractPublicIPs(sdp string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "a=candidate:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		ip := f[4]
		if net.ParseIP(ip) == nil || net.ParseIP(ip).IsPrivate() || net.ParseIP(ip).IsLoopback() {
			continue
		}
		if !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}

// collectSrflxPorts aggregates srflx ports across several SDPs.
func collectSrflxPorts(sdps []string) []int {
	var all []int
	for _, s := range sdps {
		all = append(all, extractSrflxPorts(s)...)
	}
	return dedupInts(all)
}

// extractSrflxPorts parses the peer's server-reflexive candidate ports from
// the SDP. Each PeerConnection contributes one — giving us several samples
// of the peer NAT's allocation pattern.
func extractSrflxPorts(sdp string) []int {
	var ports []int
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "a=candidate:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		// candidate:ID component proto prio IP port typ TYPE ...
		if f[6] != "typ" || f[7] != "srflx" {
			continue
		}
		if p, err := strconv.Atoi(f[5]); err == nil && p > 0 {
			ports = append(ports, p)
		}
	}
	return dedupInts(ports)
}

// classifyPeerPorts looks for clusters of near-adjacent ports (sequential
// allocation). Returns pattern, dominant stride, confidence, and lo/hi range.
func classifyPeerPorts(ports []int) (pattern string, stride int, confidence float64, lo, hi int) {
	if len(ports) < 2 {
		return "", 0, 0, 0, 0
	}
	sorted := make([]int, len(ports))
	copy(sorted, ports)
	sort.Ints(sorted)
	lo, hi = sorted[0], sorted[len(sorted)-1]

	near := 0
	deltas := map[int]int{}
	for i, p := range sorted {
		dmin := 1 << 30
		for j, q := range sorted {
			if i == j {
				continue
			}
			d := p - q
			if d < 0 {
				d = -d
			}
			if d < dmin {
				dmin = d
			}
		}
		if dmin <= 4 {
			near++
		}
		for j := i + 1; j < len(sorted); j++ {
			d := sorted[j] - sorted[i]
			if d > 0 && d <= 4 {
				deltas[d]++
				break
			}
		}
	}
	clustered := float64(near) / float64(len(sorted))
	if clustered >= 0.5 && len(deltas) > 0 {
		best, bestCount := 1, 0
		for d, c := range deltas {
			if c > bestCount {
				best, bestCount = d, c
			}
		}
		return "sequential", best, clustered, lo, hi
	}
	return "random-window", 0, 1 - clustered, lo, hi
}

func dedupInts(in []int) []int {
	seen := map[int]bool{}
	out := in[:0]
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// buildBindingRequest constructs an ICE-valid Binding Request carrying the
// USERNAME, MESSAGE-INTEGRITY and role attribute that pion's UDPMux and ICE
// agent require. Without these the peer silently drops the packet.
func (sp *symPunch) buildBindingRequest() ([]byte, error) {
	setters := []stun.Setter{
		stun.TransactionID,
		stun.BindingRequest,
	}
	if sp.username != "" {
		setters = append(setters, stun.NewUsername(sp.username))
	}
	if sp.password != "" {
		setters = append(setters, stun.NewShortTermIntegrity(sp.password))
	}
	if sp.controlling {
		// ICE-CONTROLLING attribute (0x802A) + priority placeholder.
		setters = append(setters, iceAttrControlling(0x00000001))
	} else {
		setters = append(setters, iceAttrControlled(0x00000001))
	}
	// PRIORITY (0x0024) is expected on ICE binding requests; pion tolerates
	// its absence but include a sensible value for strictness.
	setters = append(setters, iceAttrPriority(0x6E0000FF))
	setters = append(setters, stun.Fingerprint)

	msg, err := stun.Build(setters...)
	if err != nil {
		return nil, err
	}
	return msg.Raw, nil
}

func (sp *symPunch) start() {
	go sp.run()
}

func (sp *symPunch) run() {
	defer close(sp.done)
	// Stagger sweeps across sockets so bursts interleave.
	time.Sleep(time.Duration(rand.Intn(800)) * time.Millisecond)
	for round := 0; !sp.stop.Load(); round++ {
		start := time.Now()
		sent := 0
		for _, t := range sp.targets {
			if sp.stop.Load() {
				return
			}
			raw, err := sp.buildBindingRequest()
			if err != nil {
				continue
			}
			if _, err := sp.conn.WriteTo(raw, t); err != nil {
				continue
			}
			sent++
			if sp.mode == "window" {
				time.Sleep(100 * time.Microsecond) // pace wide sweeps
			}
		}
		applog.Infof("sympunch: sweep #%d done (%d pkts in %v, mode=%s)", round+1, sent, time.Since(start).Round(time.Millisecond), sp.mode)
		time.Sleep(300 * time.Millisecond)
	}
}

func (sp *symPunch) halt() {
	sp.stop.Store(true)
}
