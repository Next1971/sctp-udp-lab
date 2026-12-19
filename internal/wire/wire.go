// Package wire implements the control protocol between sctplab client and
// server: length-prefixed JSON messages over SCTP streams (and, for
// transport-neutral probes, over any io.ReadWriter).
package wire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxFrame is the maximum single control message size (1 MiB).
const MaxFrame = 1 << 20

// ErrFrameTooLarge is returned when a frame exceeds MaxFrame.
var ErrFrameTooLarge = errors.New("wire: frame too large")

// WriteMsg writes a single length-prefixed message to w.
func WriteMsg(w io.Writer, msg []byte) error {
	if len(msg) > MaxFrame {
		return ErrFrameTooLarge
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(msg)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(msg)
	return err
}

// ReadMsg reads a single length-prefixed message from r.
func ReadMsg(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrame {
		return nil, ErrFrameTooLarge
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// Control message types.
const (
	TypeHello   = "hello"
	TypeWelcome = "welcome"
	TypeRun     = "run"
	TypeDone    = "done"
	TypePing    = "ping"
	TypePong    = "pong"
	TypeKA      = "ka"
	TypeAbort   = "abort"
)

// Control is the control-plane envelope. All fields except Type are optional.
type Control struct {
	Type string `json:"type"`

	// Run parameters (TypeRun)
	Mode       string `json:"mode,omitempty"` // throughput | latency (informational)
	Dir        string `json:"dir,omitempty"`  // up | down
	DurationMS int64  `json:"duration_ms,omitempty"`
	MsgSize    int    `json:"msg_size,omitempty"`
	Streams    int    `json:"streams,omitempty"`
	Rate       int    `json:"rate,omitempty"` // latency pings per second

	// Result exchange (TypeDone)
	Bytes uint64 `json:"bytes,omitempty"`
	Err   string `json:"err,omitempty"`

	// Sender congestion-window telemetry, sampled during down runs
	// (TypeDone). Zero when the sender did not sample.
	CwndMin uint32 `json:"cwnd_min,omitempty"`
	CwndAvg uint32 `json:"cwnd_avg,omitempty"`
	CwndMax uint32 `json:"cwnd_max,omitempty"`

	// Latency probes (TypePing / TypePong)
	Seq int64 `json:"seq,omitempty"`
	T   int64 `json:"t,omitempty"` // unix nanoseconds at ping send
}

// Write marshals and writes the control message.
func (c *Control) Write(w io.Writer) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return WriteMsg(w, b)
}

// Read reads one control message.
func Read(r io.Reader) (*Control, error) {
	b, err := ReadMsg(r)
	if err != nil {
		return nil, err
	}
	c := &Control{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("wire: bad control message: %w", err)
	}
	return c, nil
}
