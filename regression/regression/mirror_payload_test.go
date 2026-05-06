// Regression test #4 — mirror payload parity.
//
// The customer must receive the upstream-sent body byte-identical, plus
// the documented headers (X-Gy-Event-Id, X-Gy-Mirror-Ts, Content-Type).
// When HMAC is enabled the X-Gy-Signature must verify against the body
// using the configured secret.
package regression

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/example/gy-split/regression/internal/harness"
)

func TestMirrorPayload_ByteIdenticalBody(t *testing.T) {
	h := harness.New(t)
	defer h.Close()

	body := []byte(`{"ccr-update":{"id":"evt-payload-1","imsi":"001010000000020","charging-id":11,"used":{"in":1,"out":2},"requested":{"in":1,"out":2},"session-id":"sess-payload"}}`)

	resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()

	if !h.WaitForMirror(1, 2*time.Second) {
		t.Fatalf("customer received %d, want 1", h.Customer.Count())
	}
	rec := h.Customer.Received()[0]

	if !bytes.Equal(rec.Body, body) {
		t.Errorf("body mismatch\n  got:  %q\n  want: %q", rec.Body, body)
	}
	if got := rec.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type: got %q, want application/json", got)
	}
	if got := rec.Header.Get("X-Gy-Event-Id"); got != "evt-payload-1" {
		t.Errorf("X-Gy-Event-Id: got %q, want evt-payload-1", got)
	}
	ts := rec.Header.Get("X-Gy-Mirror-Ts")
	if ts == "" {
		t.Error("X-Gy-Mirror-Ts: missing")
	} else if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Errorf("X-Gy-Mirror-Ts: not RFC3339Nano: %v", err)
	}
	if got := rec.Header.Get("X-Gy-Version"); got != "1" {
		t.Errorf("X-Gy-Version: got %q, want 1", got)
	}
	// HMAC was disabled — header must NOT be present.
	if got := rec.Header.Get("X-Gy-Signature"); got != "" {
		t.Errorf("X-Gy-Signature unexpectedly set when HMAC disabled: %q", got)
	}
}

func TestMirrorPayload_HMACVerifies(t *testing.T) {
	secret := []byte("regression-test-secret-key-A")
	h := harness.New(t, harness.WithHMACSecret(secret))
	defer h.Close()

	body := []byte(`{"ccr-update":{"id":"evt-payload-hmac","imsi":"001010000000021","charging-id":12,"used":{"in":3,"out":4},"requested":{"in":1,"out":2},"session-id":"sess-payload-h"}}`)

	resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()

	if !h.WaitForMirror(1, 2*time.Second) {
		t.Fatalf("customer received %d, want 1", h.Customer.Count())
	}
	rec := h.Customer.Received()[0]

	sig := rec.Header.Get("X-Gy-Signature")
	if !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("X-Gy-Signature: got %q, want sha256=...", sig)
	}
	gotMac, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		t.Fatalf("X-Gy-Signature: hex decode: %v", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(rec.Body)
	wantMac := mac.Sum(nil)
	if !hmac.Equal(gotMac, wantMac) {
		t.Errorf("X-Gy-Signature does not verify against body with the configured secret")
	}
}
