// Package forward is the synchronous billing-critical path: receive a CCR,
// proxy it to the Existing CMP Rater, return the CCA verbatim.
//
// This path must be boring and reliable. It is implemented on top of
// httputil.ReverseProxy so hop-by-hop header handling, status/body streaming,
// and X-Forwarded-For are taken from the standard library.
package forward

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/example/gy-split/internal/metrics"
)

type Proxy struct {
	target  *url.URL
	timeout time.Duration
	rp      *httputil.ReverseProxy
}

// NewProxy builds a reverse proxy targeting the given upstream URL with a
// hard total timeout per request.
func NewProxy(targetURL string, timeout time.Duration) (*Proxy, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return nil, err
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.Transport = &http.Transport{
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		DisableCompression:    true,
	}
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		classifyAndCount(err)
		w.WriteHeader(http.StatusBadGateway)
	}
	return &Proxy{target: u, timeout: timeout, rp: rp}, nil
}

// ServeWithBody forwards a request whose body has already been read into the
// caller's buffer (so the tee can mirror the same bytes).
func (p *Proxy) ServeWithBody(w http.ResponseWriter, r *http.Request, body []byte) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}

	ctx, cancel := context.WithTimeout(r.Context(), p.timeout)
	defer cancel()

	fr := r.Clone(ctx)
	fr.Body = io.NopCloser(bytes.NewReader(body))
	fr.ContentLength = int64(len(body))
	fr.RequestURI = ""

	p.rp.ServeHTTP(sw, fr)

	p.recordOutcome(sw.status, time.Since(start))
}

// Pass forwards a request without buffering its body. Used for non-POST
// traffic (e.g. management probes) that does not carry a CCR to mirror.
func (p *Proxy) Pass(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}

	ctx, cancel := context.WithTimeout(r.Context(), p.timeout)
	defer cancel()

	fr := r.Clone(ctx)
	fr.RequestURI = ""

	p.rp.ServeHTTP(sw, fr)

	p.recordOutcome(sw.status, time.Since(start))
}

func (p *Proxy) recordOutcome(status int, elapsed time.Duration) {
	metrics.ForwardLatencyMs.Observe(float64(elapsed.Milliseconds()))
	if status == 0 {
		status = http.StatusOK
	}
	metrics.ForwardRequests.WithLabelValues(strconv.Itoa(status)).Inc()
}

// classifyAndCount inspects a transport-layer error from ReverseProxy and
// increments gy_forward_errors_total with the appropriate error_class label.
// Labels here MUST match the breakdown panel in docs/03-grafana-dashboards.md.
func classifyAndCount(err error) {
	if err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline exceeded"):
		metrics.ForwardErrors.WithLabelValues("upstream_timeout").Inc()
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "dns"):
		metrics.ForwardErrors.WithLabelValues("dns_error").Inc()
	case strings.Contains(msg, "connection refused"), strings.Contains(msg, "connection reset"):
		metrics.ForwardErrors.WithLabelValues("connection_error").Inc()
	default:
		metrics.ForwardErrors.WithLabelValues("upstream_error").Inc()
	}
}

// statusWriter captures the HTTP status code so we can record it after the
// ReverseProxy has finished writing the response.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}
