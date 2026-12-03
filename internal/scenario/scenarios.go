package scenario

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/faultproxy"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
)

type Scenario struct {
	Name, Title, Summary string
	Signers              int
	run                  func(e *Env) error
}

// All lists the scenarios in the order `make scenarios` runs them.
var All = []Scenario{
	{Name: "fee-spike", Signers: 2, run: feeSpike,
		Title:   "fee-spike: 대기 중에 base fee가 100배로 뛴다",
		Summary: "mempool에 20건이 들어간 뒤 다음 블록의 base fee를 100 gwei로 올린다. 이미 서명한 트랜잭션은 maxFeePerGas가 base fee보다 낮아 채굴되지 않는다. 릴레이어가 같은 논스로 수수료를 올려 교체해야 한다."},
	{Name: "dropped", Signers: 1, run: dropped,
		Title:   "dropped: 노드가 mempool을 비운다",
		Summary: "10건이 mempool에 들어간 직후 `anvil_dropAllTransactions`로 전부 지운다. 노드 재시작이나 mempool 정리로 트랜잭션이 사라진 상황이다. 릴레이어가 이를 알아채고 저장해 둔 서명 바이트를 그대로 다시 보내야 한다. 수수료를 올릴 필요는 없다."},
	{Name: "reorg", Signers: 1, run: reorg,
		Title:   "reorg: 채굴된 트랜잭션이 든 블록이 사라진다",
		Summary: "트랜잭션이 블록에 들어갔지만 아직 확정 깊이(8블록)에 이르기 전에, 최근 3블록을 빈 블록으로 바꾼다(`anvil_reorg`). 블록이 사라지면 계정 논스가 내려가므로, 릴레이어는 다음 라운드에 그 트랜잭션을 대기로 되돌려야 한다. 다시 블록에 들어가고, 확정 직전의 블록 해시 비교까지 통과해야 확정한다."},
	{Name: "external", Signers: 1, run: external,
		Title:   "external: 같은 키를 릴레이어 밖에서 쓴다",
		Summary: "릴레이어가 논스 n+1에 보낸 트랜잭션을, 같은 키로 서명한 더 비싼 트랜잭션이 mempool에서 밀어낸다. 아직 내주지 않은 논스 n+3도 밖에서 쓴다. 논스를 잃은 요청은 새 논스로 다시 나가야 하고, 카운터는 체인에 맞춰져야 한다."},
	{Name: "rpc-faults", Signers: 3, run: rpcFaults,
		Title:   "rpc-faults: 전송의 20%가 노드에 닿지 않고, 20%는 응답을 잃고, 노드가 8초간 사라진다",
		Summary: "인스턴스 2개가 장애 주입 프록시를 거쳐 노드와 통신한다. 노드에 닿지 않은 전송과 응답만 잃은 전송은 릴레이어에게 똑같이 타임아웃으로 보인다. 두 경우 모두 논스를 건너뛰지 않고, 같은 요청을 두 번 서명하지도 않아야 한다."},
	{Name: "unfunded", Signers: 1, run: unfunded,
		Title:   "unfunded: 지갑 잔고가 0이 된다",
		Summary: "운영 중 지갑의 ETH가 바닥난다. 요청에는 잘못이 없으므로 실패시키지 않고, 새 논스 배정을 멈춘 채 입금을 기다린다. 입금되면 이어서 처리해야 한다."},
	{Name: "refused", Signers: 1, run: refused,
		Title:   "refused: 지갑 잔고보다 큰 금액의 요청",
		Summary: "1단계에서 실제로 만난 문제다. 잔고(1 ETH)보다 큰 5 ETH 전송 요청이 논스를 받은 뒤 노드에서 거절된다. 그 논스가 비면 뒤의 요청이 모두 멈춘다. 요청은 실패로 닫고, 논스는 0 ETH 자기 전송으로 채워야 한다."},
}

// Run executes one scenario and writes its report into outDir.
func Run(ctx context.Context, sc Scenario, opts Options, outDir string) (*Report, error) {
	e, err := newEnv(ctx, sc.Name, opts, sc.Signers)
	if err != nil {
		return nil, err
	}
	defer e.close()
	e.report.Title, e.report.Summary = sc.Title, sc.Summary
	if err := sc.run(e); err != nil {
		e.Expect(false, "시나리오가 끝까지 진행됨 (%v)", err)
	}
	if err := e.finish(); err != nil {
		return nil, err
	}
	if outDir != "" {
		if _, err := e.report.Write(outDir); err != nil {
			return nil, err
		}
	}
	return e.report, nil
}

func (e *Env) baseFee() (*big.Int, error) {
	h, err := e.eth.HeaderByNumber(e.ctx, nil)
	if err != nil {
		return nil, err
	}
	return h.BaseFee, nil
}

// normalFees starts every scenario from a 1 gwei base fee. It also mines a few blocks so the signers'
// funding is deeper than any reorg a scenario makes; otherwise the reorg would take the money back.
func (e *Env) normalFees() error {
	if err := e.Anvil("anvil_setNextBlockBaseFeePerGas", hexutil.EncodeBig(gwei(1))); err != nil {
		return err
	}
	return e.Anvil("anvil_mine", "0x5")
}

func feeSpike(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	if err := e.StartRelayer(e.relayerConfig("relayer-1")); err != nil {
		return err
	}
	if _, err := e.Send(10); err != nil {
		return err
	}
	if err := e.Settled(60 * time.Second); err != nil {
		return err
	}
	base, _ := e.baseFee()
	e.Step("평소 수수료(base fee %s gwei)로 10건 전송, 모두 확정", fmtGwei(base))

	if err := e.PauseMining(); err != nil {
		return err
	}
	ids, err := e.Send(20)
	if err != nil {
		return err
	}
	if err := e.Broadcast(ids); err != nil {
		return err
	}
	signedMax := new(big.Int)
	for _, id := range ids {
		r, err := e.st.GetRequest(e.ctx, id)
		if err != nil {
			return err
		}
		signedMax = maxOf(signedMax, r.Attempts[0].MaxFee)
	}
	e.Step("블록 생성을 멈추고 20건 전송. 서명한 maxFeePerGas는 최대 %s gwei", fmtGwei(signedMax))

	if err := e.Anvil("anvil_setNextBlockBaseFeePerGas", hexutil.EncodeBig(gwei(100))); err != nil {
		return err
	}
	if err := e.ResumeMining(); err != nil {
		return err
	}
	e.Step("다음 블록 base fee를 100 gwei로 올리고 블록 생성 재개")
	if err := e.Settled(120 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")

	replaced, maxPaid := 0, new(big.Int)
	for _, id := range ids {
		r, err := e.st.GetRequest(e.ctx, id)
		if err != nil {
			return err
		}
		if a := minedAttempt(r); a != nil && a.Kind == "replacement" {
			replaced++
			maxPaid = maxOf(maxPaid, a.MaxFee)
		}
	}
	e.Expect(replaced > 0, "대기 중이던 20건 중 %d건이 수수료를 올린 교체본으로 채굴됨 (교체본 maxFeePerGas 최대 %s gwei)", replaced, fmtGwei(maxPaid))
	return nil
}

func dropped(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	if err := e.StartRelayer(e.relayerConfig("relayer-1")); err != nil {
		return err
	}
	if err := e.PauseMining(); err != nil {
		return err
	}
	ids, err := e.Send(10)
	if err != nil {
		return err
	}
	if err := e.Broadcast(ids); err != nil {
		return err
	}
	pending, _ := e.poolPending()
	e.Step("블록 생성을 멈추고 10건 전송. mempool pending %d건", pending)
	if err := e.Anvil("anvil_dropAllTransactions"); err != nil {
		return err
	}
	pending, _ = e.poolPending()
	e.Step("anvil_dropAllTransactions로 mempool 비움. pending %d건", pending)
	if err := e.ResumeMining(); err != nil {
		return err
	}
	e.Step("블록 생성 재개")
	if err := e.Settled(90 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	counts, err := e.st.EventCounts(e.ctx)
	if err != nil {
		return err
	}
	attempts, err := e.st.AttemptCounts(e.ctx)
	if err != nil {
		return err
	}
	e.Expect(counts["dropped"] > 0, "노드가 잃은 트랜잭션을 알아챔 (dropped 이벤트 %d건)", counts["dropped"])
	e.Expect(attempts["replacement"] == 0 && attempts["original"] == 10, "새로 서명하지 않고 저장한 바이트를 다시 보냄 (서명 %d건 = 요청 10건, 교체 %d건)", attempts["original"], attempts["replacement"])
	return nil
}

func reorg(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	cfg := e.relayerConfig("relayer-1")
	cfg.Confirmations = 8
	if err := e.StartRelayer(cfg); err != nil {
		return err
	}
	if _, err := e.Send(12); err != nil {
		return err
	}
	var mined int
	if err := e.Until("transactions to be mined", 30*time.Second, func() (bool, error) {
		n, err := e.SlotsIn("mined")
		mined = n
		return n >= 4, err
	}); err != nil {
		return err
	}
	head, _ := e.eth.BlockNumber(e.ctx)
	e.Step("12건 전송. %d건이 블록에 들어감(확정 깊이 8블록 전), 최신 블록 %d", mined, head)
	if err := e.Anvil("anvil_reorg", 3, []any{}); err != nil {
		return err
	}
	e.Step("anvil_reorg: 최근 3블록(%d~%d)을 빈 블록으로 교체", head-2, head)
	if err := e.Settled(120 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	counts, err := e.st.EventCounts(e.ctx)
	if err != nil {
		return err
	}
	e.Expect(counts["reorged"] > 0, "블록이 사라진 트랜잭션을 확정 전에 대기로 되돌림 (reorged %d건)", counts["reorged"])
	return nil
}

func external(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	cfg := e.relayerConfig("relayer-1")
	cfg.StuckAfter = 30 * time.Second // the relayer must not outbid the outside transaction while mining is paused
	if err := e.StartRelayer(cfg); err != nil {
		return err
	}
	if _, err := e.Send(3); err != nil {
		return err
	}
	if err := e.Settled(60 * time.Second); err != nil {
		return err
	}
	if err := e.PauseMining(); err != nil {
		return err
	}
	ids, err := e.Send(3)
	if err != nil {
		return err
	}
	if err := e.Broadcast(ids); err != nil {
		return err
	}
	victim, err := e.st.GetRequest(e.ctx, ids[1])
	if err != nil {
		return err
	}
	n := *victim.Nonce
	e.Step("앞의 3건 확정 후 블록 생성을 멈추고 3건 전송 (논스 %d, %d, %d)", n-1, n, n+1)

	key := signer.DevKey("scenario/" + e.name + "/signer-1")
	self := e.signers[0].Address()
	for _, nonce := range []uint64{n, n + 2} {
		tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{ChainID: e.chainID, Nonce: nonce, GasTipCap: gwei(50),
			GasFeeCap: gwei(200), Gas: 21000, To: &self, Value: new(big.Int)}), types.LatestSignerForChainID(e.chainID), key)
		if err != nil {
			return err
		}
		if err := e.eth.SendTransaction(e.ctx, tx); err != nil {
			return fmt.Errorf("outside transaction for nonce %d: %w", nonce, err)
		}
	}
	e.Step("같은 키로 릴레이어 밖에서 서명: 논스 %d(릴레이어 것보다 비싸게, mempool에서 교체)와 논스 %d(릴레이어가 아직 내주지 않은 번호)", n, n+2)
	if err := e.ResumeMining(); err != nil {
		return err
	}
	e.Step("블록 생성 재개")
	if err := e.Settled(90 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	victim, err = e.st.GetRequest(e.ctx, ids[1])
	if err != nil {
		return err
	}
	e.Expect(victim.Status == "confirmed" && *victim.Nonce > n+2,
		"논스 %d를 잃은 요청 %d가 새 논스 %d로 다시 나가 확정됨", n, victim.ID, *victim.Nonce)
	counts, err := e.st.EventCounts(e.ctx)
	if err != nil {
		return err
	}
	e.Expect(counts["external"] == 2, "밖에서 쓴 두 논스가 external로 기록됨 (%d건)", counts["external"])
	return nil
}

func rpcFaults(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	e.proxy.Set(faultproxy.Faults{DropSend: 20, LoseSendResponse: 20, Latency: 20 * time.Millisecond})
	for _, name := range []string{"relayer-1", "relayer-2"} {
		if err := e.StartRelayer(e.relayerConfig(name)); err != nil {
			return err
		}
	}
	e.Step("인스턴스 2개 시작. 프록시: 전송 20%% 버림, 20%% 응답 잃음, 모든 호출 20ms 지연")
	if _, err := e.Send(150); err != nil {
		return err
	}
	e.Step("150건 전송")
	time.Sleep(6 * time.Second)
	e.proxy.Set(faultproxy.Faults{DropSend: 20, LoseSendResponse: 20, Latency: 20 * time.Millisecond, Outage: true})
	e.Step("노드 정전: 8초간 모든 RPC 호출에 503")
	time.Sleep(8 * time.Second)
	e.proxy.Set(faultproxy.Faults{DropSend: 20, LoseSendResponse: 20, Latency: 20 * time.Millisecond})
	e.Step("노드 복구 (전송 장애 주입은 계속)")
	if err := e.Settled(180 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	attempts, err := e.st.AttemptCounts(e.ctx)
	if err != nil {
		return err
	}
	stats := e.proxy.Stats()
	e.Expect(stats.DroppedSends > 0 && stats.LostResponses > 0, "장애가 실제로 일어남 (버린 전송 %d, 잃은 응답 %d)", stats.DroppedSends, stats.LostResponses)
	e.Expect(attempts["original"] == 150, "요청마다 서명은 한 번 (original %d건 = 요청 150건)", attempts["original"])
	return nil
}

func unfunded(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	if err := e.StartRelayer(e.relayerConfig("relayer-1")); err != nil {
		return err
	}
	if _, err := e.Send(3); err != nil {
		return err
	}
	if err := e.Settled(60 * time.Second); err != nil {
		return err
	}
	addr := e.signers[0].Address()
	if err := e.SetBalance(addr, new(big.Int)); err != nil {
		return err
	}
	e.Step("3건 확정 후 지갑 잔고를 0으로 (anvil_setBalance)")
	ids, err := e.Send(5)
	if err != nil {
		return err
	}
	e.Step("5건 전송")
	if err := e.Until("the signer to be marked unfunded", 30*time.Second, func() (bool, error) {
		c, err := e.st.EventCounts(e.ctx)
		return c["signer_unfunded"] > 0, err
	}); err != nil {
		return err
	}
	time.Sleep(4 * time.Second)
	counts, err := e.st.RequestCounts(e.ctx)
	if err != nil {
		return err
	}
	e.Step("잔고 없음 감지 후 4초: 실패 %d건, 논스를 받은 요청 %d건, 대기 %d건", counts["failed"], counts["pending"], counts["queued"])
	e.Expect(counts["failed"] == 0 && counts["pending"] == 1, "잔고가 없는 동안 실패 0건, 더 이상 논스를 내주지 않음 (논스를 받은 요청 %d건)", counts["pending"])
	if err := e.SetBalance(addr, ether(10)); err != nil {
		return err
	}
	e.Step("지갑에 10 ETH 입금")
	if err := e.Settled(60 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	ok := true
	for _, id := range ids {
		r, err := e.st.GetRequest(e.ctx, id)
		if err != nil {
			return err
		}
		ok = ok && r.Status == "confirmed"
	}
	e.Expect(ok, "입금 뒤 5건 모두 확정")
	return nil
}

func refused(e *Env) error {
	if err := e.normalFees(); err != nil {
		return err
	}
	addr := e.signers[0].Address()
	if err := e.SetBalance(addr, ether(1)); err != nil {
		return err
	}
	if err := e.StartRelayer(e.relayerConfig("relayer-1")); err != nil {
		return err
	}
	before, err := e.Send(1)
	if err != nil {
		return err
	}
	e.seq++
	tooMuch, _, err := e.st.InsertRequest(e.ctx, store.NewRequest{IdempotencyKey: fmt.Sprintf("%s-%d-too-much", e.name, e.t0.Unix()),
		To: common.HexToAddress("0x000000000000000000000000000000000000bEEF"), Value: ether(5), GasLimit: 21000})
	if err != nil {
		return err
	}
	e.report.Requests++
	after, err := e.Send(1)
	if err != nil {
		return err
	}
	e.Step("잔고 1 ETH 지갑으로 3건 전송: 1 wei, 5 ETH, 1 wei")
	if err := e.Settled(60 * time.Second); err != nil {
		return err
	}
	e.Step("모든 요청 정산")
	get := func(id int64) *store.Request { r, _ := e.st.GetRequest(e.ctx, id); return r }
	b, t, a := get(before[0]), get(tooMuch), get(after[0])
	e.Expect(t.Status == "failed" && minedAttempt(t) != nil && minedAttempt(t).Kind == "fill",
		"5 ETH 요청은 failed (%s), 그 논스 %d는 0 ETH 자기 전송으로 채워짐", t.Error, *t.Nonce)
	e.Expect(b.Status == "confirmed" && a.Status == "confirmed", "앞뒤 요청은 확정 (논스 %d, %d)", *b.Nonce, *a.Nonce)
	return nil
}

func (e *Env) poolPending() (uint64, error) {
	var status struct {
		Pending hexutil.Uint64 `json:"pending"`
	}
	err := e.rpc.CallContext(e.ctx, &status, "txpool_status")
	return uint64(status.Pending), err
}

func minedAttempt(r *store.Request) *store.Attempt {
	for i := range r.Attempts {
		if r.MinedHash != nil && r.Attempts[i].Hash == *r.MinedHash {
			return &r.Attempts[i]
		}
	}
	return nil
}

func maxOf(a, b *big.Int) *big.Int {
	if a.Cmp(b) >= 0 {
		return a
	}
	return new(big.Int).Set(b)
}

func fmtGwei(v *big.Int) string {
	if v == nil {
		return "?"
	}
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e9)).Float64()
	return fmt.Sprintf("%.3g", f)
}
