package scenario

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/faultproxy"
	"github.com/bcdy19/nonce-relayer/internal/store"
)

type step struct {
	At   time.Duration
	Text string
}

type expectation struct {
	Text string
	OK   bool
}

// Report is what a scenario run leaves behind, written as Markdown.
type Report struct {
	Name, Title, Summary string
	Started              time.Time
	Signers, Requests    int
	Steps                []step
	Expect               []expectation
	Statuses             map[string]int
	Attempts             map[string]int
	Events               map[string]int
	Proxy                *faultproxy.Stats
	Settled              time.Duration
	Problems             []string
	TimelineSlot         string
	Timeline             []store.SlotEvent
}

// Passed: the invariants hold and every expectation of the scenario was met.
func (r *Report) Passed() bool {
	if len(r.Problems) > 0 {
		return false
	}
	for _, e := range r.Expect {
		if !e.OK {
			return false
		}
	}
	return true
}

// Expect records a scenario-specific claim about the outcome.
func (e *Env) Expect(ok bool, format string, args ...any) {
	e.report.Expect = append(e.report.Expect, expectation{Text: fmt.Sprintf(format, args...), OK: ok})
}

// finish collects the outcome: invariants, chain nonces, counts and the longest slot timeline.
func (e *Env) finish() error {
	r := e.report
	var err error
	if r.Problems, err = e.st.Check(e.ctx); err != nil {
		return err
	}
	views, err := e.st.Signers(e.ctx)
	if err != nil {
		return err
	}
	for _, v := range views {
		onChain, err := e.eth.NonceAt(e.ctx, v.Address, nil)
		if err != nil {
			return err
		}
		if v.Open == 0 && onChain != v.NextNonce {
			r.Problems = append(r.Problems, fmt.Sprintf("%s: chain nonce %d, relayer next nonce %d", v.Label, onChain, v.NextNonce))
		}
		if v.Open > 0 {
			r.Problems = append(r.Problems, fmt.Sprintf("%s: %d slots still open", v.Label, v.Open))
		}
	}
	if r.Statuses, err = e.st.RequestCounts(e.ctx); err != nil {
		return err
	}
	if r.Attempts, err = e.st.AttemptCounts(e.ctx); err != nil {
		return err
	}
	if r.Events, err = e.st.EventCounts(e.ctx); err != nil {
		return err
	}
	if stats := e.proxy.Stats(); stats.DroppedSends+stats.LostResponses+stats.OutageCalls > 0 {
		r.Proxy = &stats
	}
	addr, nonce, err := e.st.BusiestSlot(e.ctx)
	if err == nil {
		label := addr.Hex()
		for _, v := range views {
			if v.Address == addr {
				label = v.Label
			}
		}
		r.TimelineSlot = fmt.Sprintf("%s / nonce %d", label, nonce)
		all, err := e.st.SlotEvents(e.ctx, addr, nonce, 200)
		if err != nil {
			return err
		}
		for _, ev := range all {
			if ev.Nonce == nonce {
				r.Timeline = append(r.Timeline, ev)
			}
		}
	}
	return nil
}

// Write saves the report as dir/<name>.md.
func (r *Report) Write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, r.Name+".md")
	return path, os.WriteFile(path, []byte(r.Markdown()), 0o644)
}

func (r *Report) Markdown() string {
	var b strings.Builder
	result := "통과"
	if !r.Passed() {
		result = "실패"
	}
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", r.Title, r.Summary)
	fmt.Fprintf(&b, "- 결과: **%s**\n- 실행: `make scenario-%s` (%s, 로컬 Anvil, 지갑 %d개, 요청 %d건)\n- 모두 끝날 때까지: %.1f초\n\n",
		result, r.Name, r.Started.Format("2006-01-02 15:04"), r.Signers, r.Requests, r.Settled.Seconds())

	b.WriteString("## 진행\n\n| 시각 | 한 일 |\n| --- | --- |\n")
	for _, s := range r.Steps {
		fmt.Fprintf(&b, "| %.1fs | %s |\n", s.At.Seconds(), s.Text)
	}

	b.WriteString("\n## 확인한 것\n\n")
	for _, e := range r.Expect {
		mark := "✅"
		if !e.OK {
			mark = "❌"
		}
		fmt.Fprintf(&b, "- %s %s\n", mark, e.Text)
	}
	if len(r.Problems) == 0 {
		b.WriteString("- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스\n")
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "- ❌ %s\n", p)
	}

	b.WriteString("\n## 숫자\n\n| 항목 | 값 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| 요청 상태 | %s |\n", counts(r.Statuses))
	fmt.Fprintf(&b, "| 서명한 트랜잭션 | %s |\n", counts(r.Attempts))
	fmt.Fprintf(&b, "| 타임라인 이벤트 | %s |\n", counts(r.Events))
	if p := r.Proxy; p != nil {
		fmt.Fprintf(&b, "| RPC 장애 주입 | 호출 %d, 전송 %d 중 버림 %d · 응답 잃음 %d, 정전 중 거절 %d |\n",
			p.Calls, p.Sends, p.DroppedSends, p.LostResponses, p.OutageCalls)
	}

	if len(r.Timeline) > 0 {
		fmt.Fprintf(&b, "\n## 가장 긴 타임라인: %s\n\n| 시각 | 이벤트 | 내용 |\n| --- | --- | --- |\n", r.TimelineSlot)
		for _, ev := range r.Timeline {
			fmt.Fprintf(&b, "| %s | `%s` | %s |\n", ev.At.Sub(r.Started).Round(100*time.Millisecond), ev.Event, strings.ReplaceAll(string(ev.Detail), "|", "\\|"))
		}
	}
	return b.String()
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
