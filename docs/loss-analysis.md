# Why pion/sctp collapses under packet loss — and what actually helps

Analysis of the loopback finding: SCTP over UDP (pion/sctp v1.12.3) drops from
~300 Mbps on a clean link to 5.1 / 1.7 / 0.8 Mbps at 1% / 5% / 10% packet
loss. (The original comparison row — "QUIC keeps 357–363 Mbps on the same
emulated path" — was an emulator bypass; see the banner above.) All numbers below are from `scripts/run_tuning.sh`
(10 s downloads, 16 KB messages, link-emu +10 ms ±2 ms jitter, 4 MB rwnd);
raw data in `results/loss-tuning.jsonl`, tables in `results/RESULTS_TUNING.md`.

> **Corrections (2026-12-19, WAN stage) — read first.** (1) Every QUIC
> number in this document is **quic-go with NewReno (beta 0.7)**, not Cubic:
> quic-go v0.48+ ships no Cubic and exposes no congestion-control hook.
> (2) The loopback "QUIC under loss" figures (357–363 Mbps) are invalid —
> the QUIC client bypassed the loss emulator (script bug); the QUIC clean
> loopback figures (≈ 374 Mbps) remain valid. Under real emulated loss on the
> WAN path quic-go/NewReno collapses as well (4.4 Mbps @1 %, 1.4 Mbps @5 %,
> RTT 55 ms) — see [wan-results.md](wan-results.md). Statements below that
> frame QUIC as the loss-tolerant reference are superseded by the WAN data.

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
| QUIC (quic-go NewReno, clean loopback; loss rows invalid — banner) | 374 Mbps | 374 Mbps |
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

### 6. Why QUIC (quic-go/NewReno) does better on a clean link — and why it collapses under loss too

On a clean loopback link quic-go reaches ≈ 374 Mbps vs pion's ≈ 316–371 Mbps:
per-ack window accounting, pacing, and loss recovery without the 1 s RTO
floor and the fast-recovery entry cost. Under random loss, however,
quic-go's stock NewReno (beta 0.7, one cut per window, +1 MSS per RTT
regrowth) follows the same Reno dynamics as pion's stock controller and
lands on the same Mathis bound within a factor of ~2 (WAN, RTT 55 ms:
4.4 Mbps @1 % and 1.4 Mbps @5 % vs pion's 2.1 and 0.9). A loss-tolerant
controller such as BBR — not available in stock quic-go — would be the
apples-to-apples "modern CC" reference; it was not measured (see the
correction banner).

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

## Fork experiments: corrected results (see experiments/README.md erratum)

The first published fork numbers (CUBIC 68-73 Mbps under loss, "loss-rate
insensitive", pacing 44x, clean-channel 443-1191 Mbps) were measurement
artifacts: every post-TLR-batch run had been served by a stale background
server (details and the new measurement-hygiene protocol in
[experiments/README.md](../experiments/README.md)). Re-measured with
verified isolation (unique per-run ports, bind checks, cwnd-telemetry
sentinel), the corrected picture is:

| Configuration (MTU 1200) | 1% loss | 5% loss | clean |
|---|---|---|---|
| stock                    | 5.4 Mbps | 0.9 Mbps ¹ | 371 Mbps |
| CUBIC (fork / PR #545)   | 5.8-7.6 | 0.4-2.6 ¹ | 398-422 Mbps |
| adaptive step            | 6.7 | 1.4 | 333 Mbps |
| pacing on stock CC       | — | 0.5-1.6 ¹ | 313 Mbps |
| stock + floor64K + rto200 | — | 20.6 | — |
| CUBIC + floor64K + rto200 | — | 20.7 | — |
| QUIC (quic-go NewReno)   | — † | — † | 374 Mbps |

¹ heavy-tailed RTO lottery at the 1 s floor; single 10 s runs spread ~6x.

Conclusions that survive the correction:

- **The mechanism analysis above stands**: cuts + 1 s RTO stalls pin the
  window (cwnd telemetry: 3-26 KB average at 5-10% loss).
- **The growth law is not the lever under heavy loss.** On top of the
  window floor + sane RTO, CUBIC and stock are identical (20.7 vs 20.6).
  CUBIC's genuine value is faster regrowth between cuts at low loss
  (+36-40% at 1%) and +7-14% clean.
- **Pacing does not fix stock CC** (no improvement, slight regression).
- **The recovery-machinery ceiling** — ~15-21 Mbps at 5% loss even with a
  forced 64-256 KB window — is the real common limit, ~17x below QUIC on
  the same emulated path. Closing it requires recovery-machinery work
  (per-ack repair, RTO floor, reassembly HOL), not congestion-control work.

## Bottom line for the masque-vpn backup-transport decision

† Loopback QUIC-under-loss was never measured (emulator bypass). On the
  WAN path (RTT 55 ms) quic-go/NewReno gives 4.4 Mbps @1 % and 1.4 Mbps
  @5 % — [wan-results.md](wan-results.md).

- **Degraded-path backup**: neither stock transport is usable — on the WAN
  path stock SCTP gives 0.9–2.1 Mbps and quic-go/NewReno 1.4–4.4 Mbps under
  1–5 % loss. The tuned SCTP floor holds ~8 Mbps there by ignoring
  congestion below 64 KB (effective, not congestion-friendly). The real
  lever for a degraded-path backup is a loss-tolerant congestion
  controller; adding SCTP does not provide one.
- **Clean-but-filtered path**: SCTP-over-UDP remains viable — genuine clean
  numbers are 371-422 Mbps vs quic-go's 374 on loopback (comparable; the
  earlier "3x faster" claims were contamination), with reliability and
  multistreaming intact. MTU 4000+ (where datagrams allow) gives a genuine
  771 Mbps.
- Upstream PR #545 (CUBIC) keeps a modest, honest pitch: +36-40% at 1%
  loss, +7-14% clean, standards-aligned, config-gated; it does not change
  the 5-10% loss regime, which is machinery-bound.
