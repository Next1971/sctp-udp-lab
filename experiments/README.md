# Experiments

## tlr-burst.patch

Local pion/sctp fork used to test whether the TLR (Tail Loss Recovery) burst
budget was the binding constraint under packet loss.

**Result: it was not.** With the burst cap lifted 64x (256/128 MTU vs 4/2 MTU),
throughput at MTU 1200 and 4000 was identical to stock (20.0 vs 19.6 Mbps @5%
loss; 69.7 vs 69.7 Mbps @5% with MTU 4000 tuning). The loss collapse is driven
by cwnd dynamics (resets + MTU-sized regrowth steps), not by the TLR limiter.

## Reproduce

```bash
cp -r "$(go env GOMODCACHE)/github.com/pion/sctp@v1.12.3" experiments/pion-sctp-tlr
chmod -R u+w experiments/pion-sctp-tlr
cd experiments/pion-sctp-tlr && git init && git apply ../tlr-burst.patch && cd ../..
go mod edit -replace github.com/pion/sctp=./experiments/pion-sctp-tlr
go build ./...          # fork build
# ... run scripts/run_tuning.sh variants ...
go mod edit -dropreplace github.com/pion/sctp   # restore stock
```

The full fork copy is not committed (see .gitignore); only the patch is.
