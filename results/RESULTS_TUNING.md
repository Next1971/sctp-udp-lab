# SCTP over UDP test results

Source: `results/loss-tuning.jsonl`

Generated: 2026-12-19 10:57:01

Total runs: 11

## throughput

| Transport | Label | Dir | Msg | Streams | Mbps | Loss % | Delivered B | Match | SRTT, ms |
|---|---|---|---|---|---|---|---|---|---|
| sctp-udp | base-l0.01 | down | 16384 | 1 | 5.117 | - | 6602752 | yes | 24.506 |
| sctp-udp | base-l0.05 | down | 16384 | 1 | 1.629 | - | 2129920 | yes | 24.048 |
| sctp-udp | ca-l0.05 | down | 16384 | 1 | 19.645 | - | 25395200 | yes | 23.568 |
| sctp-udp | mtu4000-full-clean | down | 16384 | 1 | 770.806 | - | 983302144 | yes | 1.13 |
| sctp-udp | mtu4000-full-l0.01 | down | 16384 | 1 | 89.743 | - | 112934912 | yes | 25.726 |
| sctp-udp | mtu4000-full-l0.05 | down | 16384 | 1 | 69.734 | - | 89178112 | yes | 24.057 |
| sctp-udp | mtu4000-l0.01 | down | 16384 | 1 | 15.114 | - | 19054592 | yes | 24.804 |
| sctp-udp | mtu4000-l0.05 | down | 16384 | 1 | 2.945 | - | 3850240 | yes | 23.751 |
| sctp-udp | mtu8000-full-l0.01 | down | 16384 | 1 | 146.182 | - | 191725568 | yes | 24.506 |
| sctp-udp | mtu8000-full-l0.05 | down | 16384 | 1 | 113.085 | - | 146571264 | yes | 25.272 |
| sctp-udp | rto200-l0.05 | down | 16384 | 1 | 2.165 | - | 2785280 | yes | 23.203 |

