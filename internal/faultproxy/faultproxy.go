// Package faultproxy sits between the relayer and a node and breaks JSON-RPC calls on purpose:
// it drops broadcasts before they reach the node, loses the node's answer after it accepted one,
// adds latency, and can take the node away entirely for a while.
package faultproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Faults is what the proxy currently does to calls. Percentages are 0..100.
type Faults struct {
	// DropSend: eth_sendRawTransaction never reaches the node; the caller gets a 504.
	DropSend int
	// LoseSendResponse: the node gets eth_sendRawTransaction, the caller still gets a 504.
	LoseSendResponse int
	// Latency is added to every call.
	Latency time.Duration
	// Outage answers every call with 503 without asking the node.
	Outage bool
}

// Stats counts what the proxy did.
type Stats struct {
	Calls, Sends, DroppedSends, LostResponses, OutageCalls int64
}

type Proxy struct {
	target string
	client *http.Client

	mu     sync.Mutex
	faults Faults

	calls, sends, dropped, lost, outage atomic.Int64
}

func New(target string) *Proxy {
	return &Proxy{target: target, client: &http.Client{Timeout: 30 * time.Second}}
}

func (p *Proxy) Set(f Faults) {
	p.mu.Lock()
	p.faults = f
	p.mu.Unlock()
}

func (p *Proxy) Stats() Stats {
	return Stats{Calls: p.calls.Load(), Sends: p.sends.Load(), DroppedSends: p.dropped.Load(),
		LostResponses: p.lost.Load(), OutageCalls: p.outage.Load()}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.calls.Add(1)
	p.mu.Lock()
	f := p.faults
	p.mu.Unlock()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if f.Latency > 0 {
		time.Sleep(f.Latency)
	}
	if f.Outage {
		p.outage.Add(1)
		http.Error(w, "node unavailable (injected outage)", http.StatusServiceUnavailable)
		return
	}
	send := isSend(body)
	if send {
		p.sends.Add(1)
		if roll(f.DropSend) {
			p.dropped.Add(1)
			http.Error(w, "gateway timeout (injected: request dropped)", http.StatusGatewayTimeout)
			return
		}
	}

	resp, err := p.client.Post(p.target, "application/json", bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if send && roll(f.LoseSendResponse) {
		p.lost.Add(1)
		http.Error(w, "gateway timeout (injected: response lost)", http.StatusGatewayTimeout)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
}

func roll(pct int) bool { return pct > 0 && rand.IntN(100) < pct }

// isSend reports whether the call (single or batch) broadcasts a transaction.
func isSend(body []byte) bool {
	var one struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(body, &one) == nil {
		return one.Method == "eth_sendRawTransaction"
	}
	var batch []struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(body, &batch) == nil {
		for _, c := range batch {
			if c.Method == "eth_sendRawTransaction" {
				return true
			}
		}
	}
	return false
}
