package signer

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// Keystore signs with a key from an encrypted keystore directory (the go-ethereum / geth format).
// The key is decrypted once at start and never leaves the keystore.
type Keystore struct {
	ks      *keystore.KeyStore
	acc     accounts.Account
	chainID *big.Int
}

func (k *Keystore) Address() common.Address { return k.acc.Address }

func (k *Keystore) Sign(_ context.Context, tx *types.Transaction) (*types.Transaction, error) {
	return k.ks.SignTx(k.acc, tx, k.chainID)
}

func open(dir string) *keystore.KeyStore {
	return keystore.NewKeyStore(dir, keystore.StandardScryptN, keystore.StandardScryptP)
}

// OpenKeystore unlocks every account in dir with the password, in creation order.
func OpenKeystore(dir, password string, chainID *big.Int) ([]*Keystore, error) {
	if password == "" {
		return nil, errors.New("keystore password is empty (export KEYSTORE_PASSWORD)")
	}
	ks := open(dir)
	accs := ks.Accounts()
	if len(accs) == 0 {
		return nil, fmt.Errorf("no accounts in %s", dir)
	}
	out := make([]*Keystore, len(accs))
	for i, acc := range accs {
		if err := ks.Unlock(acc, password); err != nil {
			// The error says only that the password did not decrypt the key.
			return nil, fmt.Errorf("unlock %s: %w", acc.Address.Hex(), err)
		}
		out[i] = &Keystore{ks: ks, acc: acc, chainID: chainID}
	}
	return out, nil
}

// KeystoreAddresses lists the accounts in dir without decrypting anything.
func KeystoreAddresses(dir string) []common.Address {
	accs := open(dir).Accounts()
	out := make([]common.Address, len(accs))
	for i, a := range accs {
		out[i] = a.Address
	}
	return out
}

// CreateKeys adds new random accounts to dir until it holds n, encrypted with the password, and
// returns all of their addresses.
func CreateKeys(dir, password string, n int) ([]common.Address, error) {
	if len(password) < 8 {
		return nil, errors.New("use a keystore password of at least 8 characters (export KEYSTORE_PASSWORD)")
	}
	ks := open(dir)
	for len(ks.Accounts()) < n {
		if _, err := ks.NewAccount(password); err != nil {
			return nil, err
		}
	}
	return KeystoreAddresses(dir), nil
}
