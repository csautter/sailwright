package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway/client"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func runConnect(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	command := newConnectCommand()
	command.SetArgs(args)
	command.SetOut(&out)
	command.SetErr(&out)
	command.SilenceUsage = true
	err := command.Execute()
	return out.String(), err
}

// SW-061: right after the start, connect --check reports that the gateway is
// still loading targets; with --ready it fails until the targets are loaded.
func TestConnectCheckReportsTargetsStillLoading(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	t.Setenv(client.EnvURL, h.URL)
	t.Setenv(client.EnvToken, h.Token)

	output, err := runConnect(t, "--check")
	if err != nil || !strings.Contains(output, "connected to "+h.URL) || !strings.Contains(output, "the gateway is still starting") {
		t.Fatalf("expected the connection and the loading notice, got %v:\n%s", err, output)
	}
	if output, err := runConnect(t, "--check", "--ready"); !errors.Is(err, errGatewayNotReady) || !strings.Contains(output, "still starting") {
		t.Fatalf("--ready must fail while the targets load, got %v:\n%s", err, output)
	}

	h.ReleaseListings(t)
	deadline := time.Now().Add(30 * time.Second)
	for {
		output, err = runConnect(t, "--check", "--ready")
		if err == nil {
			break
		}
		if !errors.Is(err, errGatewayNotReady) || time.Now().After(deadline) {
			t.Fatalf("--ready after the listings were released: %v:\n%s", err, output)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(output, "connected to "+h.URL) || strings.Contains(output, "still starting") || strings.Contains(output, "note:") {
		t.Fatalf("expected a plain connection line once ready, got:\n%s", output)
	}
}

// SW-061 review F-12: a gateway whose status cannot be read counts as connected
// for --check, but not as ready.
func TestConnectCheckReadyTreatsUnknownStatusAsNotReady(t *testing.T) {
	// An MCP server without gateway_info stands in for a status query that fails.
	bare := mcp.NewServer(&mcp.Implementation{Name: "bare", Version: "test"}, nil)
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return bare }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(server.Close)
	t.Setenv(client.EnvURL, server.URL)
	t.Setenv(client.EnvToken, "test-token")

	output, err := runConnect(t, "--check")
	if err != nil || !strings.Contains(output, "note: could not read the gateway status") {
		t.Fatalf("--check must report the connection and the unknown status, got %v:\n%s", err, output)
	}
	if output, err := runConnect(t, "--check", "--ready"); !errors.Is(err, errGatewayNotReady) {
		t.Fatalf("--ready must fail when the status is unknown, got %v:\n%s", err, output)
	}
}

// SW-061 review F-21: --ready accepts only a recognizable gateway status.
func TestConnectCheckReadyRequiresWellFormedStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status map[string]any
		ready  bool
	}{
		{"flag omitted", map[string]any{"gateway_version": "1.0.0"}, true},
		{"flag false", map[string]any{"gateway_version": "1.0.0", "targets_loading": false}, true},
		{"flag true", map[string]any{"gateway_version": "1.0.0", "targets_loading": true}, false},
		{"empty object", map[string]any{}, false},
		{"null flag", map[string]any{"gateway_version": "1.0.0", "targets_loading": nil}, false},
		{"string flag", map[string]any{"gateway_version": "1.0.0", "targets_loading": "no"}, false},
		{"empty version", map[string]any{"gateway_version": ""}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "test"}, nil)
			server.AddTool(&mcp.Tool{Name: "gateway_info", InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{StructuredContent: tc.status, Content: []mcp.Content{&mcp.TextContent{Text: "status"}}}, nil
				})
			endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
			t.Cleanup(endpoint.Close)
			t.Setenv(client.EnvURL, endpoint.URL)
			t.Setenv(client.EnvToken, "test-token")
			output, err := runConnect(t, "--check", "--ready")
			if tc.ready && err != nil {
				t.Fatalf("expected ready, got %v:\n%s", err, output)
			}
			if !tc.ready && !errors.Is(err, errGatewayNotReady) {
				t.Fatalf("expected not ready, got %v:\n%s", err, output)
			}
		})
	}
}

func TestConnectCheckFailsWithoutGatewayAndReadyNeedsCheck(t *testing.T) {
	server := httptest.NewServer(nil)
	url := server.URL
	server.Close()
	t.Setenv(client.EnvURL, url+"/mcp")
	t.Setenv(client.EnvToken, "test-token")
	if output, err := runConnect(t, "--check", "--ready"); err == nil || errors.Is(err, errGatewayNotReady) {
		t.Fatalf("expected a connection error without a gateway, got %v:\n%s", err, output)
	}
	if _, err := runConnect(t, "--ready"); err == nil || !strings.Contains(err.Error(), "--ready only works together with --check") {
		t.Fatalf("expected --ready without --check to be refused, got %v", err)
	}
}
