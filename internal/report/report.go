// Package report aggregates JSONL result files into a markdown report.
package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"sctp-udp-lab/internal/jsonres"
)

// Generate reads a JSONL results file, renders a markdown report and returns
// it. When outPath is non-empty it is also written there.
func Generate(inPath, outPath string) (string, error) {
	f, err := os.Open(inPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var results []jsonres.Result
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r jsonres.Result
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			continue // tolerate malformed lines
		}
		results = append(results, r)
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	grouped := map[string][]jsonres.Result{}
	for _, r := range results {
		grouped[r.Test] = append(grouped[r.Test], r)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# SCTP over UDP test results\n\n")
	fmt.Fprintf(&b, "Source: `%s`\n\n", inPath)
	fmt.Fprintf(&b, "Generated: %s\n\n", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "Total runs: %d\n\n", len(results))

	order := []string{"connect", "throughput", "latency", "throughput-ping", "soak"}
	for _, test := range order {
		rs, ok := grouped[test]
		if !ok {
			continue
		}
		sortResults(rs)
		fmt.Fprintf(&b, "## %s\n\n", test)
		switch test {
		case "connect":
			b.WriteString(table(
				[]string{"Transport", "Label", "Setup, ms", "KA RTT, ms", "SRTT, ms"},
				rows(rs, func(r jsonres.Result) []string {
					return []string{r.Transport, r.Label,
						num(r.Result, "setup_ms"), num(r.Result, "ka_rtt_ms"), num(r.Result, "srtt_ms")}
				})))
		case "throughput":
			b.WriteString(table(
				[]string{"Transport", "Label", "Dir", "Msg", "Streams", "Mbps", "Loss %", "Delivered B", "Match", "SRTT, ms"},
				rows(rs, func(r jsonres.Result) []string {
					return []string{r.Transport, r.Label,
						str(r.Params, "dir"), str(r.Params, "msg"), str(r.Params, "streams"),
						num(r.Result, "mbps"), num(r.Result, "loss_pct"),
						num(r.Result, "delivered"), boolStr(r.Result, "match"), num(r.Result, "srtt_ms")}
				})))
		case "latency":
			b.WriteString(table(
				[]string{"Transport", "Label", "Rate", "N", "Fails", "Min, ms", "Mean, ms", "P50, ms", "P95, ms", "P99, ms", "Max, ms", "Jitter, ms"},
				rows(rs, func(r jsonres.Result) []string {
					return []string{r.Transport, r.Label,
						str(r.Params, "rate"), num(r.Result, "n"), num(r.Result, "fails"),
						num(r.Result, "min_ms"), num(r.Result, "mean_ms"), num(r.Result, "p50_ms"),
						num(r.Result, "p95_ms"), num(r.Result, "p99_ms"), num(r.Result, "max_ms"), num(r.Result, "jitter_ms")}
				})))
		case "throughput-ping":
			b.WriteString(table(
				[]string{"Transport", "Label", "Msg", "Mbps", "Ping N", "Fails", "P50, ms", "P95, ms", "P99, ms", "Max, ms"},
				rows(rs, func(r jsonres.Result) []string {
					return []string{r.Transport, r.Label,
						str(r.Params, "msg"), num(r.Result, "mbps"),
						num(r.Result, "ping_n"), num(r.Result, "ping_fails"),
						num(r.Result, "p50_ms"), num(r.Result, "p95_ms"), num(r.Result, "p99_ms"), num(r.Result, "max_ms")}
				})))
		case "soak":
			b.WriteString(table(
				[]string{"Transport", "Label", "Rate", "KA, s", "Sessions", "Reconnects", "Recon, ms", "Uptime %", "Alive", "Last error"},
				rows(rs, func(r jsonres.Result) []string {
					return []string{r.Transport, r.Label,
						str(r.Params, "rate"), str(r.Params, "keepalive_s"),
						num(r.Result, "sessions"), num(r.Result, "reconnects"),
						num(r.Result, "reconnect_ms_mean"), numClamp100(r.Result, "uptime_pct"),
						boolStr(r.Result, "alive_final"), str(r.Result, "last_error")}
				})))
		}
		b.WriteString("\n")
	}

	out := b.String()
	if outPath != "" {
		if err := os.WriteFile(outPath, []byte(out), 0o644); err != nil {
			return out, err
		}
	}
	return out, nil
}

func rows(rs []jsonres.Result, f func(jsonres.Result) []string) [][]string {
	out := make([][]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, f(r))
	}
	return out
}

func table(headers []string, data [][]string) string {
	var b strings.Builder
	b.WriteString("| ")
	b.WriteString(strings.Join(headers, " | "))
	b.WriteString(" |\n|")
	for range headers {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	for _, row := range data {
		b.WriteString("| ")
		b.WriteString(strings.Join(row, " | "))
		b.WriteString(" |\n")
	}
	return b.String()
}

func sortResults(rs []jsonres.Result) {
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Transport != rs[j].Transport {
			return rs[i].Transport < rs[j].Transport
		}
		return rs[i].Label < rs[j].Label
	})
}

func m(m map[string]any, k string) (any, bool) {
	v, ok := m[k]
	return v, ok
}

func num(mm map[string]any, k string) string {
	v, ok := m(mm, k)
	if !ok {
		return "-"
	}
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "-"
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case uint64:
		return strconv.FormatUint(x, 10)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func str(mm map[string]any, k string) string {
	v, ok := m(mm, k)
	if !ok || v == nil {
		return "-"
	}
	return fmt.Sprint(v)
}

// numClamp100 formats a percentage capped at 100 (session windows may
// overshoot the requested duration by one probe interval).
func numClamp100(mm map[string]any, k string) string {
	v, ok := m(mm, k)
	if !ok {
		return "-"
	}
	f, ok := v.(float64)
	if !ok {
		return fmt.Sprint(v)
	}
	if f > 100 {
		f = 100
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func boolStr(mm map[string]any, k string) string {
	v, ok := m(mm, k)
	if !ok || v == nil {
		return "-"
	}
	if b, ok := v.(bool); ok {
		if b {
			return "yes"
		}
		return "no"
	}
	return fmt.Sprint(v)
}
