#!/usr/bin/env bash
# CC tuning matrix for the pion/sctp loss-collapse analysis.
# Variants x loss levels; results: results/loss-tuning.jsonl
set -uo pipefail
cd "$(dirname "$0")/.."

BIN=bin/sctplab.exe
mkdir -p results

R=results/loss-tuning.jsonl
: > "$R"

SRV=127.0.0.1:9899
EMU=127.0.0.1:9898
DUR=10s

cleanup() {
  taskkill //F //IM sctplab.exe > /dev/null 2>&1
}
trap cleanup EXIT

# run_variant NAME "server-flags..." "client-flags..." LOSS
run_variant() {
  local NAME="$1" SFLAGS="$2" CFLAGS="$3" LOSS="$4"
  cleanup; sleep 0.3
  # shellcheck disable=SC2086
  $BIN server -addr "$SRV" $SFLAGS > results/tune-server.log 2>&1 &
  sleep 0.7
  if [ "$LOSS" != "none" ]; then
    # shellcheck disable=SC2086
    $BIN link-emu -listen "$EMU" -target "$SRV" -loss "$LOSS" -delay 10ms -jitter 2ms > /dev/null 2>&1 &
    sleep 0.7
  else
    EMU=$SRV
  fi
  local LBL="$NAME"
  [ "$LOSS" != "none" ] && LBL="$NAME-l$LOSS"
  # shellcheck disable=SC2086
  $BIN client -server "$EMU" -mode throughput -dir down -msgsize 16384 -duration "$DUR" -out "$R" -label "$LBL" $CFLAGS \
    || echo "!! FAILED: $NAME @ $LOSS"
  if [ "$LOSS" = "none" ]; then EMU=127.0.0.1:9898; fi
}

echo "== base (pion defaults, MTU 1200) =="
run_variant base "" "" 0.01
run_variant base "" "" 0.05

echo "== rto200 only (MTU 1200) =="
run_variant rto200 "-rto-min 200" "-rto-min 200" 0.05

echo "== rto200+ca (MTU 1200) =="
run_variant ca "-rto-min 200 -ca-step 16384 -min-cwnd 65536 -fast-rtx-wnd 16384" \
               "-rto-min 200 -ca-step 16384 -min-cwnd 65536 -fast-rtx-wnd 16384" 0.05

echo "== mtu4000 =="
run_variant mtu4000 "-mtu 4000" "-mtu 4000" 0.01
run_variant mtu4000 "-mtu 4000" "-mtu 4000" 0.05

echo "== mtu4000+full =="
run_variant mtu4000-full "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" \
                          "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" 0.01
run_variant mtu4000-full "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" \
                          "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" 0.05

echo "== mtu8000+full =="
run_variant mtu8000-full "-mtu 8000 -rto-min 200 -ca-step 131072 -min-cwnd 524288 -fast-rtx-wnd 131072" \
                          "-mtu 8000 -rto-min 200 -ca-step 131072 -min-cwnd 524288 -fast-rtx-wnd 131072" 0.01
run_variant mtu8000-full "-mtu 8000 -rto-min 200 -ca-step 131072 -min-cwnd 524288 -fast-rtx-wnd 131072" \
                          "-mtu 8000 -rto-min 200 -ca-step 131072 -min-cwnd 524288 -fast-rtx-wnd 131072" 0.05

echo "== clean-channel sanity (mtu4000-full) =="
run_variant mtu4000-full-clean "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" \
                               "-mtu 4000 -rto-min 200 -ca-step 65536 -min-cwnd 262144 -fast-rtx-wnd 65536" none

echo "== report =="
$BIN report -in "$R" -out results/RESULTS_TUNING.md
echo "Done: results/RESULTS_TUNING.md"
