package output

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/example/gy-split/internal/metrics"
)

// HTTPWebhook is the launch mirror adapter: POST the event body to the
// customer's HTTPS URL, optionally HMAC-sign, hard timeout, no retry.
type HTTPWebhook struct {
	url        string
	hmacSecret []byte
	timeout    time.Duration
	userAgent  string
	version    string
	client     *http.Client
}

// NewHTTPWebhook builds an HTTPWebhook adapter. hmacSecret may be nil/empty
// to disable signing.
func NewHTTPWebhook(url string, hmacSecret []byte, timeout time.Duration, version string) *HTTPWebhook {
	return &HTTPWebhook{
		url:        url,
		hmacSecret: hmacSecret,
		timeout:    timeout,
		version:    version,
		userAgent:  "Gy-split/" + version,
		client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
				DisableCompression:  true,
			},
		},
	}
}

func (h *HTTPWebhook) Name() string { return "http_webhook" }

// Send POSTs the event body to the configured webhook URL with a hard
// timeout. Failure modes are recorded into the gy_mirror_dropped_total
// counter (channel_full is incremented at queue admission, not here).
func (h *HTTPWebhook) Send(ctx context.Context, e Event) error {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(e.Body))
	if err != nil {
		metrics.MirrorDropped.WithLabelValues("send_error").Inc()
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", h.userAgent)
	req.Header.Set("X-Gy-Event-Id", e.EventID)
	req.Header.Set("X-Gy-Mirror-Ts", e.ReceivedAt)
	req.Header.Set("X-Gy-Version", "1")

	if len(h.hmacSecret) > 0 {
		sig, err := signHMAC(h.hmacSecret, e.Body)
		if err != nil {
			metrics.MirrorHmacFailures.Inc()
			metrics.MirrorDropped.WithLabelValues("send_error").Inc()
			return err
		}
		req.Header.Set("X-Gy-Signature", "sha256="+sig)
	}

	start := time.Now()
	resp, err := h.client.Do(req)
	metrics.MirrorSendLatencyMs.Observe(float64(time.Since(start).Milliseconds()))

	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			metrics.MirrorDropped.WithLabelValues("timeout").Inc()
		} else {
			metrics.MirrorDropped.WithLabelValues("send_error").Inc()
		}
		return err
	}
	defer resp.Body.Close()
	// Drain so the connection can be reused. Bounded read; we do not care
	// about the body content (per docs/08 the customer's response body is
	// never interpreted).
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	metrics.MirrorSend.WithLabelValues(strconv.Itoa(resp.StatusCode)).Inc()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		metrics.MirrorDropped.WithLabelValues("non_2xx").Inc()
		return fmt.Errorf("non-2xx response: %d", resp.StatusCode)
	}
	return nil
}

func signHMAC(secret, body []byte) (string, error) {
	mac := hmac.New(sha256.New, secret)
	if _, err := mac.Write(body); err != nil {
		return "", err
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}
