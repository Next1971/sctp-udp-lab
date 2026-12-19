// Command sctplab is the SCTP-over-UDP lab tool: server and client roles,
// link/NAT emulators, transport baselines and the report generator.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"sctp-udp-lab/internal/client"
	"sctp-udp-lab/internal/emu"
	"sctp-udp-lab/internal/report"
	"sctp-udp-lab/internal/server"
	"sctp-udp-lab/internal/tcpprobe"
	"sctp-udp-lab/internal/udpprobe"
)

const usageText = `sctplab — SCTP over UDP lab

Usage:
  sctplab server      -addr <udp-addr>                      SCTP-over-UDP сервер
  sctplab client      -server <addr> -mode <m> [...]       Клиентские сценарии:
                      connect | throughput | latency | throughput-ping | soak
  sctplab link-emu    -listen <addr> -target <addr> [...]  Эмуляция потерь/задержки
  sctplab nat-sim     -listen <addr> -target <addr> [...]  Симулятор NAT
  sctplab natctl      -addr <addr> -cmd drop               Управление nat-sim
  sctplab bench-udp   -role server|client [...]            Raw-UDP базовая линия
  sctplab bench-tcp   -role server|client [...]            Raw-TCP базовая линия
  sctplab report      -in results.jsonl -out RESULTS.md    Отчёт из JSONL
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	sub, args := os.Args[1], os.Args[2:]
	var err error
	switch sub {
	case "server":
		err = cmdServer(args)
	case "client":
		err = cmdClient(args)
	case "link-emu":
		err = cmdLinkEmu(args)
	case "nat-sim":
		err = cmdNatSim(args)
	case "natctl":
		err = cmdNatCtl(args)
	case "bench-udp":
		err = cmdBenchUDP(args)
	case "bench-tcp":
		err = cmdBenchTCP(args)
	case "report":
		err = cmdReport(args)
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", sub)
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdServer(args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	addr := fs.String("addr", "0.0.0.0:9899", "UDP listen address")
	rwnd := fs.Uint64("rwnd", 4<<20, "advertised receive buffer, bytes")
	mtu := fs.Uint64("mtu", 1200, "SCTP packet MTU")
	peerTTL := fs.Duration("peer-ttl", 5*time.Minute, "idle peer reaping timeout")
	rtoMin := fs.Float64("rto-min", 0, "min RTO in ms (0 = pion default 1000)")
	rtoMax := fs.Float64("rto-max", 0, "max RTO in ms (0 = pion default 60000)")
	minCwnd := fs.Uint64("min-cwnd", 0, "cwnd floor, bytes (0 = pion default)")
	caStep := fs.Uint64("ca-step", 0, "congestion-avoidance cwnd step, bytes (0 = MTU)")
	fastRtx := fs.Uint64("fast-rtx-wnd", 0, "fast-retransmit burst window, bytes (0 = MTU)")
	noBlockWrite := fs.Bool("no-block-write", false, "do not block app writes on send-queue drain")
	noInterleaving := fs.Bool("no-interleaving", false, "disable I-DATA interleaving")
	fs.Parse(args)
	return server.Run(server.Options{
		Addr:           *addr,
		MaxRwnd:        uint32(*rwnd),
		MTU:            uint32(*mtu),
		IdleTTL:        *peerTTL,
		RTOMinMS:       *rtoMin,
		RTOMaxMS:       *rtoMax,
		MinCwnd:        uint32(*minCwnd),
		CwndCAStep:     uint32(*caStep),
		FastRtxWnd:     uint32(*fastRtx),
		NoBlockWrite:   *noBlockWrite,
		NoInterleaving: *noInterleaving,
	})
}

func cmdClient(args []string) error {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	serverAddr := fs.String("server", "", "server UDP address (required)")
	mode := fs.String("mode", "connect", "connect | throughput | latency | throughput-ping | soak")
	dir := fs.String("dir", "down", "throughput direction: up | down")
	duration := fs.Duration("duration", 10*time.Second, "run duration")
	msgSize := fs.Int("msgsize", 16384, "bulk message size, bytes")
	streams := fs.Int("streams", 1, "number of SCTP streams")
	rate := fs.Int("rate", 50, "pings per second")
	keepalive := fs.Duration("keepalive", 0, "keepalive interval (0 = off)")
	out := fs.String("out", "", "JSONL results file (append)")
	label := fs.String("label", "", "result label")
	rwnd := fs.Uint64("rwnd", 4<<20, "advertised receive buffer, bytes")
	cMtu := fs.Uint64("mtu", 1200, "SCTP packet MTU")
	rtoMin := fs.Float64("rto-min", 0, "min RTO in ms (0 = pion default 1000)")
	rtoMax := fs.Float64("rto-max", 0, "max RTO in ms (0 = pion default 60000)")
	minCwnd := fs.Uint64("min-cwnd", 0, "cwnd floor, bytes (0 = pion default)")
	caStep := fs.Uint64("ca-step", 0, "congestion-avoidance cwnd step, bytes (0 = MTU)")
	fastRtx := fs.Uint64("fast-rtx-wnd", 0, "fast-retransmit burst window, bytes (0 = MTU)")
	noBlockWrite := fs.Bool("no-block-write", false, "do not block app writes on send-queue drain")
	noInterleaving := fs.Bool("no-interleaving", false, "disable I-DATA interleaving")
	fs.Parse(args)
	return client.Run(client.Options{
		Server:    *serverAddr,
		Mode:      *mode,
		Dir:       *dir,
		Duration:  *duration,
		MsgSize:   *msgSize,
		Streams:   *streams,
		Rate:      *rate,
		Keepalive: *keepalive,
		Out:       *out,
		Label:     *label,
		MaxRwnd:   uint32(*rwnd),

		MTU:            uint32(*cMtu),
		RTOMinMS:       *rtoMin,
		RTOMaxMS:       *rtoMax,
		MinCwnd:        uint32(*minCwnd),
		CwndCAStep:     uint32(*caStep),
		FastRtxWnd:     uint32(*fastRtx),
		NoBlockWrite:   *noBlockWrite,
		NoInterleaving: *noInterleaving,
	})
}

func cmdLinkEmu(args []string) error {
	fs := flag.NewFlagSet("link-emu", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:9898", "UDP listen address (client side)")
	target := fs.String("target", "", "upstream server address (required)")
	loss := fs.Float64("loss", 0, "per-packet drop probability, 0..1")
	delay := fs.Duration("delay", 0, "one-way delay")
	jitter := fs.Duration("jitter", 0, "per-packet jitter (±)")
	seed := fs.Int64("seed", 1, "PRNG seed")
	queue := fs.Int("queue", 16384, "egress queue depth")
	fs.Parse(args)
	if *target == "" {
		return fmt.Errorf("-target is required")
	}
	return emu.Run(emu.Options{
		Name:   "link-emu",
		Listen: *listen,
		Target: *target,
		Loss:   *loss,
		Delay:  *delay,
		Jitter: *jitter,
		Seed:   *seed,
		Queue:  *queue,
	})
}

func cmdNatSim(args []string) error {
	fs := flag.NewFlagSet("nat-sim", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:9897", "UDP listen address (client side)")
	target := fs.String("target", "", "upstream server address (required)")
	expiry := fs.Duration("expiry", 60*time.Second, "NAT mapping idle timeout")
	ctl := fs.String("ctl", "", "optional TCP control address (drop/stats)")
	fs.Parse(args)
	if *target == "" {
		return fmt.Errorf("-target is required")
	}
	return emu.Run(emu.Options{
		Name:    "nat-sim",
		Listen:  *listen,
		Target:  *target,
		Expiry:  *expiry,
		CtlAddr: *ctl,
	})
}

func cmdNatCtl(args []string) error {
	fs := flag.NewFlagSet("natctl", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:9896", "nat-sim control address")
	cmd := fs.String("cmd", "drop", "command: drop | stats")
	fs.Parse(args)
	c, err := net.Dial("tcp", *addr)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := fmt.Fprintln(c, *cmd); err != nil {
		return err
	}
	br := make([]byte, 256)
	n, err := c.Read(br)
	if err != nil {
		return err
	}
	fmt.Println(strings.TrimSpace(string(br[:n])))
	return nil
}

func cmdBenchUDP(args []string) error {
	fs := flag.NewFlagSet("bench-udp", flag.ExitOnError)
	role := fs.String("role", "", "server | client (required)")
	addr := fs.String("addr", "0.0.0.0:9797", "server bind address")
	serverAddr := fs.String("server", "", "server address (client)")
	dir := fs.String("dir", "down", "up | down")
	duration := fs.Duration("duration", 10*time.Second, "run duration")
	pkt := fs.Int("pkt", 1200, "datagram size, bytes")
	rate := fs.Int("rate", 0, "packets per second cap (0 = blast)")
	out := fs.String("out", "", "JSONL results file (append)")
	label := fs.String("label", "", "result label")
	fs.Parse(args)
	return udpprobe.Run(udpprobe.Options{
		Role:     *role,
		Addr:     *addr,
		Server:   *serverAddr,
		Dir:      *dir,
		Duration: *duration,
		PktSize:  *pkt,
		Rate:     *rate,
		Out:      *out,
		Label:    *label,
	})
}

func cmdBenchTCP(args []string) error {
	fs := flag.NewFlagSet("bench-tcp", flag.ExitOnError)
	role := fs.String("role", "", "server | client (required)")
	addr := fs.String("addr", "0.0.0.0:9796", "server bind address")
	serverAddr := fs.String("server", "", "server address (client)")
	dir := fs.String("dir", "down", "up | down")
	duration := fs.Duration("duration", 10*time.Second, "run duration")
	msgSize := fs.Int("msgsize", 65536, "write chunk size, bytes")
	out := fs.String("out", "", "JSONL results file (append)")
	label := fs.String("label", "", "result label")
	fs.Parse(args)
	return tcpprobe.Run(tcpprobe.Options{
		Role:     *role,
		Addr:     *addr,
		Server:   *serverAddr,
		Dir:      *dir,
		Duration: *duration,
		MsgSize:  *msgSize,
		Out:      *out,
		Label:    *label,
	})
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	in := fs.String("in", "results/local.jsonl", "input JSONL file")
	out := fs.String("out", "results/RESULTS.md", "output markdown file")
	fs.Parse(args)
	text, err := report.Generate(*in, *out)
	if err != nil {
		return err
	}
	fmt.Println(text)
	return nil
}
