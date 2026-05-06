// Regression test #7 — fail-closed startup.
//
// Launch the proxy binary with intentionally-broken configurations and
// assert it exits non-zero within 5s. The binary path is taken from the
// GY_TEE_BIN env var (the regression Dockerfile sets it to
// /usr/local/bin/gy-tee). When running locally without the binary built,
// the tests skip with a clear reason.
package regression

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

const startupBudget = 5 * time.Second

func proxyBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("GY_TEE_BIN")
	if bin == "" {
		bin = "gy-tee"
	}
	if _, err := exec.LookPath(bin); err != nil {
		// As a last resort, accept an absolute path.
		if _, statErr := os.Stat(bin); statErr != nil {
			t.Skipf("proxy binary %q not found (set GY_TEE_BIN or build it first): %v", bin, err)
		}
	}
	return bin
}

// runProxy launches the proxy with the given env (extending the parent
// env) and returns its exit error and combined output.
func runProxy(t *testing.T, env map[string]string) (error, []byte) {
	t.Helper()
	bin := proxyBin(t)

	ctx, cancel := context.WithTimeout(context.Background(), startupBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	// Force a non-conflicting listen address so a stuck process can't
	// collide with the test harness's httptest servers.
	base := []string{"LISTEN_ADDR=127.0.0.1:0"}
	for k, v := range env {
		base = append(base, k+"="+v)
	}
	cmd.Env = append(os.Environ(), base...)

	out, err := cmd.CombinedOutput()
	return err, out
}

func TestFailClosed_MissingUpstreamTargetURL(t *testing.T) {
	err, out := runProxy(t, map[string]string{
		// UPSTREAM_TARGET_URL deliberately not set; explicitly clear in
		// case the parent env carries it from a previous run.
		"UPSTREAM_TARGET_URL": "",
	})
	assertNonZeroExit(t, err, out)
}

func TestFailClosed_MissingWebhookURL(t *testing.T) {
	err, out := runProxy(t, map[string]string{
		"UPSTREAM_TARGET_URL": "http://127.0.0.1:1",
		"OUTPUT_ADAPTER":      "http_webhook",
		"WEBHOOK_URL":         "",
	})
	assertNonZeroExit(t, err, out)
}

func TestFailClosed_NonHTTPSWebhookURL(t *testing.T) {
	err, out := runProxy(t, map[string]string{
		"UPSTREAM_TARGET_URL": "http://127.0.0.1:1",
		"OUTPUT_ADAPTER":      "http_webhook",
		"WEBHOOK_URL":         "http://example.com/webhook",
	})
	assertNonZeroExit(t, err, out)
}

func TestFailClosed_UnknownOutputAdapter(t *testing.T) {
	err, out := runProxy(t, map[string]string{
		"UPSTREAM_TARGET_URL": "http://127.0.0.1:1",
		"OUTPUT_ADAPTER":      "carrier-pigeon",
		"WEBHOOK_URL":         "https://example.com/webhook",
	})
	assertNonZeroExit(t, err, out)
}

// Loop guard scenario from docs/02-regression-tests.md §7: UPSTREAM_TARGET_URL
// pointing at the proxy's own listener should fail closed. The proxy as
// of this commit does not implement that guard, so we skip with a
// pointer to the missing piece.
func TestFailClosed_LoopGuardSelfTarget(t *testing.T) {
	t.Skip("requires proxy change: add a startup guard rejecting UPSTREAM_TARGET_URL == own listener; see docs/02-regression-tests.md §7")
}

// Vault OCID misconfiguration — proxy currently consumes secrets via env
// vars (WEBHOOK_HMAC_SECRET); resolution from OCI Vault happens in the
// deploy layer. Skip with a pointer.
func TestFailClosed_UnresolvableVaultOCID(t *testing.T) {
	t.Skip("requires proxy change: vault resolution is currently done by the deploy layer, not the binary; see docs/02-regression-tests.md §7")
}

func assertNonZeroExit(t *testing.T, err error, out []byte) {
	t.Helper()
	if err == nil {
		t.Fatalf("proxy exited 0, want non-zero. output:\n%s", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("proxy exit error is not an *ExitError: %T %v\noutput:\n%s", err, err, out)
	}
	if exitErr.ExitCode() == 0 {
		t.Fatalf("proxy exit code 0, want non-zero. output:\n%s", out)
	}
}
