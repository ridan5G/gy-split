// Package queue is the in-memory bounded buffer that decouples the forward
// path from mirror delivery.
//
// The contract is exactly two operations:
//
//   - Offer(): non-blocking enqueue from the forward goroutine. If the buffer
//     is full, the event is dropped and gy_mirror_dropped_total is
//     incremented with reason="channel_full". The forward path NEVER blocks.
//
//   - Run(): spawn the worker pool. Each worker drains the channel and calls
//     the adapter's Send. Failures are silently dropped (with metrics) — there
//     are no retries by design.
package queue

import (
	"context"
	"sync"

	"github.com/example/gy-split/internal/metrics"
	"github.com/example/gy-split/internal/output"
)

type Queue struct {
	ch       chan output.Event
	capacity int
	workers  int
	sender   output.Adapter
}

func New(capacity, workers int, sender output.Adapter) *Queue {
	metrics.MirrorQueueCapacity.Set(float64(capacity))
	return &Queue{
		ch:       make(chan output.Event, capacity),
		capacity: capacity,
		workers:  workers,
		sender:   sender,
	}
}

// Offer attempts a non-blocking enqueue. Returns true on success. On a full
// channel, increments the channel_full drop counter and returns false.
//
// Critical safety property: this function MUST NOT block. The forward path
// calls it on the hot path and any blocking here would couple mirror health
// to billing latency.
func (q *Queue) Offer(e output.Event) bool {
	select {
	case q.ch <- e:
		metrics.MirrorQueueDepth.Set(float64(len(q.ch)))
		return true
	default:
		metrics.MirrorDropped.WithLabelValues("channel_full").Inc()
		return false
	}
}

// Run starts the worker pool and blocks until ctx is cancelled. On cancel,
// workers exit promptly; in-flight HTTP sends abort via context propagation.
func (q *Queue) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < q.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.workerLoop(ctx)
		}()
	}
	wg.Wait()
}

func (q *Queue) workerLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-q.ch:
			metrics.MirrorQueueDepth.Set(float64(len(q.ch)))
			// Errors are swallowed: the adapter has already incremented
			// the appropriate drop reason. No retry, no log spam.
			_ = q.sender.Send(ctx, e)
		}
	}
}
