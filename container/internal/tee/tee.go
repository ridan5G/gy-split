// Package tee is the HTTP handler that joins the forward and mirror paths.
//
// On every POST: read the body once, hand a copy to the mirror queue with a
// non-blocking enqueue, then forward synchronously to the upstream rater.
// The mirror enqueue happens BEFORE the forward call so a forward failure
// (e.g. the rater is down) still produces an attempted-but-undelivered mirror
// for visibility.
package tee

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/example/gy-split/internal/forward"
	"github.com/example/gy-split/internal/metrics"
	"github.com/example/gy-split/internal/output"
	"github.com/example/gy-split/internal/queue"
)

type Handler struct {
	fwd          *forward.Proxy
	q            *queue.Queue
	maxBodyBytes int64
}

func NewHandler(fwd *forward.Proxy, q *queue.Queue, maxBodyBytes int64) *Handler {
	return &Handler{fwd: fwd, q: q, maxBodyBytes: maxBodyBytes}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only POST carries CCR-update payloads. Everything else passes through
	// untouched — we do not want to surprise an upstream that probes /
	// or sends an OPTIONS.
	if r.Method != http.MethodPost || r.Body == nil {
		h.fwd.Pass(w, r)
		return
	}

	receivedAt := time.Now().UTC().Format(time.RFC3339Nano)

	body, err := io.ReadAll(io.LimitReader(r.Body, h.maxBodyBytes+1))
	_ = r.Body.Close()
	if err != nil {
		metrics.ForwardRequests.WithLabelValues("400").Inc()
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > h.maxBodyBytes {
		metrics.ForwardRequests.WithLabelValues("413").Inc()
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}

	// Mirror first: non-blocking enqueue. Returning false here means the
	// channel is full and the drop counter has already been incremented.
	metrics.MirrorReceived.Inc()
	h.q.Offer(output.Event{
		Body:       body,
		EventID:    parseEventID(body),
		ReceivedAt: receivedAt,
	})

	// Forward: synchronous, must succeed for billing.
	h.fwd.ServeWithBody(w, r, body)
}

// parseEventID does a best-effort lookup of ccr-update.id from the upstream
// payload. Used for the X-Gy-Event-Id header. Returns "" on any failure
// (per docs/08, customers must tolerate an empty id).
func parseEventID(body []byte) string {
	var env struct {
		Update struct {
			ID json.RawMessage `json:"id"`
		} `json:"ccr-update"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return ""
	}
	raw := env.Update.ID
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return string(raw)
}
