package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway/client"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
)

func runConnectCheck(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	command := newConnectCommand()
	command.SetArgs([]string{"--check"})
	command.SetOut(&out)
	command.SetErr(&out)
	if err := command.Execute(); err != nil {
		t.Fatalf("connect --check: %v\n%s", err, out.String())
	}
	return out.String()
}

// SW-061: right after the start, connect --check reports that the gateway is
// still loading targets instead of a plain success.
func TestConnectCheckReportsTargetsStillLoading(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	t.Setenv(client.EnvURL, h.URL)
	t.Setenv(client.EnvToken, h.Token)

	output := runConnectCheck(t)
	if !strings.Contains(output, "connected to "+h.URL) || !strings.Contains(output, "the gateway is still starting") {
		t.Fatalf("expected the connection and the loading notice, got:\n%s", output)
	}

	h.ReleaseListings(t)
	deadline := time.Now().Add(30 * time.Second)
	for {
		output = runConnectCheck(t)
		if !strings.Contains(output, "still starting") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect --check still reports loading targets after the listings were released:\n%s", output)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(output, "connected to "+h.URL) {
		t.Fatalf("expected the connection line after loading, got:\n%s", output)
	}
}
