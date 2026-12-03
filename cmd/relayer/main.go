// Command relayer sends transactions for callers from a pool of signer wallets and follows every
// nonce it hands out until the transaction is confirmed. Several instances can share one database.
//
//	make relayer                                  # http://127.0.0.1:8100
//	make relayer ADDR=127.0.0.1:8101 INSTANCE=r2  # a second instance
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/api"
	"github.com/bcdy19/nonce-relayer/internal/relayer"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
)

// anvilChainID is the only chain the derived dev signers may be used on.
const anvilChainID = 31337

type config struct {
	db, rpc, addr, instance string
	web, keystore           string
	workers                 bool
	devSigners              int
	maxFeeGwei              float64
	cfg                     relayer.Config
}

func main() {
	var c config
	flag.StringVar(&c.db, "db", envOr("DATABASE_URL", "postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable"), "Postgres URL")
	flag.StringVar(&c.rpc, "rpc", envOr("RPC_URL", "http://127.0.0.1:8546"), "chain RPC URL")
	flag.StringVar(&c.addr, "addr", envOr("ADDR", "127.0.0.1:8100"), "HTTP listen address")
	flag.StringVar(&c.instance, "instance", envOr("INSTANCE", ""), "instance name (default: host name plus a random suffix)")
	flag.IntVar(&c.devSigners, "dev-signers", 5, "on the local Anvil chain, derive and fund this many signers")
	flag.StringVar(&c.keystore, "keystore", "", "encrypted keystore directory with the signer keys (password from KEYSTORE_PASSWORD); without it, Anvil dev signers")
	flag.StringVar(&c.web, "web", envOr("WEB_DIR", "web/dist"), "built console to serve at / (skipped if missing)")
	flag.BoolVar(&c.workers, "workers", true, "run signer workers; false serves the API and console read-only, e.g. to look at a scenario's database")
	flag.Float64Var(&c.maxFeeGwei, "max-fee-gwei", 0, "highest fee per gas to sign (0: no cap)")
	flag.DurationVar(&c.cfg.LeaseTTL, "lease-ttl", 10*time.Second, "signer lease length; a dead instance is replaced within this time")
	flag.DurationVar(&c.cfg.Poll, "poll", 200*time.Millisecond, "how often each signer worker runs")
	flag.Uint64Var(&c.cfg.Confirmations, "confirmations", 3, "blocks a transaction needs before it counts")
	flag.IntVar(&c.cfg.MaxInFlight, "max-in-flight", 16, "unmined transactions allowed per signer")
	flag.DurationVar(&c.cfg.Rebroadcast, "rebroadcast", 30*time.Second, "resend an unmined transaction after this long")
	flag.DurationVar(&c.cfg.StuckAfter, "stuck-after", 45*time.Second, "replace the first transaction in line with higher fees after it waits this long")
	flag.Parse()

	if c.instance == "" {
		host, _ := os.Hostname()
		suffix := make([]byte, 2)
		_, _ = rand.Read(suffix)
		c.instance = host + "-" + hex.EncodeToString(suffix)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c, log); err != nil {
		log.Error("relayer stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, c config, log *slog.Logger) error {
	st, err := store.Open(ctx, c.db)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	client, err := ethclient.DialContext(ctx, c.rpc)
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.rpc, err)
	}
	defer client.Close()
	chainID, err := client.ChainID(ctx)
	if err != nil {
		return fmt.Errorf("chain id: %w", err)
	}
	if err := st.BindChain(ctx, chainID.Uint64()); err != nil {
		return err
	}

	var signers []signer.Signer
	if c.workers && c.keystore != "" {
		// The password comes only from the environment: never a flag, never a log line.
		keys, err := signer.OpenKeystore(c.keystore, os.Getenv("KEYSTORE_PASSWORD"), chainID)
		if err != nil {
			return err
		}
		for i, k := range keys {
			if err := st.AddSigner(ctx, k.Address(), fmt.Sprintf("signer-%d", i+1)); err != nil {
				return err
			}
			signers = append(signers, k)
		}
	} else if c.workers && chainID.Uint64() == anvilChainID {
		for i := 1; i <= c.devSigners; i++ {
			s := signer.NewLocal(signer.DevKey(fmt.Sprintf("signer-%d", i)), chainID)
			// anvil_setBalance only exists on Anvil; it tops the dev signer up to 1000 ETH.
			balance := new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Ether))
			if err := client.Client().CallContext(ctx, nil, "anvil_setBalance", s.Address(), hexutil.EncodeBig(balance)); err != nil {
				return fmt.Errorf("fund dev signer: %w", err)
			}
			if err := st.AddSigner(ctx, s.Address(), fmt.Sprintf("signer-%d", i)); err != nil {
				return err
			}
			signers = append(signers, s)
		}
	}
	if c.workers && len(signers) == 0 {
		return errors.New("no signers: pass -keystore, or use the local Anvil chain (31337) for dev signers")
	}
	if c.maxFeeGwei > 0 {
		gwei := new(big.Float).Mul(big.NewFloat(c.maxFeeGwei), big.NewFloat(params.GWei))
		c.cfg.MaxFee, _ = gwei.Int(nil)
	}
	c.cfg.Instance = c.instance

	mux := http.NewServeMux()
	var estimateFrom common.Address
	if len(signers) > 0 {
		estimateFrom = signers[0].Address()
	}
	a := api.New(st, client, chainID.Uint64(), estimateFrom, log)
	a.ReadOnly, a.LeaseTTL = !c.workers, c.cfg.LeaseTTL
	a.Routes(mux)
	console := a.ServeConsole(mux, c.web)
	srv := &http.Server{Addr: c.addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServe() }()
	if c.workers {
		rl := relayer.New(c.cfg, st, client, chainID, signers, log)
		go func() { errc <- rl.Run(ctx) }()
	} else {
		go func() { <-ctx.Done(); errc <- nil }()
	}
	log.Info("relayer started", "instance", c.instance, "addr", c.addr, "chainId", chainID, "signers", len(signers),
		"workers", c.workers, "console", console)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	<-errc // the relayer releases its leases on the way out
	return nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
