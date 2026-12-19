// Command quicbench is the QUIC baseline for the SCTP lab: the same wire
// protocol and scenarios over quic-go, so SCTP and QUIC can be compared on
// identical links (including through sctplab link-emu, since QUIC is UDP-based).
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"sctp-udp-lab/internal/jsonres"
	"sctp-udp-lab/internal/wire"

	"github.com/quic-go/quic-go"
)

const (
	probeTimeout = 3 * time.Second
	dialTimeout  = 30 * time.Second
	nextProto    = "sctplab"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: quicbench server|client [flags]")
		os.Exit(2)
	}
	sub, args := os.Args[1], os.Args[2:]
	var err error
	switch sub {
	case "server":
		err = cmdServer(args)
	case "client":
		err = cmdClient(args)
	default:
		err = fmt.Errorf("unknown subcommand %q", sub)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdServer(args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	addr := fs.String("addr", "0.0.0.0:9798", "UDP listen address")
	fs.Parse(args)
	laddr, err := net.ResolveUDPAddr("udp", *addr)
	if err != nil {
		return err
	}
	pc, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return err
	}
	defer pc.Close()
	tlsCfg, err := selfSignedTLS()
	if err != nil {
		return err
	}
	listener, err := quic.Listen(pc, tlsCfg, &quic.Config{MaxIdleTimeout: 60 * time.Second})
	if err != nil {
		return err
	}
	defer listener.Close()
	log.Printf("quicbench: server listening on %s", pc.LocalAddr())
	for {
		conn, err := listener.Accept(context.Background())
		if err != nil {
			return err
		}
		go handleConn(conn)
	}
}

// handleConn serves one QUIC connection.
func handleConn(conn *quic.Conn) {
	defer conn.CloseWithError(0, "")
	ctx := context.Background()
	ctrl, err := conn.AcceptStream(ctx)
	if err != nil {
		return
	}
	var ctrlMu sync.Mutex
	sendCtrl := func(c *wire.Control) {
		ctrlMu.Lock()
		defer ctrlMu.Unlock()
		if err := c.Write(ctrl); err != nil {
			log.Printf("quicbench: control write %s: %v", c.Type, err)
		}
	}

	// up-run receive state
	var upMu sync.Mutex
	var upRun *wire.Control
	var upBytes atomic.Uint64
	var upStreams atomic.Int32
	var upWG sync.WaitGroup

	// accept uni streams for up runs
	go func() {
		for {
			st, err := conn.AcceptUniStream(ctx)
			if err != nil {
				return
			}
			upMu.Lock()
			run := upRun
			upMu.Unlock()
			if run == nil || run.Dir != "up" {
				st.CancelRead(quic.StreamErrorCode(0))
				continue
			}
			upWG.Add(1)
			upStreams.Add(1)
			go func(st *quic.ReceiveStream) {
				defer upWG.Done()
				n, _ := io.Copy(io.Discard, st)
				upBytes.Add(uint64(n))
			}(st)
		}
	}()

	for {
		msg, err := wire.Read(ctrl)
		if err != nil {
			return
		}
		switch msg.Type {
		case wire.TypeHello:
			sendCtrl(&wire.Control{Type: wire.TypeWelcome})
		case wire.TypeRun:
			switch msg.Dir {
			case "down":
				go serveDown(conn, sendCtrl, msg)
			case "up":
				upMu.Lock()
				upRun = msg
				upBytes.Store(0)
				upStreams.Store(0)
				upMu.Unlock()
			}
		case wire.TypeDone: // client finished sending (up run)
			go func() {
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					upMu.Lock()
					run := upRun
					upMu.Unlock()
					if run == nil || upStreams.Load() >= int32(run.Streams) {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				upWG.Wait()
				sendCtrl(&wire.Control{Type: wire.TypeDone, Bytes: upBytes.Load()})
			}()
		case wire.TypePing:
			sendCtrl(&wire.Control{Type: wire.TypePong, Seq: msg.Seq, T: msg.T})
		case wire.TypeKA:
			sendCtrl(&wire.Control{Type: wire.TypeKA})
		case wire.TypeAbort:
			return
		}
	}
}

// serveDown streams bulk data on N uni streams, then reports the byte count.
func serveDown(conn *quic.Conn, sendCtrl func(*wire.Control), run *wire.Control) {
	ctx := context.Background()
	dur := time.Duration(run.DurationMS) * time.Millisecond
	deadline := time.Now().Add(dur)
	msgSize := run.MsgSize
	if msgSize <= 0 {
		msgSize = 16384
	}
	buf := make([]byte, msgSize)
	var sent atomic.Uint64
	var wg sync.WaitGroup
	for i := 0; i < run.Streams; i++ {
		st, err := conn.OpenUniStreamSync(ctx)
		if err != nil {
			log.Printf("quicbench: open uni stream: %v", err)
			continue
		}
		wg.Add(1)
		go func(st *quic.SendStream) {
			defer wg.Done()
			defer st.Close()
			for time.Now().Before(deadline) {
				n, err := st.Write(buf)
				if err != nil {
					return
				}
				sent.Add(uint64(n))
			}
		}(st)
	}
	wg.Wait()
	sendCtrl(&wire.Control{Type: wire.TypeDone, Bytes: sent.Load()})
}

type clientOptions struct {
	server    string
	mode      string
	dir       string
	duration  time.Duration
	msgSize   int
	streams   int
	rate      int
	keepalive time.Duration
	out       string
	label     string
}

func cmdClient(args []string) error {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	serverAddr := fs.String("server", "", "server address (required)")
	mode := fs.String("mode", "throughput", "throughput | latency")
	dir := fs.String("dir", "down", "throughput direction: up | down")
	duration := fs.Duration("duration", 10*time.Second, "run duration")
	msgSize := fs.Int("msgsize", 16384, "bulk write size, bytes")
	streams := fs.Int("streams", 1, "number of QUIC streams")
	rate := fs.Int("rate", 50, "pings per second (latency)")
	keepalive := fs.Duration("keepalive", 0, "QUIC keepalive period (0 = off)")
	out := fs.String("out", "", "JSONL results file (append)")
	label := fs.String("label", "", "result label")
	fs.Parse(args)
	if *serverAddr == "" {
		return fmt.Errorf("-server is required")
	}
	if *streams <= 0 {
		*streams = 1
	}
	if *duration <= 0 {
		*duration = 10 * time.Second
	}
	return runClient(clientOptions{
		server: *serverAddr, mode: *mode, dir: *dir, duration: *duration,
		msgSize: *msgSize, streams: *streams, rate: *rate,
		keepalive: *keepalive, out: *out, label: *label,
	})
}

func runClient(o clientOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	qcfg := &quic.Config{MaxIdleTimeout: 60 * time.Second, KeepAlivePeriod: o.keepalive}
	tlsCfg := &tls.Config{InsecureSkipVerify: true, NextProtos: []string{nextProto}}
	t0 := time.Now()
	conn, err := quic.DialAddr(ctx, o.server, tlsCfg, qcfg)
	if err != nil {
		return fmt.Errorf("quic dial: %w", err)
	}
	defer conn.CloseWithError(0, "")
	setup := time.Since(t0)
	ctrl, err := conn.OpenStreamSync(context.Background())
	if err != nil {
		return err
	}
	if err := (&wire.Control{Type: wire.TypeHello}).Write(ctrl); err != nil {
		return err
	}
	ctrl.SetReadDeadline(time.Now().Add(10 * time.Second))
	msg, err := wire.Read(ctrl)
	ctrl.SetReadDeadline(time.Time{})
	if err != nil || msg.Type != wire.TypeWelcome {
		return fmt.Errorf("hello failed: %v", err)
	}

	switch o.mode {
	case "throughput":
		return clientThroughput(conn, ctrl, o, setup)
	case "latency":
		return clientLatency(ctrl, o, setup)
	default:
		return fmt.Errorf("unknown mode %q", o.mode)
	}
}

func clientThroughput(conn *quic.Conn, ctrl *quic.Stream, o clientOptions, setup time.Duration) error {
	run := &wire.Control{
		Type: wire.TypeRun, Mode: "throughput", Dir: o.dir,
		DurationMS: o.duration.Milliseconds(), MsgSize: o.msgSize, Streams: o.streams,
	}
	if err := run.Write(ctrl); err != nil {
		return err
	}
	r := jsonres.New("quicbench", "quic", "throughput", o.label)
	r.Params["server"] = o.server
	r.Params["dir"] = o.dir
	r.Params["msg"] = o.msgSize
	r.Params["streams"] = o.streams
	r.Params["duration_s"] = round3(o.duration.Seconds())
	r.Result["setup_ms"] = round3(jsonres.MS(setup))

	ctx := context.Background()
	t0 := time.Now()
	switch o.dir {
	case "down":
		var recv atomic.Uint64
		var wg sync.WaitGroup
		for i := 0; i < o.streams; i++ {
			st, err := conn.AcceptUniStream(ctx)
			if err != nil {
				return err
			}
			wg.Add(1)
			go func(st *quic.ReceiveStream) {
				defer wg.Done()
				n, _ := io.Copy(io.Discard, st)
				recv.Add(uint64(n))
			}(st)
		}
		ctrl.SetReadDeadline(time.Now().Add(o.duration + 30*time.Second))
		doneMsg, err := wire.Read(ctrl)
		ctrl.SetReadDeadline(time.Time{})
		if err != nil {
			return fmt.Errorf("waiting for server done: %w", err)
		}
		wgDone := make(chan struct{})
		go func() { wg.Wait(); close(wgDone) }()
		select {
		case <-wgDone:
		case <-time.After(30 * time.Second):
			return fmt.Errorf("timeout waiting for stream EOF")
		}
		elapsed := time.Since(t0)
		r.Result["delivered"] = recv.Load()
		r.Result["sent"] = doneMsg.Bytes
		r.Result["match"] = recv.Load() == doneMsg.Bytes
		r.Result["mbps"] = round3(jsonres.Mbps(recv.Load(), elapsed))
		r.Result["elapsed_s"] = round3(elapsed.Seconds())
	case "up":
		deadline := time.Now().Add(o.duration)
		var sent atomic.Uint64
		var wg sync.WaitGroup
		buf := make([]byte, o.msgSize)
		for i := 0; i < o.streams; i++ {
			st, err := conn.OpenUniStreamSync(ctx)
			if err != nil {
				return err
			}
			wg.Add(1)
			go func(st *quic.SendStream) {
				defer wg.Done()
				for time.Now().Before(deadline) {
					n, err := st.Write(buf)
					if err != nil {
						return
					}
					sent.Add(uint64(n))
				}
				st.Close()
			}(st)
		}
		wg.Wait()
		if err := (&wire.Control{Type: wire.TypeDone, Bytes: sent.Load()}).Write(ctrl); err != nil {
			return err
		}
		ctrl.SetReadDeadline(time.Now().Add(o.duration + 30*time.Second))
		doneMsg, err := wire.Read(ctrl)
		ctrl.SetReadDeadline(time.Time{})
		if err != nil {
			return fmt.Errorf("waiting for server done: %w", err)
		}
		elapsed := time.Since(t0)
		r.Result["sent"] = sent.Load()
		r.Result["delivered"] = doneMsg.Bytes
		r.Result["match"] = sent.Load() == doneMsg.Bytes
		r.Result["mbps"] = round3(jsonres.Mbps(doneMsg.Bytes, elapsed))
		r.Result["elapsed_s"] = round3(elapsed.Seconds())
	default:
		return fmt.Errorf("dir must be up or down")
	}
	printSummary(r)
	return jsonres.Append(o.out, r)
}

func clientLatency(ctrl *quic.Stream, o clientOptions, setup time.Duration) error {
	if err := (&wire.Control{
		Type: wire.TypeRun, Mode: "latency", Rate: o.rate, DurationMS: o.duration.Milliseconds(),
	}).Write(ctrl); err != nil {
		return err
	}
	rate := o.rate
	if rate <= 0 {
		rate = 1
	}
	interval := time.Second / time.Duration(rate)
	deadline := time.Now().Add(o.duration)
	var rtts []float64
	fails := 0
	for seq := int64(1); time.Now().Before(deadline); seq++ {
		t0 := time.Now()
		if err := (&wire.Control{Type: wire.TypePing, Seq: seq, T: t0.UnixNano()}).Write(ctrl); err != nil {
			return err
		}
		ctrl.SetReadDeadline(time.Now().Add(probeTimeout))
		msg, err := wire.Read(ctrl)
		ctrl.SetReadDeadline(time.Time{})
		if err != nil {
			fails++
			continue
		}
		if msg.Type == wire.TypePong && msg.Seq == seq {
			rtts = append(rtts, jsonres.MS(time.Since(t0)))
		}
		if sleepFor := interval - time.Since(t0); sleepFor > 0 {
			time.Sleep(sleepFor)
		}
	}
	r := jsonres.New("quicbench", "quic", "latency", o.label)
	r.Params["server"] = o.server
	r.Params["rate"] = o.rate
	r.Params["duration_s"] = round3(o.duration.Seconds())
	r.Result["setup_ms"] = round3(jsonres.MS(setup))
	sorted := jsonres.SortedClone(rtts)
	r.Result["n"] = len(rtts)
	r.Result["fails"] = fails
	r.Result["min_ms"] = round3(jsonres.Min(sorted))
	r.Result["mean_ms"] = round3(jsonres.Mean(rtts))
	r.Result["p50_ms"] = round3(jsonres.Percentile(sorted, 50))
	r.Result["p95_ms"] = round3(jsonres.Percentile(sorted, 95))
	r.Result["p99_ms"] = round3(jsonres.Percentile(sorted, 99))
	r.Result["max_ms"] = round3(jsonres.Max(sorted))
	r.Result["jitter_ms"] = round3(jsonres.JitterRFC3550(rtts))
	printSummary(r)
	return jsonres.Append(o.out, r)
}

// selfSignedTLS builds an in-memory self-signed certificate for the server.
func selfSignedTLS() (*tls.Config, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	return &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{nextProto}}, nil
}

func round3(x float64) float64 {
	return float64(int64(x*1000+0.5)) / 1000
}

func printSummary(r *jsonres.Result) {
	out := fmt.Sprintf("[quicbench] transport=%s test=%s", r.Transport, r.Test)
	if r.Label != "" {
		out += " label=" + r.Label
	}
	out += " |"
	for k, v := range r.Result {
		out += fmt.Sprintf(" %s=%v", k, v)
	}
	fmt.Println(out)
}
