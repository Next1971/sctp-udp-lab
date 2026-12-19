# WAN stage results (VPS ↔ home client)

Date: 2026-12-19. Raw data: `results/vps.jsonl` (56 records, every run with
`delivered == sent`). Reproduce with `VPS=<host> bash scripts/run_vps.sh`
(server side: `docs/vps-runbook.md`).

## Setup

| | |
|---|---|
| Server | VPS, Ubuntu 24.04, kernel 6.8, 1 vCPU / 2 GB; lab servers under `nice -n 19` next to production proxy services |
| Client | Windows PC on **2.4 GHz 802.11n Wi-Fi** (270 Mbps PHY, signal 87%), behind a home NAT |
| Path RTT | ≈ 52–57 ms (ICMP min/avg/max 51/58/81 ms, 0 % loss idle) |
| SCTP | pion/sctp v1.12.3 over UDP (userspace), MTU 1200, 16 KB messages |
| QUIC | quic-go v0.66 with its **stock congestion control: NewReno, beta = 0.7** (not configurable via the public API; there is no Cubic in current quic-go) |
| TCP | kernel TCP (cubic) on the VPS |
| UDP | rate-limited steady probes (path capacity) |
| Loss | emulated **client-side** with `sctplab link-emu` (no `tc`/netem on the VPS), on top of the real path |

Hygiene: unique emu port per run, server-side bind verification, and the
sender-cwnd telemetry sentinel on every SCTP download (all present). The very
first batch was measured **through an active MASQUE VPN tunnel** on the test
PC (full-tunnel client) and is kept separately in
`results/vps_via_masque_tunnel.jsonl`; everything below is the direct path.

## Path capacity (steady UDP, VPS → client)

| Offered | Delivered | Loss |
|---|---|---|
| 28.8 Mbps | 28.8 Mbps | 0.03 % |
| 57.6 Mbps | 57.2 Mbps | 0.69 % |
| 96 Mbps | 71.2 Mbps | 22.9 % |

Downlink capacity ≈ **72 Mbps**; some loss appears already at 57 Mbps. The
upload direction (client → VPS) showed no such ceiling in the tested range.

## Results

### Clean path (no emulated loss), Mbps — median [min–max] over 10 s runs

| Transport | Download (VPS → client) | Upload (client → VPS) |
|---|---|---|
| SCTP over UDP, stock | 8.8 [5.6–9.4] (n=3) | 15.3 [5.9–48.8] (n=3) |
| SCTP, tuned (floor 64 KB + RTO 200 ms) | 10.1 [10.0–10.2] (n=2) | 24.5 (n=1) |
| QUIC (quic-go, NewReno) | 23.8 [19.6–27.8] (n=4) | 9.9 [9.0–11.4] (n=3) |
| TCP (kernel, cubic) | 14.6 [14.4–14.7] (n=2) | 16.7 [7.8–21.3] (n=3) |

Stock SCTP uses ≈ 12–14 % of the path's steady-UDP capacity and is the most
variable transport in both directions; QUIC is the most consistent
downloader. Sender-cwnd telemetry on SCTP downloads: 62–71 KB average,
100–126 KB maximum — the window is cut (fast recovery) before it grows further.

### Under emulated loss (download unless noted), Mbps

| Loss | SCTP stock | SCTP tuned | QUIC (NewReno) |
|---|---|---|---|
| 1 % | 2.07 [1.81–2.50] (n=3) | 8.7 (n=1) | 4.4 [3.9–4.9] (n=2) |
| 5 % | 0.90 [0.89–0.95] (n=3) | 8.2 [7.7–8.5] (n=3) | 1.4 (n=1) |
| 5 %, upload | 0.74 (n=1) | 8.7 (n=1) | — |

- **Stock SCTP sits exactly on the Reno (Mathis) bound** for this RTT
  (≈ 1.95 Mbps at 1 %, ≈ 0.9 Mbps at 5 %): it is TCP-friendly by construction
  and collapses with every loss-regime CC of that family.
- **quic-go/NewReno is 1.5–2× above stock SCTP** and still collapses.
- **The tuned SCTP floor is flat at ≈ 8–8.7 Mbps regardless of loss** —
  4–9× over stock and 2–6× over quic-go here. It works by refusing to shrink
  the window below 64 KB (≈ 8.7 Mbps at 55 ms RTT), i.e. it **ignores
  congestion signals below the floor**. That is not congestion-friendly;
  it is only acceptable as an explicitly configured backup mode where the
  operator accepts ~8 Mbps of non-responsive traffic.
- Control: QUIC through the emulator with `loss=0` gives 25.7 Mbps (≈ direct),
  so the emulator itself does not cause the QUIC collapse.

### Pacing (fork, `SCTP_PACING=1`), Mbps

| Path | Stock | Stock + pacing | Tuned | Tuned + pacing |
|---|---|---|---|---|
| clean | 8.8 | 5.2 [4.6–5.8] | 10.1 | 8.4 |
| 1 % loss | 2.07 | 1.9 | 8.7 | 8.0 |
| 5 % loss | 0.90 | 0.96 | 8.2 | 7.1 |

Pacing does **not** help on the real path and costs ~40 % on the clean
path. The "policer punishes SCTP bursts" hypothesis is refuted here.

### Latency

| | p50 | p95 | p99 | max | jitter |
|---|---|---|---|---|---|
| SCTP idle (50 pps) | 55.6 ms | 81.1 | 126.1 | 298.7 | 9.4 |
| QUIC idle (50 pps) | 52.3 ms | 60.3 | 69.1 | 72.0 | 3.3 |
| SCTP under own 5 Mbps download | 110.4 ms | 282.3 | 607.7 | 607.7 | 17.4 |

Handshake: SCTP 106 ms (2 RTT) vs QUIC 58 ms. SCTP's tail is heavier idle
and much heavier under its own bulk stream (control traffic queues behind
bulk data in the same association window).

### NAT traversal (real home NAT)

| Scenario (180–240 s soak) | Sessions | Reconnects | Alive |
|---|---|---|---|
| 1 ping/s + keepalive 25 s | 1 | 0 | yes |
| quiet, keepalive 25 s only | 1 | 0 | yes |
| quiet, keepalive 90 s only | 1 | 0 | yes |

The home NAT's UDP mapping survived ≥ 90 s of silence; a 25 s keepalive is a
safe default. Earlier loopback finding stands: keepalive must be shorter
than the NAT timeout, or the association dies.

## Corrections to earlier documents (found during this stage)

1. **Loopback "QUIC under loss" numbers were invalid.** `scripts/run_local.sh`
   used a helper with the direct server address hardcoded, so the QUIC client
   bypassed the emulator: "QUIC 357/359/363 Mbps at 1/5/10 % loss" was QUIC
   on a clean loopback link (hence equal to its clean 374 Mbps). Fixed in the
   script; the only valid QUIC-under-loss data is the WAN table above.
   SCTP and raw-UDP loopback rows were routed through the emulator correctly.
2. **"quic-go runs Cubic with pacing" was wrong.** quic-go v0.48+ has no
   public congestion-control hook; the stock controller is `NewRenoSender`
   with `renoBeta = 0.7`. Every earlier sentence that said "QUIC (Cubic)"
   should read "quic-go with NewReno". A loss-tolerant controller (e.g. BBR,
   available in other QUIC stacks but not in stock quic-go) was **not**
   measured and would likely change the under-loss ranking.

## Incidental observation: inside the MASQUE VPN tunnel

With the main project's client active in full-tunnel mode (PC → MASQUE
server → VPS, RTT 78 ms), the same inner tests gave: TCP 5.7 down / 20.9 up,
QUIC 9.5/5.4 down / 4.6 up, SCTP 4.9/2.8 down / 11.2 up, and a 28.8 Mbps
inner UDP flow lost 14 %. Uncontrolled (single runs, tunnel server hop
included) — a datapoint for the main project, not a benchmark.

## Bottom line for the backup-transport decision

- **SCTP over UDP works end-to-end on a real path**: NAT traversal, handshake
  in 2 RTT, byte-perfect delivery in all runs, keepalive holds the mapping.
- **As a degraded-path backup it is weak**: stock collapses to 0.9–2 Mbps;
  the floor trick gives a flat ~8 Mbps by ignoring congestion; quic-go's
  NewReno is 1.4–4.4 Mbps. Nobody here is good under 1–5 % loss at 55 ms RTT.
- **On a clean path SCTP is 2.4× slower than quic-go** (9 vs 24 Mbps) on a
  72 Mbps path, and has a heavier latency tail, especially under its own load.
- **Recommendation for masque-vpn**: keep QUIC as the primary and backup
  transport; the higher-leverage work for degraded paths is congestion
  control on the QUIC side (a loss-tolerant controller) rather than adding
  SCTP. SCTP-over-UDP remains a reasonable candidate only for the narrow
  "clean but protocol-filtered" niche, in tuned-floor mode, if a non-QUIC
  wire image is ever needed.
- Not measured: kernel SCTP (module available on the VPS, not loaded),
  QUIC with BBR/Cubic, other times of day (evening peak, Wi-Fi interference).
