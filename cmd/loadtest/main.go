// Command loadtest runs several relayer processes against the local Anvil chain, sends requests at a
// fixed rate through their HTTP APIs, kills one process with SIGKILL partway and starts it again, then
// measures throughput and latency from the database and checks that every nonce was used exactly once.
//
//	make load                  # 5 signers, 30 requests/s for 60s
//	make load RATE=60          # more than the signers can carry
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/jackc/pgx/v5"
)

type config struct {
	db, rpc, bin, out, name, logs string
	keystore, dbName, explorer    string
	to                            string
	instances, signers, inFlight  int
	rate                          float64
	duration, killAt, restartAt   time.Duration
	leaseTTL, poll                time.Duration
}

type run struct {
	cfg     config
	dbURL   string
	st      *store.Store
	eth     *ethclient.Client
	procs   []*exec.Cmd
	t0      time.Time
	steps   []step
	sent    atomic.Int64
	queued  atomic.Int64
	failed  atomic.Int64
	retried atomic.Int64
}

type step struct {
	at   time.Duration
	text string
}

func main() {
	var c config
	flag.StringVar(&c.db, "db", "postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable", "Postgres URL; the run creates its own database on this server")
	flag.StringVar(&c.rpc, "rpc", "http://127.0.0.1:8546", "Anvil RPC URL")
	flag.StringVar(&c.bin, "bin", "bin/relayer", "relayer binary")
	flag.StringVar(&c.out, "out", "docs/load", "directory for the report (empty: none)")
	flag.StringVar(&c.name, "name", "", "report name (default from the parameters)")
	flag.StringVar(&c.logs, "logs", "load-logs", "directory for the relayer logs")
	flag.IntVar(&c.instances, "instances", 3, "relayer processes")
	flag.IntVar(&c.signers, "signers", 5, "signer wallets")
	flag.IntVar(&c.inFlight, "max-in-flight", 16, "unmined transactions per signer")
	flag.Float64Var(&c.rate, "rate", 30, "requests per second")
	flag.DurationVar(&c.duration, "duration", 60*time.Second, "how long to send")
	flag.DurationVar(&c.killAt, "kill-at", 20*time.Second, "SIGKILL relayer-2 at this point (0: never)")
	flag.DurationVar(&c.restartAt, "restart-at", 40*time.Second, "start relayer-2 again at this point (0: never)")
	flag.DurationVar(&c.leaseTTL, "lease-ttl", 6*time.Second, "signer lease length")
	flag.StringVar(&c.keystore, "keystore", "", "use the signers in this encrypted keystore (KEYSTORE_PASSWORD) instead of Anvil dev signers")
	flag.StringVar(&c.dbName, "dbname", "load_run", "database the run creates (dropped first)")
	flag.StringVar(&c.explorer, "explorer", "", "block explorer base URL for links in the report")
	flag.StringVar(&c.to, "to", "", "send every transfer to this address (default: a new address per request; on chains that charge for creating accounts, 21000 gas is not enough for that)")
	flag.DurationVar(&c.poll, "poll", 200*time.Millisecond, "relayer worker poll interval")
	flag.Parse()
	if c.keystore != "" {
		c.signers = len(signer.KeystoreAddresses(c.keystore))
		if c.signers == 0 {
			fmt.Fprintln(os.Stderr, "error: no accounts in", c.keystore)
			os.Exit(1)
		}
	}
	if c.name == "" {
		c.name = fmt.Sprintf("%dsigners-%grps", c.signers, c.rate)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := &run{cfg: c}
	err := r.execute(ctx)
	r.stopAll()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func (r *run) execute(ctx context.Context) error {
	c := r.cfg
	var err error
	if r.eth, err = ethclient.DialContext(ctx, c.rpc); err != nil {
		return err
	}
	defer r.eth.Close()
	if c.keystore != "" {
		// Unlock once here so a wrong password stops the run with a clear message instead of three
		// relayers exiting quietly while the run waits for them to answer.
		chainID, err := r.eth.ChainID(ctx)
		if err != nil {
			return err
		}
		if _, err := signer.OpenKeystore(c.keystore, os.Getenv("KEYSTORE_PASSWORD"), chainID); err != nil {
			return err
		}
	}
	if r.dbURL, err = freshDatabase(ctx, c.db, c.dbName); err != nil {
		return err
	}
	if r.st, err = store.Open(ctx, r.dbURL); err != nil {
		return err
	}
	defer r.st.Close()
	if err := os.MkdirAll(c.logs, 0o755); err != nil {
		return err
	}

	r.procs = make([]*exec.Cmd, c.instances)
	for i := range c.instances {
		if err := r.start(i); err != nil {
			return err
		}
	}
	apis := make([]string, c.instances)
	for i := range apis {
		apis[i] = fmt.Sprintf("http://127.0.0.1:%d", 8200+i)
		if err := waitHealthy(ctx, apis[i]); err != nil {
			return fmt.Errorf("relayer-%d did not answer on %s (%w); last log line: %s", i+1, apis[i], err, lastLine(filepath.Join(c.logs, fmt.Sprintf("relayer-%d.log", i+1))))
		}
	}
	// Wait until every instance holds a signer, so the run starts balanced.
	if err := until(ctx, 30*time.Second, func() (bool, error) {
		views, err := r.st.Signers(ctx)
		if err != nil {
			return false, err
		}
		owners := map[string]bool{}
		for _, v := range views {
			if v.LeaseOwner != nil {
				owners[*v.LeaseOwner] = true
			}
		}
		return len(owners) == min(c.instances, c.signers), nil
	}); err != nil {
		return err
	}

	r.t0 = time.Now()
	r.note("인스턴스 %d개, 지갑 %d개로 시작. 초당 %g건씩 %s 동안 전송", c.instances, c.signers, c.rate, c.duration)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 256)
	tick := time.NewTicker(time.Duration(float64(time.Second) / c.rate))
	defer tick.Stop()
	killed, restarted := false, false
	for i := 0; time.Since(r.t0) < c.duration; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		if c.killAt > 0 && !killed && time.Since(r.t0) >= c.killAt && c.instances > 1 {
			killed = true
			_ = r.procs[1].Process.Kill()
			r.note("relayer-2를 SIGKILL")
		}
		if c.restartAt > 0 && killed && !restarted && time.Since(r.t0) >= c.restartAt {
			restarted = true
			if err := r.start(1); err != nil {
				return err
			}
			r.note("relayer-2 다시 시작")
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			r.post(apis, i)
		}(i)
	}
	wg.Wait()
	r.note("전송 끝: %d건 접수, 접수 실패 %d건 (다른 인스턴스로 다시 보낸 요청 %d건)", r.queued.Load(), r.failed.Load(), r.retried.Load())

	if err := until(ctx, 10*time.Minute, func() (bool, error) {
		counts, err := r.st.RequestCounts(ctx)
		if err != nil || counts["queued"]+counts["pending"] > 0 {
			return false, err
		}
		views, err := r.st.Signers(ctx)
		for _, v := range views {
			if v.Open > 0 {
				return false, err
			}
		}
		return true, err
	}); err != nil {
		return err
	}
	r.note("모든 요청 정산")
	return r.report(ctx)
}

// post queues request i through one API and, if that instance does not answer, through the next one
// with the same idempotency key.
func (r *run) post(apis []string, i int) {
	r.sent.Add(1)
	to := common.BigToAddress(big.NewInt(int64(0x10ad0000 + i)))
	if r.cfg.to != "" {
		to = common.HexToAddress(r.cfg.to)
	}
	body, _ := json.Marshal(map[string]any{"idempotencyKey": fmt.Sprintf("load-%d", i), "to": to.Hex(), "value": "1", "gasLimit": 21000})
	for try := range len(apis) {
		if try > 0 {
			r.retried.Add(1)
		}
		resp, err := httpClient.Post(apis[(i+try)%len(apis)]+"/v1/requests", "application/json", bytes.NewReader(body))
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
			r.queued.Add(1)
			return
		}
	}
	r.failed.Add(1)
}

var httpClient = &http.Client{Timeout: 5 * time.Second}

func (r *run) start(i int) error {
	c := r.cfg
	log, err := os.OpenFile(filepath.Join(c.logs, fmt.Sprintf("relayer-%d.log", i+1)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	args := []string{"-db", r.dbURL, "-rpc", c.rpc, "-addr", fmt.Sprintf("127.0.0.1:%d", 8200+i),
		"-instance", fmt.Sprintf("relayer-%d", i+1), "-max-in-flight", fmt.Sprint(c.inFlight), "-lease-ttl", c.leaseTTL.String(), "-poll", c.poll.String(), "-web", ""}
	if c.keystore != "" {
		args = append(args, "-keystore", c.keystore) // KEYSTORE_PASSWORD reaches the child through the environment
	} else {
		args = append(args, "-dev-signers", fmt.Sprint(c.signers))
	}
	cmd := exec.Command(c.bin, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", c.bin, err)
	}
	r.procs[i] = cmd
	go func() { _ = cmd.Wait(); log.Close() }()
	return nil
}

func (r *run) stopAll() {
	for _, p := range r.procs {
		if p != nil && p.Process != nil {
			_ = p.Process.Signal(syscall.SIGTERM)
		}
	}
	time.Sleep(time.Second)
}

func (r *run) note(format string, args ...any) {
	s := step{at: time.Since(r.t0), text: fmt.Sprintf(format, args...)}
	r.steps = append(r.steps, s)
	fmt.Printf("  %6.1fs  %s\n", s.at.Seconds(), s.text)
}

func waitHealthy(ctx context.Context, api string) error {
	return until(ctx, 30*time.Second, func() (bool, error) {
		resp, err := httpClient.Get(api + "/healthz")
		if err != nil {
			return false, nil
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK, nil
	})
}

func lastLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return lines[len(lines)-1]
}

func until(ctx context.Context, timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := cond()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func freshDatabase(ctx context.Context, baseURL, name string) (string, error) {
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return "", err
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}
