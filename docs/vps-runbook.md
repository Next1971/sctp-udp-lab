# VPS runbook — WAN stage (executed 2026-12-19)

Goal: validate SCTP-over-UDP on a real path (Windows client at home ↔ Linux
VPS): throughput, RTT, behavior under loss, NAT. Results:
[wan-results.md](wan-results.md).

The procedure below was designed for a VPS that runs **production services**
(proxy servers, nginx, a bot) and must keep them untouched. Every step is
additive and reversible, and cleanup is verified against a pre-test snapshot.

## Safety protocol (used, and required for re-runs)

1. **Read-only reconnaissance first**: OS/kernel, SCTP availability
   (`lsmod | grep sctp`, `modinfo sctp`), `ss -tulnp`, running services,
   `ufw status verbose`, `tc qdisc show`, disk/memory, free ports.
2. **No `tc`/netem on the main interface** — it would shape SSH and every
   production flow. Loss is emulated client-side with `sctplab link-emu`.
3. **ufw**: only `ufw status`, `ufw allow <port> comment 'sctp-udp-lab'`,
   and the matching `ufw --force delete allow <port>` at the end. Never
   `reset`, `disable`, `default ...`, or broad ranges. Snapshot
   `ufw status numbered` before and diff (numbering ignored) after cleanup.
4. **Separate directory** (`/opt/sctp-udp-lab`), **`nice -n 19`**, `nohup`,
   one PID file per process; stop only by PID after checking the process
   name (`ps -o comm=`) is a lab binary.
5. No package installs, no `sysctl`, no `modprobe`, no systemd units for a
   short test; `iperf3` was skipped (built-in TCP/UDP baselines used).
6. Keep transfers short (10–15 s runs) and the total volume bounded; the
   whole WAN matrix here moved ~0.8 GB.
7. Measurement hygiene: unique local emulator port per run, server bind
   check, telemetry sentinel on SCTP downloads; confirm the client is not
   behind a VPN tunnel (`Find-NetRoute -RemoteIPAddress <vps>` on Windows).

## 1. Build and upload

Cross-compile locally; the server needs no Go:

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/linux/sctplab ./cmd/sctplab
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/linux/quicbench ./cmd/quicbench
sha256sum bin/linux/*                      # verify again on the server after upload
ssh user@vps 'mkdir -p /opt/sctp-udp-lab/{logs,run,results} && cd /opt/sctp-udp-lab && ufw status numbered > ufw_before.txt'
scp bin/linux/sctplab bin/linux/quicbench user@vps:/opt/sctp-udp-lab/
```

## 2. Ports

| Port | Service | Purpose |
|---|---|---|
| UDP 9899 | `sctplab server` | SCTP over UDP, stock config |
| UDP 9890 | `sctplab server -rto-min 200 -min-cwnd 65536` | tuned SCTP (floor + RTO) |
| UDP 9891 / 9892 | fork binary, `SCTP_PACING=1` | pacing experiments (optional) |
| UDP 9798 | `quicbench server` | QUIC baseline |
| UDP 9797 | `sctplab bench-udp -role server` | raw-UDP capacity probes |
| TCP 9796 | `sctplab bench-tcp -role server` | kernel-TCP baseline |

All must be free before use (`ss -un` / `ss -ln`); open each with
`ufw allow <port>/<proto> comment 'sctp-udp-lab'`.

## 3. Start (one PID file each, low priority)

```bash
cd /opt/sctp-udp-lab
start() { local name=$1; shift; nohup nice -n 19 "$@" > "logs/$name.log" 2>&1 & echo $! > "run/$name.pid"; }
start sctplab   ./sctplab server -addr 0.0.0.0:9899 -rwnd 4194304
start quicbench ./quicbench server -addr 0.0.0.0:9798
start bench-udp ./sctplab bench-udp -role server -addr 0.0.0.0:9797
start bench-tcp ./sctplab bench-tcp -role server -addr 0.0.0.0:9796
sleep 1.5; ss -tulnp | grep -E ':(9899|9798|9797|9796)\b'   # must show only lab PIDs
```

## 4. Client matrix (Windows)

```bash
VPS=<host> bash scripts/run_vps.sh basics clean loss nat
```

## 5. Cleanup (verified)

```bash
cd /opt/sctp-udp-lab
for f in run/*.pid; do pid=$(cat "$f"); comm=$(ps -o comm= -p "$pid");
  case "$comm" in sctplab|quicbench|sctplab-fork) kill "$pid";; *) echo "SKIP $f ($comm)";; esac; done
for p in 9899/udp 9890/udp 9891/udp 9892/udp 9798/udp 9797/udp 9796/tcp; do ufw --force delete allow "$p"; done
diff <(sed -E 's/^\[ *[0-9]+\] //; s/  */ /g' ufw_before.txt | sort) <(ufw status numbered | sed -E 's/^\[ *[0-9]+\] //; s/  */ /g' | sort)
```

The run on 2026-12-19 ended with: 7 lab processes stopped by verified PID,
all lab ports closed, **ufw ruleset identical to the pre-test snapshot**,
production services active with unchanged PIDs, load 0.00, lab directory
removed.

## Kernel SCTP (not tested)

The VPS kernel ships SCTP as a module (`CONFIG_IP_SCTP=m`, `sctp.ko`), not
loaded; no userspace SCTP tools installed. Testing kernel SCTP with RFC 6951
UDP encapsulation would need `modprobe sctp` plus lksctp-tools — a separate,
explicitly approved change, not part of this stage.
