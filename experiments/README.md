# Experiments

Local pion/sctp forks used to test congestion-control hypotheses. The full
fork copies are not committed (see .gitignore); only the patches are, so
anyone can reproduce from the stock module.

## cc-fork.patch — adaptive CA step, RFC 9438 CUBIC, token-bucket pacing

Three independent experiments, each gated by an env var so one binary serves
all A/B configurations (299-line diff against pion/sctp v1.12.3):

- `SCTP_ADAPTIVE_STEP=1` — congestion-avoidance growth step becomes
  `max(MTU, cwnd/8)` per RTT instead of stock's `max(MTU, cwndCAStep)`.
- `SCTP_CUBIC=1` — RFC 9438 CUBIC, per-RTT (delay-time) approximation:
  `W_cubic(t) = C(t-K)^3 + W_max`, beta = 717/1024, C = 0.4, fast
  convergence; multiplicative decrease at fast-recovery entry, epoch reset
  at RTO, `max(W_cubic(t), Reno estimate)` with a per-RTT jump cap standing
  in for tcp_cubic's per-ack smoothing.
- `SCTP_PACING=1` — token-bucket pacing for new data in
  `popPendingDataChunksToSend` (retransmissions bypass): rate = cwnd/SRTT,
  burst = max(16xMTU, 4ms of rate), one-shot wake-up timer for the next
  packet's worth of tokens.

### Fast-convergence erratum (2026-12-19, caught in review)

The first published CUBIC numbers (results/cc-fork.jsonl) were measured with
a wrong fast-convergence multiplier: `(2-beta)/2 ~= 0.65` instead of the
RFC 9438 sec 4.7 / Linux `cubictcp_recalc_ssthresh` value
`(1+beta)/2 = (1024+717)/2048 ~= 0.85`:

```c
if (tcp_snd_cwnd(tp) < ca->last_max_cwnd && fast_convergence)
        ca->last_max_cwnd = (tcp_snd_cwnd(tp) * (BICTCP_BETA_SCALE + beta))
                             / (2 * BICTCP_BETA_SCALE);
else
        ca->last_max_cwnd = tcp_snd_cwnd(tp);
```

Note the Linux-faithful detail: the reduced value IS stored in W_last_max and
the new epoch's origin W_max is that same value (`bictcp_update`:
`bic_origin_point = last_max_cwnd`), so a compounding ratchet under sustained
early losses is intended behavior — it is bounded and self-stabilizing once
the window reaches the shrinking plateau. The fix changed only the
multiplier (0.65 -> 0.85). RFC 9438 also notes fast convergence targets
multi-flow environments (SHOULD be off for single flows); Linux keeps it on
by default, and so does this fork.

Effect of the fix: loss throughput unchanged within noise (~5%), clean
channel 443 -> 1191 Mbps (+170%) — the 0.65 ratchet was crushing the
plateau whenever the rare loopback loss event engaged fast convergence.
Corrected numbers below; cc-fork.jsonl retains the bugged runs for the
record.

### Measured (down, 16 KB messages, MTU 1200, link-emu +10 ms ±2 ms, 10 s)

| Configuration            | 1% loss | 5% loss | 10% loss | clean (direct) |
|---|---|---|---|---|
| stock pion/sctp          | 5.1 Mbps | 1.6 Mbps | 0.8 Mbps | ~316 Mbps |
| adaptive step            | 71.0 | 76.4 | 53.5 | 438 Mbps |
| CUBIC (fixed 0.85)       | 71.7 | 68.5 | **73.5** | **1191 Mbps** |
| pacing only (stock CC)   | — | **70.6** | — | — |
| adaptive + pacing        | — | 74.9 | — | — |
| CUBIC + pacing           | 70.8 | 72.7 | 64.8 | 984 Mbps |
| QUIC (same emu path)     | 357 | 359 | 363 | ~374 Mbps |

Observations:

- **Pacing alone lifts stock CC 44x at 5% loss** (1.6 -> 70.6 Mbps) — the
  biggest single lever found. Working hypothesis (circumstantial, see
  loss-analysis.md): pion's SS/CA growth hooks are gated on
  `pendingQueue.size() > 0` at SACK-arrival time, and the instant-drain write
  path leaves the queue empty at those instants under lossy paths, freezing
  cwnd at the FR floor; pacing keeps the queue non-empty and unlocks growth.
- CUBIC is loss-rate-insensitive (68-74 Mbps at 1-10%) as expected; the
  multiplier fix mainly restored clean-channel throughput.
- All CC variants converge to ~70-75 Mbps at MTU 1200 under loss — still
  ~5x below QUIC on the same path. The residual gap is per-ack loss
  recovery/CC granularity (quic-go reacts and paces per ack; our hooks are
  per-RTT and pion's fast-recovery entries keep halving the window).
- Pacing costs ~17% on a clean loopback (1191 -> 984 Mbps): token-bucket
  timer wakes vs 0.6 ms RTT.
- Byte-perfect delivery (`delivered == sent`) in every fork run.

### Reproduce

```bash
cp -r "$(go env GOMODCACHE)/github.com/pion/sctp@v1.12.3" experiments/pion-sctp-tlr
chmod -R u+w experiments/pion-sctp-tlr
cd experiments/pion-sctp-tlr && git init && git apply ../cc-fork.patch && cd ../..
go mod edit -replace github.com/pion/sctp=./experiments/pion-sctp-tlr
go build -o bin/sctplab-fork.exe ./cmd/sctplab
# the server env vars control the sender for -dir down runs:
SCTP_CUBIC=1 SCTP_PACING=1 ./bin/sctplab-fork.exe server -addr 127.0.0.1:9899 &
./bin/sctplab-fork.exe link-emu -listen 127.0.0.1:9898 -target 127.0.0.1:9899 -loss 0.05 -delay 10ms -jitter 2ms &
./bin/sctplab-fork.exe client -server 127.0.0.1:9898 -mode throughput -dir down -duration 10s
go mod edit -dropreplace github.com/pion/sctp   # restore stock
```

## tlr-burst.patch — TLR burst limiter (acquitted)

Earlier hypothesis test: lifted the TLR (Tail Loss Recovery) burst budget
64x (256/128 MTU vs stock 4/2 MTU). **Result: no change** — throughput at
MTU 1200 and 4000 matched stock exactly (20.0 vs 19.6 and 69.7 vs 69.7
Mbps @5% loss). The TLR limiter gates sends only during tail-loss recovery
episodes and does not bind when cwnd itself is pinned low. TLR was reverted
to stock inside the cc-fork above (the experiments are independent of it).

## upstream-cubic branch (submitted upstream)

Submitted as **pion/sctp PR [#545](https://github.com/pion/sctp/pull/545)**
(branch: https://github.com/Next1971/sctp/tree/cubic-congestion-control) —
the CUBIC experiment ported to upstream quality: `Config.EnableCubic` +
`WithEnableCubic` option (pion API style, default off), helpers in a separate
`cubic.go`, and a `cubic_test.go` unit suite. Full upstream test suite passes.

The pacing observation went upstream as
**issue [#546](https://github.com/pion/sctp/issues/546)** (pendingQueue
growth-gate hypothesis, with the 44x pacing-on-stock-CC measurement).

End-to-end benchmark of the actual PR branch (same conditions as above;
`results/upstream-cubic.jsonl`):

| Config                     | 1% loss | 5% loss | 10% loss | clean (direct) |
|---|---|---|---|---|
| PR branch, EnableCubic=true | 65.3 | 75.6 | 72.6 Mbps | 896 Mbps |
| stock v1.12.3 (reference)   | 5.1 | 1.6 | 0.8 Mbps | ~316 Mbps |

(The "stock" control run of this batch was invalidated by a port-bind race
with the previous run's server — the measured 69 Mbps was the leftover CUBIC
server; the reference stock row is the v1.12.3 published matrix, whose CC
code is line-identical to current main.)
