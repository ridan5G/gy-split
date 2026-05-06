// Regression test #3 — mirror isolation.
//
// A failing customer endpoint MUST NOT leak into the forward path. Send a
// volume of CCRs while the customer mock returns 5xx and assert that
// forward-path success rate and latency distribution are unchanged versus
// a happy-customer baseline run, and that send_error / non_2xx drops
// rise as expected.
package regression

import (
	"bytes"
	"net/http"
	"sort"
	"testing"
	"time"

	gymetrics "github.com/example/gy-split/internal/metrics"
	"github.com/example/gy-split/regression/internal/harness"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMirrorIsolation_CustomerFailingDoesNotAffectForward(t *testing.T) {
	const N = 200
	body := []byte(`{"ccr-update":{"id":"evt-iso-1","imsi":"001010000000010","charging-id":1,"used":{"in":1,"out":1},"requested":{"in":1,"out":1},"session-id":"sess-iso"}}`)

	// Baseline: customer is healthy.
	baselineP99 := runForwardLoad(t, N, body, http.StatusOK, 0)

	// Failure: customer returns 500. Forward path must be unaffected.
	beforeNon2xx := testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("non_2xx"))
	failureP99 := runForwardLoad(t, N, body, http.StatusInternalServerError, 0)
	afterNon2xx := testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("non_2xx"))

	// Forward latency must not regress meaningfully when the customer
	// fails. We allow a generous slack (4x) because absolute numbers in a
	// CI runner are noisy at this small N. The point is to catch a
	// regression where the forward path *waits* on the mirror.
	if failureP99 > 4*baselineP99 && failureP99 > 50*time.Millisecond {
		t.Errorf("forward p99 regressed under customer failure: baseline=%s, failure=%s",
			baselineP99, failureP99)
	}

	delta := afterNon2xx - beforeNon2xx
	if delta < float64(N)*0.5 {
		t.Errorf("non_2xx drops only rose by %.0f, expected ~%d", delta, N)
	}
}

func TestMirrorIsolation_CustomerTimeoutDoesNotAffectForward(t *testing.T) {
	const N = 50
	body := []byte(`{"ccr-update":{"id":"evt-iso-2","imsi":"001010000000011","charging-id":2,"used":{"in":1,"out":1},"requested":{"in":1,"out":1},"session-id":"sess-iso-2"}}`)

	h := harness.New(t,
		harness.WithMirrorSendTimeout(50*time.Millisecond),
		harness.WithMirrorWorkers(2),
	)
	defer h.Close()
	h.Customer.Delay(500 * time.Millisecond) // far longer than the send timeout

	beforeTimeout := testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("timeout"))
	for i := 0; i < N; i++ {
		resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST %d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("forward status %d, want 200", resp.StatusCode)
		}
	}
	if h.Rater.Count() != N {
		t.Errorf("rater received %d, want %d (forward path affected by mirror timeout)", h.Rater.Count(), N)
	}

	// Allow workers time to time out their in-flight sends.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("timeout"))-beforeTimeout >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if testutil.ToFloat64(gymetrics.MirrorDropped.WithLabelValues("timeout"))-beforeTimeout < 1 {
		t.Errorf("expected at least one timeout drop, got 0")
	}
}

// runForwardLoad sends n requests through a fresh harness whose customer
// returns status with delay, and returns the p99 forward latency.
func runForwardLoad(t *testing.T, n int, body []byte, status int, delay time.Duration) time.Duration {
	t.Helper()
	h := harness.New(t)
	defer h.Close()
	h.Customer.RespondWith(status)
	if delay > 0 {
		h.Customer.Delay(delay)
	}

	durs := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		start := time.Now()
		resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST %d: %v", i, err)
		}
		_ = resp.Body.Close()
		durs = append(durs, time.Since(start))
		if resp.StatusCode != http.StatusOK {
			t.Errorf("forward status %d, want 200 (req %d)", resp.StatusCode, i)
		}
	}
	if h.Rater.Count() != n {
		t.Errorf("rater received %d, want %d", h.Rater.Count(), n)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p99 := durs[(len(durs)*99)/100]
	return p99
}
