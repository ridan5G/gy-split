// Package mockrater is a tiny stand-in for the Existing CMP Rater used by
// the regression suite. It records every received HTTP request verbatim
// so tests can assert byte-for-byte forward parity (regression test #1).
package mockrater

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
)

// Received is one captured request. Fields are populated as the rater saw
// them on the wire — no normalization, no header re-ordering.
type Received struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Rater is the mock. Build one with New, then point the proxy at URL().
type Rater struct {
	srv *httptest.Server

	mu       sync.Mutex
	received []Received

	// CCA is the canned response body the rater returns. Defaults to a
	// minimal valid CCA JSON object.
	cca []byte
}

func New() *Rater {
	r := &Rater{cca: []byte(`{"cca-update":{"result-code":2001}}`)}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	return r
}

func (r *Rater) URL() string { return r.srv.URL }

func (r *Rater) Close() { r.srv.Close() }

// SetCCA changes the bytes returned to the upstream. Call before sending
// any request you intend to assert on.
func (r *Rater) SetCCA(b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cca = append([]byte(nil), b...)
}

// Received returns a snapshot of all requests received so far.
func (r *Rater) Received() []Received {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Received, len(r.received))
	copy(out, r.received)
	return out
}

func (r *Rater) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.received)
}

func (r *Rater) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()

	rec := Received{
		Method: req.Method,
		Path:   req.URL.Path,
		Header: req.Header.Clone(),
		Body:   append([]byte(nil), body...),
	}

	r.mu.Lock()
	r.received = append(r.received, rec)
	cca := r.cca
	r.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, bytes.NewReader(cca))
}
