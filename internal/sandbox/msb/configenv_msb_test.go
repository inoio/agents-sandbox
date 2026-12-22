//go:build msb

package msb

import (
	"context"
	"strconv"
	"testing"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest/runtime"
)

// TestRealHandleConfigEnvRoundTrip proves the read-back contract against the
// real runtime: a sandbox created with env persists it in its inspection
// envelope under spec.env, and ConfigEnv() decodes it back.
func TestRealHandleConfigEnvRoundTrip(t *testing.T) {
	runtime.EnsureIsolatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	name := "agents-sandbox-msb-test-" + strconv.FormatInt(time.Now().UnixNano(), 10)

	if _, err := msbSdk.CreateSandbox(
		ctx,
		name,
		msbSdk.WithImage("alpine:3.20"),
		msbSdk.WithReplace(),
		msbSdk.WithDetached(),
		msbSdk.WithIdleTimeout(runtime.TestIdleTimeout),
		msbSdk.WithEnv(map[string]string{"LIVE_ENV_PROBE": "yes"}),
	); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	t.Cleanup(func() { cleanupRealSandbox(t, name) })

	raw, err := msbSdk.GetSandbox(ctx, name)
	if err != nil {
		t.Fatalf("GetSandbox: %v", err)
	}
	handle, err := sandboxHandleFrom(ctx, raw)
	if err != nil {
		t.Fatalf("resolve handle: %v", err)
	}

	env, err := handle.ConfigEnv()
	if err != nil {
		t.Fatalf("ConfigEnv: %v", err)
	}
	if env["LIVE_ENV_PROBE"] != "yes" {
		t.Errorf("ConfigEnv()[LIVE_ENV_PROBE] = %q, want yes", env["LIVE_ENV_PROBE"])
	}
}
