# Experiments

Local pion/sctp forks used to test congestion-control hypotheses. The full
fork copies are not committed (see .gitignore); only the patches are, so
anyone can reproduce from the stock module.

## cc-fork.patch — adaptive CA step + RFC 9438 CUBIC (2026-12-19)

Two independent congestion-control experiments, each gated by an env var so
one binary serves all A/B configurations:

- `SCTP_ADAPTIVE_STEP=1` — congestion-avoidance growth step becomes
  `max(MTU, cwnd/8)` per RTT instead of stock's `max(MTU, cwndCAStep)`
  (= MTU by default). ~10 lines touched.
- `SCTP_CUBIC=1` — RFC 9438 CUBIC, per-RTT (delay-time) approximation:
  `W_cubic(t) = C(t-K)^3 + W_max` with beta = 717/1024, C = 0.4, fast
  convergence; multiplicative decrease at fast-recovery entry, epoch reset
  at RTO, per-RTT jump cap standing in for tcp_cubic's per-ack smoothing.
  ~80 lines touched (state + 3 hooks + 2 helpers).

Measured (down, 16 KB messages, MTU 1200, link-emu +10 ms ±2 ms, 10 s runs;
raw data in `results/cc-fork.jsonl`, tables in `results/RESULTS_FORK.md`):

| Configuration       | 1% loss | 5% loss | 10% loss | clean (direct) |
|---|---|---|---|---|
| stock pion/sctp      | 5.1 Mbps | 1.6 Mbps | 0.8 Mbps | ~316 Mbps |
| adaptive step        | 71.0 | 76.4 | 53.5 | 438 Mbps |
| CUBIC                | 72.4 | 68.6 | 69.3 | 443 Mbps |
| CUBIC + rto-min 200  | — | 71.5 | 70.6 | — |
| QUIC (same emu path) | 357 | 359 | 363 | ~374 Mbps |

Observations:

- **CUBIC is loss-rate-insensitive** (69-72 Mbps at 1/5/10%) — the hallmark
  of the algorithm; adaptive step degrades at 10%.
- Both fixes also lift *clean-channel* throughput ~40% (faster window growth
  after the rare loss/reorder event).
- Byte-perfect delivery everywhere (`delivered == sent` in all runs).
- The remaining ~5x gap to QUIC is consistent across loss levels and is
  most plausibly per-ack CC smoothing + pacing (quic-go) vs our per-RTT
  hook + burst sends (pion has no pacing at all). Pacing is the next lever.
- `rto-min 200` adds ~4% on top of CUBIC — secondary.

### Reproduce

```bash
cp -r "$(go env GOMODCACHE)/github.com/pion/sctp@v1.12.3" experiments/pion-sctp-tlr
chmod -R u+w experiments/pion-sctp-tlr
cd experiments/pion-sctp-tlr && git init && git apply ../cc-fork.patch && cd ../..
go mod edit -replace github.com/pion/sctp=./experiments/pion-sctp-tlr
go build -o bin/sctplab-fork.exe ./cmd/sctplab
# the server env var controls the sender for -dir down runs:
SCTP_CUBIC=1 ./bin/sctplab-fork.exe server -addr 127.0.0.1:9899 &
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
