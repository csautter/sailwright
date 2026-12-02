package runner_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway/client"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
	"github.com/csautter/dev-alchemy/test/e2e/runner"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeGateway is a minimal MCP server that reports a chosen host OS and records the
// provision_local requests it receives. It runs nothing.
type fakeGateway struct {
	mu       sync.Mutex
	requests []map[string]any
	infos    int
}

func startFakeGateway(t *testing.T, hostOS string) (*fakeGateway, client.Endpoint) {
	t.Helper()
	fake := &fakeGateway{}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-gateway", Version: "test"}, nil)
	object := map[string]any{"type": "object"}
	reply := func(content map[string]any) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}, StructuredContent: content}
	}
	server.AddTool(&mcp.Tool{Name: "gateway_info", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		fake.mu.Lock()
		fake.infos++
		fake.mu.Unlock()
		return reply(map[string]any{"host_os": hostOS, "host_arch": "amd64", "binary_sha256": "fake", "gateway_version": "test", "approval_enabled": true}), nil
	})
	server.AddTool(&mcp.Tool{Name: "provision_local", InputSchema: object}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, args)
		fake.mu.Unlock()
		return reply(map[string]any{"job_id": "job1", "state": "succeeded", "tier": "approved", "exit_code": 0}), nil
	})
	server.AddTool(&mcp.Tool{Name: "job_output", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return reply(map[string]any{"data": "PLAY RECAP\nlocalhost : ok=1 changed=0 unreachable=0 failed=0\n", "next_offset": 1}), nil
	})
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(httpServer.Close)
	return fake, client.Endpoint{URL: httpServer.URL, Source: "test"}
}

func (f *fakeGateway) provisionRequests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.requests...)
}

// TestLocalCheckUsesGatewayHostOS runs the repository local-check scenario against
// gateways on different host OSes: the runner process OS must not decide the request.
func TestLocalCheckUsesGatewayHostOS(t *testing.T) {
	for hostOS, wantFlag := range map[string]bool{"windows": false, "linux": true, "darwin": true} {
		t.Run(hostOS, func(t *testing.T) {
			fake, endpoint := startFakeGateway(t, hostOS)
			executor := &runner.GatewayExecutor{Endpoint: endpoint, PollInterval: time.Millisecond}
			ctx := context.Background()
			if err := executor.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = executor.Close() })

			report := runner.Run(ctx, loadRepoScenario(t, "local-check"), executor, runner.RunOptions{Getenv: func(string) string { return "" }})
			if !report.Passed || report.Environment.HostOS != hostOS {
				t.Fatalf("local-check on %s:\n%s", hostOS, runner.Markdown(report))
			}

			// A direct Run call without a host OS asks the gateway for it.
			step := loadRepoScenario(t, "local-check").Steps[0]
			if _, err := executor.Run(ctx, runner.StepRequest{Step: step, Getenv: func(string) string { return "" }}); err != nil {
				t.Fatal(err)
			}

			requests := fake.provisionRequests()
			if len(requests) != 2 {
				t.Fatalf("got %d provision_local requests, want 2", len(requests))
			}
			for i, args := range requests {
				value, set := args["no_ask_become_pass"]
				if args["check"] != true || set != wantFlag || (set && value != true) {
					t.Fatalf("%s request %d: %+v (want no_ask_become_pass=%v)", hostOS, i, args, wantFlag)
				}
			}
		})
	}
}

// TestLocalCheckDirectExecutorUsesRuntimeOS runs local-check with the direct executor:
// the flag follows the OS sailwright runs on, and the host-change gate still applies.
func TestLocalCheckDirectExecutorUsesRuntimeOS(t *testing.T) {
	binary := gatewaytest.BuildFakeCLI(t)
	t.Setenv("FAKE_CLI_STATE", t.TempDir())
	getenv := func(string) string { return "" }
	scenario := loadRepoScenario(t, "local-check")

	gated := runner.Run(context.Background(), scenario, &runner.DirectExecutor{Binary: binary}, runner.RunOptions{Getenv: getenv})
	if gated.Passed || len(gated.Steps) != 1 || gated.Steps[0].Argv != nil || !strings.Contains(gated.Steps[0].Reason, "host changes are not allowed") {
		t.Fatalf("local-check must not run without host changes allowed:\n%s", runner.Markdown(gated))
	}

	report := runner.Run(context.Background(), scenario, &runner.DirectExecutor{Binary: binary, AllowHostChanges: true}, runner.RunOptions{Getenv: getenv})
	if !report.Passed {
		t.Fatalf("local-check failed:\n%s", runner.Markdown(report))
	}
	want := "provision local --yes --check --no-ask-become-pass"
	if runtime.GOOS == "windows" {
		want = "provision local --yes --check"
	}
	if got := strings.Join(report.Steps[0].Argv, " "); got != want {
		t.Fatalf("argv %q, want %q", got, want)
	}
}
