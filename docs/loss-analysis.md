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
fragment; fragment loss amplification makes that strictly worse). So on real
WAN paths the honest ceiling of the tuning matrix is the ~20 Mbps row
(1–10% loss, all knobs applied). That is a **10–18x gap to QUIC** under loss.
Good enough for a control channel or keepalive lane; not for bulk backup.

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

### Upstream opportunities (if we want SCTP under loss to be competitive)

1. Make `cwndCAStep`/`MinCwnd` defaults adaptive (e.g. step = cwnd/8, floor
   = 16–64 KB) — the single biggest measured lever, config-level today.
2. `defaultRTOMin: 1000 → 200`.
3. Port a Cubic controller — the structural fix; big effort.
4. Pacing — sends are bursty; on shaping paths bursts induce loss.

## Bottom line for the masque-vpn backup-transport decision

- **Degraded-path backup** (the usual reason to switch to a backup): QUIC —
  already the main project's transport — wins by 1–2 orders of magnitude
  under loss, even against fully-tuned pion/sctp. SCTP-over-UDP adds no
  capability here.
- **Clean-but-filtered path** (DPI mangles/kills TCP or known VPN protocols,
  but the raw UDP path itself is clean): tuned SCTP-over-UDP is viable —
  reliable, byte-perfect, multistreaming, and on clean links actually faster
  than quic-go in our loopback runs (771 vs 374 Mbps) thanks to simpler
  framing. This is the remaining niche worth the WAN stage.
