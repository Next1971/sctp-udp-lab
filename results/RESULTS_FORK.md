# SCTP over UDP test results

Source: `results/cc-fork.jsonl`

Generated: 2026-12-19 11:15:23

Total runs: 10

## throughput

| Transport | Label | Dir | Msg | Streams | Mbps | Loss % | Delivered B | Match | SRTT, ms |
|---|---|---|---|---|---|---|---|---|---|
| sctp-udp | adaptive-l0 | down | 16384 | 1 | 438.271 | - | 559071232 | yes | 0.75 |
| sctp-udp | adaptive-l0.01 | down | 16384 | 1 | 70.963 | - | 91258880 | yes | 24.184 |
| sctp-udp | adaptive-l0.05 | down | 16384 | 1 | 76.416 | - | 96370688 | yes | 21.168 |
| sctp-udp | adaptive-l0.10 | down | 16384 | 1 | 53.469 | - | 75317248 | yes | 247.93 |
| sctp-udp | cubic-l0 | down | 16384 | 1 | 442.817 | - | 554745856 | yes | 0.557 |
| sctp-udp | cubic-l0.01 | down | 16384 | 1 | 72.435 | - | 92061696 | yes | 21.997 |
| sctp-udp | cubic-l0.05 | down | 16384 | 1 | 68.582 | - | 88391680 | yes | 22.662 |
| sctp-udp | cubic-l0.10 | down | 16384 | 1 | 69.272 | - | 90095616 | yes | 22.479 |
| sctp-udp | cubic-rto200-l0.05 | down | 16384 | 1 | 71.456 | - | 92274688 | yes | 22.703 |
| sctp-udp | cubic-rto200-l0.10 | down | 16384 | 1 | 70.622 | - | 90341376 | yes | 22.223 |

