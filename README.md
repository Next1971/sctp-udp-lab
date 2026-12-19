# sctp-udp-lab

Research lab: **SCTP over UDP as a backup transport for a VPN**.

This is a standalone exploratory project — deliberately kept separate from the
main VPN project ([masque-vpn](https://github.com/next1971/masque-vpn)). It
evaluates whether an SCTP association tunneled over plain UDP (RFC 6951 style,
userspace stack) is a viable backup transport: throughput, latency, behavior
under packet loss, NAT traversal. Integration into the main project is a
decision to be made **after** the WAN stage validates the loopback findings.

## Current status (2026-12-19)

Loopback matrix complete: 27 runs across connect / throughput / latency /
RTT-under-load / loss (1%, 5%, 10%) / NAT scenarios. Full data:
[results/RESULTS.md](results/RESULTS.md).

**What works:**

- Association setup over a single UDP port in ~4 ms; byte-perfect delivery
  (delivered == sent) in **all 27 runs** — SCTP reliability holds.
- Multistreaming confirmed: RTT probes run in the *same* association as a
  305 Mbps bulk download — p50 1.65 ms, zero probe loss, no head-of-line
  blocking between streams.
- NAT: keepalive shorter than the NAT mapping timeout holds the mapping
  indefinitely (0 reconnects in 40 s); a forced mapping drop is detected and
  auto-reconnected in ~9 ms.
- Clean-link throughput (loopback): 170–340 Mbps depending on message size
  (1–64 KB), ~310 Mbps upload; comparable to QUIC (~360 Mbps) under the same
  conditions.

**Key finding — loss kills pion/sctp (and what actually fixes it):**

| Loss | SCTP over UDP | + floor64K + rto200 | + CUBIC (same knobs) | QUIC (quic-go) |
|---|---|---|---|---|
| 1% | 5.1 Mbps | — | 5.8-7.6 Mbps | 357 Mbps |
| 5% | ~1 Mbps ¹ | **20.6 Mbps** | **20.7 Mbps** | 359 Mbps |
| 10% | 0.4 Mbps ¹ | — | 0.8-1.0 Mbps ¹ | 363 Mbps |

¹ At 5-10% loss with the default 1 s RTO floor, 10 s runs are a heavy-tailed
lottery (same-config spread up to ~6x). See the erratum in
[experiments/README.md](experiments/README.md): the fork-era numbers first
published here (~70 Mbps "CUBIC band") were a stale-server measurement
artifact, corrected after re-measurement with verified isolation.

Root cause and the tuning recipe are analyzed in depth in
[docs/loss-analysis.md](docs/loss-analysis.md): the collapse comes from
WebRTC-oriented congestion-control defaults (cwnd resets to 1×MTU on RTO,
MTU-sized regrowth steps, 1000 ms RTO floor) — not from the TLR burst
limiter, which a fork experiment
([experiments/](experiments/README.md)) definitively ruled out. All tuning
knobs (`-rto-min -ca-step -min-cwnd -fast-rtx-wnd -mtu`) are wired into both
binaries; the tuning matrix is reproducible via `scripts/run_tuning.sh`
(results in `results/RESULTS_TUNING.md`).

Beyond tuning, a local pion/sctp fork implements three structural
experiments (`experiments/cc-fork.patch`, env-gated): an adaptive CA step,
an RFC 9438 CUBIC port, and token-bucket pacing. Corrected measurements
(see the erratum) show: **CUBIC speeds regrowth between cuts** (+36-40% at
1% loss, +7-14% clean) but is **identical to stock once the window floor +
sane RTO are applied** (20.7 vs 20.6 Mbps @5%); **pacing does not improve
stock CC**. The genuine levers under loss are `-min-cwnd` and `-rto-min`;
the hard limit is a recovery-machinery ceiling of ~20 Mbps at 5% loss
(vs QUIC's 359 on the same path). Validated data:
`results/clean-rerun.jsonl`, `results/ceiling.jsonl`; CUBIC went upstream
as [pion/sctp#545](https://github.com/pion/sctp/pull/545) with corrected
numbers.

**Implication for the main project:** a backup transport is typically switched
to *because* the primary path has degraded. On degraded links pion/sctp is
dramatically worse than the main project's existing QUIC transport. The
remaining case for SCTP-over-UDP is a *clean but protocol-filtered* path where
TCP is throttled/detected and a lightweight reliable userspace transport with
multistreaming is needed. The WAN stage should confirm whether real-world links
match the loopback loss profile.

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

## WAN stage (VPS)

Planned next; see [docs/vps-runbook.md](docs/vps-runbook.md): Linux VPS as
the server, Windows client over a real internet path, iperf3 and netem for
path baselines and controlled loss.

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
