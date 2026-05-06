// Package output defines the interface mirror events flow through to reach
// downstream consumers (customer webhook, future Kafka, future WebSocket).
//
// The interface is deliberately tiny: an adapter takes a buffered Event and
// must complete (success or failure) within its own bounded timeout. There are
// no retries — that contract is enforced by callers, not by adapters.
package output

import "context"

// Event is the unit of work flowing through the mirror path. It is the
// upstream-sent body, plus a couple of metadata fields lifted out for
// adapters that emit them as headers (e.g. http_webhook).
type Event struct {
	// Body is the raw JSON bytes the upstream sent. Mirrored byte-identical.
	Body []byte

	// EventID is the best-effort id field parsed from the payload. May be
	// empty if the body did not parse or did not carry an id.
	EventID string

	// ReceivedAt is the proxy receive time, ISO-8601 UTC.
	ReceivedAt string
}

// Adapter is what main.go wires into the queue's worker pool. Implementations
// MUST NOT retry, MUST respect their own timeout, and MUST be safe for
// concurrent use across many worker goroutines.
type Adapter interface {
	Name() string
	Send(ctx context.Context, e Event) error
}
