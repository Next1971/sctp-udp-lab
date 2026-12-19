// Package emu implements a UDP middlebox used for two purposes:
//
//   - link-emu: emulates a lossy/delayed path (per-packet drop probability,
//     fixed one-way delay plus jitter) so SCTP, QUIC and raw UDP can be
//     compared under identical network conditions without root access;
//   - nat-sim: emulates a NAT with idle-timeout mapping expiry (outbound
//     traffic refreshes or recreates the mapping, unsolicited inbound
//     traffic is dropped), to test keepalive and reconnection logic.
package emu

import (
	"bufio"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options configure the proxy.
type Options struct {
	Name    string        // log prefix (link-emu | nat-sim)
	Listen  string        // UDP address clients connect to
	Target  string        // upstream server address
	Loss    float64       // per-packet drop probability, both directions
	Delay   time.Duration // fixed one-way delay
	Jitter  time.Duration // uniform ±jitter added per packet
	Seed    int64         // PRNG seed (deterministic loss)
	Expiry  time.Duration // NAT mapping idle timeout; 0 = never expire
	CtlAddr string        // optional TCP control endpoint ("drop" / "stats")
	Queue   int           // per-direction egress queue depth
}

const (
	// QueueDepthDefault is used when Options.Queue is unset.
	QueueDepthDefault = 16384

	// sockBuf keeps kernel UDP buffers large enough to absorb bursts on
	// loopback (Windows defaults overflow at a few thousand pps).
	sockBuf = 4 << 20
)

// Run starts the proxy and blocks until the listener socket fails.
func Run(o Options) error {
	if o.Queue <= 0 {
		o.Queue = QueueDepthDefault
	}
	laddr, err := net.ResolveUDPAddr("udp", o.Listen)
	if err != nil {
		return err
	}
	taddr, err := net.ResolveUDPAddr("udp", o.Target)
	if err != nil {
		return err
	}
	pc, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return err
	}
	p := &Proxy{
		o:    o,
		pc:   pc,
		tgt:  taddr,
		maps: make(map[string]*mapping),
		rng:  rand.New(rand.NewPCG(uint64(o.Seed), uint64(o.Seed)+1)),
	}
	pc.SetReadBuffer(sockBuf)
	pc.SetWriteBuffer(sockBuf)
	defer pc.Close()
	if o.CtlAddr != "" {
		go p.ctlLoop()
	}
	log.Printf("%s: listening %s -> %s (loss=%.1f%% delay=%s jitter=%s expiry=%s)",
		p.o.Name, pc.LocalAddr(), o.Target, o.Loss*100, o.Delay, o.Jitter, o.Expiry)
	return p.clientLoop()
}

// Proxy owns the client-facing socket and all mappings.
type Proxy struct {
	o   Options
	pc  *net.UDPConn
	tgt *net.UDPAddr

	mu   sync.Mutex
	maps map[string]*mapping // by client address string

	rngMu sync.Mutex
	rng   *rand.Rand

	drops   atomic.Uint64
	forward atomic.Uint64
}

// mapping is one NAT binding: client address + dedicated upstream socket.
type mapping struct {
	key    string
	client *net.UDPAddr
	up     *net.UDPConn

	mu   sync.Mutex
	last time.Time

	c2s *delayQ // client -> server
	s2c *delayQ // server -> client
}

func (m *mapping) touch() {
	m.mu.Lock()
	m.last = time.Now()
	m.mu.Unlock()
}

func (m *mapping) age() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.last)
}

func (p *Proxy) clientLoop() error {
	buf := make([]byte, 65535)
	for {
		n, caddr, err := p.pc.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		key := caddr.String()
		p.mu.Lock()
		mm := p.maps[key]
		if mm != nil && p.o.Expiry > 0 && mm.age() > p.o.Expiry {
			p.closeMappingLocked(key, mm)
			mm = nil // outbound packet recreates the mapping (NAT remap)
		}
		if mm == nil {
			up, err := net.DialUDP("udp", nil, p.tgt)
			if err != nil {
				p.mu.Unlock()
				continue
			}
			up.SetReadBuffer(sockBuf)
			up.SetWriteBuffer(sockBuf)
			mm = &mapping{key: key, client: caddr, up: up, last: time.Now()}
			mm.c2s = newDelayQ(p.o.Queue, func(b []byte) error { _, err := up.Write(b); return err })
			mm.s2c = newDelayQ(p.o.Queue, func(b []byte) error { _, err := p.pc.WriteToUDP(b, caddr); return err })
			p.maps[key] = mm
			log.Printf("%s: new mapping %s -> %s", p.o.Name, caddr, up.LocalAddr())
			go p.upstreamLoop(mm)
		}
		p.mu.Unlock()

		mm.touch()
		if p.drop() {
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		mm.c2s.push(pkt, p.sendAt())
	}
}

func (p *Proxy) upstreamLoop(mm *mapping) {
	buf := make([]byte, 65535)
	for {
		n, err := mm.up.Read(buf)
		if err != nil {
			return // mapping closed
		}
		p.mu.Lock()
		alive := p.maps[mm.key] == mm
		p.mu.Unlock()
		if !alive {
			return
		}
		if p.o.Expiry > 0 && mm.age() > p.o.Expiry {
			// Expired NAT mapping: unsolicited inbound traffic is dropped.
			p.closeMapping(mm.key, mm)
			return
		}
		mm.touch()
		if p.drop() {
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		mm.s2c.push(pkt, p.sendAt())
	}
}

func (p *Proxy) closeMapping(key string, mm *mapping) {
	p.mu.Lock()
	p.closeMappingLocked(key, mm)
	p.mu.Unlock()
}

func (p *Proxy) closeMappingLocked(key string, mm *mapping) {
	if cur, ok := p.maps[key]; ok && cur == mm {
		delete(p.maps, key)
	}
	mm.c2s.Close()
	mm.s2c.Close()
	mm.up.Close()
}

// dropAll closes every mapping and returns how many were dropped.
func (p *Proxy) dropAll() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.maps)
	for k, mm := range p.maps {
		p.closeMappingLocked(k, mm)
	}
	return n
}

// drop decides per-packet loss with the shared seeded PRNG.
func (p *Proxy) drop() bool {
	if p.o.Loss <= 0 {
		return false
	}
	p.rngMu.Lock()
	d := p.rng.Float64() < p.o.Loss
	p.rngMu.Unlock()
	if d {
		p.drops.Add(1)
	} else {
		p.forward.Add(1)
	}
	return d
}

// sendAt computes the scheduled wire time for a packet: now + delay ± jitter.
func (p *Proxy) sendAt() time.Time {
	at := time.Now().Add(p.o.Delay)
	if p.o.Jitter > 0 {
		p.rngMu.Lock()
		at = at.Add(time.Duration(p.rng.Float64()*2*float64(p.o.Jitter)) - p.o.Jitter)
		p.rngMu.Unlock()
	}
	return at
}

func (p *Proxy) ctlLoop() {
	ln, err := net.Listen("tcp", p.o.CtlAddr)
	if err != nil {
		log.Printf("%s: ctl listen failed: %v", p.o.Name, err)
		return
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			sc := bufio.NewScanner(c)
			for sc.Scan() {
				switch strings.ToLower(strings.TrimSpace(sc.Text())) {
				case "drop", "expire":
					n := p.dropAll()
					fmt.Fprintf(c, "dropped=%d remaining=%d drops=%d forwarded=%d\n",
						n, p.mappingCount(), p.drops.Load(), p.forward.Load())
				case "stats":
					fmt.Fprintf(c, "mappings=%d drops=%d forwarded=%d\n",
						p.mappingCount(), p.drops.Load(), p.forward.Load())
				default:
					fmt.Fprintln(c, "unknown command")
				}
			}
		}(c)
	}
}

func (p *Proxy) mappingCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.maps)
}

// qitem is one queued outbound packet with its scheduled wire time.
type qitem struct {
	buf []byte
	at  time.Time
}

// delayQ preserves FIFO order, holding each packet until its send time.
// Packets already due when the queue drains are flushed in a batch, so the
// OS timer resolution does not limit throughput.
type delayQ struct {
	items    chan qitem
	write    func([]byte) error
	done     chan struct{}
	once     sync.Once
	overflow atomic.Uint64
}

func newDelayQ(depth int, write func([]byte) error) *delayQ {
	q := &delayQ{
		items: make(chan qitem, depth),
		write: write,
		done:  make(chan struct{}),
	}
	go q.drain()
	return q
}

func (q *delayQ) push(b []byte, at time.Time) {
	select {
	case <-q.done:
		return
	default:
	}
	select {
	case q.items <- qitem{buf: b, at: at}:
	default:
		q.overflow.Add(1) // queue full: drop (overload, distinct from emulated loss)
	}
}

// Close stops the queue; pending packets are discarded.
func (q *delayQ) Close() {
	q.once.Do(func() { close(q.done) })
}

func (q *delayQ) drain() {
	var prev time.Time
	for {
		var it qitem
		select {
		case <-q.done:
			return
		case it = <-q.items:
		}
		at := it.at
		if at.Before(prev) {
			at = prev // keep FIFO wire order under jitter
		}
		prev = at
		if d := time.Until(at); d > 0 {
			time.Sleep(d)
		}
		_ = q.write(it.buf)
		// Flush everything that is already due without sleeping per packet.
	flush:
		for {
			select {
			case <-q.done:
				return
			case nx := <-q.items:
				if nx.at.After(time.Now()) {
					at = nx.at
					if at.Before(prev) {
						at = prev
					}
					prev = at
					if d := time.Until(at); d > 0 {
						time.Sleep(d)
					}
					_ = q.write(nx.buf)
					continue flush
				}
				_ = q.write(nx.buf)
			default:
				break flush
			}
		}
	}
}
