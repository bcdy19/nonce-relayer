#!/usr/bin/env bash
# Runs three relayer instances against the local Anvil chain, sends transfers through all of them,
# kills one instance with SIGKILL halfway, and checks that every nonce was used exactly once.
# Needs `make up` first. Uses its own database (e2e_run, recreated each time) so a restarted Anvil
# never meets nonce counters left over from an earlier chain. Logs go to ./e2e-logs.
set -euo pipefail
cd "$(dirname "$0")/.."

N=${N:-300}
LOGS=e2e-logs
mkdir -p bin "$LOGS"
go build -o bin/relayer ./cmd/relayer
go build -o bin/relayerctl ./cmd/relayerctl
DB="postgres://relayer:relayer@127.0.0.1:54349/e2e_run?sslmode=disable"
docker compose exec -T postgres dropdb -U relayer --if-exists --force e2e_run
docker compose exec -T postgres createdb -U relayer e2e_run

pids=()
cleanup() { for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done; wait 2>/dev/null || true; }
trap cleanup EXIT

for i in 1 2 3; do
  ./bin/relayer -db "$DB" -instance "relayer-$i" -addr "127.0.0.1:810$((i - 1))" -lease-ttl 6s >"$LOGS/relayer-$i.log" 2>&1 &
  pids+=($!)
done
for port in 8100 8101 8102; do
  for _ in $(seq 1 50); do curl -sf "http://127.0.0.1:$port/healthz" >/dev/null && break; sleep 0.2; done
done
sleep 3 # one lease round so the signers are spread over the three instances

( sleep 4; kill -9 "${pids[1]}"; echo ">>> relayer-2 killed with SIGKILL" ) &
killer=$!
./bin/relayerctl send -n "$N" -api http://127.0.0.1:8100,http://127.0.0.1:8102
wait "$killer"
./bin/relayerctl check -db "$DB"
