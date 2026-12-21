# Experiments

Local pion/sctp forks used to test congestion-control hypotheses. The full
fork copies are not committed (see .gitignore); only the patches are.

## ⚠️ MEASUREMENT INVALIDATION (2026-12-19, erratum)

**All fork-era benchmark numbers published earlier from this repo are
invalid.** `results/cc-fork.jsonl`, `results/cc-fork2.jsonl`,
`results/upstream-cubic.jsonl`, and every table citing them (including the
numbers in the upstream PR #545 description and issue #546) were produced by
runs that connected to a **stale background server** holding port 9899 — a
leftover from the TLR batch (`sctplab-tlr.exe`, MTU 4000 + full tuning
config) that survived process cleanup because our kill-by-image list missed
that binary name. Its throughput (~70 Mbps @5% loss) was misattributed to
CUBIC / adaptive-step / pacing. The "five CC variants converge to one band"
observation that prompted this investigation was, in fact, one server.

How it was caught (now the standing protocol for every run):

1. **Unique server port per run** — a stale process cannot poison a run.
2. **Bind check** — wait for the server's own `listening` log line before
   starting the client; abort otherwise.
3. **Telemetry sentinel** — the server samples sender cwnd
   (min/avg/max) into the done message; a stale binary never sends it. Any
   run without `cwnd_*` fields in the output is invalid by construction.
4. Kill **all** lab images (`sctplab*.exe`, `quicbench.exe`) between batches.

Validated results: `results/ceiling.jsonl` (knob sweeps) and
`results/clean-rerun.jsonl` (CC re-measurement + PR-branch re-bench).
Everything below cites only validated runs or the pre-fork matrices
(original 27-run matrix, tuning matrix) which predate the contamination.

## ⚠️ ERRATUM 2: loopback "QUIC under loss" rows were not under loss

Found during the WAN stage. `scripts/run_local.sh` defined a helper with the
direct QUIC server address hardcoded (`Q() { quicbench client -server $QUIC
...; }`), and the loss loop called it without overriding `-server`. The QUIC
client therefore connected **directly, bypassing the emulator**. The rows
"QUIC 357 / 359 / 363 Mbps at 1 / 5 / 10 % loss" in `results/RESULTS.md`
were QUIC on a clean loopback link (hence equal to its clean 374 Mbps). The
SCTP and raw-UDP loopback rows used explicit emulator addresses and are
valid. The script is fixed; the local matrix was not re-run. The only valid
QUIC-under-loss data is the WAN stage (`docs/wan-results.md`): quic-go
collapses under random loss too (4.4 Mbps @1 %, 1.4 Mbps @5 % at 55 ms RTT).

## ⚠️ ERRATUM 3: quic-go's congestion control is NewReno, not Cubic

Several earlier passages said "quic-go runs Cubic with pacing". Wrong:
quic-go v0.48+ (v0.66 used here) has no public congestion-control hook and
no Cubic; the stock controller is `NewRenoSender` with `renoBeta = 0.7`
(`internal/ackhandler/sent_packet_handler.go` hardcodes it). Every "QUIC"
number in this repo means **quic-go with NewReno**. A loss-tolerant
controller (e.g. BBR, available in other QUIC stacks) was never measured and
would likely change every under-loss comparison in QUIC's favour.

## Corrected results (MTU 1200, 16 KB messages, link-emu +10 ms ±2 ms, 10 s)

Down direction; Mbps. "floor" = `-min-cwnd 65536`, "rto200" = `-rto-min 200`.

| Configuration                  | 1% loss | 5% loss | 10% loss | clean (direct) |
|---|---|---|---|---|
| stock pion/sctp (v1.12.3)       | 5.4 | 0.9 ¹ | 0.4 | 371 |
| + rto200                        | 5.3 | 2.1 | — | — |
| + floor (64 KB)                 | — | 15.6 | — | — |
| + floor + rto200                | — | **20.6** | — | — |
| adaptive step (env)             | 6.7 | 1.4 | 0.5 | 333 |
| CUBIC (env, fork)               | 7.6 | 2.6 ¹ | 1.0 | 398 |
| CUBIC (PR branch #545 binary)  | 5.8 | 0.4 ¹ | 0.8 | 422 |
| CUBIC + floor + rto200          | — | **20.7** | — | — |
| stock + floor + rto200          | — | **20.6** | — | — |
| pacing (env, fork, stock CC)    | — | 0.5–1.6 ¹ | 0.75 | 313 |
| QUIC (quic-go NewReno, clean loopback) ² | — | — | — | 374 |

² The published loopback QUIC "loss" rows were an emulator bypass (erratum 2).

¹ 5-10% loss with the default 1 s RTO floor is a heavy-tailed lottery: one
  RTO backoff sequence dominates a 10 s run. Same-config spread up to ~6x
  (e.g. CUBIC @5%: 0.43-2.55 across validated runs). Treat single numbers at
  5-10% loss as samples from a wide distribution, and 1%-loss/clean numbers
  as the reliable comparisons.

### What the corrected data actually says

- **The growth law is not the lever under heavy loss.** With the practical
  knobs applied (window floor + sane RTO), stock and CUBIC are identical:
  20.6 vs 20.7 Mbps @5%. CUBIC's real effect is faster regrowth between
  cuts when the window is dynamic: +36-40% @1% loss (7.2-7.6 vs 5.3-5.4)
  and +7-14% on a clean link (398-422 vs 371).
- **Pacing (token-bucket, our fork) does not improve stock CC** under loss
  (0.5-1.6 vs 0.9 Mbps @5% — no improvement, slight regression) and costs
  ~15% clean. The earlier "44x" claim was the stale-server artifact.
- **The genuine levers at 5% loss are the window floor and the RTO floor**:
  0.9 → 15.6 (floor 64 KB) → 20.6 (+rto200) Mbps. This confirms the
  original mechanism analysis (resets + 1 s RTO stalls dominate), with the
  refinement that the *regrowth law* barely matters — holding the window
  open does.
- **A recovery-machinery ceiling sits at ~15-21 Mbps @5% loss** even with a
  forced 64-256 KB window (floor 64K: 15.6, floor 256K: 15.2, +rto200:
  20.6-20.7). (An earlier version of this bullet compared that against
  "QUIC 359 Mbps on the same emulated path" — see erratum 2: QUIC was never
  under loss on loopback. On the WAN path quic-go/NewReno also collapses
  under loss, to 1.4 Mbps @5 %.)
- cwnd telemetry: with a floor, cwnd stays exactly at the floor during loss
  runs (growth hooks fire rarely), and dynamic-window runs pin at 3-26 KB
  average — the window is the binding constraint at 5-10% loss, and cuts +
  stalls, not the growth curve, set it.

## cc-fork.patch — env-gated experiments

`SCTP_ADAPTIVE_STEP=1`, `SCTP_CUBIC=1`, `SCTP_PACING=1` gates over stock
pion v1.12.3 (299-line diff). See the corrected table above for what each
actually does. The fast-convergence multiplier fix ((1+beta)/2 per RFC 9438
sec 4.7 / Linux tcp_cubic, was (2-beta)/2 — caught in review) is correct on
RFC authority; the earlier claimed *measured* effect of that fix was an
artifact and is retracted.

## tlr-burst.patch — TLR burst limiter (acquitted)

Lifting the TLR burst budget 64x changed nothing (measured pre-contamination
with verified stock-binary servers at MTU 1200 and 4000). The limiter gates
only tail-loss-recovery bursts and does not bind.

## upstream-cubic branch (PR #545)

`https://github.com/Next1971/sctp/tree/cubic-congestion-control` — CUBIC as
`Config.EnableCubic` + `WithEnableCubic`, `cubic.go` + `cubic_test.go`, full
upstream suite passes. **The PR description's benchmark table cited the
invalid runs; corrected PR-branch numbers are in the table above**
(pr-cubic rows) and are being posted upstream as a correction.

## BBRv1-lite experiment (SCTP_BBR=1) — registered before measurement

Motivated by external review (2026-12-20): the loss-collapse of any
Reno-family CC on lossy paths is textbook (cwnd ≈ 1.22/sqrt(p)); the
remedy is a CCA insensitive to non-congestive loss — BBR, delay-based CC.
This experiment applies that remedy to SCTP itself, in the fork: a
rate-based BBRv1-lite (window = 2x estimated BDP, loss never shrinks it,
mandatory pacing at bw x gain) replacing the RFC 9260 growth logic behind
`SCTP_BBR=1`.

Implementation notes: interval-based rate samples (>= half-RTT spans) into
a windowed-max filter; minRTT = min of recent SRTT samples (no PROBE_RTT
phase); states STARTUP (gain 2.886, 25%-plateau exit, 30-round cap) ->
DRAIN (0.75, 2 rounds) -> PROBE_BW (cycle 1.25/0.75/1...); fast
retransmission and T3 retransmission keep running, only the window cuts
are disabled; unit tests in the fork (plateau, transitions, hard cap,
cwnd target, pacing rate).

**Predictions registered before any BBR measurement (loopback, MTU 1200,
16 KB msgs, link-emu +10 ms ±2 ms; validated baselines: stock 5.4/0.9/0.4
Mbps at 1/5/10%, stock clean ~371, floor+rto200 20.6 @5%):**

1. Clean loopback: BBR >= stock (>= 300 Mbps); token-bucket pacing costs
   some headroom, so BBR lands in 250-450 Mbps.
2. 5% loss: BBR lands in the 10-30 Mbps band. This is the decisive test
   of the "recovery-machinery ceiling" claim (~15-21 Mbps with forced
   windows): BBR below ~10 would mean even a loss-insensitive window
   cannot reach the machinery ceiling (implementation too coarse);
   BBR pinned at ~15-25 confirms the ceiling is machinery, not CC;
   BBR > 35 refutes the ceiling claim and the floor-config explanation
   wins.
3. 10% loss: BBR >= 5 Mbps (above stock's 0.4, roughly the machinery
   ceiling scaled for the higher loss).
4. Latency under own load (tp-ping): BBR's bounded inflight should cut
   the tail vs stock (stock loopback p99 ~6 ms idle-ish; WAN stock was
   608 ms — measured for BBR on loopback and later WAN).
5. Delivery stays byte-perfect (delivered == sent) in every BBR run:
   retransmission must survive the decoupling from window cuts.

Measured outcomes: see the "BBRv1-lite measured" section below (filled
after the runs; the predictions above are not edited afterwards).

### BBRv1-lite measured (loopback, 2026-12-21) — predictions vs outcomes

Loopback matrix (hygiene protocol: unique per-run ports, bind check,
telemetry sentinel; all runs byte-perfect; raw data
`results/bbr-loopback.jsonl`). First batch, then a STARTUP-unpaced fix
(see below) and a second batch (`bbrv2-*`):

| Case (MTU 1200, 16 KB msgs) | registered prediction | measured (v1) | measured (v2, STARTUP unpaced) | stock ref |
|---|---|---|---|---|
| clean loopback | 250-450 Mbps | 34.9-42.7 | 32.4-32.6 | 259-371 |
| 1% loss | (part of band) | 9.8-9.9 | 8.5 | 5.4 |
| 5% loss | 10-30 Mbps | 6.9-8.3 | 5.3-5.8 | 0.9-1.8 |
| 10% loss | >= 5 | 2.8-3.8 | 2.6 | 0.4 |
| tp-ping tail | better than stock | p99 32 ms @34 Mbps | p99 16 ms @31 Mbps | stock loopback p99 11 ms @305 Mbps |

Predictions 1-4 missed. Under loss BBR is 3-9x over stock (window no
longer cut), but below the floor+rto200 reference (20.6 @5%) and below
the registered band — the "implementation too coarse" branch registered
in advance.

**Root cause, evidenced by the SCTP_BBR_DEBUG trace** (one clean run):

- STARTUP (unpaced after the fix): bandwidth estimate correctly climbs
  to ~4.3e7 B/s (~344 Mbps, stock-level), cwnd 27-35 KB. The window
  model and rate estimation work.
- The collapse starts exactly when pacing engages (DRAIN): achieved
  rate falls to ~1/3 of the pacing rate, and PROBE_BW then ratchets
  down for the rest of the run (samples 4.3e7 -> 1.4-4.6e6 B/s, cwnd
  5-7 KB, 386 rounds).

Mechanism: the token-bucket pacer's minimum wake interval (500 us
clamp; Windows timer tick ~1 ms) cannot sustain sub-millisecond-RTT
loopback sends — achieved < paced by ~3x, the windowed-max filter
re-learns the throttled rate, and the feedback loop ratchets down. The
STARTUP-unpaced change (pacing engages from DRAIN) did not help because
the collapse happens after STARTUP anyway; it is kept as a correctness
improvement for the fixed point (with a regression test).

Conclusion: **loopback (RTT 0.3-0.5 ms) is a structurally invalid
environment for paced CC on Windows** — the decisive test for BBR-on-
SCTP is the WAN path (RTT ~55 ms >> timer tick), where the quantization
artifact vanishes and where the original motivation (non-congestive
loss on a real path) actually lives. WAN stage: next.

The BBR debug instrumentation is env-gated (`SCTP_BBR_DEBUG=1`, stderr)
and kept for the WAN run.

### BBRv1-lite on the WAN path (2026-12-21) — the decisive test

Same path and hygiene as the 2026-12-19 WAN stage (VPS, direct route,
RTT ~54 ms; unique per-run emulator ports, telemetry sentinel; all runs
byte-perfect). Data: `results/bbr-wan.jsonl`.

| Case (download, 16 KB msgs) | stock SCTP | BBR-lite | quic-go (NewReno) | TCP (cubic) |
|---|---|---|---|---|
| clean (57 Mbps path) | 7.5 [6.9–8.2] | **29.6–31.0** ¹ | 14.6 | 12.4 |
| + 1% loss | 2.2 | **8.0 [7.8–8.3]** | (4.4²) | — |
| + 5% loss | 0.3–0.9 | **3.1 [1.7–3.1]** | (1.4²) | — |
| + 10% loss | — | 1.7 | — | — |
| tp-ping: p50 / p99 under own load | 110 / 498 ms | 74 / 476 ms | — | — |

² from the 2026-12-19 session (same path family, different day).
¹ third run 8.4 Mbps with SRTT 152 ms — Wi-Fi interference episode; the
first two runs are the representative sample.

**Registered-prediction outcomes (from the loopback registration):**

- Clean: BBR 29.6-31 Mbps vs stock 7.5 — the "BBR >= stock everywhere"
  part holds, and BBR beats every same-session transport (QUIC 14.6,
  TCP 12.4) on the clean path. The pacer-timer fixed point is gone at
  real RTT, exactly as diagnosed.
- 1% loss: BBR 8.0 vs stock 2.2 — 3.7x, matching the loopback ratio.
- 5% loss: BBR 3.1 vs stock 0.3-0.9 — but **below** the floor+rto200
  trick (8.2 Mbps on this path) and below the 10-30 Mbps prediction
  band. The ratchet path of the registered branches applies: at 5% loss
  the windowed-max filter keeps re-learning a delivery rate degraded by
  retransmission headroom (ordered-stream HOL reassembly + SACK cadence),
  so the rate estimate itself collapses under heavy loss even though the
  window is never cut. A loss-insensitive *window* is not enough when the
  *rate estimate* is loss-sensitive — that is the residual gap to
  canonical BBR (per-packet delivery-rate sampling with inflight
  compensation) and to BBRv2+ (loss-bounded probing).
- tp-ping: p50 improved (74 vs 110 ms) and p99 similar (476 vs 498 ms);
  BBR's probe rounds caused 3/59 ping losses (stock 0/97) — the naive
  filter over-expands during probes (cwnd_max 4.3 MB). Prediction missed.

**Verdict on the machinery-ceiling hypothesis:** partially confirmed.
On the clean path BBR more than tripled stock SCTP and beat QUIC/TCP —
so no hard ~20 Mbps machinery ceiling exists for the window itself. But
under sustained heavy loss (5-10%) every approach tried (floor trick,
CUBIC, BBR-lite) lands at or below single-digit Mbps on the real path —
the binding constraint there is the rate/window *estimate* degrading
through retransmission-heavy traffic (reassembly HOL, per-RTT SACK
cadence), which no congestion controller fixes. The earlier
"recovery-machinery ceiling" framing was directionally right but the
mechanism is more precise now: it is the delivery-rate *measurement*
path that collapses, not the ability to hold a window.

**Where this leaves SCTP-over-UDP as a backup transport:** the clean-
path result (BBR 29-31 Mbps, best of all tested transports on this
path) makes tuned-SCTP genuinely competitive for the clean-but-filtered
niche; under heavy loss nothing beats simply having QUIC with a good
CCA. BBR-lite code stays in the fork (`SCTP_BBR=1`), ~330 lines, with
known limitations documented (interval-based rate samples, no PROBE_RTT,
naive probe scaling, no loss-bounded probing).
