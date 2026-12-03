package relayer_test

import (
	"context"
	"testing"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/relayer"
)

func TestInstancesShareSignersWithoutGaps(t *testing.T) {
	w := newWorld(t, evenly(5)...)
	for _, name := range []string{"relayer-1", "relayer-2", "relayer-3"} {
		w.start(name, nil)
	}
	const n = 300
	w.enqueue(0, n)
	w.waitConfirmed(n, 90*time.Second)
	w.verify()

	by, err := w.st.AssignmentsByInstance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("nonces handed out per instance: %v", by)
	if len(by) < 2 {
		t.Errorf("one instance did all the work: %v", by)
	}
}

func TestCrashedInstanceIsReplaced(t *testing.T) {
	w := newWorld(t, evenly(3)...)
	crash := w.start("relayer-a", func(c *relayer.Config) { c.CrashOnStop = true })
	time.Sleep(300 * time.Millisecond) // let relayer-a take every signer first
	w.start("relayer-b", nil)

	const n = 150
	w.enqueue(0, n)
	w.waitConfirmed(30, 60*time.Second)
	crash() // relayer-a dies holding its leases and maybe some signed but unsent transactions
	w.enqueue(n, 50)
	w.waitConfirmed(n+50, 90*time.Second)

	for _, v := range w.verify() {
		if v.LeaseOwner == nil || *v.LeaseOwner != "relayer-b" {
			t.Errorf("%s is held by %v after relayer-a died", v.Label, v.LeaseOwner)
		}
	}
}
