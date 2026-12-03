package gateway_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SW-061: the gateway listens before the CLI listings finish (they take more
// than ten seconds on Hyper-V hosts). Tools that resolve targets wait for them.
func TestGatewayListensWhileTargetsLoadAndVMToolsWait(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	session := h.Connect(t)

	// The harness listens with every listing held, so answering at all proves the
	// gateway no longer waits for the targets before it listens.
	var info gateway.GatewayInfo
	mustCall(t, session, "gateway_info", nil, &info)
	if !info.TargetsLoading {
		t.Fatalf("expected targets_loading while the listings are held, got %+v", info)
	}
	if !h.Gateway.TargetsLoading() {
		t.Fatal("expected the startup refresh to still run")
	}

	created := make(chan error, 1)
	var view gateway.JobView
	go func() {
		created <- call(t, session, "vm_create", map[string]any{"os": "ubuntu"}, &view)
	}()
	select {
	case err := <-created:
		t.Fatalf("vm_create must wait for the targets, returned early: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	h.ReleaseListings()
	select {
	case err := <-created:
		if err != nil {
			t.Fatalf("vm_create after the targets loaded: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("vm_create still waits after the listings were released")
	}
	if done := waitJob(t, session, view.ID); done.State != gateway.JobSucceeded {
		t.Fatalf("expected the create job to succeed, got %+v", done)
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

func TestVMToolGivesUpWaitingForTargetsWithItsRequest(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	session := h.Connect(t)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "vm_start", Arguments: map[string]any{"os": "ubuntu"}})
	if err == nil {
		t.Fatal("expected vm_start to fail when the request ends before the targets load")
	}
	if invocations := h.Invocations(t); hasCommand(invocations, "start", "ubuntu") {
		t.Fatalf("vm_start must not run before the targets load: %+v", invocations)
	}
}

func hasCommand(invocations []gatewaytest.Invocation, command, osName string) bool {
	for _, invocation := range invocations {
		if len(invocation.Argv) >= 2 && invocation.Argv[0] == command && invocation.Argv[1] == osName {
			return true
		}
	}
	return false
}
