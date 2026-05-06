// Package mockcustomer is the configurable receiver used in place of the
// real customer webhook for regression tests #3, #4, #5, #8. It records
// every received request and exposes knobs for slow / failing / blocking
// behavior.
package mockcustomer

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

type Received struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type Customer struct {
	srv *httptest.Server

	mu       sync.Mutex
	received []Received
	status   int
	delay    time.Duration
	block    chan struct{} // when non-nil, handler blocks on it before responding
}

func New() *Customer {
	c := &Customer{status: http.StatusOK}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	return c
}

func (c *Customer) URL() string { return c.srv.URL }

func (c *Customer) Close() {
	c.Unblock()
	c.srv.Close()
}

// RespondWith makes the next requests reply with the given HTTP status.
func (c *Customer) RespondWith(status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = status
}

// Delay adds an artificial latency to every response.
func (c *Customer) Delay(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delay = d
}

// Block makes every subsequent request hang until Unblock is called. Used
// by test #5 to saturate the proxy's mirror channel.
func (c *Customer) Block() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.block == nil {
		c.block = make(chan struct{})
	}
}

func (c *Customer) Unblock() {
	c.mu.Lock()
	ch := c.block
	c.block = nil
	c.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (c *Customer) Received() []Received {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Received, len(c.received))
	copy(out, c.received)
	return out
}

func (c *Customer) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.received)
}

func (c *Customer) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()

	c.mu.Lock()
	c.received = append(c.received, Received{
		Method: req.Method,
		Path:   req.URL.Path,
		Header: req.Header.Clone(),
		Body:   append([]byte(nil), body...),
	})
	delay := c.delay
	status := c.status
	block := c.block
	c.mu.Unlock()

	if block != nil {
		select {
		case <-block:
		case <-req.Context().Done():
			return
		}
	}
	if delay > 0 {
		time.Sleep(delay)
	}
	w.WriteHeader(status)
}
