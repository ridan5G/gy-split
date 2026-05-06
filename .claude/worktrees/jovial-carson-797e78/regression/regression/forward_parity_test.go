// Regression test #1 — forward parity.
//
// Replay a known CCR through the proxy and assert the mock rater received
// byte-identical bytes (body, method, path) and the upstream got the
// rater's CCA back unchanged. Any failure here blocks deploy per
// docs/02-regression-tests.md §1.
package regression

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/example/gy-split/regression/internal/harness"
)

func TestForwardParity_ByteIdentical(t *testing.T) {
	h := harness.New(t)
	defer h.Close()

	body := []byte(`{"ccr-update":{"id":"evt-parity-1","imsi":"001010000000099","charging-id":777,"used":{"in":1,"out":2},"requested":{"in":1048576,"out":1048576},"session-id":"sess-parity"}}`)
	cca := []byte(`{"cca-update":{"result-code":2001,"id":"evt-parity-1"}}`)
	h.Rater.SetCCA(cca)

	resp, err := http.Post(h.Proxy.URL+"/ccr-update", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: got %d, want 200", resp.StatusCode)
	}

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if !bytes.Equal(got, cca) {
		t.Fatalf("upstream got CCA != rater CCA\n  got:  %q\n  want: %q", got, cca)
	}

	// Rater must have received exactly one request, byte-identical.
	rec := h.Rater.Received()
	if len(rec) != 1 {
		t.Fatalf("rater received %d requests, want 1", len(rec))
	}
	if rec[0].Method != http.MethodPost {
		t.Errorf("rater method: got %s, want POST", rec[0].Method)
	}
	if rec[0].Path != "/ccr-update" {
		t.Errorf("rater path: got %s, want /ccr-update", rec[0].Path)
	}
	if !bytes.Equal(rec[0].Body, body) {
		t.Errorf("rater body mismatch\n  got:  %q\n  want: %q", rec[0].Body, body)
	}
	if ct := rec[0].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("rater Content-Type: got %q, want application/json", ct)
	}

	// Wait for mirror enqueue+send to complete; the customer should also
	// have received the same body. (Forward parity is the assertion here,
	// but a missing mirror would indicate a wiring regression.)
	if !h.WaitForMirror(1, 2*time.Second) {
		t.Fatalf("customer received %d, want 1", h.Customer.Count())
	}
	if mirrored := h.Customer.Received()[0].Body; !bytes.Equal(mirrored, body) {
		t.Errorf("customer body mismatch\n  got:  %q\n  want: %q", mirrored, body)
	}
}

func TestForwardParity_NonPostPassesThrough(t *testing.T) {
	h := harness.New(t)
	defer h.Close()

	resp, err := http.Get(h.Proxy.URL + "/some/path?q=1")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if h.Rater.Count() != 1 {
		t.Fatalf("rater received %d, want 1 (non-POST should still forward)", h.Rater.Count())
	}
	rec := h.Rater.Received()[0]
	if rec.Method != http.MethodGet {
		t.Errorf("method: got %s, want GET", rec.Method)
	}
	// httputil.ReverseProxy preserves path + query.
	if !strings.HasPrefix(rec.Path, "/some/path") {
		t.Errorf("path: got %s, want /some/path...", rec.Path)
	}
	if h.Customer.Count() != 0 {
		t.Errorf("customer received %d for a non-POST, want 0", h.Customer.Count())
	}
}
