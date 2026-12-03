package chain

import (
	"context"
	"errors"
	"testing"
)

type rpcError struct{ msg string }

func (e rpcError) Error() string  { return e.msg }
func (e rpcError) ErrorCode() int { return -32000 }

func TestClassify(t *testing.T) {
	cases := []struct {
		err  error
		want SendResult
	}{
		{nil, Accepted},
		{rpcError{"already known"}, AlreadyKnown},                          // geth
		{rpcError{"transaction already imported"}, AlreadyKnown},           // anvil
		{rpcError{"Known transaction"}, AlreadyKnown},                      // besu
		{rpcError{"nonce too low: next nonce 5, tx nonce 3"}, NonceTooLow}, // geth
		{rpcError{"NONCE_TOO_LOW"}, NonceTooLow},                           // besu
		{rpcError{"replacement transaction underpriced"}, Underpriced},
		{rpcError{"REPLACEMENT_UNDERPRICED"}, Underpriced},
		{rpcError{"transaction underpriced: tip needed 1, tip permitted 0"}, FeeTooLow},
		{rpcError{"max fee per gas less than block base fee"}, FeeTooLow},
		{rpcError{"insufficient funds for gas * price + value"}, Rejected},
		{rpcError{"intrinsic gas too low"}, Rejected},
		{errors.New("insufficient funds for gas * price + value"), Rejected}, // in-process backend, no RPC wrapper
		{context.DeadlineExceeded, Unknown},
		{errors.New("dial tcp 127.0.0.1:8545: connect: connection refused"), Unknown},
	}
	for _, c := range cases {
		if got := Classify(c.err); got != c.want {
			t.Errorf("Classify(%v) = %s, want %s", c.err, got, c.want)
		}
	}
}
