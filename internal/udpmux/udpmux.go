// Package udpmux multiplexes several logical peer connections over a single
// server-side UDP socket. Inbound datagrams are demultiplexed by remote
// address; unknown senders create a new PeerConn handed to Accept.
package udpmux

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	maxPeersDefault  = 128
	acceptQueueDepth  = 64
	inboxDepth        = 512
	readBufSize       = 65535
	reapInterval      = 15 * time.Second
)

// ErrClosed is returned by Accept after the mux has been closed.
var ErrClosed = errors.New("udpmux: closed")

// Mux owns a UDP socket and the set of active peer connections.
type Mux struct {
	conn *net.UDPConn

	mu       sync.Mutex
	peers    map[string]*PeerConn
	closed   bool
	maxPeers int
	idleTTL  time.Duration

	acceptq chan *PeerConn
	done    chan struct{}
}

// Option configures a Mux.
type Option func(*Mux)

// WithIdleTTL sets how long an idle peer is kept before being reaped.
func WithIdleTTL(d time.Duration) Option {
	return func(m *Mux) {
		if d > 0 {
			m.idleTTL = d
		}
	}
}

// WithMaxPeers caps the number of concurrent peer connections.
func WithMaxPeers(n int) Option {
	return func(m *Mux) {
		if n > 0 {
			m.maxPeers = n
		}
	}
}

// New wraps conn in a mux and starts its read and reap loops.
func New(conn *net.UDPConn, opts ...Option) *Mux {
	// enlarge kernel buffers: default Windows UDP buffers overflow under bursts
	conn.SetReadBuffer(4 << 20)
	conn.SetWriteBuffer(4 << 20)
	m := &Mux{
		conn:     conn,
		peers:    make(map[string]*PeerConn),
		maxPeers: maxPeersDefault,
		idleTTL:  5 * time.Minute,
		acceptq:  make(chan *PeerConn, acceptQueueDepth),
		done:     make(chan struct{}),
	}
	for _, o := range opts {
		o(m)
	}
	go m.readLoop()
	go m.reapLoop()
	return m
}

// Accept blocks until a new peer is seen or the mux is closed.
func (m *Mux) Accept() (*PeerConn, error) {
	select {
	case p := <-m.acceptq:
		return p, nil
	case <-m.done:
		return nil, ErrClosed
	}
}

// Close tears down the mux and all peer connections.
func (m *Mux) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	peers := make([]*PeerConn, 0, len(m.peers))
	for _, p := range m.peers {
		peers = append(peers, p)
	}
	m.peers = map[string]*PeerConn{}
	m.mu.Unlock()
	close(m.done)
	for _, p := range peers {
		p.shutdown()
	}
	return m.conn.Close()
}

func (m *Mux) readLoop() {
	buf := make([]byte, readBufSize)
	for {
		n, raddr, err := m.conn.ReadFromUDP(buf)
		if err != nil {
			return // socket closed
		}
		key := raddr.String()
		m.mu.Lock()
		p, ok := m.peers[key]
		isNew := false
		if !ok {
			if m.closed || len(m.peers) >= m.maxPeers {
				m.mu.Unlock()
				continue
			}
			p = newPeer(m, m.conn.LocalAddr().(*net.UDPAddr), raddr)
			m.peers[key] = p
			isNew = true
		}
		m.mu.Unlock()
		if isNew {
			select {
			case m.acceptq <- p:
			case <-m.done:
				return
			default:
				// Accept queue full: reject the new peer and drop the packet.
				m.remove(key, p)
				continue
			}
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		p.deliver(pkt)
	}
}

func (m *Mux) reapLoop() {
	t := time.NewTicker(reapInterval)
	defer t.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-t.C:
			cutoff := time.Now().Add(-m.idleTTL)
			m.mu.Lock()
			var dead []*PeerConn
			for k, p := range m.peers {
				p.mu.Lock()
				last := p.lastSeen
				p.mu.Unlock()
				if last.Before(cutoff) {
					dead = append(dead, p)
					delete(m.peers, k)
				}
			}
			m.mu.Unlock()
			for _, p := range dead {
				p.shutdown()
			}
		}
	}
}

// remove deletes p from the peer map if it is still the registered peer for key.
func (m *Mux) remove(key string, p *PeerConn) {
	m.mu.Lock()
	if cur, ok := m.peers[key]; ok && cur == p {
		delete(m.peers, key)
	}
	m.mu.Unlock()
}

// PeerConn is a packet-oriented net.Conn bound to one remote UDP address.
// Each Read returns exactly one datagram.
type PeerConn struct {
	mux   *Mux
	laddr *net.UDPAddr
	raddr *net.UDPAddr

	inbox  chan []byte
	closed chan struct{}
	once   sync.Once

	mu       sync.Mutex
	lastSeen time.Time
}

func newPeer(m *Mux, l, r *net.UDPAddr) *PeerConn {
	return &PeerConn{
		mux:     m,
		laddr:   l,
		raddr:   r,
		inbox:   make(chan []byte, inboxDepth),
		closed:  make(chan struct{}),
		lastSeen: time.Now(),
	}
}

// deliver enqueues one inbound datagram, dropping it if the inbox is full
// (path backpressure emulation).
func (p *PeerConn) deliver(pkt []byte) {
	p.mu.Lock()
	p.lastSeen = time.Now()
	p.mu.Unlock()
	select {
	case p.inbox <- pkt:
	default:
	}
}

func (p *PeerConn) shutdown() {
	p.once.Do(func() { close(p.closed) })
}

// Read returns a single inbound datagram.
func (p *PeerConn) Read(b []byte) (int, error) {
	select {
	case pkt := <-p.inbox:
		return copy(b, pkt), nil
	case <-p.closed:
		return 0, io.EOF
	}
}

// Write sends one datagram to the bound remote address.
func (p *PeerConn) Write(b []byte) (int, error) {
	select {
	case <-p.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	return p.mux.conn.WriteToUDP(b, p.raddr)
}

// Close detaches the peer from the mux.
func (p *PeerConn) Close() error {
	p.shutdown()
	p.mux.remove(p.raddr.String(), p)
	return nil
}

func (p *PeerConn) LocalAddr() net.Addr                { return p.laddr }
func (p *PeerConn) RemoteAddr() net.Addr               { return p.raddr }
func (p *PeerConn) SetDeadline(t time.Time) error      { return nil }
func (p *PeerConn) SetReadDeadline(t time.Time) error  { return nil }
func (p *PeerConn) SetWriteDeadline(t time.Time) error { return nil }
