// Regression test #8 — secret rotation.
//
// Two assertions, depending on what the proxy supports:
//
//   - Static: instantiating two HTTPWebhook adapters with different
//     secrets produces two correctly-signed signatures. Always runs.
//
//   - Live: rotating the secret on a running adapter without restart
//     emits the new signature for subsequent events. The current
//     HTTPWebhook struct holds hmacSecret as an unexported field with no
//     setter; this sub-test skips with a Skipf pointing at the missing
//     SetSecret method until the proxy implements live rotation.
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

func TestSecretRotation_StaticSecretsProduceDistinctValidSignatures(t *testing.T) {
	body := []byte(`{"ccr-update":{"id":"evt-rot-1","imsi":"001010000000040","charging-id":31,"used":{"in":1,"out":2},"requested":{"in":1,"out":2},"session-id":"sess-rot"}}`)

	secretA := []byte("rotation-secret-A")
	secretB := []byte("rotation-secret-B")

	sigA := captureSignature(t, secretA, body)
	sigB := captureSignature(t, secretB, body)

	if sigA == sigB {
		t.Fatalf("rotation produced identical signatures across distinct secrets — HMAC is not body+key dependent")
	}
	verifyHMAC(t, secretA, body, sigA)
	verifyHMAC(t, secretB, body, sigB)
}

func TestSecretRotation_LiveRotationOnRunningAdapter(t *testing.T) {
	t.Skip("requires proxy change: HTTPWebhook needs a SetSecret([]byte) method to rotate without restart; see container/internal/output/http_webhook.go:21")
}

func captureSignature(t *testing.T, secret, body []byte) string {
	t.Helper()
	h := harness.New(t, harness.WithHMACSecret(secret))
	defer h.Close()

	resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()

	if !h.WaitForMirror(1, 2*time.Second) {
		t.Fatalf("customer received %d, want 1", h.Customer.Count())
	}
	sig := h.Customer.Received()[0].Header.Get("X-Gy-Signature")
	if !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("X-Gy-Signature: got %q, want sha256=...", sig)
	}
	return sig
}

func verifyHMAC(t *testing.T, secret, body []byte, sig string) {
	t.Helper()
	gotMac, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		t.Fatalf("hex decode: %v", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(gotMac, mac.Sum(nil)) {
		t.Fatalf("signature does not verify against secret + body")
	}
}
