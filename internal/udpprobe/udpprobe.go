// Package udpprobe is a raw-UDP throughput baseline: no reliability, no
// congestion control — the upper bound of the UDP path. Used to compare
// SCTP and QUIC overhead on the same link.
package udpprobe

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"sctp-udp-lab/internal/jsonres"
)

// Options configure the probe for either role.
type Options struct {
	Role     string // server | client
	Addr     string // server: bind address
	Server   string // client: server address
	Dir      string // down | up
	Duration time.Duration
	PktSize  int
	Rate     int // packets per second cap; 0 = blast
	Out      string
	Label    string
}

// udpCtl is the control datagram (JSON, always starts with '{').
type udpCtl struct {
	Dir        string `json:"dir,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Pkt        int    `json:"pkt,omitempty"`
	Rate       int    `json:"rate,omitempty"`
	OK         bool   `json:"ok,omitempty"`
	Done       bool   `json:"done,omitempty"`
	Bytes      uint64 `json:"bytes,omitempty"`
	Packets    uint64 `json:"packets,omitempty"`
}

// seqStats tracks packet sequence gaps.
type seqStats struct {
	first, last uint64
	count       uint64
}

func (s *seqStats) observe(seq uint64) {
	if s.count == 0 {
		s.first = seq
	}
	s.last = seq
	s.count++
}

func (s *seqStats) lossPct() float64 {
	expected := s.last - s.first + 1
	if expected <= s.count {
		return 0
	}
	return float64(expected-s.count) / float64(expected) * 100
}

const sockBuf = 4 << 20 // Windows default UDP buffers overflow at high pps

// Run executes the probe in the configured role.
func Run(o Options) error {
	if o.PktSize <= 0 {
		o.PktSize = 1200
	}
	if o.Duration <= 0 {
		o.Duration = 10 * time.Second
	}
	switch o.Role {
	case "server":
		return runServer(o)
	case "client":
		return runClient(o)
	default:
		return fmt.Errorf("role must be server or client")
	}
}

// upSession is per-client receive state for up runs.
type upSession struct {
	mu     sync.Mutex
	stats  seqStats
	bytes  uint64
	last   time.Time
}

func runServer(o Options) error {
	laddr, err := net.ResolveUDPAddr("udp", o.Addr)
	if err != nil {
		return err
	}
	pc, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return err
	}
	pc.SetReadBuffer(sockBuf)
	pc.SetWriteBuffer(sockBuf)
	defer pc.Close()
	log.Printf("bench-udp: server listening on %s", pc.LocalAddr())

	var mu sync.Mutex
	sessions := make(map[string]*upSession)
	// reap stale sessions
	go func() {
		for {
			time.Sleep(30 * time.Second)
			mu.Lock()
			for k, s := range sessions {
				s.mu.Lock()
				idle := time.Since(s.last) > 2*time.Minute
				s.mu.Unlock()
				if idle {
					delete(sessions, k)
				}
			}
			mu.Unlock()
		}
	}()

	buf := make([]byte, 65535)
	for {
		n, raddr, err := pc.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		pkt := buf[:n]
		if len(pkt) > 0 && pkt[0] == '{' {
			var c udpCtl
			if err := json.Unmarshal(pkt, &c); err != nil {
				continue
			}
			switch {
			case c.Dir != "":
				pc.WriteToUDP(mustJSON(udpCtl{OK: true}), raddr)
				if c.Dir == "down" {
					go blastDown(pc, raddr, c)
				} else if c.Dir == "up" {
					mu.Lock()
					sessions[raddr.String()] = &upSession{last: time.Now()}
					mu.Unlock()
				}
			case c.Done:
				mu.Lock()
				s := sessions[raddr.String()]
				delete(sessions, raddr.String())
				mu.Unlock()
				if s == nil {
					continue
				}
				s.mu.Lock()
				reply := udpCtl{Done: true, Bytes: s.bytes, Packets: s.stats.count}
				s.mu.Unlock()
				pc.WriteToUDP(mustJSON(reply), raddr)
			}
			continue
		}
		if len(pkt) < 8 {
			continue
		}
		mu.Lock()
		s := sessions[raddr.String()]
		mu.Unlock()
		if s == nil {
			continue
		}
		s.mu.Lock()
		s.stats.observe(binary.BigEndian.Uint64(pkt[:8]))
		s.bytes += uint64(n)
		s.last = time.Now()
		s.mu.Unlock()
	}
}

// blastDown streams sequence-numbered packets to the client for the run
// duration, then sends the done marker.
func blastDown(pc *net.UDPConn, raddr *net.UDPAddr, c udpCtl) {
	pktSize := c.Pkt
	if pktSize <= 0 {
		pktSize = 1200
	}
	buf := make([]byte, pktSize)
	for i := range buf {
		buf[i] = 0xAB
	}
	deadline := time.Now().Add(time.Duration(c.DurationMS) * time.Millisecond)
	interval := time.Duration(0)
	if c.Rate > 0 {
		interval = time.Second / time.Duration(c.Rate)
	}
	var sent uint64
	seq := uint64(0)
	tPrev := time.Now()
	for time.Now().Before(deadline) {
		seq++
		binary.BigEndian.PutUint64(buf[:8], seq)
		if _, err := pc.WriteToUDP(buf, raddr); err != nil {
			return
		}
		sent++
		if interval > 0 {
			tPrev = tPrev.Add(interval)
			if d := time.Until(tPrev); d > 0 {
				time.Sleep(d)
			}
		}
	}
	pc.WriteToUDP(mustJSON(udpCtl{Done: true, Bytes: sent * uint64(pktSize), Packets: sent}), raddr)
}

func runClient(o Options) error {
	raddr, err := net.ResolveUDPAddr("udp", o.Server)
	if err != nil {
		return err
	}
	udp, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return err
	}
	udp.SetReadBuffer(sockBuf)
	udp.SetWriteBuffer(sockBuf)
	defer udp.Close()

	if o.Dir == "" {
		o.Dir = "down"
	}
	req := udpCtl{Dir: o.Dir, DurationMS: o.Duration.Milliseconds(), Pkt: o.PktSize, Rate: o.Rate}
	if _, err := udp.Write(mustJSON(req)); err != nil {
		return err
	}

	r := jsonres.New("sctplab", "udp", "throughput", o.Label)
	r.Params["server"] = o.Server
	r.Params["dir"] = o.Dir
	r.Params["pkt"] = o.PktSize
	r.Params["rate"] = o.Rate
	r.Params["duration_s"] = round3(o.Duration.Seconds())

	switch o.Dir {
	case "down":
		return clientDown(udp, o, r)
	case "up":
		return clientUp(udp, o, r)
	default:
		return fmt.Errorf("dir must be up or down")
	}
}

func clientDown(udp *net.UDPConn, o Options, r *jsonres.Result) error {
	buf := make([]byte, 65535)
	var stats seqStats
	var bytes uint64
	var serverSent uint64
	t0 := time.Time{}
	deadline := time.Now().Add(o.Duration + 30*time.Second)
	for {
		udp.SetReadDeadline(deadline)
		n, err := udp.Read(buf)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		pkt := buf[:n]
		if pkt[0] == '{' {
			var c udpCtl
			if err := json.Unmarshal(pkt, &c); err != nil {
				continue
			}
			if c.OK {
				continue
			}
			if c.Done {
				serverSent = c.Bytes
				break
			}
			continue
		}
		if len(pkt) < 8 {
			continue
		}
		if t0.IsZero() {
			t0 = time.Now()
		}
		stats.observe(binary.BigEndian.Uint64(pkt[:8]))
		bytes += uint64(n)
	}
	elapsed := time.Since(t0)
	r.Result["delivered"] = bytes
	r.Result["sent"] = serverSent
	r.Result["packets"] = stats.count
	r.Result["loss_pct"] = round3(stats.lossPct())
	r.Result["mbps"] = round3(jsonres.Mbps(bytes, elapsed))
	r.Result["elapsed_s"] = round3(elapsed.Seconds())
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

func clientUp(udp *net.UDPConn, o Options, r *jsonres.Result) error {
	buf := make([]byte, o.PktSize)
	for i := range buf {
		buf[i] = 0xAB
	}
	deadline := time.Now().Add(o.Duration)
	interval := time.Duration(0)
	if o.Rate > 0 {
		interval = time.Second / time.Duration(o.Rate)
	}
	var sent uint64
	seq := uint64(0)
	tPrev := time.Now()
	for time.Now().Before(deadline) {
		seq++
		binary.BigEndian.PutUint64(buf[:8], seq)
		if _, err := udp.Write(buf); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		sent++
		if interval > 0 {
			tPrev = tPrev.Add(interval)
			if d := time.Until(tPrev); d > 0 {
				time.Sleep(d)
			}
		}
	}
	if _, err := udp.Write(mustJSON(udpCtl{Done: true, Bytes: sent * uint64(o.PktSize), Packets: sent})); err != nil {
		return err
	}
	// wait for the server's received count
	udp.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf2 := make([]byte, 65535)
	var c udpCtl
	for {
		n, err := udp.Read(buf2)
		if err != nil {
			return fmt.Errorf("waiting for server reply: %w", err)
		}
		if buf2[0] != '{' {
			continue
		}
		if err := json.Unmarshal(buf2[:n], &c); err != nil || !c.Done {
			continue
		}
		break
	}
	sentBytes := sent * uint64(o.PktSize)
	r.Result["sent"] = sentBytes
	r.Result["delivered"] = c.Bytes
	r.Result["packets"] = c.Packets
	expected := float64(sent)
	loss := 0.0
	if expected > 0 {
		loss = (expected - float64(c.Packets)) / expected * 100
	}
	r.Result["loss_pct"] = round3(loss)
	r.Result["mbps"] = round3(jsonres.Mbps(c.Bytes, o.Duration))
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func round3(x float64) float64 {
	return float64(int64(x*1000+0.5)) / 1000
}

func printSummary(r *jsonres.Result) {
	out := fmt.Sprintf("[bench-udp] transport=%s test=%s", r.Transport, r.Test)
	if r.Label != "" {
		out += " label=" + r.Label
	}
	out += " |"
	for k, v := range r.Result {
		out += fmt.Sprintf(" %s=%v", k, v)
	}
	fmt.Println(out)
}
