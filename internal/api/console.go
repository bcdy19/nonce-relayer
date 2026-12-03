package api

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"golang.org/x/sync/errgroup"
)

// consoleRoutes are the read endpoints the console polls.
func (a *API) consoleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/overview", a.overview)
	mux.HandleFunc("GET /v1/requests", a.listRequests)
	mux.HandleFunc("GET /v1/signers/{address}/slots", a.listSlots)
	mux.HandleFunc("GET /v1/signers/{address}/slots/{nonce}", a.getSlot)
}

// ServeConsole serves the built console from dir, falling back to index.html. A missing dir is skipped.
func (a *API) ServeConsole(mux *http.ServeMux, dir string) bool {
	if dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		return false
	}
	files := os.DirFS(dir)
	fileServer := http.FileServerFS(files)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(filepath.Clean(r.URL.Path), "/")
		if _, err := fs.Stat(files, name); name == "" || err != nil {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	}))
	return true
}

func (a *API) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{"chainId": a.chainID, "readOnly": a.ReadOnly}
	var g errgroup.Group
	var head any
	g.Go(func() error {
		h, err := a.chain.HeaderByNumber(ctx, nil)
		if err != nil {
			head = map[string]any{"error": err.Error()}
			return nil
		}
		v := map[string]any{"number": h.Number.Uint64(), "time": h.Time}
		if h.BaseFee != nil {
			v["baseFee"] = h.BaseFee.String()
		}
		head = v
		return nil
	})
	var requests, attempts, events map[string]int
	var instances []store.InstanceView
	g.Go(func() (err error) { requests, err = a.st.RequestCounts(ctx); return })
	g.Go(func() (err error) { attempts, err = a.st.AttemptCounts(ctx); return })
	g.Go(func() (err error) { events, err = a.st.EventCounts(ctx); return })
	g.Go(func() (err error) { instances, err = a.st.Instances(ctx, a.LeaseTTL); return })
	if err := g.Wait(); err != nil {
		a.fail(w, err)
		return
	}
	out["head"], out["requests"], out["attempts"], out["events"], out["instances"] = head, requests, attempts, events, instances
	writeJSON(w, http.StatusOK, out)
}

func (a *API) listRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit := clampLimit(q.Get("limit"), 50, 200)
	rows, err := a.st.Requests(r.Context(), q.Get("status"), before, limit)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rows})
}

type slotView struct {
	Nonce       uint64        `json:"nonce"`
	State       string        `json:"state"`
	Epoch       int64         `json:"epoch"`
	Request     *slotReqView  `json:"request"`
	MinedTx     *string       `json:"minedTx"`
	MinedBlock  *uint64       `json:"minedBlock"`
	MinedStatus *uint64       `json:"minedStatus"`
	MinedKind   string        `json:"minedKind,omitempty"`
	Attempts    []attemptView `json:"attempts"`
}

type slotReqView struct {
	ID              int64  `json:"id"`
	Status          string `json:"status"`
	CancelRequested bool   `json:"cancelRequested"`
}

func viewSlot(sl store.Slot) slotView {
	v := slotView{Nonce: sl.Nonce, State: sl.State, Epoch: sl.Epoch, Attempts: []attemptView{}}
	if sl.Request != nil {
		v.Request = &slotReqView{ID: sl.Request.ID, Status: sl.Request.Status, CancelRequested: sl.Request.CancelRequested}
	}
	if sl.MinedHash != nil {
		h, b, st := sl.MinedHash.Hex(), sl.MinedBlock, sl.MinedStatus
		v.MinedTx, v.MinedBlock, v.MinedStatus = &h, &b, &st
		if m := sl.MinedAttempt(); m != nil {
			v.MinedKind = m.Kind
		}
	}
	for _, at := range sl.Attempts {
		v.Attempts = append(v.Attempts, viewAttempt(at))
	}
	return v
}

func (a *API) listSlots(w http.ResponseWriter, r *http.Request) {
	addr, ok := parseAddress(w, r.PathValue("address"))
	if !ok {
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseUint(q.Get("before"), 10, 64)
	slots, err := a.st.SlotPage(r.Context(), addr, before, clampLimit(q.Get("limit"), 120, 500))
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]slotView, len(slots))
	for i, sl := range slots {
		out[i] = viewSlot(sl)
	}
	writeJSON(w, http.StatusOK, map[string]any{"slots": out})
}

func (a *API) getSlot(w http.ResponseWriter, r *http.Request) {
	addr, ok := parseAddress(w, r.PathValue("address"))
	if !ok {
		return
	}
	nonce, err := strconv.ParseUint(r.PathValue("nonce"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "nonce must be a number")
		return
	}
	sl, err := a.st.GetSlot(r.Context(), addr, nonce)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such slot")
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	events, err := a.st.SlotTimeline(r.Context(), addr, nonce)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"slot": viewSlot(*sl), "events": events})
}

func parseAddress(w http.ResponseWriter, s string) (common.Address, bool) {
	if !common.IsHexAddress(s) {
		writeError(w, http.StatusBadRequest, "address must be a 0x address")
		return common.Address{}, false
	}
	return common.HexToAddress(s), true
}

func clampLimit(s string, def, max int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return min(n, max)
}

// readOnlyGuard refuses writes when the server only shows a database (another run's, a scenario's).
func (a *API) readOnlyGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.ReadOnly {
			writeError(w, http.StatusForbidden, "this server is read-only (started with -workers=false)")
			return
		}
		next(w, r)
	}
}
