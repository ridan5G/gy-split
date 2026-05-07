// Command gy-tee is the Gy-split transparent reverse proxy.
//
// See docs/01-gy-split.md for the design. The binary:
//   - listens for HTTP POSTs from the upstream PCEF/sender,
//   - forwards each request synchronously to the Existing CMP Rater,
//   - in parallel, enqueues a copy of the body for fire-and-forget delivery
//     to the customer webhook via the configured output adapter.
//
// Configuration is via environment variables (see docs/01-gy-split.md
// "Configuration & secrets"). Secrets (WEBHOOK_URL, WEBHOOK_HMAC_SECRET) are
// expected to be injected from OCI Vault by the deployment.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/example/gy-split/internal/forward"
	"github.com/example/gy-split/internal/output"
	"github.com/example/gy-split/internal/queue"
	"github.com/example/gy-split/internal/tee"
)

const version = "0.1.0"

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	fwd, err := forward.NewProxy(cfg.upstreamTargetURL, cfg.forwardTimeout)
	if err != nil {
		log.Fatalf("forward: %v", err)
	}

	sender, err := buildAdapter(cfg)
	if err != nil {
		log.Fatalf("adapter: %v", err)
	}

	q := queue.New(cfg.mirrorQueueCap, cfg.mirrorWorkers, sender)
	teeHandler := tee.NewHandler(fwd, q, cfg.maxBodyBytes)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("/", teeHandler)

	srv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.forwardTimeout + 2*time.Second,
		WriteTimeout:      cfg.forwardTimeout + 2*time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Workers run on their own context so they keep draining while the HTTP
	// server is gracefully shutting down (otherwise events enqueued by
	// in-flight handlers during shutdown would all be orphaned).
	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	workersDone := make(chan struct{})
	go func() {
		q.Run(workerCtx)
		close(workersDone)
	}()

	go func() {
		log.Printf("Gy-tee %s listening on %s -> %s", version, cfg.listenAddr, cfg.upstreamTargetURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	<-sigCtx.Done()
	log.Printf("shutdown signal received")

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("http shutdown: %v", err)
	}

	cancelWorkers()
	<-workersDone
	log.Printf("clean shutdown complete")
}

type config struct {
	listenAddr        string
	upstreamTargetURL string
	forwardTimeout    time.Duration
	outputAdapter     string
	webhookURL        string
	hmacSecret        []byte
	mirrorQueueCap    int
	mirrorWorkers     int
	mirrorSendTimeout time.Duration
	maxBodyBytes      int64
}

func loadConfig() (config, error) {
	c := config{
		listenAddr:        envOr("LISTEN_ADDR", ":8080"),
		upstreamTargetURL: os.Getenv("UPSTREAM_TARGET_URL"),
		outputAdapter:     envOr("OUTPUT_ADAPTER", "http_webhook"),
		webhookURL:        os.Getenv("WEBHOOK_URL"),
		hmacSecret:        []byte(os.Getenv("WEBHOOK_HMAC_SECRET")),
	}
	if c.upstreamTargetURL == "" {
		return c, errors.New("UPSTREAM_TARGET_URL is required")
	}
	if err := ensureNoLoop(c.listenAddr, c.upstreamTargetURL); err != nil {
		return c, err
	}

	var err error
	if c.forwardTimeout, err = msEnv("FORWARD_TIMEOUT_MS", 5000); err != nil {
		return c, err
	}
	if c.mirrorSendTimeout, err = msEnv("MIRROR_SEND_TIMEOUT_MS", 2000); err != nil {
		return c, err
	}
	if c.mirrorQueueCap, err = intEnv("MIRROR_QUEUE_CAP", 50000); err != nil {
		return c, err
	}
	if c.mirrorWorkers, err = intEnv("MIRROR_WORKERS", 16); err != nil {
		return c, err
	}
	maxBody, err := intEnv("MAX_BODY_BYTES", 64*1024)
	if err != nil {
		return c, err
	}
	c.maxBodyBytes = int64(maxBody)
	return c, nil
}

func buildAdapter(cfg config) (output.Adapter, error) {
	switch cfg.outputAdapter {
	case "http_webhook":
		if cfg.webhookURL == "" {
			return nil, errors.New("WEBHOOK_URL is required for http_webhook adapter")
		}
		if !strings.HasPrefix(cfg.webhookURL, "https://") {
			return nil, errors.New("WEBHOOK_URL must use https://")
		}
		return output.NewHTTPWebhook(cfg.webhookURL, cfg.hmacSecret, cfg.mirrorSendTimeout, version), nil
	default:
		return nil, fmt.Errorf("unknown OUTPUT_ADAPTER %q", cfg.outputAdapter)
	}
}

// ensureNoLoop rejects an UPSTREAM_TARGET_URL that points back at this
// proxy's own listener. A loop would forward every CCR back into the
// proxy, exhaust connections, and silently break billing — fail-closed
// startup is the only safe behavior (docs/02-regression-tests.md §7).
//
// The check is intentionally narrow: same port, AND the target host is
// either empty/loopback/unspecified (meaning "this machine"). A
// listen-on-all-interfaces deploy (LISTEN_ADDR=":8080") still catches the
// common misconfig where someone copy-pastes the proxy URL into
// UPSTREAM_TARGET_URL.
func ensureNoLoop(listenAddr, targetURL string) error {
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		return nil
	}
	targetHost, targetPort, err := net.SplitHostPort(u.Host)
	if err != nil {
		targetHost = u.Hostname()
		switch u.Scheme {
		case "http":
			targetPort = "80"
		case "https":
			targetPort = "443"
		default:
			return nil
		}
	}
	_, listenPort, err := net.SplitHostPort(listenAddr)
	if err != nil || listenPort == "" {
		return nil
	}
	if targetPort != listenPort {
		return nil
	}
	if !isLocalHost(targetHost) {
		return nil
	}
	return fmt.Errorf("UPSTREAM_TARGET_URL %q targets the proxy's own listener (port %s) — refusing to start", targetURL, listenPort)
}

func isLocalHost(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsUnspecified()
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("invalid int for %s: %w", key, err)
	}
	return n, nil
}

func msEnv(key string, defMs int) (time.Duration, error) {
	n, err := intEnv(key, defMs)
	if err != nil {
		return 0, err
	}
	return time.Duration(n) * time.Millisecond, nil
}
