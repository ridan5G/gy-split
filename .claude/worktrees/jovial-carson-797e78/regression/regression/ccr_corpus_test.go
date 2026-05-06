// Regression test #10 — CCR corpus regression.
//
// Replay every JSON sample under testdata/ccr-corpus/ through the proxy.
// For each: assert the rater received byte-identical bytes (the #1
// invariant) and the customer received byte-identical bytes (the #4
// invariant). New corpus samples are added when a real-world incident
// reveals a gap (per docs/02-regression-tests.md §10).
package regression

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/gy-split/regression/internal/harness"
)

func TestCCRCorpus_ReplayParity(t *testing.T) {
	corpusDir := filepath.Join("..", "testdata", "ccr-corpus")
	entries, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatalf("read corpus dir %s: %v", corpusDir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("no corpus samples found in %s", corpusDir)
	}

	secret := []byte("corpus-test-secret")

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := e.Name()
		t.Run(name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(corpusDir, name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}

			h := harness.New(t,
				harness.WithMaxBodyBytes(1<<20),
				harness.WithHMACSecret(secret),
			)
			defer h.Close()

			resp, err := http.Post(h.Proxy.URL, "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatalf("POST: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("forward status: got %d, want 200", resp.StatusCode)
			}

			// Forward parity (#1).
			if h.Rater.Count() != 1 {
				t.Fatalf("rater received %d, want 1", h.Rater.Count())
			}
			rec := h.Rater.Received()[0]
			if !bytes.Equal(rec.Body, body) {
				t.Fatalf("rater body mismatch (length: got %d, want %d)", len(rec.Body), len(body))
			}

			// Mirror payload parity (#4).
			if !h.WaitForMirror(1, 2*time.Second) {
				t.Fatalf("customer received %d, want 1", h.Customer.Count())
			}
			cust := h.Customer.Received()[0]
			if !bytes.Equal(cust.Body, body) {
				t.Fatalf("customer body mismatch (length: got %d, want %d)", len(cust.Body), len(body))
			}

			sig := cust.Header.Get("X-Gy-Signature")
			if !strings.HasPrefix(sig, "sha256=") {
				t.Fatalf("X-Gy-Signature: got %q, want sha256=...", sig)
			}
			gotMac, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
			if err != nil {
				t.Fatalf("hex decode: %v", err)
			}
			mac := hmac.New(sha256.New, secret)
			mac.Write(body)
			if !hmac.Equal(gotMac, mac.Sum(nil)) {
				t.Fatalf("HMAC does not verify for %s", name)
			}
		})
	}
}
