# sctp-udp-lab

Research lab: **SCTP over UDP as a backup transport for a VPN**.

This is a standalone exploratory project — deliberately kept separate from the
main VPN project ([masque-vpn](https://github.com/next1971/masque-vpn)). It
evaluates whether an SCTP association tunneled over plain UDP (RFC 6951 style,
userspace stack) is a viable backup transport: throughput, latency, behavior
under packet loss, NAT traversal. Integration into the main project is a
decision to be made **after** the WAN stage validates the loopback findings.

## Current status (2026-12-19): WAN stage complete

Stages: loopback matrix (27 runs, [results/RESULTS.md](results/RESULTS.md))
→ loss analysis and config tuning ([docs/loss-analysis.md](docs/loss-analysis.md))
→ fork experiments (with published errata, see
[experiments/README.md](experiments/README.md)) → **WAN stage on a real
VPS ↔ home-client path** ([docs/wan-results.md](docs/wan-results.md),
`results/vps.jsonl`, 56 runs, every one byte-perfect).

**WAN headline numbers** — RTT ≈ 55 ms, 2.4 GHz Wi-Fi client behind a home
NAT, downlink capacity ≈ 72 Mbps (steady UDP); Mbps, medians of 10–15 s runs:

| Scenario (download) | SCTP stock | SCTP tuned ¹ | QUIC (quic-go, NewReno) | TCP (kernel, cubic) |
|---|---|---|---|---|
| clean path | 8.8 | 10.1 | 23.8 | 14.6 |
| + 1 % loss | 2.1 | 8.7 | 4.4 | — |
| + 5 % loss | 0.9 | 8.2 | 1.4 | — |

¹ `-min-cwnd 65536 -rto-min 200`: the window never shrinks below 64 KB
(≈ 8.7 Mbps at this RTT), i.e. it ignores congestion signals below the
floor. Effective, but not congestion-friendly — backup mode only.

**What works on the real path:** NAT traversal from a home NAT, handshake
in 2 RTT (106 ms), byte-perfect delivery in all 56 runs, a 25 s keepalive
holds the mapping (the NAT survived 90 s of silence), idle latency p50 56 ms.

**What does not:** under loss stock SCTP sits exactly on the Reno (Mathis)
bound; pacing — a plausible fix — was refuted on the real path (−40 % on the
clean path, no gain under loss); SCTP's latency tail is heavier than QUIC's
(p99 126 vs 69 ms idle, 608 ms under its own bulk stream); on the clean path
it reaches 2.4× less than quic-go and ~12 % of the path capacity.

**Loopback findings that still stand:** reliability and multistreaming
(RTT probes ride the same association as a bulk download); the collapse
mechanism (cwnd resets to 1×MTU on RTO, one-MTU regrowth steps, 1 s RTO
floor — RFC 9260 defaults tuned for WebRTC media); the TLR burst limiter is
not the cause; `-min-cwnd` and `-rto-min` are the only knobs that matter
under loss. Tuning matrix: `scripts/run_tuning.sh`.

**Corrections published during the project** (each documented in place):

1. Fork-era loopback numbers (~70 Mbps "CUBIC band", "pacing 44x") were a
   stale-server measurement artifact.
2. Loopback "QUIC under loss" rows (357–363 Mbps) were invalid: the QUIC
   client bypassed the emulator (script bug, fixed).
3. "quic-go runs Cubic" was wrong: stock quic-go uses NewReno (beta 0.7)
   and exposes no congestion-control hook. All "QUIC" numbers here mean
   quic-go with NewReno.

**Implication for the main project:** keep QUIC as both primary and backup
transport. On degraded paths the lever is congestion control on the QUIC
side (a loss-tolerant controller such as BBR — not available in stock
quic-go, not measured here), not adding SCTP. SCTP-over-UDP remains a
candidate only for a *clean but protocol-filtered* path, in tuned-floor
mode, if a non-QUIC wire image is ever needed.

## Architecture

```
                          single UDP port
sctplab client ──UDP──► sctplab server
   SCTP (pion/sctp)       udpmux (demux by sender address)
   stream 0 = control     └─ one SCTP association per client
   streams 1..N = data
```

- `cmd/sctplab` — main binary: server, client, emulators, baselines, report.
- `cmd/quicbench` — QUIC baseline (quic-go), same wire protocol.
- `internal/wire` — length-prefixed JSON control protocol.
- `internal/udpmux` — UDP socket multiplexer (server side).
- `internal/emu` — UDP middlebox: link-emu (loss/delay/jitter) and
  nat-sim (mapping expiry, forced drop via TCP control channel).
- `internal/udpprobe`, `internal/tcpprobe` — raw baselines.
- `internal/report` — JSONL → markdown report generator.
- `internal/jsonres` — result schema + metrics helpers.

## Build

```bash
go build -o bin/sctplab ./cmd/sctplab      # add .exe on Windows
go build -o bin/quicbench ./cmd/quicbench
```

## Quick start

```bash
# terminal 1
./bin/sctplab server -addr 127.0.0.1:9899
# terminal 2
./bin/sctplab client -server 127.0.0.1:9899 -mode connect
./bin/sctplab client -server 127.0.0.1:9899 -mode throughput -dir down -duration 10s
./bin/sctplab client -server 127.0.0.1:9899 -mode latency -rate 50 -duration 10s
```

## Commands

| Command | Purpose |
|---|---|
| `sctplab server` | SCTP-over-UDP server (single UDP port, many associations) |
| `sctplab client -mode connect` | handshake + keepalive RTT smoke test |
| `sctplab client -mode throughput -dir up\|down` | bulk transfer, `-msgsize`, `-streams` |
| `sctplab client -mode latency -rate N` | RTT probes: p50/p95/p99/jitter |
| `sctplab client -mode throughput-ping` | RTT under load (multistreaming demo) |
| `sctplab client -mode soak` | long session with auto-reconnect (`-keepalive`) |
| `sctplab link-emu` | UDP proxy: `-loss -delay -jitter -seed` |
| `sctplab nat-sim` | NAT: `-expiry`, TCP control (`natctl -cmd drop`) |
| `sctplab bench-udp` / `bench-tcp` | raw baselines |
| `quicbench server/client` | QUIC: `-mode throughput\|latency` |
| `sctplab report` | JSONL → `results/RESULTS.md` |

CC tuning flags (client and server; for `-dir down` runs the **server** is the
bulk sender, so its flags rule): `-rto-min -rto-max -min-cwnd -ca-step
-fast-rtx-wnd -mtu -no-block-write -no-interleaving` — see
[docs/loss-analysis.md](docs/loss-analysis.md) for what each one does.

## Full local matrix

```bash
bash scripts/run_local.sh   # ~5-6 minutes, everything lands in results/
```

Scenarios: connect; throughput (1K/16K/64K messages, 1/4 streams, up/down);
idle latency; RTT under load; loss matrix 1/5/10% (SCTP vs QUIC vs raw UDP,
all through the same link-emu); NAT (keepalive < expiry, forced mapping drop →
reconnect, quiet mode, keepalive > expiry). All runs append JSONL records to
`results/local.jsonl`; the report generator renders `results/RESULTS.md`.
Note: the QUIC loss rows in the published `results/RESULTS.md` predate the
emulator-bypass fix (correction 2 above) and are not valid loss data; the
script is fixed but the local matrix was not re-run — the valid
QUIC-under-loss data is from the WAN stage.

## WAN stage (VPS)

Done — results and analysis in [docs/wan-results.md](docs/wan-results.md);
server procedure (non-destructive deployment on a production host, ufw
handling, cleanup verification) in [docs/vps-runbook.md](docs/vps-runbook.md);
client matrix: `VPS=<host> bash scripts/run_vps.sh`.

## Technical notes

- **pion/sctp streams are strictly message-oriented**: `Stream.Read` returns
  a `short buffer` error when the buffer is smaller than the next message —
  read buffers must exceed the maximum message size (handled in
  `internal/client`). `io.Copy` is unusable here (io.Discard reads in 512-byte
  chunks).
- `Config.BlockWrite=true` makes `Write` block until the send queue drains
  (natural backpressure) — but without write deadlines a dead association
  blocks forever; probe loops set deadlines.
- `Stream.Close()` resets the stream; before closing we wait for
  `BufferedAmount() == 0` so delivered/sent byte counts match exactly.
- Windows default UDP socket buffers (~64 KB) overflow at a few thousand pps
  on loopback, corrupting loss measurements — all UDP sockets get 4 MB
  buffers.
- Raw UDP "blast" on loopback shows receive-buffer loss (~2%); UDP baselines
  under loss use a rate cap for fair comparison.
