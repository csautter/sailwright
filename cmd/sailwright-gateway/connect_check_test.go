package main

import (
	"context"
	"testing"
	"time"

	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
)

// SW-061: right after the start, connect --check reports that the gateway is
// still loading targets instead of a plain success.
func TestConnectCheckReportsTargetsStillLoading(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{HoldListings: true})
	session := h.Connect(t)

	if !gatewayStillLoadingTargets(context.Background(), session) {
		t.Fatal("expected connect --check to report loading targets while the listings are held")
	}

	h.ReleaseListings()
	deadline := time.Now().Add(30 * time.Second)
	for gatewayStillLoadingTargets(context.Background(), session) {
		if time.Now().After(deadline) {
			t.Fatal("connect --check still reports loading targets after the listings were released")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
