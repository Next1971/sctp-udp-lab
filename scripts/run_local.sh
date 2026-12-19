#!/usr/bin/env bash
# Full local SCTP over UDP test matrix (loopback).
# Duration ~5-6 minutes. Results: results/local.jsonl + results/RESULTS.md
set -uo pipefail
cd "$(dirname "$0")/.."

BIN=bin
mkdir -p "$BIN" results
echo "== build =="
go build -o "$BIN/sctplab.exe" ./cmd/sctplab || exit 1
go build -o "$BIN/quicbench.exe" ./cmd/quicbench || exit 1

R=results/local.jsonl
: > "$R"

SRV=127.0.0.1:9899
QUIC=127.0.0.1:9798
UDPB=127.0.0.1:9797
TCPB=127.0.0.1:9796

echo "== starting servers =="
"$BIN/sctplab.exe" server -addr "$SRV" > results/server.log 2>&1 &
"$BIN/quicbench.exe" server -addr "$QUIC" > results/quic.log 2>&1 &
"$BIN/sctplab.exe" bench-udp -role server -addr "$UDPB" > results/bench-udp.log 2>&1 &
"$BIN/sctplab.exe" bench-tcp -role server -addr "$TCPB" > results/bench-tcp.log 2>&1 &
sleep 1

cleanup() {
  echo ""
  echo "== stopping processes =="
  taskkill //F //IM sctplab.exe > /dev/null 2>&1
  taskkill //F //IM quicbench.exe > /dev/null 2>&1
}
trap cleanup EXIT

C() { "$BIN/sctplab.exe" client -server "$SRV" "$@"; }
Q() { "$BIN/quicbench.exe" client -server "$QUIC" "$@"; }
RUN() { "$@" || echo "!! FAILED: $*"; }

echo "== 1. connect =="
RUN C -mode connect -out "$R"

echo "== 2. throughput (clean link) =="
for M in 1024 16384 65536; do
  RUN C -mode throughput -dir down -msgsize "$M" -duration 8s -out "$R" -label "msg$M"
done
RUN C -mode throughput -dir down -msgsize 16384 -streams 4 -duration 8s -out "$R" -label streams4
RUN C -mode throughput -dir up -msgsize 16384 -duration 8s -out "$R" -label up
RUN Q -mode throughput -dir down -msgsize 16384 -duration 8s -out "$R" -label clean
RUN Q -mode throughput -dir up -msgsize 16384 -duration 8s -out "$R" -label clean-up
RUN "$BIN/sctplab.exe" bench-udp -role client -server "$UDPB" -dir down -duration 8s -out "$R" -label blast
RUN "$BIN/sctplab.exe" bench-udp -role client -server "$UDPB" -dir down -duration 8s -rate 3000 -out "$R" -label rate3000
RUN "$BIN/sctplab.exe" bench-tcp -role client -server "$TCPB" -dir down -duration 8s -out "$R" -label clean

echo "== 3. latency (idle) =="
RUN C -mode latency -rate 50 -duration 8s -out "$R" -label idle
RUN Q -mode latency -rate 50 -duration 8s -out "$R" -label idle

echo "== 4. RTT under load (multistreaming) =="
RUN C -mode throughput-ping -dir down -msgsize 16384 -rate 50 -duration 8s -out "$R" -label tp-ping

echo "== 5. loss matrix (link-emu: +10ms, jitter 2ms) =="
for LOSS in 0.01 0.05 0.10; do
  # SCTP over UDP
  "$BIN/sctplab.exe" link-emu -listen 127.0.0.1:9898 -target "$SRV" -loss "$LOSS" -delay 10ms -jitter 2ms > /dev/null 2>&1 &
  E1=$!
  sleep 1
  RUN "$BIN/sctplab.exe" client -server 127.0.0.1:9898 -mode throughput -dir down -msgsize 16384 -duration 8s -out "$R" -label "loss$LOSS"
  kill $E1 2>/dev/null
  # message-size impact (5% loss, 1KB instead of 16KB)
  if [ "$LOSS" = "0.05" ]; then
    "$BIN/sctplab.exe" link-emu -listen 127.0.0.1:9898 -target "$SRV" -loss "$LOSS" -delay 10ms -jitter 2ms > /dev/null 2>&1 &
    E1=$!
    sleep 1
    RUN "$BIN/sctplab.exe" client -server 127.0.0.1:9898 -mode throughput -dir down -msgsize 1024 -duration 8s -out "$R" -label "loss$LOSS-msg1024"
    kill $E1 2>/dev/null
  fi
  # QUIC (explicit -server through the emu: the Q() helper hardcodes the
  # direct server address, which silently bypassed the emulator before)
  "$BIN/sctplab.exe" link-emu -listen 127.0.0.1:9795 -target "$QUIC" -loss "$LOSS" -delay 10ms -jitter 2ms > /dev/null 2>&1 &
  E2=$!
  sleep 1
  RUN "$BIN/quicbench.exe" client -server 127.0.0.1:9795 -mode throughput -dir down -msgsize 16384 -duration 8s -out "$R" -label "loss$LOSS"
  kill $E2 2>/dev/null
  # raw UDP
  "$BIN/sctplab.exe" link-emu -listen 127.0.0.1:9794 -target "$UDPB" -loss "$LOSS" -delay 10ms -jitter 2ms > /dev/null 2>&1 &
  E3=$!
  sleep 1
  RUN "$BIN/sctplab.exe" bench-udp -role client -server 127.0.0.1:9794 -dir down -duration 8s -rate 3000 -out "$R" -label "loss$LOSS"
  kill $E3 2>/dev/null
done

echo "== 6. NAT traversal =="
NAT=127.0.0.1:9897
CTL=127.0.0.1:9896
"$BIN/sctplab.exe" nat-sim -listen "$NAT" -target "$SRV" -expiry 15s -ctl "$CTL" > results/nat-sim.log 2>&1 &
NATPID=$!
sleep 1
# 6a. active traffic + keepalive < expiry -> no breaks
RUN "$BIN/sctplab.exe" client -server "$NAT" -mode soak -rate 2 -keepalive 5s -duration 40s -out "$R" -label nat-ka5s-r2
# 6b. forced mapping drop mid-session -> must reconnect
( RUN "$BIN/sctplab.exe" client -server "$NAT" -mode soak -rate 2 -keepalive 5s -duration 35s -out "$R" -label nat-drop-reconnect > /dev/null 2>&1 ) &
SOPID=$!
sleep 12
"$BIN/sctplab.exe" natctl -addr "$CTL" -cmd drop
wait $SOPID
# 6c. quiet mode: mapping held by keepalive only (5s < expiry 15s)
RUN "$BIN/sctplab.exe" client -server "$NAT" -mode soak -rate 0 -keepalive 5s -duration 40s -out "$R" -label nat-quiet-ka5s
# 6d. keepalive > expiry -> break, then reconnect
RUN "$BIN/sctplab.exe" client -server "$NAT" -mode soak -rate 0 -keepalive 30s -duration 40s -out "$R" -label nat-quiet-ka30s-gt-expiry15s
kill $NATPID 2>/dev/null

echo "== 7. report =="
"$BIN/sctplab.exe" report -in "$R" -out results/RESULTS.md
echo ""
echo "Done: results/RESULTS.md"
