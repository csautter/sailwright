package gateway_test

import (
	"strings"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
)

// SW-061: the gateway listens before the CLI listings finish (they take about
// ten seconds on Hyper-V hosts). Until then, tools that resolve targets answer
// with a retryable error instead of waiting, so no job can start after its
// client gave up (review F-01).
func TestGatewayListensWhileTargetsLoadAndVMToolsAskToRetry(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	session := h.Connect(t)

	// The harness listens with every listing held, so answering at all proves the
	// gateway no longer waits for the targets before it listens.
	var info gateway.GatewayInfo
	mustCall(t, session, "gateway_info", nil, &info)
	if !info.TargetsLoading {
		t.Fatalf("expected targets_loading while the listings are held, got %+v", info)
	}

	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"vm_create", map[string]any{"os": "ubuntu"}},
		{"vm_start", map[string]any{"os": "ubuntu"}},
		{"run_cli", map[string]any{"args": []string{"start", "ubuntu"}}},
	} {
		started := time.Now()
		err := call(t, session, tool.name, tool.args, nil)
		if err == nil || !strings.Contains(err.Error(), "still loading targets") || !strings.Contains(err.Error(), "retry") {
			t.Fatalf("%s during startup: expected a retryable loading error, got %v", tool.name, err)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("%s must answer at once during startup, took %s", tool.name, elapsed)
		}
	}

	h.ReleaseListings(t)
	deadline := time.Now().Add(30 * time.Second)
	for h.Gateway.TargetsLoading() {
		if time.Now().After(deadline) {
			t.Fatal("targets still loading after the listings were released")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, invocation := range h.Invocations(t) {
		if len(invocation.Argv) > 0 && (invocation.Argv[0] == "create" || invocation.Argv[0] == "start") && (len(invocation.Argv) < 2 || invocation.Argv[1] != "list") {
			t.Fatalf("a refused startup call ran the CLI after loading: %v", invocation.Argv)
		}
	}

	var view gateway.JobView
	mustCall(t, session, "vm_create", map[string]any{"os": "ubuntu"}, &view)
	if done := waitJob(t, session, view.ID); done.State != gateway.JobSucceeded {
		t.Fatalf("expected the create job to succeed after loading, got %+v", done)
	}

	var loaded gateway.GatewayInfo
	mustCall(t, session, "gateway_info", nil, &loaded)
	if loaded.TargetsLoading || len(loaded.Targets["create"]) == 0 {
		t.Fatalf("expected loaded targets after the refresh, got loading=%v targets=%v", loaded.TargetsLoading, loaded.Targets)
	}
	if console := h.Console.String(); !strings.Contains(console, "targets loaded after") {
		t.Fatalf("expected the console to report the loaded targets, got:\n%s", console)
	}
}
