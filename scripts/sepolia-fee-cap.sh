#!/usr/bin/env bash
# Shows on Sepolia what happens when the operator's fee cap is below what the chain asks for:
#   1. a relayer runs with -max-fee-gwei set to half the current base fee and sends 3 transfers;
#      they are priced out, and replacing them would break the cap, so it logs bump_capped and waits;
#   2. the relayer is restarted without the cap; it replaces the stuck transactions with higher fees
#      on the same nonces and they are mined.
# Needs make up, KEYSTORE_DIR with funded signers and KEYSTORE_PASSWORD in the environment.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${KEYSTORE_PASSWORD:?export KEYSTORE_PASSWORD first (read -r -s KEYSTORE_PASSWORD && export KEYSTORE_PASSWORD)}"
: "${KEYSTORE_DIR:?set KEYSTORE_DIR}"
RPC=${SEPOLIA_RPC_URL:-https://ethereum-sepolia-rpc.publicnode.com}
DBNAME=sepolia_fee_cap
DB="postgres://relayer:relayer@127.0.0.1:54349/$DBNAME?sslmode=disable"
API=http://127.0.0.1:8110
LOGS=sepolia-logs
mkdir -p bin "$LOGS"
go build -o bin/relayer ./cmd/relayer
go build -o bin/relayerctl ./cmd/relayerctl

docker compose exec -T postgres dropdb -U relayer --if-exists --force "$DBNAME"
docker compose exec -T postgres createdb -U relayer "$DBNAME"

pid=""
cleanup() { [ -n "$pid" ] && kill "$pid" 2>/dev/null; wait 2>/dev/null || true; }
trap cleanup EXIT

base=$(curl -s -XPOST "$RPC" -H 'content-type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"eth_getBlockByNumber","params":["latest",false]}' |
  python3 -c 'import sys,json; print(int(json.load(sys.stdin)["result"]["baseFeePerGas"],16))')
cap=$(python3 -c "print(f'{max(1, $base // 2) / 1e9:.12f}')")
echo ">>> base fee $base wei; starting a relayer capped at $cap gwei"

start() {
  ./bin/relayer -keystore "$KEYSTORE_DIR" -rpc "$RPC" -db "$DB" -addr "${API#http://}" -instance "$1" \
    -web "" -poll 2s -stuck-after 30s "${@:2}" >>"$LOGS/fee-cap.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 60); do curl -sf "$API/healthz" >/dev/null && return; sleep 1; done
  echo "relayer did not start; see $LOGS/fee-cap.log"; exit 1
}
count() { curl -s "$API/v1/overview" | python3 -c "import sys,json; d=json.load(sys.stdin); print(d['$1'].get('$2',0))"; }

start capped -max-fee-gwei "$cap"
for i in 1 2 3; do
  curl -s -XPOST "$API/v1/requests" -d "{\"idempotencyKey\":\"fee-cap-$(date +%s)-$i\",\"to\":\"0x000000000000000000000000000000000000dEaD\",\"value\":\"1\",\"gasLimit\":21000}" >/dev/null
done
echo ">>> 3 transfers queued; waiting for the relayer to hit the cap (up to 3 minutes)"
for _ in $(seq 1 180); do [ "$(count events bump_capped)" -gt 0 ] && break; sleep 1; done
echo ">>> bump_capped events: $(count events bump_capped); pending: $(count requests pending)"
sleep 15 # one more look: still nothing mined while capped
echo ">>> after 15 more seconds: confirmed $(count requests confirmed), pending $(count requests pending)"
kill "$pid"; wait "$pid" 2>/dev/null || true; pid=""

echo ">>> restarting without the cap"
start uncapped
for _ in $(seq 1 300); do
  [ "$(count requests confirmed)" -eq 3 ] && break
  sleep 2
done
echo ">>> confirmed $(count requests confirmed) of 3"
./bin/relayerctl txs -db "$DB" -explorer https://sepolia.etherscan.io
