#!/usr/bin/env bash
# WAN test matrix against a VPS running the lab servers (docs/vps-runbook.md).
#
# Usage: VPS=<host> bash scripts/run_vps.sh [basics] [clean] [loss] [nat]
#
# Hygiene protocol (see experiments/README.md erratum):
#  - every emulated run gets its own local link-emu port (and PID), killed after;
#  - every SCTP download run must carry sender-cwnd telemetry (cwnd_avg) or it
#    is flagged INVALID (a stale server binary never emits it).
set -uo pipefail
cd "$(dirname "$0")/.."
VPS=${VPS:?set VPS=<host>}
BIN=bin
R=${R:-results/vps.jsonl}
LOG=results/vps_run.log
mkdir -p results
: >> "$LOG"
EMU_PORT=${EMU_PORT:-11098}
EMU_PID=""

ts() { date +%H:%M:%S; }
note() { echo "[$(ts)] $*" | tee -a "$LOG"; }

# run <label> <cmd...>   label prefix "DOWN" = sctp download, telemetry required
run() {
  local label=$1; shift
  local sentinel=0
  case "$label" in DOWN:*) sentinel=1; label=${label#DOWN:};; esac
  note "== $label"
  local out rc
  out=$("$@" 2>&1); rc=$?
  echo "$out" | tee -a "$LOG"
  [ $rc -ne 0 ] && note "!! FAILED (rc=$rc): $label"
  if [ $sentinel -eq 1 ] && ! echo "$out" | grep -q "cwnd_avg"; then
    note "!! NO TELEMETRY SENTINEL - run INVALID: $label"
  fi
  sleep 1
}

C() { "$BIN/sctplab.exe" client "$@"; }
Q() { "$BIN/quicbench.exe" client "$@"; }

# emu_start <loss> <target-port>: client-side loss emulation to $VPS:<port>
emu_start() {
  EMU_PORT=$((EMU_PORT + 1))
  "$BIN/sctplab.exe" link-emu -listen "127.0.0.1:$EMU_PORT" -target "$VPS:$2" -loss "$1" > /dev/null 2>&1 &
  EMU_PID=$!
  sleep 1
  EMU_ADDR="127.0.0.1:$EMU_PORT"
  note "link-emu loss=$1 -> $VPS:$2 via $EMU_ADDR (pid $EMU_PID)"
}
emu_stop() { [ -n "$EMU_PID" ] && kill "$EMU_PID" 2>/dev/null; EMU_PID=""; sleep 0.5; }

want() { local p; for p in "$@"; do [ "$p" = "$1" ] 2>/dev/null && return 0; done; return 1; }

PHASES=${*:-"basics clean loss nat"}
for PH in $PHASES; do
  note "######## phase: $PH"
  case "$PH" in
  basics)
    run "connect"              C -server "$VPS:9899" -mode connect -out "$R" -label wan
    run "latency-sctp"         C -server "$VPS:9899" -mode latency -rate 50 -duration 20s -out "$R" -label wan
    run "latency-quic"         Q -server "$VPS:9798" -mode latency -rate 50 -duration 20s -out "$R" -label wan
    ;;
  clean)
    run "DOWN:sctp-clean-down-1"  C -server "$VPS:9899" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "DOWN:sctp-clean-down-2"  C -server "$VPS:9899" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "sctp-clean-up"           C -server "$VPS:9899" -mode throughput -dir up   -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "quic-clean-down-1"       Q -server "$VPS:9798" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "quic-clean-down-2"       Q -server "$VPS:9798" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "quic-clean-up"           Q -server "$VPS:9798" -mode throughput -dir up   -msgsize 16384 -duration 10s -out "$R" -label wan-clean
    run "tcp-clean-down"          "$BIN/sctplab.exe" bench-tcp -role client -server "$VPS:9796" -dir down -duration 10s -out "$R" -label wan-clean
    run "tcp-clean-up"            "$BIN/sctplab.exe" bench-tcp -role client -server "$VPS:9796" -dir up   -duration 10s -out "$R" -label wan-clean
    run "udp-rate3000-down"       "$BIN/sctplab.exe" bench-udp -role client -server "$VPS:9797" -dir down -duration 10s -rate 3000 -out "$R" -label wan
    run "DOWN:sctp-clean-tp-ping" C -server "$VPS:9899" -mode throughput-ping -dir down -msgsize 16384 -rate 50 -duration 10s -out "$R" -label wan
    ;;
  loss)
    for i in 1 2 3; do
      emu_start 0.01 9899
      run "DOWN:sctp-stock-l1-$i" C -server "$EMU_ADDR" -mode throughput -dir down -msgsize 16384 -duration 15s -out "$R" -label wan-loss1
      emu_stop
    done
    for i in 1 2 3; do
      emu_start 0.05 9899
      run "DOWN:sctp-stock-l5-$i" C -server "$EMU_ADDR" -mode throughput -dir down -msgsize 16384 -duration 15s -out "$R" -label wan-loss5
      emu_stop
    done
    for i in 1 2 3; do
      emu_start 0.05 9890
      run "DOWN:sctp-tuned-l5-$i" C -server "$EMU_ADDR" -mode throughput -dir down -msgsize 16384 -duration 15s -out "$R" -label wan-loss5-tuned
      emu_stop
    done
    emu_start 0.05 9899
    run "sctp-stock-up-l5" C -server "$EMU_ADDR" -mode throughput -dir up -msgsize 16384 -duration 10s -out "$R" -label wan-loss5-up
    emu_stop
    emu_start 0.05 9899
    run "sctp-tuned-up-l5" C -server "$EMU_ADDR" -mode throughput -dir up -msgsize 16384 -duration 10s -rto-min 200 -min-cwnd 65536 -out "$R" -label wan-loss5-up-tuned
    emu_stop
    emu_start 0.01 9798
    run "quic-l1-down" Q -server "$EMU_ADDR" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-loss1
    emu_stop
    emu_start 0.05 9798
    run "quic-l5-down" Q -server "$EMU_ADDR" -mode throughput -dir down -msgsize 16384 -duration 10s -out "$R" -label wan-loss5
    emu_stop
    ;;
  nat)
    run "nat-active-ka25"  C -server "$VPS:9899" -mode soak -rate 1 -keepalive 25s -duration 180s -out "$R" -label wan-nat-active-ka25
    run "nat-quiet-ka25"   C -server "$VPS:9899" -mode soak -rate 0 -keepalive 25s -duration 180s -out "$R" -label wan-nat-quiet-ka25
    run "nat-quiet-ka90"   C -server "$VPS:9899" -mode soak -rate 0 -keepalive 90s -duration 240s -out "$R" -label wan-nat-quiet-ka90
    ;;
  esac
done
note "phases done: $PHASES -> $R"
