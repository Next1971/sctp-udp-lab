// Package server implements the sctplab server role: it terminates SCTP
// associations arriving over a single UDP socket and serves benchmark runs.
package server

import (
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"sctp-udp-lab/internal/udpmux"
	"sctp-udp-lab/internal/wire"

	"github.com/pion/sctp"
)

// Options configure the server.
type Options struct {
	Addr           string
	MaxRwnd        uint32
	MTU            uint32
	IdleTTL        time.Duration // idle peer reaping
	RTOMinMS       float64       // 0 = pion default (1000)
	RTOMaxMS       float64       // 0 = pion default (60000)
	MinCwnd        uint32        // 0 = pion default
	CwndCAStep     uint32        // 0 = pion default (MTU per CA ack round)
	FastRtxWnd     uint32        // 0 = pion default (MTU-sized fast rtx bursts)
	NoBlockWrite   bool          // do not block app writes on send-queue drain
	NoInterleaving bool          // disable I-DATA interleaving (pion default: on)
}

// Run listens and serves until the process is stopped.
func Run(o Options) error {
	addr, err := net.ResolveUDPAddr("udp", o.Addr)
	if err != nil {
		return err
	}
	pc, err := net.ListenUDP("udp", addr)
	if err != nil {
		return err
	}
	defer pc.Close()
	mux := udpmux.New(pc, udpmux.WithIdleTTL(o.IdleTTL))
	log.Printf("server: listening on %s (SCTP over UDP, rwnd=%d mtu=%d rto-min=%.0fms min-cwnd=%d ca-step=%d fast-rtx=%d)",
		pc.LocalAddr(), o.MaxRwnd, o.MTU, o.RTOMinMS, o.MinCwnd, o.CwndCAStep, o.FastRtxWnd)
	for {
		peer, err := mux.Accept()
		if err != nil {
			log.Printf("server: mux closed: %v", err)
			return nil
		}
		log.Printf("server: peer %s connected", peer.RemoteAddr())
		go handlePeer(peer, o)
	}
}

func handlePeer(peer *udpmux.PeerConn, o Options) {
	defer peer.Close()
	cfg := sctp.Config{
		NetConn:              peer,
		MaxReceiveBufferSize: o.MaxRwnd,
		MaxMessageSize:       1 << 20,
		BlockWrite:           !o.NoBlockWrite,
		MTU:                  o.MTU,
		RTOMax:               o.RTOMaxMS,
		MinCwnd:              o.MinCwnd,
		CwndCAStep:           o.CwndCAStep,
		FastRtxWnd:           o.FastRtxWnd,
	}
	opts := []sctp.ServerOption{cfg}
	if o.RTOMinMS > 0 {
		opts = append(opts, sctp.WithRTOMin(o.RTOMinMS))
	}
	if o.NoInterleaving {
		opts = append(opts, sctp.WithEnableInterleaving(false))
	}
	assoc, err := sctp.ServerWithOptions(opts...)
	if err != nil {
		log.Printf("server: %s: association failed: %v", peer.RemoteAddr(), err)
		return
	}
	defer assoc.Close()
	log.Printf("server: %s: association established", peer.RemoteAddr())
	s := newSession(assoc)
	s.serve()
	log.Printf("server: %s: association closed", peer.RemoteAddr())
}

// session holds per-association benchmark state.
type session struct {
	assoc *sctp.Association

	ctrlMu sync.Mutex
	ctrl   *sctp.Stream

	runCh chan *wire.Control // run parameters for inbound data pumps (up runs)

	mu        sync.Mutex
	upRun     *wire.Control
	upBytes   atomic.Uint64
	upWG      sync.WaitGroup
	upStreams atomic.Int32
}

func newSession(assoc *sctp.Association) *session {
	return &session{
		assoc: assoc,
		runCh: make(chan *wire.Control, 4),
	}
}

// serve accepts streams until the association dies. Stream 0 is the control
// channel; every other stream is a data stream of an "up" run.
func (s *session) serve() {
	for {
		stream, err := s.assoc.AcceptStream()
		if err != nil {
			return
		}
		if stream.StreamIdentifier() == 0 {
			go s.controlLoop(stream)
			continue
		}
		go s.dataStream(stream)
	}
}

func (s *session) controlLoop(stream *sctp.Stream) {
	s.ctrlMu.Lock()
	s.ctrl = stream
	s.ctrlMu.Unlock()
	for {
		msg, err := wire.Read(stream)
		if err != nil {
			return
		}
		switch msg.Type {
		case wire.TypeHello:
			s.send(&wire.Control{Type: wire.TypeWelcome})
		case wire.TypeRun:
			s.startRun(msg)
		case wire.TypeDone:
			s.finishUpRun()
		case wire.TypePing:
			s.send(&wire.Control{Type: wire.TypePong, Seq: msg.Seq, T: msg.T})
		case wire.TypeKA:
			s.send(&wire.Control{Type: wire.TypeKA})
		case wire.TypeAbort:
			s.assoc.Abort("client request")
			return
		}
	}
}

// send writes a control message; errors are logged and dropped.
func (s *session) send(c *wire.Control) {
	s.ctrlMu.Lock()
	ctrl := s.ctrl
	s.ctrlMu.Unlock()
	if ctrl == nil {
		return
	}
	if err := c.Write(ctrl); err != nil {
		log.Printf("server: control write %s: %v", c.Type, err)
	}
}

// startRun dispatches a client run request.
func (s *session) startRun(run *wire.Control) {
	switch run.Dir {
	case "down":
		dur := time.Duration(run.DurationMS) * time.Millisecond
		deadline := time.Now().Add(dur)
		msgSize := run.MsgSize
		if msgSize <= 0 {
			msgSize = 16384
		}
		var sent atomic.Uint64
		var wg sync.WaitGroup
		for i := 1; i <= run.Streams; i++ {
			st, err := s.assoc.OpenStream(uint16(i), sctp.PayloadTypeUnknown)
			if err != nil {
				log.Printf("server: open stream %d: %v", i, err)
				continue
			}
			wg.Add(1)
			go func(st *sctp.Stream) {
				defer wg.Done()
				s.sourceLoop(st, msgSize, deadline, &sent)
			}(st)
		}
		go func() {
			// Sample the sender cwnd while the run is active: min/avg/max
			// tell whether the window (not the recovery machinery) binds.
			sampleStop := make(chan struct{})
			resCh := make(chan [3]uint32, 1)
			go func() {
				t := time.NewTicker(50 * time.Millisecond)
				defer t.Stop()
				var mn, mx, sum, n uint32
				for {
					select {
					case <-sampleStop:
						if n == 0 {
							resCh <- [3]uint32{}
							return
						}
						resCh <- [3]uint32{mn, sum / n, mx}
						return
					case <-t.C:
						c := s.assoc.CWND()
						if n == 0 {
							mn, mx = c, c
						} else {
							if c < mn {
								mn = c
							}
							if c > mx {
								mx = c
							}
						}
						sum += c
						n++
					}
				}
			}()
			wg.Wait()
			close(sampleStop)
			stats := <-resCh
			s.send(&wire.Control{Type: wire.TypeDone, Bytes: sent.Load(),
				CwndMin: stats[0], CwndAvg: stats[1], CwndMax: stats[2]})
		}()
	case "up":
		s.mu.Lock()
		s.upBytes.Store(0)
		s.upStreams.Store(0)
		s.upRun = run
		s.mu.Unlock()
		select {
		case s.runCh <- run:
		default:
			log.Printf("server: previous run still active, ignoring new up run")
		}
	default:
		log.Printf("server: unknown run dir %q", run.Dir)
	}
}

// sourceLoop is the server-side bulk sender for down runs.
func (s *session) sourceLoop(st *sctp.Stream, msgSize int, deadline time.Time, sent *atomic.Uint64) {
	buf := make([]byte, msgSize)
	for time.Now().Before(deadline) {
		n, err := st.Write(buf)
		if err != nil {
			log.Printf("server: source stream %d: %v", st.StreamIdentifier(), err)
			return
		}
		sent.Add(uint64(n))
	}
	drainAndClose(st, 15*time.Second)
}

// dataStream serves one accepted inbound data stream (up direction).
func (s *session) dataStream(st *sctp.Stream) {
	var run *wire.Control
	select {
	case run = <-s.runCh:
	case <-time.After(10 * time.Second):
		st.Close()
		return
	}
	if run.Dir != "up" {
		st.Close()
		return
	}
	s.upWG.Add(1)
	defer s.upWG.Done()
	s.upStreams.Add(1)
	defer st.Close()
	buf := make([]byte, (1<<20)+512)
	for {
		n, err := st.Read(buf)
		if n > 0 {
			s.upBytes.Add(uint64(n))
		}
		if err != nil {
			return
		}
	}
}

// finishUpRun replies with the total received byte count once all inbound
// streams have reached EOF (client closes streams before sending done).
func (s *session) finishUpRun() {
	s.mu.Lock()
	run := s.upRun
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if run == nil || s.upStreams.Load() >= int32(run.Streams) {
				s.upWG.Wait()
				close(done)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	s.send(&wire.Control{Type: wire.TypeDone, Bytes: s.upBytes.Load()})
}

// drainAndClose waits for the association to flush buffered data before
// resetting the stream, so byte counts stay exact.
func drainAndClose(st *sctp.Stream, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for st.BufferedAmount() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	st.Close()
}
