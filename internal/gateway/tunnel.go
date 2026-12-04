package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func allowedTunnelAddress(address netip.Addr, extra []netip.Prefix) error {
	address = address.Unmap()
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.Zone() != "" {
		return fmt.Errorf("VM address is not an allowed unicast guest address")
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("cannot check host addresses")
	}
	onLink := false
	for _, value := range local {
		prefix, err := netip.ParsePrefix(value.String())
		if err != nil {
			return fmt.Errorf("cannot parse host interface address")
		}
		if prefix.Addr().Unmap() == address {
			return fmt.Errorf("VM address belongs to the host")
		}
		// A guest the host reaches directly shares a subnet with one of its
		// interfaces (the hypervisor bridge or switch, or the LAN for bridged
		// guests). Anything else would be routed, so a guest that reports a
		// foreign address cannot turn the tunnel into a path to other networks.
		if !prefix.Addr().IsLoopback() && prefix.Masked().Contains(address) {
			onLink = true
		}
	}
	for _, prefix := range extra {
		if prefix.Contains(address) {
			onLink = true
		}
	}
	if !onLink {
		return fmt.Errorf("VM address is outside the host's directly connected subnets; add its network to tunnel_allowed_cidrs if the guest is routed")
	}
	return nil
}

// tunnelPorts are the guest services a tunnel may reach.
var tunnelPorts = map[int]bool{22: true, 5985: true, 5986: true}

// protocolPorts are the ports a tunnel may use for each guest protocol.
var protocolPorts = map[string]map[int]bool{"ssh": {22: true}, "winrm": {5985: true, 5986: true}}

// tunnelDialTimeout bounds the connection to the guest service.
const tunnelDialTimeout = 10 * time.Second

// tunnelRefusal is an HTTP status with the reason shown to the agent and audited.
type tunnelRefusal struct {
	status int
	reason string
}

// serveTunnel checks the request, connects to the guest and relays bytes until
// either side closes, the stream is idle or the gateway shuts down.
func (g *Gateway) serveTunnel(w http.ResponseWriter, r *http.Request) {
	if !g.enterBackground() {
		http.Error(w, "gateway is closing", http.StatusServiceUnavailable)
		return
	}
	defer g.background.Done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(g.backgroundCtx, cancel)()
	deny := func(refusal tunnelRefusal) {
		_ = g.audit.Record(AuditEvent{Event: "tunnel_denied", Peer: r.Header.Get(peerHeader), HTTPStatus: refusal.status, Error: refusal.reason})
		http.Error(w, refusal.reason, refusal.status)
	}

	query, port, refusal := parseTunnelRequest(r)
	if refusal != nil {
		deny(*refusal)
		return
	}
	if err := checkVMTargetSyntax(query.Get("os"), query.Get("type"), query.Get("arch"), query.Get("name")); err != nil {
		deny(tunnelRefusal{http.StatusBadRequest, err.Error()})
		return
	}
	// Target resolution needs the start catalog. Right after the gateway started it
	// may still be loading; wait with the request instead of refusing a valid target
	// as "not listed". Requests that are invalid anyway were refused above.
	if g.tunnelStartupWait != nil && g.TargetsLoading() {
		g.tunnelStartupWait()
	}
	if err := g.waitForTargets(ctx); err != nil {
		deny(tunnelRefusal{http.StatusServiceUnavailable, "the gateway is still loading targets; retry in a few seconds"})
		return
	}
	target, err := g.grammar().ResolveVMTarget(vmAccessListing, query.Get("os"), query.Get("type"), query.Get("arch"), "", query.Get("name"))
	if err != nil {
		deny(tunnelRefusal{http.StatusBadRequest, err.Error()})
		return
	}
	select {
	case g.tunnelSlots <- struct{}{}:
		defer func() { <-g.tunnelSlots }()
	default:
		deny(tunnelRefusal{http.StatusTooManyRequests, "tunnel limit reached"})
		return
	}
	vm, refusal := g.authorizeTunnel(ctx, target, port)
	if refusal != nil {
		deny(*refusal)
		return
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, tunnelDialTimeout)
	upstream, err := g.tunnelDial(dialCtx, "tcp", net.JoinHostPort(vm.Address.String(), strconv.Itoa(port)))
	cancelDial()
	if err != nil {
		deny(tunnelRefusal{http.StatusBadGateway, "cannot connect to guest service"})
		return
	}
	defer upstream.Close()

	peer := r.Header.Get(peerHeader)
	params := map[string]any{"os": vm.OS, "type": vm.Type, "arch": vm.Arch, "name": target.Name, "engine": vm.Engine, "network_mode": vm.NetworkMode, "address": vm.Address.String(), "port": port}
	risk := []string{}
	if lanReachable(vm.NetworkMode) {
		risk = append(risk, "LAN_OR_UNKNOWN_NETWORK")
	}
	if err := g.audit.Record(AuditEvent{Event: "tunnel_opened", Peer: peer, Params: params, Risk: risk}); err != nil {
		http.Error(w, "audit unavailable", http.StatusServiceUnavailable)
		return
	}
	// Every recorded tunnel_opened gets a tunnel_closed, also when the upgrade fails.
	started := time.Now()
	closeErr := ""
	defer func() {
		_ = g.audit.Record(AuditEvent{Event: "tunnel_closed", Peer: peer, Params: params, Error: closeErr, DurationMS: time.Since(started).Milliseconds()})
	}()
	downstream, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		closeErr = "HTTP upgrade unavailable"
		http.Error(w, closeErr, http.StatusInternalServerError)
		return
	}
	defer downstream.Close()
	sent, received := g.relayTunnel(downstream, buffered, upstream)
	params["bytes_to_vm"], params["bytes_from_vm"] = sent, received
}

// enterBackground registers work that Close waits for; false once closing.
func (g *Gateway) enterBackground() bool {
	g.backgroundMu.Lock()
	defer g.backgroundMu.Unlock()
	if g.closed {
		return false
	}
	g.background.Add(1)
	return true
}

// parseTunnelRequest checks the upgrade shape and parameters. The target is not
// trusted beyond naming a listed VM; the address always comes from the pinned CLI.
// parseTunnelRequest checks everything that does not need the target catalog:
// the upgrade envelope, the query parameters and the port.
func parseTunnelRequest(r *http.Request) (url.Values, int, *tunnelRefusal) {
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "sailwright-tunnel") || !headerToken(r.Header.Get("Connection"), "upgrade") || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return nil, 0, &tunnelRefusal{http.StatusBadRequest, "expected an HTTP tunnel upgrade without a body"}
	}
	query := r.URL.Query()
	for key, values := range query {
		if (key != "os" && key != "type" && key != "arch" && key != "port" && key != "name") || len(values) != 1 {
			return nil, 0, &tunnelRefusal{http.StatusBadRequest, "invalid tunnel parameters"}
		}
	}
	port, err := strconv.Atoi(query.Get("port"))
	if err != nil || !tunnelPorts[port] {
		return nil, 0, &tunnelRefusal{http.StatusForbidden, "port is not allowed"}
	}
	return query, port, nil
}

// authorizeTunnel decides whether the agent may reach the VM now and returns its
// current address.
func (g *Gateway) authorizeTunnel(ctx context.Context, target VMTarget, port int) (ManagedVM, *tunnelRefusal) {
	if !g.ownership.allowed(target.Key()) {
		return ManagedVM{}, &tunnelRefusal{http.StatusForbidden, "VM was not created by this gateway; call vm_info to request operator approval"}
	}
	vm, err := g.vmResolver.ResolveFresh(ctx, target.OS, target.Type, target.Arch, target.Name)
	if err != nil {
		// The detailed reason goes to the operator console (see CLIManagedVMResolver).
		return ManagedVM{}, &tunnelRefusal{http.StatusNotFound, "managed VM is unavailable or not running"}
	}
	allowed, err := g.ownership.confirm(target.Key(), vm.InstanceID)
	g.recordOwnership(err)
	if !allowed {
		return ManagedVM{}, &tunnelRefusal{http.StatusForbidden, "VM was recreated outside this gateway; call vm_info to request operator approval"}
	}
	if err := allowedTunnelAddress(vm.Address, g.cfg.TunnelPrefixes); err != nil {
		return ManagedVM{}, &tunnelRefusal{http.StatusForbidden, err.Error()}
	}
	if !protocolPorts[vm.Protocol][port] {
		return ManagedVM{}, &tunnelRefusal{http.StatusForbidden, "port does not match the VM's guest protocol"}
	}
	return vm, nil
}

// lanReachable reports network modes in which the guest may sit on the LAN.
func lanReachable(mode string) bool {
	return mode != "nat" && mode != "user"
}

// relayTunnel completes the upgrade and copies bytes in both directions. Activity
// in either direction extends the idle deadline; gateway shutdown closes both ends.
func (g *Gateway) relayTunnel(downstream net.Conn, buffered *bufio.ReadWriter, upstream net.Conn) (sent, received int64) {
	if _, err := buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sailwright-tunnel\r\n\r\n"); err != nil {
		return 0, 0
	}
	if err := buffered.Flush(); err != nil {
		return 0, 0
	}
	touch := func() {
		deadline := time.Now().Add(g.cfg.TunnelIdleTimeoutValue)
		_ = upstream.SetDeadline(deadline)
		_ = downstream.SetDeadline(deadline)
	}
	touch()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-g.backgroundCtx.Done():
			_ = downstream.Close()
			_ = upstream.Close()
		case <-done:
		}
	}()
	counts := make(chan int64, 1)
	go func() {
		n, _ := io.Copy(&activityWriter{Writer: upstream, touch: touch}, buffered.Reader)
		if c, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
		counts <- n
	}()
	received, _ = io.Copy(&activityWriter{Writer: downstream, touch: touch}, upstream)
	// Once the guest closes output there is no useful remaining request stream.
	_ = downstream.Close()
	_ = upstream.Close()
	return <-counts, received
}

type activityWriter struct {
	io.Writer
	touch func()
}

func (w *activityWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if n > 0 {
		w.touch()
	}
	return n, err
}

func headerToken(value, token string) bool {
	for _, part := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}
