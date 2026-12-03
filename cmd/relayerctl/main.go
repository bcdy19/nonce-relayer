// Command relayerctl drives and inspects a running relayer.
//
//	relayerctl send -n 200 -api http://127.0.0.1:8100,http://127.0.0.1:8101   # queue transfers, wait for them
//	relayerctl check                                                         # database invariants vs the chain
//	relayerctl new-signers -keystore DIR -n 3                                # encrypted signer keys (KEYSTORE_PASSWORD)
//	relayerctl balances -keystore DIR -rpc URL                               # addresses, balances, nonces (no password)
//	relayerctl txs -explorer https://sepolia.etherscan.io                    # requests and their transactions as Markdown
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: relayerctl send|check|new-signers|balances|txs [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "send":
		err = send(os.Args[2:])
	case "check":
		err = check(os.Args[2:])
	case "new-signers":
		err = newSigners(os.Args[2:])
	case "balances":
		err = balances(os.Args[2:])
	case "txs":
		err = txs(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// send queues n small transfers spread over the given API addresses, then waits until all are settled.
func send(args []string) error {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	n := fs.Int("n", 100, "number of transfers")
	apis := fs.String("api", "http://127.0.0.1:8100", "comma-separated relayer API addresses, used in turn")
	workers := fs.Int("concurrency", 20, "requests in flight at once")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for all transfers to settle")
	_ = fs.Parse(args)

	targets := strings.Split(*apis, ",")
	run := make([]byte, 4)
	_, _ = rand.Read(run)
	prefix := "send-" + hex.EncodeToString(run)
	ids := make([]int64, *n)
	var failed atomic.Int64
	jobs := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()
	for range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				to := common.BigToAddress(big.NewInt(int64(0xbeef0000 + i)))
				body, _ := json.Marshal(map[string]any{"idempotencyKey": fmt.Sprintf("%s-%d", prefix, i), "to": to.Hex(), "value": "1", "gasLimit": 21000})
				var out struct {
					ID    int64  `json:"id"`
					Error string `json:"error"`
				}
				if err := post(targets[i%len(targets)]+"/v1/requests", body, &out); err != nil {
					fmt.Fprintf(os.Stderr, "request %d: %v\n", i, err)
					failed.Add(1)
					continue
				}
				ids[i] = out.ID
			}
		}()
	}
	for i := range *n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	fmt.Printf("queued %d requests in %s (%d failed to queue)\n", *n-int(failed.Load()), time.Since(start).Round(time.Millisecond), failed.Load())

	deadline := time.Now().Add(*timeout)
	for {
		counts := map[string]int{}
		for i, id := range ids {
			if id == 0 {
				continue
			}
			var r struct {
				Status string `json:"status"`
			}
			if err := get(targets[i%len(targets)]+fmt.Sprintf("/v1/requests/%d", id), &r); err != nil {
				return err
			}
			counts[r.Status]++
		}
		settled := counts["confirmed"] + counts["reverted"] + counts["failed"] + counts["cancelled"]
		fmt.Printf("  %5.1fs  %v\n", time.Since(start).Seconds(), counts)
		if settled == *n-int(failed.Load()) {
			fmt.Printf("all settled in %s\n", time.Since(start).Round(time.Millisecond))
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not settled after %s", *timeout)
		}
		time.Sleep(2 * time.Second)
	}
}

// check runs the database invariants and compares every signer's nonce counter with the chain.
func check(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	db := fs.String("db", envOr("DATABASE_URL", "postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable"), "Postgres URL")
	rpc := fs.String("rpc", envOr("RPC_URL", "http://127.0.0.1:8546"), "chain RPC URL")
	_ = fs.Parse(args)
	ctx := context.Background()
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	client, err := ethclient.DialContext(ctx, *rpc)
	if err != nil {
		return err
	}
	defer client.Close()

	problems, err := st.Check(ctx)
	if err != nil {
		return err
	}
	signers, err := st.Signers(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%-10s %-42s %10s %10s %6s %10s  %s\n", "signer", "address", "next nonce", "chain", "open", "confirmed", "lease")
	for _, s := range signers {
		onChain, err := client.NonceAt(ctx, s.Address, nil)
		if err != nil {
			return err
		}
		lease := "-"
		if s.LeaseOwner != nil {
			lease = fmt.Sprintf("%s (epoch %d)", *s.LeaseOwner, s.LeaseEpoch)
		}
		fmt.Printf("%-10s %-42s %10d %10d %6d %10d  %s\n", s.Label, s.Address.Hex(), s.NextNonce, onChain, s.Open, s.Confirmed, lease)
		// With nothing open, every nonce handed out must be used on chain and nothing else.
		if s.Open == 0 && onChain != s.NextNonce {
			problems = append(problems, fmt.Sprintf("%s: chain nonce %d but relayer next nonce %d", s.Label, onChain, s.NextNonce))
		}
	}
	counts, err := st.RequestCounts(ctx)
	if err != nil {
		return err
	}
	by, err := st.AssignmentsByInstance(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("\nrequests: %v\nnonces handed out per instance: %s\n", counts, sortedMap(by))
	if len(problems) > 0 {
		fmt.Println("\nPROBLEMS")
		for _, p := range problems {
			fmt.Println("  " + p)
		}
		return fmt.Errorf("%d problems", len(problems))
	}
	fmt.Println("\nOK: no gaps, no duplicates, chain matches")
	return nil
}

func sortedMap(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

func post(url string, body []byte, out any) error {
	resp, err := httpClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s: %s", resp.Status, e.Error)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func get(url string, out any) error {
	resp, err := httpClient.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// newSigners creates encrypted keys until the keystore holds n and prints their addresses. The keys
// themselves are never printed; the password comes from KEYSTORE_PASSWORD.
func newSigners(args []string) error {
	fs := flag.NewFlagSet("new-signers", flag.ExitOnError)
	dir := fs.String("keystore", envOr("KEYSTORE_DIR", ""), "keystore directory")
	n := fs.Int("n", 3, "number of signers the keystore should hold")
	_ = fs.Parse(args)
	if *dir == "" {
		return fmt.Errorf("-keystore is required")
	}
	addrs, err := signer.CreateKeys(*dir, os.Getenv("KEYSTORE_PASSWORD"), *n)
	if err != nil {
		return err
	}
	fmt.Printf("keystore %s holds %d signers:\n", *dir, len(addrs))
	for i, a := range addrs {
		fmt.Printf("  signer-%d  %s\n", i+1, a.Hex())
	}
	return nil
}

// balances shows each keystore address with its balance and nonce. It needs no password.
func balances(args []string) error {
	fs := flag.NewFlagSet("balances", flag.ExitOnError)
	dir := fs.String("keystore", envOr("KEYSTORE_DIR", ""), "keystore directory")
	rpc := fs.String("rpc", envOr("RPC_URL", "http://127.0.0.1:8546"), "chain RPC URL")
	explorer := fs.String("explorer", "", "block explorer base URL, e.g. https://sepolia.etherscan.io")
	_ = fs.Parse(args)
	ctx := context.Background()
	client, err := ethclient.DialContext(ctx, *rpc)
	if err != nil {
		return err
	}
	defer client.Close()
	for i, a := range signer.KeystoreAddresses(*dir) {
		bal, err := client.BalanceAt(ctx, a, nil)
		if err != nil {
			return err
		}
		nonce, err := client.NonceAt(ctx, a, nil)
		if err != nil {
			return err
		}
		eth, _ := new(big.Float).Quo(new(big.Float).SetInt(bal), big.NewFloat(1e18)).Float64()
		line := fmt.Sprintf("  signer-%d  %s  %.6f ETH  nonce %d", i+1, a.Hex(), eth, nonce)
		if *explorer != "" {
			line += "  " + *explorer + "/address/" + a.Hex()
		}
		fmt.Println(line)
	}
	return nil
}

// txs prints requests with every transaction signed for them, as a Markdown table with explorer links.
func txs(args []string) error {
	fs := flag.NewFlagSet("txs", flag.ExitOnError)
	db := fs.String("db", envOr("DATABASE_URL", "postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable"), "Postgres URL")
	explorer := fs.String("explorer", "https://sepolia.etherscan.io", "block explorer base URL")
	limit := fs.Int("limit", 50, "most recent requests to show")
	interesting := fs.Bool("interesting", false, "only requests with more than one transaction, or that failed or were cancelled")
	_ = fs.Parse(args)
	ctx := context.Background()
	st, err := store.Open(ctx, *db)
	if err != nil {
		return err
	}
	defer st.Close()
	rows, err := st.Requests(ctx, "", 0, 1000)
	if err != nil {
		return err
	}
	link := func(h common.Hash) string {
		s := h.Hex()
		return fmt.Sprintf("[%s…%s](%s/tx/%s)", s[:10], s[len(s)-4:], *explorer, s)
	}
	gwei := func(v *big.Int) string {
		f, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e9)).Float64()
		if f < 0.001 {
			return fmt.Sprintf("%s wei", v)
		}
		return fmt.Sprintf("%.3g gwei", f)
	}
	fmt.Println("| 요청 | 상태 | 지갑 / 논스 | 서명한 트랜잭션 (maxFeePerGas) |")
	fmt.Println("| --- | --- | --- | --- |")
	shown := 0
	for _, row := range rows {
		if shown >= *limit {
			break
		}
		r, err := st.GetRequest(ctx, row.ID)
		if err != nil {
			return err
		}
		if *interesting && len(r.Attempts) < 2 && r.Status != "failed" && r.Status != "cancelled" {
			continue
		}
		var parts []string
		for _, a := range r.Attempts {
			p := fmt.Sprintf("%s %s (%s)", a.Kind, link(a.Hash), gwei(a.MaxFee))
			if r.MinedHash != nil && *r.MinedHash == a.Hash {
				p = "**" + p + " 채굴**"
			}
			parts = append(parts, p)
		}
		nonce := "-"
		if r.Nonce != nil {
			nonce = fmt.Sprintf("%s / %d", row.SignerTag, *r.Nonce)
		}
		status := r.Status
		if r.Error != "" {
			status += " (" + r.Error + ")"
		}
		fmt.Printf("| #%d | %s | %s | %s |\n", r.ID, status, nonce, strings.Join(parts, " → "))
		shown++
	}
	return nil
}
