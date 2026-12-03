// Package chain is the part of an Ethereum node the relayer talks to, and how it reads the node's
// answer to a broadcast.
package chain

import (
	"context"
	"errors"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
)

// Client is satisfied by *ethclient.Client and by the in-process simulated backend used in tests.
type Client interface {
	ChainID(ctx context.Context) (*big.Int, error)
	BlockNumber(ctx context.Context) (uint64, error)
	HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error)
	NonceAt(ctx context.Context, account common.Address, block *big.Int) (uint64, error)
	BalanceAt(ctx context.Context, account common.Address, block *big.Int) (*big.Int, error)
	PendingNonceAt(ctx context.Context, account common.Address) (uint64, error)
	SuggestGasTipCap(ctx context.Context) (*big.Int, error)
	EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error)
	SendTransaction(ctx context.Context, tx *types.Transaction) error
	TransactionReceipt(ctx context.Context, hash common.Hash) (*types.Receipt, error)
	TransactionByHash(ctx context.Context, hash common.Hash) (tx *types.Transaction, isPending bool, err error)
}

// SendResult is what a broadcast told us about the transaction.
type SendResult int

const (
	// Accepted: the node took the transaction into its pool.
	Accepted SendResult = iota
	// AlreadyKnown: the node already has this exact transaction. As good as Accepted; it happens when
	// an earlier send went through but its response was lost.
	AlreadyKnown
	// NonceTooLow: the account's nonce has moved past this one. Either one of our attempts for the
	// nonce is already mined, or something else used it; the receipts decide which.
	NonceTooLow
	// Underpriced: another transaction with the same nonce is in the pool and this one does not
	// raise both fees enough to replace it.
	Underpriced
	// FeeTooLow: the node will not take the transaction at this price at all (fee cap below the
	// base fee, tip below the pool minimum). A higher-fee version of it would be accepted.
	FeeTooLow
	// Rejected: the node refused it for good (insufficient funds, gas limit too low or above the
	// block's). Sending the same bytes again will not help.
	Rejected
	// Unknown: no answer from the node (timeout, connection reset). The transaction may or may not
	// have arrived; sending the same signed bytes again is always safe.
	Unknown
)

func (r SendResult) String() string {
	return [...]string{"accepted", "already_known", "nonce_too_low", "underpriced", "fee_too_low", "rejected", "unknown"}[r]
}

// Classify reads the error from SendTransaction. The messages differ between clients (geth, Anvil,
// Besu), so each case lists the variants seen in their source.
func Classify(err error) SendResult {
	if err == nil {
		return Accepted
	}
	msg := strings.ToLower(err.Error())
	switch {
	case containsAny(msg, "already known", "already imported", "known transaction", "already in the mempool"):
		return AlreadyKnown
	case containsAny(msg, "nonce too low", "nonce_too_low"):
		return NonceTooLow
	case containsAny(msg, "replacement transaction underpriced", "replacement_underpriced"):
		return Underpriced
	case containsAny(msg, "transaction underpriced", "fee cap less than block base fee", "max fee per gas less than block base fee",
		"gas price too low", "gas_price_below_minimum", "fee per gas less than"):
		return FeeTooLow
	}
	// A JSON-RPC error object means the node answered and said no. Anything else is transport.
	var rpcErr rpc.Error
	if errors.As(err, &rpcErr) {
		return Rejected
	}
	var httpErr rpc.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode < 500 {
		return Rejected
	}
	if containsAny(msg, "insufficient funds", "exceeds block gas limit", "intrinsic gas too low") {
		return Rejected
	}
	return Unknown
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
