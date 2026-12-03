// Package api is the relayer's HTTP interface: callers queue transactions and read their state.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/chain"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

type API struct {
	// ReadOnly refuses new requests and cancellations: the server only shows a database.
	ReadOnly bool
	// LeaseTTL tells which instances count as alive in the overview.
	LeaseTTL time.Duration

	st      *store.Store
	chain   chain.Client
	chainID uint64
	// estimateFrom is the account gas is estimated for. Any signer works: all are plain accounts.
	estimateFrom common.Address
	log          *slog.Logger
}

func New(st *store.Store, client chain.Client, chainID uint64, estimateFrom common.Address, log *slog.Logger) *API {
	return &API{st: st, chain: client, chainID: chainID, estimateFrom: estimateFrom, log: log, LeaseTTL: 10 * time.Second}
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/requests", a.readOnlyGuard(a.createRequest))
	mux.HandleFunc("GET /v1/requests/{id}", a.getRequest)
	mux.HandleFunc("POST /v1/requests/{id}/cancel", a.readOnlyGuard(a.cancelRequest))
	mux.HandleFunc("GET /v1/signers", a.listSigners)
	mux.HandleFunc("GET /healthz", a.health)
	a.consoleRoutes(mux)
}

type createBody struct {
	IdempotencyKey string `json:"idempotencyKey"`
	To             string `json:"to"`
	Value          string `json:"value"` // wei, decimal
	Data           string `json:"data"`  // 0x hex
	GasLimit       uint64 `json:"gasLimit"`
}

// createRequest queues a transaction. The same idempotency key with the same transaction returns the
// first request (200); with a different one it is refused (409). Without gasLimit the gas is estimated
// now, so a call that would revert is refused here, before it takes a nonce.
func (a *API) createRequest(w http.ResponseWriter, r *http.Request) {
	var body createBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if key := r.Header.Get("Idempotency-Key"); key != "" && body.IdempotencyKey == "" {
		body.IdempotencyKey = key
	}
	if body.IdempotencyKey == "" || len(body.IdempotencyKey) > 200 {
		writeError(w, http.StatusBadRequest, "idempotencyKey is required (at most 200 characters)")
		return
	}
	if !common.IsHexAddress(body.To) {
		writeError(w, http.StatusBadRequest, "to must be a 0x address")
		return
	}
	value := new(big.Int)
	if body.Value != "" {
		if _, ok := value.SetString(body.Value, 10); !ok || value.Sign() < 0 {
			writeError(w, http.StatusBadRequest, "value must be a non-negative decimal amount in wei")
			return
		}
	}
	var data []byte
	if body.Data != "" && body.Data != "0x" {
		var err error
		if data, err = hexutil.Decode(body.Data); err != nil {
			writeError(w, http.StatusBadRequest, "data must be 0x-prefixed hex")
			return
		}
	}
	to := common.HexToAddress(body.To)
	// The node's estimate is the floor, not a fixed 21000: chains change what a transfer costs (Sepolia
	// charges far more for one that creates an account, and less for a call that moves no ETH).
	gas := body.GasLimit
	est, estErr := a.chain.EstimateGas(r.Context(), ethereum.CallMsg{From: a.estimateFrom, To: &to, Value: value, Data: data})
	switch {
	case gas == 0 && estErr != nil:
		writeError(w, http.StatusUnprocessableEntity, "gas estimation failed: "+estErr.Error())
		return
	case gas == 0:
		gas = est + est/5 // 20% headroom: state can change between estimation and execution
	case estErr == nil && gas < est:
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("gasLimit %d is below the estimate %d", gas, est))
		return
	}
	// A caller that sets gasLimit for a call the node cannot estimate (it would revert now) is trusted.

	id, created, err := a.st.InsertRequest(r.Context(), store.NewRequest{IdempotencyKey: body.IdempotencyKey, To: to, Value: value, Data: data, GasLimit: gas})
	if errors.Is(err, store.ErrIdempotencyConflict) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	req, err := a.st.GetRequest(r.Context(), id)
	if err != nil {
		a.fail(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusAccepted
	}
	writeJSON(w, code, view(req))
}

func (a *API) getRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a number")
		return
	}
	req, err := a.st.GetRequest(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such request")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view(req))
}

// cancelRequest cancels a queued request at once (200, status cancelled). A pending one already holds
// a nonce, so its transaction is replaced with a 0-ETH fill; whichever is mined decides whether it
// ends cancelled or confirmed (202, cancelRequested true).
func (a *API) cancelRequest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a number")
		return
	}
	switch err := a.st.CancelRequest(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such request")
		return
	case errors.Is(err, store.ErrNotCancellable):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		a.fail(w, err)
		return
	}
	req, err := a.st.GetRequest(r.Context(), id)
	if err != nil {
		a.fail(w, err)
		return
	}
	code := http.StatusOK
	if req.Status == "pending" {
		code = http.StatusAccepted
	}
	writeJSON(w, code, view(req))
}

type signerView struct {
	store.SignerView
	// ChainNonce is the account nonce at the head; nextNonce − chainNonce nonces are in flight.
	ChainNonce *uint64 `json:"chainNonce"`
	Balance    *string `json:"balance"`
}

func (a *API) listSigners(w http.ResponseWriter, r *http.Request) {
	signers, err := a.st.Signers(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]signerView, len(signers))
	var wg sync.WaitGroup
	for i, s := range signers {
		out[i].SignerView = s
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n, err := a.chain.NonceAt(r.Context(), s.Address, nil); err == nil {
				out[i].ChainNonce = &n
			}
			if b, err := a.chain.BalanceAt(r.Context(), s.Address, nil); err == nil {
				v := b.String()
				out[i].Balance = &v
			}
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"signers": out})
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	status := map[string]any{"chainId": a.chainID}
	code := http.StatusOK
	if head, err := a.chain.BlockNumber(r.Context()); err != nil {
		status["rpc"], code = err.Error(), http.StatusServiceUnavailable
	} else {
		status["head"] = head
	}
	if err := a.st.Ping(r.Context()); err != nil {
		status["db"], code = err.Error(), http.StatusServiceUnavailable
	}
	writeJSON(w, code, status)
}

type requestView struct {
	ID              int64         `json:"id"`
	IdempotencyKey  string        `json:"idempotencyKey"`
	Status          string        `json:"status"`
	To              string        `json:"to"`
	Value           string        `json:"value"`
	Data            string        `json:"data"`
	GasLimit        uint64        `json:"gasLimit"`
	Signer          *string       `json:"signer"`
	Nonce           *uint64       `json:"nonce"`
	TxHash          *string       `json:"txHash"`
	Attempts        []attemptView `json:"attempts"`
	Error           string        `json:"error,omitempty"`
	CancelRequested bool          `json:"cancelRequested"`
	CreatedAt       time.Time     `json:"createdAt"`
	UpdatedAt       time.Time     `json:"updatedAt"`
}

type attemptView struct {
	TxHash     string     `json:"txHash"`
	Kind       string     `json:"kind"`
	MaxFee     string     `json:"maxFeePerGas"`
	Tip        string     `json:"maxPriorityFeePerGas"`
	Broadcasts int        `json:"broadcasts"`
	LastSentAt *time.Time `json:"lastSentAt"`
	LastResult string     `json:"lastResult,omitempty"`
	LastError  string     `json:"lastError,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

func viewAttempt(a store.Attempt) attemptView {
	return attemptView{TxHash: a.Hash.Hex(), Kind: a.Kind, MaxFee: a.MaxFee.String(), Tip: a.Tip.String(),
		Broadcasts: a.Broadcasts, LastSentAt: a.LastSentAt, LastResult: a.LastResult, LastError: a.LastError, CreatedAt: a.CreatedAt}
}

// view shapes a request for callers. txHash is the mined transaction once there is one, before that
// the newest attempt: the hash a caller should watch can change while a stuck transaction is replaced.
func view(r *store.Request) requestView {
	v := requestView{ID: r.ID, IdempotencyKey: r.Key, Status: r.Status, To: r.To.Hex(), Value: r.Value.String(),
		Data: hexutil.Encode(r.Data), GasLimit: r.GasLimit, Nonce: r.Nonce, Error: r.Error, CancelRequested: r.CancelRequested,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Attempts: []attemptView{}}
	if r.Signer != nil {
		s := r.Signer.Hex()
		v.Signer = &s
	}
	for _, a := range r.Attempts {
		v.Attempts = append(v.Attempts, viewAttempt(a))
	}
	switch {
	case r.MinedHash != nil:
		h := r.MinedHash.Hex()
		v.TxHash = &h
	case len(v.Attempts) > 0:
		h := v.Attempts[len(v.Attempts)-1].TxHash
		v.TxHash = &h
	}
	return v
}

func (a *API) fail(w http.ResponseWriter, err error) {
	a.log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
