# Why pion/sctp collapses under packet loss — and what actually helps

Analysis of the loopback finding: SCTP over UDP (pion/sctp v1.12.3) drops from
~300 Mbps on a clean link to 5.1 / 1.7 / 0.8 Mbps at 1% / 5% / 10% packet
loss, while QUIC (quic-go, Cubic) keeps 357 / 359 / 363 Mbps on the same
emulated path. All numbers below are from `scripts/run_tuning.sh`
(10 s downloads, 16 KB messages, link-emu +10 ms ±2 ms jitter, 4 MB rwnd);
raw data in `results/loss-tuning.jsonl`, tables in `results/RESULTS_TUNING.md`.

## TL;DR

The collapse is not a bug but a compound of WebRTC-oriented defaults hitting a
bulk-transfer use case:

1. **Brutal cwnd resets** — every RTO sets `cwnd = 1×MTU` (1200 bytes!),
   every fast-recovery entry sets `cwnd = max(cwnd/2, 4×MTU)`.
2. **MTU-sized congestion-avoidance steps** — after a reset, cwnd regrows by one
   MTU per fully-acked window: at 24 ms RTT, climbing back to 64 KB from the
   4.4 KB default takes ~51 RTT ≈ 1.2 s. At 5% loss the next loss event arrives
   long before the climb finishes, so cwnd never regrows. This is the core loop.
3. **RTO floor of 1000 ms** (RFC 6298 recommends 200; Linux uses 200) — any
   tail loss not caught by RACK/miss-indicators stalls the pipe for a second
   or more, with 2x backoff per retry up to 60 s.
4. **Small MTU amplifies per-byte loss** — a 16 KB message is 14 fragments at
   MTU 1200, so 5% per-packet loss means ~50% of messages need a retransmit;
   at MTU 4000 it is 4 fragments and ~81% survive.

What does *not* cause it (verified): the TLR burst limiter, message
fragmentation, BlockWrite, UDP buffers. A fork with the TLR burst budget
lifted 64x reproduced stock results exactly (see `experiments/`).

Measured improvements without touching the library (all flags now in
`sctplab server/client`):

| Configuration (down, 16 KB msgs) | 1% loss | 5% loss |
|---|---|---|
| Defaults, MTU 1200 (baseline) | 5.1 Mbps | 1.6 Mbps |
| `-rto-min 200` | — | 2.2 Mbps |
| `-rto-min 200 -ca-step 16384 -min-cwnd 65536 -fast-rtx-wnd 16384` | — | 19.6 Mbps |
| MTU 4000, defaults | 15.1 Mbps | 2.9 Mbps |
| MTU 4000 + full tuning | **89.7 Mbps** | **69.7 Mbps** |
| MTU 8000 + full tuning | **146 Mbps** | **113 Mbps** |
| QUIC on the same path | 357 Mbps | 359 Mbps |
| Tuned SCTP, clean link (sanity) | 771 Mbps, no regression | — |

## Mechanism, with code references

(file/line references are pion/sctp v1.12.3)

### 1. Loss detection is actually modern

pion v1.12.3 implements RACK (RFC 8985, `rackReoWnd`, `rackDeliveredTime`),
a PTO/TLP-style probe timer (`onPTOTimerLocked`, PTO = 2×SRTT + 2 ms), and
miss-indicator-based fast recovery (3 dup-SACK equivalents,
`processFastRetransmission`). So losses *are* detected quickly — the problem
is what happens after detection.

### 2. Every recovery resets the window

- T3-RTX expiry (`onRtxTimeout`, association.go ~4660):
  `ssthresh = max(cwnd/2, 4×MTU); cwnd = 1×MTU` → **1200 bytes in flight**.
  At 24 ms RTT that is an instantaneous rate of 0.4 Mbps.
- Fast recovery entry (handleSack path ~3227):
  `ssthresh = max(cwnd/2, 4×MTU); cwnd = ssthresh`.
- Initial/reset value: `cwnd = min(4×MTU, max(2×MTU, 4380))` → the constant
  **4380** we saw pinned in every default run at MTU 1200.

### 3. Regrowth is one-MTU-per-RTT by default

Congestion avoidance (association.go ~3166): per fully-acked cwnd,
`cwnd += max(MTU, cwndCAStep)` with `cwndCAStep` defaulting to 0 → +1200 B
per round trip. Slow start is exponential (per-byte, `cwnd += min(acked, cwnd)`),
but only up to `ssthresh`, which has just been cut; after an RTO `ssthresh` is
tiny (4×MTU) so slow start ends within one RTT and CA crawling begins:
4380 → 64 KB needs ~51 RTT ≈ **1.2 s at 24 ms RTT**. At 5% loss a loss event
occurs every ~20 packets ≈ every 5 RTTs at typical windows — the window never
finishes regrowing before the next reset. Measured steady state: cwnd = 4380,
throughput 1.6 Mbps ≈ 4380×8/24ms×recovery overhead. The model matches.

### 4. The RTO floor makes tail losses cost a second

`defaultRTOMin = 1000 ms` (rtx_timer.go). RFC 6298 suggests 200 ms; Linux
uses 200 ms; quic-go has no such floor (its PTO is SRTT-derived). PTO probes
usually fire first (2×SRTT), so the floor mainly bites on multi-loss tails.
Still measurable: lowering it alone gives +33% at 5% loss.

### 5. TLR: suspected, then acquitted

Tail Loss Recovery gates *all* transmissions during recovery to a burst
budget — 4×MTU in the first RTT, 2×MTU after, stepped down to 1.25×MTU on
repeated loss (`tlrBurstDefault*` constants, quarter-MTU units). That is a
~0.5–1.6 Mbps cap at MTU 1200/24 ms — suspiciously equal to our collapse
numbers. So we forked pion locally and lifted the budget 64x
(`experiments/tlr-burst.patch`): **zero change** at both MTU 1200 (20.0 vs
19.6 Mbps) and MTU 4000 (69.7 vs 69.7 Mbps). Reason: with default cwnd pinned
at 4380, the TLR budget (4800 B) rarely binds; the window itself is the
constraint. TLR is protective for WebRTC media bursts, not the killer here.

### 6. Why QUIC doesn't collapse

quic-go runs Cubic with pacing: multiplicative decrease once per recovery
(not per loss), cubic regrowth function, and loss recovery that keeps the pipe
full via SACK + PTO. Under 10% loss it sustains ~360 Mbps where pion's
Reno-flavored CC sustains ~20 Mbps tuned / 0.8 Mbps default. This is a
congestion-control sophistication gap, not a "SCTP vs QUIC protocol" gap —
kernel SCTP with CUBIC would behave much closer to QUIC.

## Practical guidance

### For WAN-realistic MTU (~1200–1400)

Path MTU limits SCTP-over-UDP packets to ~1200 B (larger packets would IP-
fragment; fragment loss amplification makes that strictly worse). Config
tuning alone reaches ~16-23 Mbps under 1-10% loss (10-18x behind QUIC), but
the CUBIC fork (see next section) reaches **~70 Mbps at the same MTU**,
closing the gap to ~5x. Good enough for bulk backup in a pinch; the residual
gap is pacing + per-ack smoothing.

### Where large MTU is legal (loopback, some LAN/overlay paths)

If the underlying path accepts large UDP datagrams without fragmentation
(test it!), MTU 4000–8000 + tuning gives 70–146 Mbps under 1–5% loss and
771 Mbps clean — beating quic-go's loopback numbers on clean paths.

### Recommended flags (already wired into both binaries)

```
-rto-min 200            # RFC 6298 floor instead of pion's 1000 ms
-ca-step 65536          # 64 KB CA step instead of MTU-sized
-min-cwnd 262144        # floor the window after resets
-fast-rtx-wnd 65536     # allow large fast-retransmit bursts
-mtu 4000               # only where large datagrams are safe
```

### Upstream opportunities (status after the fork experiments)

1. Adaptive CA default (step = cwnd/8) — measured: 14-67x under loss; a
   one-line default change upstream.
2. CUBIC port — measured in our fork: 14-87x, loss-rate-insensitive
   (~80 lines); the structural fix, viable as a config-gated upstream PR.
3. Pacing — the remaining ~5x gap to QUIC; the next real work.
4. `defaultRTOMin: 1000 → 200` — +33% alone, +4% on top of CUBIC; RFC
   9260 conformists may resist (sec 14.5 specifies 1 s).

## Fork experiments: what actually fixes it (measured)

We implemented all three upstream candidates as env-gated patches to a local
fork (`experiments/cc-fork.patch`, 299-line diff against v1.12.3):

1. **Adaptive CA step** (`SCTP_ADAPTIVE_STEP=1`): the congestion-avoidance
   growth step becomes `max(MTU, cwnd/8)` per RTT instead of one MTU —
   ~10 lines.
2. **RFC 9438 CUBIC** (`SCTP_CUBIC=1`): full state machine (W_max,
   W_last_max, epoch, K = cbrt(W_max(1-beta)/C), beta = 717/1024, C = 0.4,
   fast convergence), multiplicative decrease at fast-recovery entry (cwnd x0.7
   instead of x0.5), epoch reset at RTO, `max(W_cubic(t), Reno estimate)`
   with a per-RTT jump cap standing in for tcp_cubic's per-ack smoothing.
3. **Token-bucket pacing** (`SCTP_PACING=1`): new-data sends in
   `popPendingDataChunksToSend` are gated by a bucket at rate cwnd/SRTT,
   burst = max(16xMTU, 4 ms of rate); retransmissions bypass pacing.

### Fast-convergence erratum

The first published CUBIC numbers (`results/cc-fork.jsonl`) were measured
with a wrong fast-convergence multiplier — `(2-beta)/2 ~= 0.65` instead of
the RFC 9438 sec 4.7 / Linux `cubictcp_recalc_ssthresh` value
`(1+beta)/2 ~= 0.85` of cwnd (caught in review). The Linux-faithful
structure — reduced value stored in W_last_max and the new epoch origin
W_max equal to it — was kept; only the multiplier was fixed. Effect:
loss-level numbers unchanged within ~5% noise; clean channel
443 -> **1191 Mbps** (+170%), because the 0.65 ratchet had been crushing
the plateau whenever the rare loopback loss event engaged fast convergence.

### Results (down, 16 KB messages, WAN-realistic MTU 1200, link-emu +10 ms ±2 ms, 10 s)

| Configuration            | 1% loss | 5% loss | 10% loss | clean (direct) |
|---|---|---|---|---|
| stock pion/sctp          | 5.1 Mbps | 1.6 Mbps | 0.8 Mbps | ~316 Mbps |
| adaptive step            | 71.0 | 76.4 | 53.5 | 438 Mbps |
| CUBIC (fixed 0.85)       | 71.7 | 68.5 | **73.5** | **1191 Mbps** |
| pacing only (stock CC)   | — | **70.6** | — | — |
| adaptive + pacing        | — | 74.9 | — | — |
| CUBIC + pacing           | 70.8 | 72.7 | 64.8 | 984 Mbps |
| QUIC (same emu path)     | 357 | 359 | 363 | ~374 Mbps |

Findings:

- **Pacing alone lifts stock CC 44x at 5% loss** (1.6 -> 70.6 Mbps) — the
  biggest single lever found, and it needs no CC changes at all. Working
  hypothesis (circumstantial, worth a targeted confirmation before filing
  upstream): pion's SS/CA growth hooks are gated on
  `pendingQueue.size() > 0` at SACK-arrival time; the instant-drain write
  path leaves the queue empty at those instants under lossy paths, so cwnd
  never regrows beyond the FR floor; pacing keeps the queue non-empty and
  unlocks the growth hooks. This would also explain why CUBIC/adaptive
  worked without pacing: they amplify the few firings (x1.5 / cwnd/8 per
  firing) while stock CA gains only one MTU per firing.
- **CUBIC behaves like CUBIC**: loss-rate-insensitive (68-74 Mbps at 1-10%).
  The multiplier fix mainly restored clean-channel throughput.
- All CC variants converge to ~70-75 Mbps at MTU 1200 under loss — still
  ~5x below QUIC on the same emu path. The residual gap is per-ack loss
  recovery and per-ack CC/pacing granularity: quic-go reacts to every ack
  and paces every packet; pion's hooks fire per RTT at best, and its
  miss-indicator fast recovery keeps halving the window under sustained
  loss. Closing it would require per-ack CC + pacing, i.e. a much deeper
  sender rework.
- Pacing costs ~17% on a clean loopback (1191 -> 984 Mbps) — token-bucket
  timer wakes vs 0.6 ms RTT; acceptable, and irrelevant on real WAN RTTs.
- Byte-perfect delivery in every fork run: reliability is untouched.
- Effort, empirically validated: adaptive step = hours; CUBIC port = ~80
  lines, one focused evening; pacing = ~100 lines, another evening.

### Upstream guidance for pion/sctp

- The CUBIC port is upstream-viable: localized changes (3 hook sites +
  state), RFC-backed, gated behind a config option to preserve WebRTC
  defaults. Our benchmark harness + JSONL data make a strong PR attachment.
- The growth-hook gating (`pendingQueue.size() > 0` as a growth condition)
  deserves investigation upstream regardless of CC choice — if the
  hypothesis holds, it is a stock performance bug affecting every bulk
  sender on lossy paths.
- The adaptive step is a one-line default change but changes behavior for
  all users; CUBIC-behind-a-flag is the safer upstream story.
- `RTO.Min` 1000 -> 200 would deviate from RFC 9260 sec 14.5 defaults
  (which *specify* 1 s); Linux deviates for performance, but expect
  pushback — keep it as an option.

## Bottom line for the masque-vpn backup-transport decision

- **Degraded-path backup** (the usual reason to switch to a backup): QUIC —
  already the main project's transport — still wins, but with the fork the
  picture changes materially: stock 5.1/1.6/0.8 Mbps becomes ~70 Mbps at
  1/5/10% loss (WAN MTU 1200) with either CUBIC or mere pacing. A patched
  SCTP is a plausible degraded-path fallback at ~5x below QUIC, and a
  strong one if an upstream PR lands.
- **Clean-but-filtered path** (DPI mangles/kills TCP or known VPN protocols,
  but the raw UDP path itself is clean): tuned SCTP-over-UDP is viable —
  reliable, byte-perfect, multistreaming, and on clean links much faster
  than quic-go in our loopback runs (1191 fork / 771 tuned-MTU4000 vs
  374 Mbps) thanks to simpler framing. This is the remaining niche worth
  the WAN stage.
- The fork (`experiments/cc-fork.patch`: CUBIC + pacing + adaptive step,
  env-gated) is small enough to carry, and strong enough (with our
  benchmark data) for upstream PRs to pion/sctp.
