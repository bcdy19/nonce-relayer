package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/bcdy19/nonce-relayer/internal/testenv"
)

func TestMigrateTwiceAndConcurrently(t *testing.T) {
	url := testenv.SchemaURL(t)
	ctx := context.Background()

	// Three instances starting at the same moment all migrate the same schema.
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := store.Open(ctx, url)
			if err != nil {
				errs[i] = err
				return
			}
			defer s.Close()
			errs[i] = s.Migrate(ctx)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	s := testenv.OpenStoreAt(t, url)
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestBindChain(t *testing.T) {
	s := testenv.OpenStore(t)
	ctx := context.Background()
	if err := s.BindChain(ctx, 31337); err != nil {
		t.Fatal(err)
	}
	if err := s.BindChain(ctx, 31337); err != nil {
		t.Fatalf("same chain again: %v", err)
	}
	if err := s.BindChain(ctx, 11155111); !errors.Is(err, store.ErrWrongChain) {
		t.Fatalf("other chain: got %v, want ErrWrongChain", err)
	}
}
