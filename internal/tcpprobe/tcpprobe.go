// Package tcpprobe is a raw-TCP throughput baseline (iperf-style bulk
// transfer in userspace). Loss emulation for TCP is done at the VPS stage
// with netem, not locally.
package tcpprobe

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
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
	MsgSize  int
	Out      string
	Label    string
}

// tcpReq is the one-line JSON request sent by the client.
type tcpReq struct {
	Dir        string `json:"dir"`
	DurationMS int64  `json:"duration_ms"`
	MsgSize    int    `json:"msg_size"`
	Bytes      uint64 `json:"bytes,omitempty"`
}

// Run executes the probe in the configured role.
func Run(o Options) error {
	if o.MsgSize <= 0 {
		o.MsgSize = 65536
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

func runServer(o Options) error {
	ln, err := net.Listen("tcp", o.Addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	log.Printf("bench-tcp: server listening on %s", ln.Addr())
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go handleConn(c)
	}
}

func handleConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var req tcpReq
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	buf := make([]byte, 1<<20)
	switch req.Dir {
	case "down":
		deadline := time.Now().Add(time.Duration(req.DurationMS) * time.Millisecond)
		msg := make([]byte, req.MsgSize)
		for time.Now().Before(deadline) {
			if _, err := c.Write(msg); err != nil {
				return
			}
		}
	case "up":
		n, _ := io.CopyBuffer(io.Discard, br, buf)
		fmt.Fprintf(c, "%s\n", mustJSON(tcpReq{Bytes: uint64(n)}))
	}
}

func runClient(o Options) error {
	if o.Dir == "" {
		o.Dir = "down"
	}
	c, err := net.Dial("tcp", o.Server)
	if err != nil {
		return err
	}
	defer c.Close()
	req := tcpReq{Dir: o.Dir, DurationMS: o.Duration.Milliseconds(), MsgSize: o.MsgSize}
	if _, err := c.Write(append(mustJSON(req), '\n')); err != nil {
		return err
	}

	r := jsonres.New("sctplab", "tcp", "throughput", o.Label)
	r.Params["server"] = o.Server
	r.Params["dir"] = o.Dir
	r.Params["msg"] = o.MsgSize
	r.Params["duration_s"] = round3(o.Duration.Seconds())

	buf := make([]byte, 1<<20)
	switch o.Dir {
	case "down":
		t0 := time.Now()
		n, err := io.CopyBuffer(io.Discard, bufio.NewReader(c), buf)
		if err != nil {
			return err
		}
		elapsed := time.Since(t0)
		r.Result["delivered"] = uint64(n)
		r.Result["mbps"] = round3(jsonres.Mbps(uint64(n), elapsed))
		r.Result["elapsed_s"] = round3(elapsed.Seconds())
	case "up":
		deadline := time.Now().Add(o.Duration)
		msg := make([]byte, o.MsgSize)
		var sent uint64
		for time.Now().Before(deadline) {
			n, err := c.Write(msg)
			if err != nil {
				return err
			}
			sent += uint64(n)
		}
		tcp := c.(*net.TCPConn)
		if err := tcp.CloseWrite(); err != nil {
			return err
		}
		br := bufio.NewReader(c)
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("waiting for server reply: %w", err)
		}
		var reply tcpReq
		if err := json.Unmarshal(line, &reply); err != nil {
			return err
		}
		r.Result["sent"] = sent
		r.Result["delivered"] = reply.Bytes
		r.Result["match"] = sent == reply.Bytes
		r.Result["mbps"] = round3(jsonres.Mbps(reply.Bytes, o.Duration))
	default:
		return fmt.Errorf("dir must be up or down")
	}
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
	out := fmt.Sprintf("[bench-tcp] transport=%s test=%s", r.Transport, r.Test)
	if r.Label != "" {
		out += " label=" + r.Label
	}
	out += " |"
	for k, v := range r.Result {
		out += fmt.Sprintf(" %s=%v", k, v)
	}
	fmt.Println(out)
}
