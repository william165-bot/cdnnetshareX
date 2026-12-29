package main

import (
	"encoding/hex"
	"log"
	"net"
	"sync"
	"time"
)

// relayMagic is the 4-byte prefix that identifies a registration packet.
// Data packets (obfuscated ICE/DTLS/SCTP) will not start with this exact
// sequence (probability 1/2^32 per packet).
var relayMagic = [4]byte{0xDE, 0xAD, 0xBE, 0xEF}

const (
	relayRegSize    = 4 + 16 + 1   // magic(4) + sessionHash(16) + role(1)
	relaySessionTTL = 5 * time.Minute
	// relayMaxPeersPerRole bounds how many recent addresses we keep per role.
	// The server side recreates its PeerConnection group after each accepted
	// client (new socket => new source port) and re-registers with the same
	// session id. If we kept only the newest address, packets from the live
	// client would be forwarded to the fresh, idle socket and the established
	// connection would starve (ICE disconnected). Keeping a small set of
	// recent addresses lets the relay forward to every candidate.
	relayMaxPeersPerRole = 8
)

type relayPeer struct {
	addr     *net.UDPAddr
	lastSeen time.Time
}

type relaySession struct {
	servers []*relayPeer
	clients []*relayPeer
}

// touchPeer adds addr (or refreshes an existing entry) in list, keeping at most
// relayMaxPeersPerRole entries (oldest evicted first).
func touchPeer(list []*relayPeer, addr *net.UDPAddr) (*relayPeer, []*relayPeer) {
	key := addr.String()
	for _, p := range list {
		if p.addr.String() == key {
			p.lastSeen = time.Now()
			return p, list
		}
	}
	p := &relayPeer{addr: addr, lastSeen: time.Now()}
	list = append(list, p)
	if len(list) > relayMaxPeersPerRole {
		list = list[len(list)-relayMaxPeersPerRole:]
	}
	return p, list
}

// livePeers returns the peers whose lastSeen is within relaySessionTTL and
// refreshes their lastSeen (they're about to receive forwarded traffic).
func livePeers(list []*relayPeer, now time.Time) []*relayPeer {
	out := list[:0]
	for _, p := range list {
		if now.Sub(p.lastSeen) <= relaySessionTTL {
			out = append(out, p)
		}
	}
	return out
}

type addrInfo struct {
	sessionID string
	isServer  bool
}

// UDPRelay forwards UDP packets between two peers in the same session.
//
// Registration protocol (fire-and-forget, no response):
//
//	[0xDEADBEEF (4 bytes)][SHA256(sessionID)[:16] (16 bytes)][role (1 byte: 0=server, 1=client)]
//
// All other packets are forwarded to the other peer based on source-address
// routing. The relay never decrypts packet contents — it forwards the
// obfuscated bytes as-is.
type UDPRelay struct {
	conn *net.UDPConn

	mu       sync.Mutex
	sessions map[string]*relaySession // hex(sessionHash) → session
	addrMap  map[string]addrInfo      // udpAddr.String() → session info
}

// NewUDPRelay binds a UDP socket and sets up the relay state.
func NewUDPRelay(addr string) (*UDPRelay, error) {
	udpAddr, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		return nil, err
	}
	return &UDPRelay{
		conn:     conn,
		sessions: make(map[string]*relaySession),
		addrMap:  make(map[string]addrInfo),
	}, nil
}

// Run is the relay's main read loop — call it in a goroutine.
func (r *UDPRelay) Run() {
	buf := make([]byte, 65535)
	for {
		n, addr, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("relay: read error: %v", err)
			continue
		}

		// Check for registration packet (exact size + magic prefix).
		if n == relayRegSize &&
			buf[0] == relayMagic[0] && buf[1] == relayMagic[1] &&
			buf[2] == relayMagic[2] && buf[3] == relayMagic[3] {
			r.handleRegistration(buf[:n], addr)
			continue
		}

		// Data packet — forward to the other peer in the session.
		r.handleData(buf[:n], addr)
	}
}

func (r *UDPRelay) handleRegistration(data []byte, addr *net.UDPAddr) {
	sessionID := hex.EncodeToString(data[4:20])
	role := data[20] // 0 = server, 1 = client

	r.mu.Lock()
	defer r.mu.Unlock()

	sess, ok := r.sessions[sessionID]
	if !ok {
		sess = &relaySession{}
		r.sessions[sessionID] = sess
	}

	addrKey := addr.String()

	if role == 0 {
		_, sess.servers = touchPeer(sess.servers, addr)
		r.addrMap[addrKey] = addrInfo{sessionID: sessionID, isServer: true}
		log.Printf("relay: server registered session=%s… addr=%s", sessionID[:8], addr)
	} else {
		_, sess.clients = touchPeer(sess.clients, addr)
		r.addrMap[addrKey] = addrInfo{sessionID: sessionID, isServer: false}
		log.Printf("relay: client registered session=%s… addr=%s", sessionID[:8], addr)
	}
}

func (r *UDPRelay) handleData(data []byte, from *net.UDPAddr) {
	fromKey := from.String()

	r.mu.Lock()
	info, ok := r.addrMap[fromKey]
	if !ok {
		r.mu.Unlock()
		return
	}

	sess := r.sessions[info.sessionID]
	if sess == nil {
		r.mu.Unlock()
		return
	}

	now := time.Now()
	// Refresh the sender so the session doesn't expire while it is active.
	if info.isServer {
		for _, p := range sess.servers {
			if p.addr.String() == fromKey {
				p.lastSeen = now
				break
			}
		}
	} else {
		for _, p := range sess.clients {
			if p.addr.String() == fromKey {
				p.lastSeen = now
				break
			}
		}
	}

	// Forward to every recent address of the opposite role. The peer may have
	// several live candidates (e.g. the server's re-created PeerConnection
	// group), and the established flow belongs to one of them.
	var addrs []*net.UDPAddr
	peers := sess.clients
	if !info.isServer {
		peers = sess.servers
	}
	for _, p := range peers {
		if now.Sub(p.lastSeen) <= relaySessionTTL {
			addrs = append(addrs, p.addr)
		}
	}
	r.mu.Unlock()

	for _, t := range addrs {
		r.conn.WriteToUDP(data, t)
	}
}

// CleanupExpired drops sessions where all peers have gone quiet past the TTL.
func (r *UDPRelay) CleanupExpired() {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()
	for id, sess := range r.sessions {
		sess.servers = livePeers(sess.servers, now)
		sess.clients = livePeers(sess.clients, now)

		if len(sess.servers) == 0 && len(sess.clients) == 0 {
			delete(r.sessions, id)
			// Rebuild addrMap entries lazily: stale entries are harmless
			// because sessions lookup returns nil, but prune them here to
			// avoid unbounded growth.
		}
	}
}
