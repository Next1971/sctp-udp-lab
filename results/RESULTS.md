> **Note (2026-12-19):** the QUIC rows labelled `loss0.01`, `loss0.05`,
> `loss0.10` in this report are invalid — the QUIC client bypassed the loss
> emulator (see erratum 2 in `experiments/README.md`). All other rows are
> unaffected. Valid QUIC-under-loss data: `docs/wan-results.md`.

# SCTP over UDP test results

Source: `results/local.jsonl`

Generated: 2026-12-19 10:46:36

Total runs: 27

## connect

| Transport | Label | Setup, ms | KA RTT, ms | SRTT, ms |
|---|---|---|---|---|
| sctp-udp |  | 4.111 | 1.361 | 0.764 |

## throughput

| Transport | Label | Dir | Msg | Streams | Mbps | Loss % | Delivered B | Match | SRTT, ms |
|---|---|---|---|---|---|---|---|---|---|
| quic | clean | down | 16384 | 1 | 359.564 | - | 359612416 | yes | - |
| quic | clean-up | up | 16384 | 1 | 341.914 | - | 341950464 | yes | - |
| quic | loss0.01 | down | 16384 | 1 | 357.101 | - | 357138432 | yes | - |
| quic | loss0.05 | down | 16384 | 1 | 359.223 | - | 359317504 | yes | - |
| quic | loss0.10 | down | 16384 | 1 | 362.659 | - | 362692608 | yes | - |
| sctp-udp | loss0.01 | down | 16384 | 1 | 5.064 | - | 5144576 | yes | 24.038 |
| sctp-udp | loss0.05 | down | 16384 | 1 | 1.689 | - | 1818624 | yes | 25.274 |
| sctp-udp | loss0.10 | down | 16384 | 1 | 0.797 | - | 917504 | yes | 24.049 |
| sctp-udp | msg1024 | down | 1024 | 1 | 169.524 | - | 169966592 | yes | 0 |
| sctp-udp | msg16384 | down | 16384 | 1 | 315.883 | - | 316702720 | yes | 0 |
| sctp-udp | msg65536 | down | 65536 | 1 | 339.278 | - | 340197376 | yes | 0.565 |
| sctp-udp | streams4 | down | 16384 | 4 | 304.994 | - | 312918016 | yes | 0.539 |
| sctp-udp | up | up | 16384 | 1 | 309.964 | - | 310788096 | yes | 0.375 |
| tcp | clean | down | 65536 | - | 3993.918 | - | 4003266560 | - | - |
| udp | blast | down | - | - | 542.899 | 0 | 542874000 | - | - |
| udp | loss0.01 | down | - | - | 28.521 | 0.963 | 28522800 | - | - |
| udp | loss0.05 | down | - | - | 27.387 | 4.9 | 27388800 | - | - |
| udp | loss0.10 | down | - | - | 25.994 | 9.742 | 25993200 | - | - |
| udp | rate3000 | down | - | - | 28.798 | 0 | 28800000 | - | - |

## latency

| Transport | Label | Rate | N | Fails | Min, ms | Mean, ms | P50, ms | P95, ms | P99, ms | Max, ms | Jitter, ms |
|---|---|---|---|---|---|---|---|---|---|---|---|
| quic | idle | 50 | 387 | 0 | 0 | 0.675 | 0.659 | 1.795 | 4.883 | 12.903 | 0.488 |
| sctp-udp | idle | 50 | 385 | 0 | 0 | 1.117 | 0.759 | 1.901 | 29.861 | 44.264 | 0.861 |

## throughput-ping

| Transport | Label | Msg | Mbps | Ping N | Fails | P50, ms | P95, ms | P99, ms | Max, ms |
|---|---|---|---|---|---|---|---|---|---|
| sctp-udp | tp-ping | 16384 | 304.823 | 391 | 0 | 1.65 | 3.982 | 11.216 | 28.432 |

## soak

| Transport | Label | Rate | KA, s | Sessions | Reconnects | Recon, ms | Uptime % | Alive | Last error |
|---|---|---|---|---|---|---|---|---|---|
| sctp-udp | nat-drop-reconnect | 2 | 5 | 2 | 1 | 8.666 | 100 | yes | probe timeout (connection lost) |
| sctp-udp | nat-ka5s-r2 | 2 | 5 | 1 | 0 | - | 100 | yes |  |
| sctp-udp | nat-quiet-ka30s-gt-expiry15s | 0 | 30 | 1 | 0 | - | 100 | no | probe timeout (connection lost) |
| sctp-udp | nat-quiet-ka5s | 0 | 5 | 1 | 0 | - | 100 | yes |  |

