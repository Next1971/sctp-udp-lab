# SCTP over UDP test results

Source: `results/cc-fork2.jsonl`

Generated: 2026-12-19 11:40:22

Total runs: 10

## throughput

| Transport | Label | Dir | Msg | Streams | Mbps | Loss % | Delivered B | Match | SRTT, ms |
|---|---|---|---|---|---|---|---|---|---|
| sctp-udp | adappace-l0.05 | down | 16384 | 1 | 74.946 | - | 95977472 | yes | 20.126 |
| sctp-udp | cubic2-l0 | down | 16384 | 1 | 1190.666 | - | 1491468288 | yes | 0.57 |
| sctp-udp | cubic2-l0.01 | down | 16384 | 1 | 71.658 | - | 93290496 | yes | 41.866 |
| sctp-udp | cubic2-l0.05 | down | 16384 | 1 | 68.456 | - | 88293376 | yes | 20.73 |
| sctp-udp | cubic2-l0.10 | down | 16384 | 1 | 73.514 | - | 92684288 | yes | 23.857 |
| sctp-udp | cubicpace-l0 | down | 16384 | 1 | 983.853 | - | 1255063552 | yes | 0.556 |
| sctp-udp | cubicpace-l0.01 | down | 16384 | 1 | 70.823 | - | 92618752 | yes | 24.202 |
| sctp-udp | cubicpace-l0.05 | down | 16384 | 1 | 72.663 | - | 91586560 | yes | 24.94 |
| sctp-udp | cubicpace-l0.10 | down | 16384 | 1 | 64.772 | - | 85262336 | yes | 21.892 |
| sctp-udp | pace-l0.05 | down | 16384 | 1 | 70.559 | - | 90636288 | yes | 20.503 |

