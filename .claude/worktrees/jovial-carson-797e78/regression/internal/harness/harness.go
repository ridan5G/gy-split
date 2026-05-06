// Package harness wires the proxy under test against in-process
// mock-rater and mock-customer servers. Each test builds a fresh harness
// and tears it down with Close so tests do not share goroutine state.
package harness

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/example/gy-split/internal/forward"
	"github.com/example/gy-split/internal/output"
	"github.com/example/gy-split/internal/queue"
	gytee "github.com/example/gy-split/internal/tee"

	"github.com/example/gy-split/regression/internal/mockcustomer"
	"github.com/example/gy-split/regression/internal/mockrater"
)

const TestVersion = "regression-test"

type Options struct {
	ForwardTimeout    time.Duration
	MirrorQueueCap    int
	MirrorWorkers     int
	MirrorSendTimeout time.Duration
	MaxBodyBytes      int64
	HMACSecret        []byte
}

func defaultOptions() Options {
	return Options{
		ForwardTimeout:    5 * time.Second,
		MirrorQueueCap:    1024,
		MirrorWorkers:     4,
		MirrorSendTimeout: 2 * time.Second,
		MaxBodyBytes:      1 << 20, // 1 MiB; bigger than the corpus' large sample
	}
}

type Option func(*Options)

func WithMirrorQueueCap(n int) Option        { return func(o *Options) { o.MirrorQueueCap = n } }
func WithMirrorWorkers(n int) Option         { return func(o *Options) { o.MirrorWorkers = n } }
func WithMirrorSendTimeout(d time.Duration) Option {
	return func(o *Options) { o.MirrorSendTimeout = d }
}
func WithForwardTimeout(d time.Duration) Option { return func(o *Options) { o.ForwardTimeout = d } }
func WithHMACSecret(s []byte) Option            { return func(o *Options) { o.HMACSecret = s } }
func WithMaxBodyBytes(n int64) Option           { return func(o *Options) { o.MaxBodyBytes = n } }

type Harness struct {
	Proxy    *httptest.Server
	Rater    *mockrater.Rater
	Customer *mockcustomer.Customer
	Queue    *queue.Queue
	Adapter  *output.HTTPWebhook
	Options  Options

	cancelWorkers context.CancelFunc
	workersDone   chan struct{}
}

// New builds a fresh harness: mock rater + mock customer + proxy adapter +
// queue + tee handler + httptest server fronting it. Caller MUST defer
// h.Close().
func New(t *testing.T, opts ...Option) *Harness {
	t.Helper()
	o := defaultOptions()
	for _, opt := range opts {
		opt(&o)
	}

	rater := mockrater.New()
	customer := mockcustomer.New()

	fwd, err := forward.NewProxy(rater.URL(), o.ForwardTimeout)
	if err != nil {
		rater.Close()
		customer.Close()
		t.Fatalf("forward.NewProxy: %v", err)
	}

	adapter := output.NewHTTPWebhook(customer.URL(), o.HMACSecret, o.MirrorSendTimeout, TestVersion)
	q := queue.New(o.MirrorQueueCap, o.MirrorWorkers, adapter)
	handler := gytee.NewHandler(fwd, q, o.MaxBodyBytes)
	srv := httptest.NewServer(handler)

	workerCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		q.Run(workerCtx)
		close(done)
	}()

	return &Harness{
		Proxy:         srv,
		Rater:         rater,
		Customer:      customer,
		Queue:         q,
		Adapter:       adapter,
		Options:       o,
		cancelWorkers: cancel,
		workersDone:   done,
	}
}

func (h *Harness) Close() {
	h.Proxy.Close()
	h.cancelWorkers()
	<-h.workersDone
	h.Customer.Close()
	h.Rater.Close()
}

// WaitForMirror polls until either count requests have reached the
// customer mock or the deadline elapses. Returns whether the count was
// hit.
func (h *Harness) WaitForMirror(count int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if h.Customer.Count() >= count {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return h.Customer.Count() >= count
}
