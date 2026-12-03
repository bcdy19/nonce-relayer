# Local workflow: make up → make e2e (three instances, one killed halfway) → make scenarios
COMPOSE      := docker compose
DATABASE_URL ?= postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable
RPC_URL      ?= http://127.0.0.1:8546

.PHONY: up relayer console view send check e2e scenarios load down clean test fmt-check \
	sepolia-signers sepolia-balances relayer-sepolia sepolia-load sepolia-fee-cap

up:
	$(COMPOSE) up -d --wait postgres anvil

ADDR     ?= 127.0.0.1:8100
INSTANCE ?= relayer-1
# One instance with the console at http://$(ADDR). Start more with another ADDR and INSTANCE,
# e.g. make relayer ADDR=127.0.0.1:8101 INSTANCE=relayer-2
relayer: console
	go run ./cmd/relayer -db '$(DATABASE_URL)' -rpc '$(RPC_URL)' -addr $(ADDR) -instance $(INSTANCE)

# Builds the console into web/dist (the relayer serves it).
console: web/node_modules
	cd web && npm run build

web/node_modules: web/package-lock.json
	cd web && npm ci
	touch web/node_modules

# Opens another run's database read-only in the console, e.g. make view DB=scenario_fee_spike
# (scenario databases are named scenario_<name>, the last load test is load_run).
DB ?= scenario_fee_spike
view: console
	go run ./cmd/relayer -workers=false -instance console -addr $(ADDR) -rpc '$(RPC_URL)' \
		-db 'postgres://relayer:relayer@127.0.0.1:54349/$(DB)?sslmode=disable'

N   ?= 100
API ?= http://127.0.0.1:8100
# Queue N transfers through the running instances and wait until they settle.
send:
	go run ./cmd/relayerctl send -n $(N) -api $(API)

# Database invariants and every signer's nonce against the chain.
check:
	go run ./cmd/relayerctl check -db '$(DATABASE_URL)' -rpc '$(RPC_URL)'

# Three instances, N transfers, one instance killed with SIGKILL halfway, then check.
e2e:
	N=$(N) ./scripts/e2e.sh

SCENARIO_OUT ?= docs/scenarios
# Break the chain on purpose while the relayer works; reports go to docs/scenarios.
# make scenarios runs all of them, make scenario-<name> one (fee-spike, dropped, reorg, external,
# rpc-faults, unfunded, refused).
scenarios:
	go run ./cmd/scenario -db '$(DATABASE_URL)' -rpc '$(RPC_URL)' -out '$(SCENARIO_OUT)' all

scenario-%:
	go run ./cmd/scenario -db '$(DATABASE_URL)' -rpc '$(RPC_URL)' -out '$(SCENARIO_OUT)' $*

SIGNERS  ?= 5
RATE     ?= 30
DURATION ?= 60s
LOAD_OUT ?= docs/load
# Three relayer processes, RATE requests/s for DURATION, relayer-2 killed at 20s and restarted at 40s.
# Throughput, latency percentiles and invariants go to docs/load/<signers>signers-<rate>rps.md.
load:
	go build -o bin/relayer ./cmd/relayer
	go run ./cmd/loadtest -db '$(DATABASE_URL)' -rpc '$(RPC_URL)' -signers $(SIGNERS) -rate $(RATE) -duration $(DURATION) -out '$(LOAD_OUT)'

down:
	$(COMPOSE) down

# Removes the relayer database and the chain state.
clean:
	$(COMPOSE) down -v

# The store tests need Postgres (make up starts it).
test:
	RELAYER_TEST_DATABASE_URL='$(DATABASE_URL)' go test ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

# --- Sepolia ---------------------------------------------------------------------------------
# Signer keys live in an encrypted keystore outside the repository. The password is read from
# KEYSTORE_PASSWORD only; set it in your own shell first:
#   read -r -s KEYSTORE_PASSWORD && export KEYSTORE_PASSWORD
SEPOLIA_RPC_URL      ?= https://ethereum-sepolia-rpc.publicnode.com
SEPOLIA_DATABASE_URL ?= postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer_sepolia?sslmode=disable
KEYSTORE_DIR         ?= $(HOME)/.nonce-relayer/sepolia-keystore
# Sepolia charges far more than 21000 gas for a transfer that creates an account, so the load run
# sends to an address that already exists.
SEPOLIA_SINK         ?= 0x000000000000000000000000000000000000dEaD
SEPOLIA_SIGNERS      ?= 3

# Creates the signer keys (prints addresses only). Fund each address with a little Sepolia ETH.
sepolia-signers:
	go run ./cmd/relayerctl new-signers -keystore '$(KEYSTORE_DIR)' -n $(SEPOLIA_SIGNERS)

sepolia-balances:
	go run ./cmd/relayerctl balances -keystore '$(KEYSTORE_DIR)' -rpc '$(SEPOLIA_RPC_URL)' -explorer https://sepolia.etherscan.io

# One relayer with the console on http://127.0.0.1:8100, against Sepolia.
relayer-sepolia: console
	$(COMPOSE) exec -T postgres createdb -U relayer nonce_relayer_sepolia 2>/dev/null || true
	go run ./cmd/relayer -keystore '$(KEYSTORE_DIR)' -rpc '$(SEPOLIA_RPC_URL)' -db '$(SEPOLIA_DATABASE_URL)' -instance sepolia-1 -poll 2s

# Three processes, 2 requests/s for 40s, relayer-2 killed at 15s and restarted at 30s; report in docs/sepolia.
sepolia-load:
	go build -o bin/relayer ./cmd/relayer
	go run ./cmd/loadtest -db '$(DATABASE_URL)' -rpc '$(SEPOLIA_RPC_URL)' -keystore '$(KEYSTORE_DIR)' -dbname sepolia_load \
		-rate 2 -duration 40s -kill-at 15s -restart-at 30s -lease-ttl 10s -poll 2s -to $(SEPOLIA_SINK) \
		-name sepolia-load -out docs/sepolia -explorer https://sepolia.etherscan.io

# A fee cap below the base fee blocks the replacements; lifting it lets them through.
sepolia-fee-cap:
	KEYSTORE_DIR='$(KEYSTORE_DIR)' SEPOLIA_RPC_URL='$(SEPOLIA_RPC_URL)' ./scripts/sepolia-fee-cap.sh
