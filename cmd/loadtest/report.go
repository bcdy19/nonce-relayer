package main

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const bucket = 5 * time.Second

func (r *run) report(ctx context.Context) error {
	c := r.cfg
	stats, err := r.st.LoadStats(ctx, bucket)
	if err != nil {
		return err
	}
	problems, err := r.st.Check(ctx)
	if err != nil {
		return err
	}
	views, err := r.st.Signers(ctx)
	if err != nil {
		return err
	}
	for _, v := range views {
		onChain, err := r.eth.NonceAt(ctx, v.Address, nil)
		if err != nil {
			return err
		}
		if onChain != v.NextNonce {
			problems = append(problems, fmt.Sprintf("%s: chain nonce %d, relayer next nonce %d", v.Label, onChain, v.NextNonce))
		}
	}
	statuses, _ := r.st.RequestCounts(ctx)
	attempts, _ := r.st.AttemptCounts(ctx)
	events, _ := r.st.EventCounts(ctx)
	byInstance, _ := r.st.AssignmentsByInstance(ctx)
	epochs, _ := r.st.MaxEpochs(ctx)
	blockTime, err := r.blockTime(ctx)
	if err != nil {
		return err
	}

	span := stats.Last.Sub(stats.First).Seconds()
	throughput := 0.0
	if span > 0 {
		throughput = float64(stats.Settled) / span
	}
	capacity := float64(c.signers*c.inFlight) / blockTime.Seconds()
	peak := 0
	for _, b := range stats.Buckets {
		peak = max(peak, b.Mined)
	}

	var b strings.Builder
	result := "통과"
	if len(problems) > 0 || statuses["confirmed"] != int(r.queued.Load()) {
		result = "실패"
	}
	chainID, err := r.eth.ChainID(ctx)
	if err != nil {
		return err
	}
	where, command := "로컬 Anvil", fmt.Sprintf("make load SIGNERS=%d RATE=%g", c.signers, c.rate)
	if chainID.Uint64() == 11155111 {
		where, command = "Sepolia", "make sepolia-load"
	}
	fmt.Fprintf(&b, "# 부하 테스트 (%s): 지갑 %d개, 초당 %g건\n\n", where, c.signers, c.rate)
	fmt.Fprintf(&b, "- 결과: **%s**\n- 실행: `%s` (%s, %s)\n\n", result, command, r.t0.Format("2006-01-02 15:04"), where)

	b.WriteString("## 설정\n\n| 항목 | 값 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| relayer 프로세스 | %d개 (relayer-2를 %s에 SIGKILL, %s에 다시 시작) |\n", c.instances, c.killAt, c.restartAt)
	fmt.Fprintf(&b, "| 지갑 | %d개, 지갑당 미채굴 트랜잭션 최대 %d건 |\n", c.signers, c.inFlight)
	fmt.Fprintf(&b, "| 요청 | 초당 %g건 × %s, HTTP API로 인스턴스에 돌아가며 전송 |\n", c.rate, c.duration)
	fmt.Fprintf(&b, "| 블록 | 평균 %.1f초, 확정 깊이 3블록 |\n", blockTime.Seconds())
	fmt.Fprintf(&b, "| 임대 만료 | %s |\n", c.leaseTTL)

	b.WriteString("\n## 결과\n\n| 항목 | 값 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| 접수 | %d건 (접수 실패 %d건, 죽은 인스턴스 대신 다른 인스턴스로 같은 멱등키 재전송 %d건) |\n", r.queued.Load(), r.failed.Load(), r.retried.Load())
	fmt.Fprintf(&b, "| 요청 상태 | %s |\n", counts(statuses))
	fmt.Fprintf(&b, "| 처리량 | 평균 초당 %.1f건 (첫 접수부터 마지막 정산까지 %.0f초), 5초 구간 최대 초당 %.1f건 채굴 |\n", throughput, span, float64(peak)/bucket.Seconds())
	fmt.Fprintf(&b, "| 이론 상한 | 지갑 %d × in-flight %d ÷ 블록 %.1f초 = 초당 %.0f건 |\n", c.signers, c.inFlight, blockTime.Seconds(), capacity)
	fmt.Fprintf(&b, "| 서명한 트랜잭션 | %s |\n", counts(attempts))
	fmt.Fprintf(&b, "| 인스턴스별 배정 논스 | %s |\n", counts(byInstance))
	fmt.Fprintf(&b, "| 지갑별 임대 세대 번호 | %s |\n", counts(epochs))
	fmt.Fprintf(&b, "| 타임라인 이벤트 | %s |\n", counts(events))

	b.WriteString("\n## 지연 (초)\n\n| 구간 | p50 | p95 | p99 | 최대 |\n| --- | ---: | ---: | ---: | ---: |\n")
	for _, row := range []struct {
		name string
		p    func() [4]float64
	}{
		{"접수 → 논스 배정", func() [4]float64 {
			return [4]float64{stats.Queue.P50, stats.Queue.P95, stats.Queue.P99, stats.Queue.Max}
		}},
		{"접수 → 블록 포함", func() [4]float64 {
			return [4]float64{stats.Inclusion.P50, stats.Inclusion.P95, stats.Inclusion.P99, stats.Inclusion.Max}
		}},
		{"접수 → 확정(3블록)", func() [4]float64 {
			return [4]float64{stats.Confirm.P50, stats.Confirm.P95, stats.Confirm.P99, stats.Confirm.Max}
		}},
	} {
		v := row.p()
		fmt.Fprintf(&b, "| %s | %.1f | %.1f | %.1f | %.1f |\n", row.name, v[0], v[1], v[2], v[3])
	}
	b.WriteString("\n블록 포함 시각은 릴레이어가 영수증을 확인한 시각입니다(최대 0.2초 늦음).\n")

	b.WriteString("\n## 5초 구간별 흐름\n\n| 구간 | 접수 | 블록 포함 | 확정 | 일어난 일 |\n| --- | ---: | ---: | ---: | --- |\n")
	for _, bk := range stats.Buckets {
		var notes []string
		for _, s := range r.steps {
			at := s.at + r.t0.Sub(stats.First)
			if at >= bk.Start && at < bk.Start+bucket && s.at > 0 {
				notes = append(notes, s.text)
			}
		}
		fmt.Fprintf(&b, "| %3.0f–%.0fs | %d | %d | %d | %s |\n", bk.Start.Seconds(), (bk.Start + bucket).Seconds(), bk.Created, bk.Mined, bk.Confirmed, strings.Join(notes, "; "))
	}

	if c.explorer != "" {
		b.WriteString("\n## 지갑\n\n| 지갑 | 주소 | 이번 실행에서 쓴 논스 |\n| --- | --- | --- |\n")
		for _, v := range views {
			first, last := "-", "-"
			if slots, err := r.st.SlotPage(ctx, v.Address, 0, 1); err == nil && len(slots) > 0 {
				last = fmt.Sprint(slots[0].Nonce)
			}
			if lo, err := r.st.FirstNonce(ctx, v.Address); err == nil {
				first = fmt.Sprint(lo)
			}
			fmt.Fprintf(&b, "| %s | [%s](%s/address/%s) | %s – %s |\n", v.Label, v.Address.Hex(), c.explorer, v.Address.Hex(), first, last)
		}
	}

	b.WriteString("\n## 확인한 것\n\n")
	if statuses["confirmed"] == int(r.queued.Load()) {
		fmt.Fprintf(&b, "- ✅ 접수한 %d건이 모두 확정\n", r.queued.Load())
	} else {
		fmt.Fprintf(&b, "- ❌ 접수 %d건, 확정 %d건\n", r.queued.Load(), statuses["confirmed"])
	}
	if len(problems) == 0 {
		b.WriteString("- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스\n")
	}
	for _, p := range problems {
		fmt.Fprintf(&b, "- ❌ %s\n", p)
	}

	fmt.Print("\n" + b.String())
	if c.out != "" {
		if err := os.MkdirAll(c.out, 0o755); err != nil {
			return err
		}
		path := filepath.Join(c.out, c.name+".md")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			return err
		}
		fmt.Println("report:", path)
	}
	if result != "통과" {
		return fmt.Errorf("load test failed")
	}
	return nil
}

// blockTime averages the last 20 block intervals.
func (r *run) blockTime(ctx context.Context) (time.Duration, error) {
	head, err := r.eth.HeaderByNumber(ctx, nil)
	if err != nil {
		return 0, err
	}
	back := new(big.Int).Sub(head.Number, big.NewInt(20))
	if back.Sign() < 0 {
		back.SetInt64(0)
	}
	old, err := r.eth.HeaderByNumber(ctx, back)
	if err != nil {
		return 0, err
	}
	n := new(big.Int).Sub(head.Number, old.Number).Int64()
	if n == 0 {
		return 2 * time.Second, nil
	}
	return time.Duration(float64(head.Time-old.Time) / float64(n) * float64(time.Second)), nil
}

func counts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}
