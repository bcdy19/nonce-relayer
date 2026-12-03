// Package signer signs transactions for the relayer's wallets. The relayer only sees this interface,
// so a remote signer (KMS, HSM, custody service) can take the place of the local key.
package signer

import (
	"context"
	"crypto/ecdsa"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

type Signer interface {
	Address() common.Address
	Sign(ctx context.Context, tx *types.Transaction) (*types.Transaction, error)
}

// Local signs with a private key held in memory.
type Local struct {
	key    *ecdsa.PrivateKey
	addr   common.Address
	signer types.Signer
}

func NewLocal(key *ecdsa.PrivateKey, chainID *big.Int) *Local {
	return &Local{key: key, addr: crypto.PubkeyToAddress(key.PublicKey), signer: types.LatestSignerForChainID(chainID)}
}

func (l *Local) Address() common.Address { return l.addr }

func (l *Local) Sign(_ context.Context, tx *types.Transaction) (*types.Transaction, error) {
	return types.SignTx(tx, l.signer, l.key)
}

// DevKey derives a key for the local chain from a public label: keccak256("nonce-relayer/local/<label>").
// Anyone can recompute it, so it must never hold anything outside a local test chain.
func DevKey(label string) *ecdsa.PrivateKey {
	key, err := crypto.ToECDSA(crypto.Keccak256([]byte("nonce-relayer/local/" + label)))
	if err != nil {
		panic(err) // a keccak output is a valid key with overwhelming probability
	}
	return key
}
