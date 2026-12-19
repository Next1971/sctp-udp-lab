// Package client implements the sctplab client role: it establishes SCTP
// associations over UDP and runs the benchmark scenarios (connect,
// throughput, latency, throughput-ping, soak).
package client

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"sctp-udp-lab/internal/jsonres"
	"sctp-udp-lab/internal/wire"

	"github.com/pion/sctp"
)

// Options configure one client run.
type Options struct {
	Server    string
	Mode      string // connect | throughput | latency | throughput-ping | soak
	Dir       string // up | down (throughput)
	Duration  time.Duration
	MsgSize   int
	Streams   int
	Rate      int // pings per second (latency / soak / throughput-ping)
	Keepalive time.Duration
	Out       string // JSONL results file
	Label     string
	MaxRwnd   uint32

	// SCTP tuning knobs (both sides should match in A/B runs; for -dir down
	// the server sender rules — see sctplab server flags).
	MTU            uint32
	RTOMinMS       float64
	RTOMaxMS       float64
	MinCwnd        uint32
	CwndCAStep     uint32
	FastRtxWnd     uint32
	NoBlockWrite   bool
	NoInterleaving bool
}

const (
	msgSizeMax   = 1 << 20
	streamsMax   = 32
	dialTimeout  = 30 * time.Second
	readCopyBuf  = msgSizeMax + 512 // > max message: pion Read errors on short buffer
	probeTimeout = 3 * time.Second
)

// Run executes one client scenario.
func Run(o Options) error {
	if o.Server == "" {
		return fmt.Errorf("-server is required")
	}
	if o.Duration <= 0 {
		o.Duration = 10 * time.Second
	}
	if o.MsgSize <= 0 {
		o.MsgSize = 16384
	}
	if o.MsgSize > msgSizeMax {
		return fmt.Errorf("msgsize must be <= %d", msgSizeMax)
	}
	if o.Streams <= 0 {
		o.Streams = 1
	}
	if o.Streams > streamsMax {
		return fmt.Errorf("streams must be <= %d", streamsMax)
	}
	switch o.Mode {
	case "connect":
		return runConnect(o)
	case "throughput":
		return runThroughput(o)
	case "latency":
		return runLatency(o)
	case "throughput-ping":
		return runThroughputPing(o)
	case "soak":
		return runSoak(o)
	default:
		return fmt.Errorf("unknown mode %q", o.Mode)
	}
}

// association wraps one SCTP association over UDP.
type association struct {
	assoc *sctp.Association
	ctrl  *sctp.Stream
	udp   *net.UDPConn

	mu    sync.Mutex
	setup time.Duration
}

// dial performs the SCTP handshake and the hello/welcome exchange.
func dial(o Options) (*association, error) {
	raddr, err := net.ResolveUDPAddr("udp", o.Server)
	if err != nil {
		return nil, err
	}
	udp, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil, err
	}
	udp.SetReadBuffer(4 << 20)
	udp.SetWriteBuffer(4 << 20)
	a := &association{udp: udp}
	mtu := o.MTU
	if mtu == 0 {
		mtu = 1200
	}
	cfg := sctp.Config{
		NetConn:              udp,
		MaxReceiveBufferSize: o.MaxRwnd,
		MaxMessageSize:       msgSizeMax,
		BlockWrite:           !o.NoBlockWrite,
		MTU:                  mtu,
		RTOMax:               o.RTOMaxMS,
		MinCwnd:              o.MinCwnd,
		CwndCAStep:           o.CwndCAStep,
		FastRtxWnd:           o.FastRtxWnd,
	}
	opts := []sctp.ClientOption{cfg}
	if o.RTOMinMS > 0 {
		opts = append(opts, sctp.WithRTOMin(o.RTOMinMS))
	}
	if o.NoInterleaving {
		opts = append(opts, sctp.WithEnableInterleaving(false))
	}
	type res struct {
		assoc *sctp.Association
		err   error
	}
	ch := make(chan res, 1)
	t0 := time.Now()
	go func() {
		assoc, err := sctp.ClientWithOptions(opts...)
		ch <- res{assoc, err}
	}()
	var assoc *sctp.Association
	select {
	case r := <-ch:
		if r.err != nil {
			udp.Close()
			return nil, fmt.Errorf("sctp handshake: %w", r.err)
		}
		assoc = r.assoc
		a.setup = time.Since(t0)
	case <-time.After(dialTimeout):
		udp.Close() // unblocks the handshake goroutine
		return nil, fmt.Errorf("sctp handshake: timeout after %s", dialTimeout)
	}
	a.assoc = assoc
	ctrl, err := assoc.OpenStream(0, sctp.PayloadTypeUnknown)
	if err != nil {
		assoc.Close()
		udp.Close()
		return nil, fmt.Errorf("open control stream: %w", err)
	}
	a.ctrl = ctrl
	if err := a.hello(); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

func (a *association) hello() error {
	if err := a.send(&wire.Control{Type: wire.TypeHello}); err != nil {
		return err
	}
	a.ctrl.SetReadDeadline(time.Now().Add(10 * time.Second))
	msg, err := wire.Read(a.ctrl)
	a.ctrl.SetReadDeadline(time.Time{})
	if err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	if msg.Type != wire.TypeWelcome {
		return fmt.Errorf("hello: unexpected message %q", msg.Type)
	}
	return nil
}

// send serializes control-channel writes.
func (a *association) send(c *wire.Control) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return c.Write(a.ctrl)
}

func (a *association) Close() {
	a.assoc.Close()
	a.udp.Close()
}

// demux fans inbound control messages out per type.
type demux struct {
	a         *association
	pongs     chan wire.Control
	dones     chan wire.Control
	kaReplies atomic.Int64
	closed    chan struct{}
	once      sync.Once
}

func newDemux(a *association) *demux {
	d := &demux{
		a:      a,
		pongs:  make(chan wire.Control, 256),
		dones:  make(chan wire.Control, 4),
		closed: make(chan struct{}),
	}
	go d.loop()
	return d
}

func (d *demux) loop() {
	defer d.once.Do(func() { close(d.closed) })
	for {
		msg, err := wire.Read(d.a.ctrl)
		if err != nil {
			return
		}
		switch msg.Type {
		case wire.TypePong:
			select {
			case d.pongs <- *msg:
			default:
			}
		case wire.TypeDone:
			select {
			case d.dones <- *msg:
			default:
			}
		case wire.TypeKA:
			d.kaReplies.Add(1)
		case wire.TypeAbort:
			return
		}
	}
}

// startKeepalive emits keepalives on the control stream; the server echoes
// them, so both directions refresh the NAT mapping.
func startKeepalive(a *association, interval time.Duration, stop <-chan struct{}) {
	if interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := a.send(&wire.Control{Type: wire.TypeKA}); err != nil {
					return
				}
			}
		}
	}()
}

func round3(x float64) float64 {
	return float64(int64(x*1000+0.5)) / 1000
}

func printSummary(r *jsonres.Result) {
	out := fmt.Sprintf("[%s] transport=%s test=%s", r.Tool, r.Transport, r.Test)
	if r.Label != "" {
		out += " label=" + r.Label
	}
	out += " |"
	for k, v := range r.Result {
		out += fmt.Sprintf(" %s=%v", k, v)
	}
	fmt.Println(out)
}

func runConnect(o Options) error {
	a, err := dial(o)
	if err != nil {
		return err
	}
	defer a.Close()
	// one keepalive round trip as a smoke check
	t0 := time.Now()
	if err := a.send(&wire.Control{Type: wire.TypeKA}); err != nil {
		return err
	}
	a.ctrl.SetReadDeadline(time.Now().Add(probeTimeout))
	msg, err := wire.Read(a.ctrl)
	a.ctrl.SetReadDeadline(time.Time{})
	if err != nil || msg.Type != wire.TypeKA {
		return fmt.Errorf("keepalive check failed: %v", err)
	}
	r := jsonres.New("sctplab", "sctp-udp", "connect", o.Label)
	r.Params["server"] = o.Server
	r.Result["setup_ms"] = round3(jsonres.MS(a.setup))
	r.Result["ka_rtt_ms"] = round3(jsonres.MS(time.Since(t0)))
	r.Result["srtt_ms"] = round3(a.assoc.SRTT())
	r.Result["cwnd"] = a.assoc.CWND()
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

// download opens o.Streams streams, counts inbound bulk data and waits for
// the server's done marker. If ping is true, probes RTT concurrently.
func download(a *association, d *demux, o Options, ping bool) (map[string]any, error) {
	streams := make([]*sctp.Stream, 0, o.Streams)
	for i := 1; i <= o.Streams; i++ {
		st, err := a.assoc.OpenStream(uint16(i), sctp.PayloadTypeUnknown)
		if err != nil {
			return nil, err
		}
		streams = append(streams, st)
	}
	var recv atomic.Uint64
	var wg sync.WaitGroup
	for _, st := range streams {
		wg.Add(1)
		go func(st *sctp.Stream) {
			defer wg.Done()
			// pion streams are message-oriented: a buffer smaller than the
			// message yields "short buffer", so keep it above max message size.
			buf := make([]byte, readCopyBuf)
			for {
				n, err := st.Read(buf)
				recv.Add(uint64(n))
				if err != nil {
					return
				}
			}
		}(st)
	}
	var pingRes struct {
		rtts  []float64
		fails int
	}
	pingDone := make(chan struct{})
	if ping {
		go func() {
			defer close(pingDone)
			pingRes.rtts, pingRes.fails, _ = pingLoop(a, d, o.Rate, o.Duration, nil, false)
		}()
	}
	t0 := time.Now()
	var doneMsg wire.Control
	select {
	case doneMsg = <-d.dones:
	case <-d.closed:
		return nil, fmt.Errorf("association closed before done")
	case <-time.After(o.Duration + 30*time.Second):
		return nil, fmt.Errorf("timeout waiting for server done")
	}
	wgDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(wgDone)
	}()
	select {
	case <-wgDone:
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("timeout waiting for stream EOF")
	}
	elapsed := time.Since(t0)
	res := map[string]any{
		"delivered": recv.Load(),
		"sent":      doneMsg.Bytes,
		"match":     recv.Load() == doneMsg.Bytes,
		"mbps":      round3(jsonres.Mbps(recv.Load(), elapsed)),
		"elapsed_s": round3(elapsed.Seconds()),
	}
	if doneMsg.CwndMax > 0 {
		res["cwnd_min"] = doneMsg.CwndMin
		res["cwnd_avg"] = doneMsg.CwndAvg
		res["cwnd_max"] = doneMsg.CwndMax
	}
	if ping {
		<-pingDone
		sorted := jsonres.SortedClone(pingRes.rtts)
		res["ping_n"] = len(pingRes.rtts)
		res["ping_fails"] = pingRes.fails
		res["p50_ms"] = round3(jsonres.Percentile(sorted, 50))
		res["p95_ms"] = round3(jsonres.Percentile(sorted, 95))
		res["p99_ms"] = round3(jsonres.Percentile(sorted, 99))
		res["max_ms"] = round3(jsonres.Max(pingRes.rtts))
		res["jitter_ms"] = round3(jsonres.JitterRFC3550(pingRes.rtts))
	}
	return res, nil
}

// upload blasts bulk data on o.Streams streams and waits for the server's
// received-byte count.
func upload(a *association, d *demux, o Options) (map[string]any, error) {
	deadline := time.Now().Add(o.Duration)
	var sent atomic.Uint64
	var wg sync.WaitGroup
	buf := make([]byte, o.MsgSize)
	for i := 1; i <= o.Streams; i++ {
		st, err := a.assoc.OpenStream(uint16(i), sctp.PayloadTypeUnknown)
		if err != nil {
			return nil, err
		}
		wg.Add(1)
		go func(st *sctp.Stream) {
			defer wg.Done()
			for time.Now().Before(deadline) {
				n, err := st.Write(buf)
				if err != nil {
					return
				}
				sent.Add(uint64(n))
			}
			// let the association drain buffered data, then reset the stream
			drainDeadline := time.Now().Add(15 * time.Second)
			for st.BufferedAmount() > 0 && time.Now().Before(drainDeadline) {
				time.Sleep(20 * time.Millisecond)
			}
			st.Close()
		}(st)
	}
	t0 := time.Now()
	wg.Wait()
	if err := a.send(&wire.Control{Type: wire.TypeDone, Bytes: sent.Load()}); err != nil {
		return nil, err
	}
	var doneMsg wire.Control
	select {
	case doneMsg = <-d.dones:
	case <-d.closed:
		return nil, fmt.Errorf("association closed waiting for server done")
	case <-time.After(o.Duration + 30*time.Second):
		return nil, fmt.Errorf("timeout waiting for server done")
	}
	elapsed := time.Since(t0)
	return map[string]any{
		"sent":      sent.Load(),
		"delivered": doneMsg.Bytes,
		"match":     sent.Load() == doneMsg.Bytes,
		"mbps":      round3(jsonres.Mbps(doneMsg.Bytes, elapsed)),
		"elapsed_s": round3(elapsed.Seconds()),
	}, nil
}

func runThroughput(o Options) error {
	a, err := dial(o)
	if err != nil {
		return err
	}
	defer a.Close()
	d := newDemux(a)
	stop := make(chan struct{})
	defer close(stop)
	if o.Keepalive > 0 {
		startKeepalive(a, o.Keepalive, stop)
	}
	run := &wire.Control{
		Type:       wire.TypeRun,
		Mode:       "throughput",
		Dir:        o.Dir,
		DurationMS: o.Duration.Milliseconds(),
		MsgSize:    o.MsgSize,
		Streams:    o.Streams,
	}
	if err := a.send(run); err != nil {
		return err
	}
	r := jsonres.New("sctplab", "sctp-udp", "throughput", o.Label)
	r.Params["server"] = o.Server
	r.Params["dir"] = o.Dir
	r.Params["msg"] = o.MsgSize
	r.Params["streams"] = o.Streams
	r.Params["duration_s"] = round3(o.Duration.Seconds())
	switch o.Dir {
	case "down":
		res, err := download(a, d, o, false)
		if err != nil {
			return err
		}
		mergeResult(r, res)
	case "up":
		res, err := upload(a, d, o)
		if err != nil {
			return err
		}
		mergeResult(r, res)
	default:
		return fmt.Errorf("dir must be up or down")
	}
	r.Result["srtt_ms"] = round3(a.assoc.SRTT())
	r.Result["cwnd"] = a.assoc.CWND()
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

func runLatency(o Options) error {
	a, err := dial(o)
	if err != nil {
		return err
	}
	defer a.Close()
	d := newDemux(a)
	stop := make(chan struct{})
	defer close(stop)
	if o.Keepalive > 0 {
		startKeepalive(a, o.Keepalive, stop)
	}
	if err := a.send(&wire.Control{
		Type: wire.TypeRun, Mode: "latency",
		Rate: o.Rate, DurationMS: o.Duration.Milliseconds(),
	}); err != nil {
		return err
	}
	rtts, fails, err := pingLoop(a, d, o.Rate, o.Duration, stop, false)
	if err != nil {
		return err
	}
	r := jsonres.New("sctplab", "sctp-udp", "latency", o.Label)
	r.Params["server"] = o.Server
	r.Params["rate"] = o.Rate
	r.Params["duration_s"] = round3(o.Duration.Seconds())
	mergeResult(r, rttResult(rtts, fails))
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

func runThroughputPing(o Options) error {
	a, err := dial(o)
	if err != nil {
		return err
	}
	defer a.Close()
	d := newDemux(a)
	stop := make(chan struct{})
	defer close(stop)
	if o.Keepalive > 0 {
		startKeepalive(a, o.Keepalive, stop)
	}
	run := &wire.Control{
		Type:       wire.TypeRun,
		Mode:       "throughput",
		Dir:        "down",
		DurationMS: o.Duration.Milliseconds(),
		MsgSize:    o.MsgSize,
		Streams:    o.Streams,
	}
	if err := a.send(run); err != nil {
		return err
	}
	res, err := download(a, d, o, true)
	if err != nil {
		return err
	}
	r := jsonres.New("sctplab", "sctp-udp", "throughput-ping", o.Label)
	r.Params["server"] = o.Server
	r.Params["dir"] = "down"
	r.Params["msg"] = o.MsgSize
	r.Params["streams"] = o.Streams
	r.Params["rate"] = o.Rate
	r.Params["duration_s"] = round3(o.Duration.Seconds())
	mergeResult(r, res)
	r.Result["srtt_ms"] = round3(a.assoc.SRTT())
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

// rttResult computes the standard latency metrics from raw RTT samples.
func rttResult(rtts []float64, fails int) map[string]any {
	sorted := jsonres.SortedClone(rtts)
	return map[string]any{
		"n":         len(rtts),
		"fails":     fails,
		"min_ms":    round3(jsonres.Min(sorted)),
		"mean_ms":   round3(jsonres.Mean(rtts)),
		"p50_ms":    round3(jsonres.Percentile(sorted, 50)),
		"p95_ms":    round3(jsonres.Percentile(sorted, 95)),
		"p99_ms":    round3(jsonres.Percentile(sorted, 99)),
		"max_ms":    round3(jsonres.Max(sorted)),
		"jitter_ms": round3(jsonres.JitterRFC3550(rtts)),
	}
}

// pingLoop probes RTT at rate pings per second until dur elapses or a
// failure occurs. failFast aborts on the first probe timeout (soak mode);
// otherwise timeouts are only counted (latency mode). A nil stop channel
// never interrupts it.
func pingLoop(a *association, d *demux, rate int, dur time.Duration, stop <-chan struct{}, failFast bool) ([]float64, int, error) {
	if rate <= 0 {
		rate = 1
	}
	interval := time.Second / time.Duration(rate)
	deadline := time.Now().Add(dur)
	var rtts []float64
	fails := 0
	seq := int64(0)
	for {
		if time.Now().After(deadline) {
			return rtts, fails, nil
		}
		seq++
		t0 := time.Now()
		// bound the send: on a dead association BlockWrite would block forever
		a.ctrl.SetWriteDeadline(t0.Add(probeTimeout))
		err := a.send(&wire.Control{Type: wire.TypePing, Seq: seq, T: t0.UnixNano()})
		a.ctrl.SetWriteDeadline(time.Time{})
		if err != nil {
			return rtts, fails, fmt.Errorf("ping send: %w", err)
		}
		select {
		case p := <-d.pongs:
			if p.Seq == seq {
				rtts = append(rtts, jsonres.MS(time.Since(t0)))
			} // stale pongs ignored
		case <-time.After(probeTimeout):
			if failFast {
				return rtts, fails, fmt.Errorf("probe timeout (connection lost)")
			}
			fails++
		case <-stop:
			return rtts, fails, nil
		case <-d.closed:
			return rtts, fails, fmt.Errorf("association closed")
		}
		// pace to the target rate
		if sleepFor := interval - time.Since(t0); sleepFor > 0 {
			select {
			case <-time.After(sleepFor):
			case <-stop:
				return rtts, fails, nil
			}
		}
	}
}

func runSoak(o Options) error {
	r := jsonres.New("sctplab", "sctp-udp", "soak", o.Label)
	r.Params["server"] = o.Server
	r.Params["rate"] = o.Rate
	r.Params["keepalive_s"] = round3(o.Keepalive.Seconds())
	r.Params["duration_s"] = round3(o.Duration.Seconds())

	deadline := time.Now().Add(o.Duration)
	var sessions, reconnects int
	var reconnectMs []float64
	uptime := time.Duration(0)
	aliveFinal := false
	lastErr := ""
	failAt := time.Time{}

	for time.Now().Before(deadline) {
		t0 := time.Now()
		a, err := dial(o)
		if err != nil {
			lastErr = err.Error()
			if failAt.IsZero() {
				failAt = time.Now()
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}
		sessions++
		if !failAt.IsZero() {
			reconnects++
			reconnectMs = append(reconnectMs, round3(jsonres.MS(time.Since(failAt))))
			failAt = time.Time{}
		}
		d := newDemux(a)
		stop := make(chan struct{})
		if o.Keepalive > 0 {
			startKeepalive(a, o.Keepalive, stop)
		}
		werr := soakWindow(a, d, o, deadline)
		uptime += time.Since(t0)
		close(stop)
		a.Close()
		if werr == nil {
			aliveFinal = true
			break
		}
		lastErr = werr.Error()
		failAt = time.Now()
	}

	res := map[string]any{
		"sessions":    sessions,
		"reconnects":  reconnects,
		"uptime_pct":  round3(float64(uptime) / float64(o.Duration) * 100),
		"alive_final": aliveFinal,
		"last_error":  lastErr,
	}
	if len(reconnectMs) > 0 {
		res["reconnect_ms_mean"] = round3(jsonres.Mean(reconnectMs))
	}
	mergeResult(r, res)
	printSummary(r)
	return jsonres.Append(o.Out, r)
}

// soakWindow keeps one session active until the global deadline.
// rate>0: continuous ping loop, first probe failure ends the session.
// rate==0: quiet mode (keepalive only), liveness verified by a final probe.
func soakWindow(a *association, d *demux, o Options, globalDeadline time.Time) error {
	if o.Rate > 0 {
		_, _, err := pingLoop(a, d, o.Rate, time.Until(globalDeadline), nil, true)
		return err
	}
	rest := time.Until(globalDeadline) - 5*time.Second
	if rest > 0 {
		// keepalive reply watchdog: dead association => no replies
		if o.Keepalive > 0 {
			window := o.Keepalive * 3
			watch := time.Now().Add(window)
			last := d.kaReplies.Load()
			for time.Now().Before(watch) && time.Now().Before(globalDeadline) {
				time.Sleep(200 * time.Millisecond)
				if d.kaReplies.Load() > last {
					last = d.kaReplies.Load()
					watch = time.Now().Add(window)
				}
			}
			if time.Now().Before(globalDeadline) && d.kaReplies.Load() == last {
				return fmt.Errorf("keepalive reply timeout")
			}
		} else {
			time.Sleep(rest)
		}
	}
	// final liveness probe
	if err := a.send(&wire.Control{Type: wire.TypePing, Seq: 1, T: time.Now().UnixNano()}); err != nil {
		return fmt.Errorf("probe send: %w", err)
	}
	select {
	case <-d.pongs:
		return nil
	case <-time.After(probeTimeout):
		return fmt.Errorf("probe timeout (connection lost)")
	case <-d.closed:
		return fmt.Errorf("association closed")
	}
}

func mergeResult(r *jsonres.Result, m map[string]any) {
	for k, v := range m {
		r.Result[k] = v
	}
}
