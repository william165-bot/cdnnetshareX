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
// Key idea ("ISP NAT fingerprinting"):
// The remote SDP carries one srflx candidate per PeerConnection, i.e. several
// samples of the peer NAT's port-allocation behaviour. From those samples we
// classify the peer's NAT:
//
//   - sequential  : ports cluster and step by +1/+2 from a random base
//                   (typical of consumer routers / carrier NATs).
//                   → predict the next port and spray a TIGHT window near it.
//   - random-window: ports are spread uniformly inside a bounded range
//                   (e.g. Linux nf_nat random SNAT).
//                   → spray the bounded window inferred from the samples.
//
// Both peers run this logic, so each side punches toward where the other's
// NAT is expected to be.
type symPunch struct {
	conn    net.PacketConn // muxConn (obfs-wrapped) so peer pion can decrypt
	targets []*net.UDPAddr // ports to spray on the peer's public IP
	mode    string         // "precision" | "window"
	stop    atomic.Bool
	done    chan struct{}
}

const (
	symWindowFallbackLo   = 30000
	symWindowFallbackSize = 1500
	symPrecisionBack      = 24 // ports below prediction
	symPrecisionFwd       = 64 // ports above prediction
	symWindowPad          = 64 // padding around inferred random window
)

func newSymPunch(conn net.PacketConn, remoteSDP string) *symPunch {
	return newSymPunchWithSamples(conn, remoteSDP, nil)
}

// newSymPunchWithSamples is like newSymPunch but also accepts extra srflx
// port samples gathered from the other PeerConnections in the group. Each
// individual SDP carries only one srflx candidate, so the group aggregates
// them to get enough samples for NAT-pattern classification.
func newSymPunchWithSamples(conn net.PacketConn, remoteSDP string, extra []int) *symPunch {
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
	applog.Infof("sympunch: armed for %v (%d targets, mode=%s)", ips, len(targets), mode)
	return &symPunch{conn: conn, targets: targets, mode: mode, done: make(chan struct{})}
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

func (sp *symPunch) start() {
	go sp.run()
}

func (sp *symPunch) run() {
	defer close(sp.done)
	buf := make([]byte, 120)
	// Stagger sweeps across sockets so bursts interleave.
	time.Sleep(time.Duration(rand.Intn(800)) * time.Millisecond)
	for round := 0; !sp.stop.Load(); round++ {
		start := time.Now()
		sent := 0
		for _, t := range sp.targets {
			if sp.stop.Load() {
				return
			}
			msg := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
			copy(buf[:0], msg.Raw)
			if _, err := sp.conn.WriteTo(buf[:len(msg.Raw)], t); err != nil {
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
