// Regression test #5 — drop-on-overflow.
//
// Saturate the in-memory mirror channel and assert:
//   - overflow events are dropped with reason="channel_full"
//   - the process does not panic
//   - goroutines return to baseline once the customer unblocks
//   - the forward path is unaffected throughout
package regression

import (
	"bytes"
	"net/http"
	"runtime"
	"testing"
	"time"

	gymetrics "github.com/example/gy-split/internal/metrics"
	"github.com/example/gy-split/regression/internal/harness"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestDropOnOverflow_ChannelFullCounted(t *testing.T) {
	const queueCap = 8
	const workers = 1
	const events = 200

	gBefore := runtime.NumGoroutine()

	h := harness.New(t,
		harness.WithMirrorQueueCap(queueCap),
		harness.WithMirrorWorkers(workers),
		harness.WithMirrorSendTimeout(30*time.Second), // keep the worker stuck
	)
	closed := false
	defer func() {
		if !closed {
			h.Close()
		}
	}()
	h.Customer.Block()

	body := []byte(`{"ccr-update":{"id":"evt-drop","imsi":"001010000000030","charging-id":21,"used":{"in":1,"out":2},"requested":{"in":1,"out":2},"session-id":"sess-drop"}}`)

	beforeFull := testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("channel_full"))

	for i := 0; i < events; i++ {
		resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST %d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("forward status on req %d: %d, want 200 (mirror back-pressure leaked)", i, resp.StatusCode)
		}
	}

	if h.Rater.Count() != events {
		t.Errorf("rater received %d, want %d (forward path affected by mirror saturation)", h.Rater.Count(), events)
	}

	afterFull := testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("channel_full"))
	dropped := afterFull - beforeFull

	// We expect at least events - queueCap - workers - some-slack drops.
	// One worker is stuck on the blocked customer; it has consumed at
	// most one event off the channel before stalling. The channel can
	// hold queueCap. So at least events-queueCap-1 must have been
	// dropped.
	want := float64(events - queueCap - workers - 4)
	if dropped < want {
		t.Errorf("channel_full drops = %.0f, want >= %.0f (events=%d, cap=%d, workers=%d)",
			dropped, want, events, queueCap, workers)
	}

	// Release the blocked customer; closing the harness will then drain
	// the queue cleanly.
	h.Customer.Unblock()
	h.Close()
	closed = true

	// Goroutines should return to baseline within 10s of unblock + close.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		// Allow some slack — http.Server's persistent connection goroutines
		// may take a moment to wind down.
		if runtime.NumGoroutine()-gBefore < 10 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("goroutine count did not return near baseline within 10s: before=%d, after=%d",
		gBefore, runtime.NumGoroutine())
}
