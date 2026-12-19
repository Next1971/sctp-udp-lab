// Package jsonres defines the common result schema written by every probe
// (SCTP, QUIC, raw UDP, raw TCP) and helpers for computing metrics.
package jsonres

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Result is a single benchmark run, serialized as one JSON line (JSONL).
type Result struct {
	Tool      string         `json:"tool"`      // sctplab | quicbench
	Transport string         `json:"transport"` // sctp-udp | quic | udp | tcp
	Test      string         `json:"test"`      // connect | throughput | latency | throughput-ping | soak
	Label     string         `json:"label,omitempty"`
	Time      string         `json:"time"`
	Params    map[string]any `json:"params"`
	Result    map[string]any `json:"result"`
}

// New creates a result with the fixed fields populated.
func New(tool, transport, test, label string) *Result {
	return &Result{
		Tool:      tool,
		Transport: transport,
		Test:      test,
		Label:     label,
		Time:      time.Now().UTC().Format(time.RFC3339),
		Params:    map[string]any{},
		Result:    map[string]any{},
	}
}

// Append marshals r as a single JSON line and appends it to path.
// Empty path is a no-op.
func Append(path string, r *Result) error {
	if path == "" {
		return nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// SortedClone returns a sorted copy of v.
func SortedClone(v []float64) []float64 {
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	return c
}

// Percentile returns the p-th percentile (0..100) of an ascending sorted slice.
func Percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

// Mean returns the arithmetic mean.
func Mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// Max returns the maximum value.
func Max(v []float64) float64 {
	m := 0.0
	for i, x := range v {
		if i == 0 || x > m {
			m = x
		}
	}
	return m
}

// Min returns the minimum value.
func Min(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	m := v[0]
	for _, x := range v {
		if x < m {
			m = x
		}
	}
	return m
}

// JitterRFC3550 returns inter-arrival jitter per RFC 3550 (continuous mean
// of |delta| between consecutive samples, EWMA with factor 1/16).
func JitterRFC3550(samples []float64) float64 {
	j := 0.0
	for i := 1; i < len(samples); i++ {
		d := math.Abs(samples[i] - samples[i-1])
		j += (d - j) / 16
	}
	return j
}

// Mbps converts a byte count over an elapsed duration to megabits per second.
func Mbps(bytes uint64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(bytes) * 8 / (d.Seconds() * 1e6)
}

// MS converts a duration to milliseconds as float.
func MS(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}
