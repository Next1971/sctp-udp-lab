# VPS runbook — SCTP over UDP WAN stage

Goal: validate SCTP-over-UDP on a real path (Windows client at home ↔
Linux VPS with a public IP): throughput, RTT, behavior under loss, NAT.

> Status: not started yet — deliberately deferred until the loopback stage is
> fully reviewed.

## 1. VPS preparation

Requirements: Linux x86-64, root, open UDP ports. Examples for Debian/Ubuntu.

The server does not need Go — cross-compile locally:

```bash
GOOS=linux GOARCH=amd64 go build -o bin/sctplab-linux ./cmd/sctplab
GOOS=linux GOARCH=amd64 go build -o bin/quicbench-linux ./cmd/quicbench
scp bin/sctplab-linux user@vps:~/sctplab
scp bin/quicbench-linux user@vps:~/quicbench
ssh user@vps 'chmod +x ~/sctplab ~/quicbench'
```

### Ports

| Port | Service |
|---|---|
| UDP 9899 | sctplab server (SCTP over UDP) |
| UDP 9798 | quicbench server |
| UDP 9797 | bench-udp server |
| TCP 9796 | bench-tcp server |
| TCP 5201 | iperf3 server |

```bash
ufw allow 9899/udp 9798/udp 9797/udp 9796/tcp 5201/tcp
```

### systemd unit (`/etc/systemd/system/sctplab.service`)

```ini
[Unit]
Description=sctplab server (SCTP over UDP)
After=network.target

[Service]
ExecStart=/home/user/sctplab server -addr 0.0.0.0:9899
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
```

```bash
systemctl enable --now sctplab
journalctl -u sctplab -f   # association logs
```

## 2. Path baselines

```bash
# on the VPS
apt install -y iperf3
iperf3 -s                       # TCP+UDP baseline

# on the client (Windows): iperf3 via scoop/choco
iperf3 -c <vps> -t 15                    # TCP down
iperf3 -c <vps> -t 15 -R                 # TCP up
iperf3 -c <vps> -t 15 -u -b 200M         # UDP down
iperf3 -c <vps> -t 15 -u -b 200M -R      # UDP up
```

Or with the built-in baselines (no iperf3 needed on the client):

```bash
./bin/sctplab bench-tcp -role client -server <vps>:9796 -dir down -duration 15s -out results/vps.jsonl
./bin/sctplab bench-udp -role client -server <vps>:9797 -dir down -duration 15s -rate 20000 -out results/vps.jsonl
./bin/quicbench client -server <vps>:9798 -mode throughput -duration 15s -out results/vps.jsonl
```

## 3. WAN SCTP scenarios

```bash
./bin/sctplab client -server <vps>:9899 -mode connect -out results/vps.jsonl
./bin/sctplab client -server <vps>:9899 -mode throughput -dir down -msgsize 16384 -duration 20s -out results/vps.jsonl -label wan
./bin/sctplab client -server <vps>:9899 -mode throughput -dir up   -msgsize 16384 -duration 20s -out results/vps.jsonl -label wan
./bin/sctplab client -server <vps>:9899 -mode latency -rate 50 -duration 20s -out results/vps.jsonl -label wan
./bin/sctplab client -server <vps>:9899 -mode throughput-ping -msgsize 16384 -duration 20s -out results/vps.jsonl -label wan
./bin/sctplab client -server <vps>:9899 -mode soak -rate 2 -keepalive 10s -duration 600s -out results/vps.jsonl -label wan-10min
```

## 4. Controlled loss on the WAN path (root required)

netem on the server's egress toward the client (server → client):

```bash
# 5% loss toward the client
tc qdisc add dev eth0 root netem loss 5% delay 40ms

# remove
tc qdisc del dev eth0 root
```

Alternative without root: run link-emu on the VPS side (adds a hop):

```bash
./sctplab link-emu -listen 0.0.0.0:9898 -target 127.0.0.1:9899 -loss 0.05
# the client connects to <vps>:9898
```

## 5. Report

```bash
./bin/sctplab report -in results/vps.jsonl -out results/RESULTS_VPS.md
```

## 6. Success criteria (for the integration decision)

- Association establishes from behind NAT on the first try; keepalive shorter
  than the NAT timeout holds the association indefinitely.
- Throughput on a clean WAN path: at least ~60-70% of raw UDP on the same path
  (SCTP framing + userspace stack overhead).
- Under 1-5% loss: connection stays up, goodput degrades more gracefully than
  the transport being backed up; zero lost bytes (SCTP reliability).
- Reconnect after a break: automatic, under 5 seconds.
