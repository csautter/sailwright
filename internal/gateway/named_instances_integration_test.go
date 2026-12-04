package gateway_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/csautter/dev-alchemy/internal/gateway"
	"github.com/csautter/dev-alchemy/internal/gateway/gatewaytest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNamedInstancesRemainIndependentThroughGateway(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{GateForeignVMs: true})
	session := h.Connect(t)
	args := func(name string) map[string]any {
		return map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": name}
	}
	job := func(tool, name string) {
		t.Helper()
		var view gateway.JobView
		mustCall(t, session, tool, args(name), &view)
		if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
			t.Fatalf("%s %s: %+v console=%s", tool, name, got, h.Console.String())
		}
	}
	for _, name := range []string{"", "a", "b"} {
		job("vm_create", name)
		job("vm_start", name)
	}
	for _, name := range []string{"a", "b"} {
		var info gateway.VMInfoOutput
		mustCall(t, session, "vm_info", args(name), &info)
		if info.Name != name || !strings.Contains(info.SSHConfig, "ubuntu/server/amd64/"+name+" 22") {
			t.Fatalf("wrong named info: %+v", info)
		}
	}
	var listing gateway.ListTargetsOutput
	mustCall(t, session, "list_targets", map[string]any{"command": "start"}, &listing)
	names := map[string]bool{}
	for _, vm := range listing.Targets {
		if vm.OS == "ubuntu" && vm.Type == "server" && vm.Arch == "amd64" && vm.Fields["state"] == "running" {
			names[vm.Name] = true
		}
	}
	if len(names) != 3 {
		t.Fatalf("missing instances: %+v", listing.Targets)
	}
	job("vm_destroy", "a")
	for _, name := range []string{"", "b"} {
		var info gateway.VMInfoOutput
		mustCall(t, session, "vm_info", args(name), &info)
		if info.Name != name {
			t.Fatal(info.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(h.FakeStateDir, "ubuntu-server-amd64-a")); !os.IsNotExist(err) {
		t.Fatal("destroy left instance a")
	}
	data, err := os.ReadFile(filepath.Join(h.StateDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"name":"b"`) {
		t.Fatal("named audit entry missing")
	}
	// The default is still foreign after recreation; name b's grant cannot open it.
	job("vm_destroy", "")
	if err := os.WriteFile(filepath.Join(h.FakeStateDir, "ubuntu-server-amd64"), []byte("running"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "vm_info", Arguments: args("")})
	if err == nil && !result.IsError {
		t.Fatal("named ownership leaked to the default")
	}
	job("vm_destroy", "b")
}

func TestGatewayInstanceBudgetAndNameValidation(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{})
	session := h.Connect(t)
	for _, name := range []string{"a", "b", "c", "d"} {
		var view gateway.JobView
		mustCall(t, session, "vm_create", map[string]any{"os": "ubuntu", "name": name}, &view)
		if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
			t.Fatal(got)
		}
	}
	var view gateway.JobView
	mustCall(t, session, "vm_create", map[string]any{"os": "ubuntu", "name": "e"}, &view)
	if got := waitJob(t, session, view.ID); got.State != gateway.JobFailed || !strings.Contains(got.Error, "instance limit") {
		t.Fatalf("budget: %+v", got)
	}
	before := len(h.Invocations(t))
	for _, name := range []string{"all", "default", "UPPER", "../escape"} {
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "vm_create", Arguments: map[string]any{"os": "ubuntu", "name": name}})
		if err == nil && !result.IsError {
			t.Fatalf("accepted %q", name)
		}
	}
	// Validation must not dispatch a create job for a rejected name.
	for _, inv := range h.Invocations(t)[before:] {
		if len(inv.Argv) > 1 && inv.Argv[0] == "create" && inv.Argv[1] != "list" {
			data, _ := json.Marshal(inv.Argv)
			t.Fatalf("dispatched invalid name: %s", data)
		}
	}
	mustCall(t, session, "vm_destroy", map[string]any{"os": "ubuntu", "name": "a"}, &view)
	waitJob(t, session, view.ID)
	mustCall(t, session, "vm_create", map[string]any{"os": "ubuntu", "name": "e"}, &view)
	if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
		t.Fatalf("budget not released after destroy: %+v", got)
	}
}

func TestDestroyNamedVMTwice(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	for _, tool := range []string{"vm_create", "vm_destroy"} {
		var view gateway.JobView
		mustCall(t, session, tool, args, &view)
		if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
			t.Fatalf("%s: %+v", tool, got)
		}
	}

	// QEMU discovery lists libvirt domains only; an explicit destroy inspection
	// of the name, which also covers the managed disk, confirms absence.
	override := filepath.Join(h.FakeStateDir, "destroy-list-output")
	if err := os.WriteFile(override, []byte(`{"schema_version":2,"targets":[`+
		`{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","fields":{"state":"missing","destroy":"already absent"}},`+
		`{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","name":"work","fields":{"state":"missing","destroy":"already absent"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(h.Invocations(t))
	var view gateway.JobView
	mustCall(t, session, "vm_destroy", args, &view)
	if err := os.Remove(override); err != nil {
		t.Fatal(err)
	}
	if view.State != gateway.JobSucceeded || view.Tier != "safe" || view.ExitCode == nil || *view.ExitCode != 0 {
		t.Fatalf("second destroy: %+v", view)
	}
	if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
		t.Fatalf("no-op status: %+v", got)
	}
	queried := false
	for _, inv := range h.Invocations(t)[before:] {
		if len(inv.Argv) < 2 || inv.Argv[0] != "destroy" {
			continue
		}
		if inv.Argv[1] != "list" {
			t.Fatalf("no-op ran a destroy command: %v", inv.Argv)
		}
		queried = true
	}
	if !queried {
		t.Fatal("second destroy did not query a fresh listing")
	}

	f, err := os.Open(filepath.Join(h.StateDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	found := false
	audit := json.NewDecoder(f)
	for audit.More() {
		var event gateway.AuditEvent
		if err := audit.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Event == "vm_destroy_noop" && event.JobID == view.ID &&
			event.Params["target"] == "ubuntu/server/amd64/work" && event.Decision == "absent" {
			found = true
		}
	}
	if !found {
		t.Fatal("no-op audit event missing")
	}

	// A later VM at this target still belongs to the operator.
	if err := os.WriteFile(filepath.Join(h.FakeStateDir, "ubuntu-server-amd64-work"), []byte("stopped"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := call(t, session, "vm_destroy", args, nil); err == nil || !strings.Contains(err.Error(), "needs host approval") {
		t.Fatalf("recreated VM did not require approval: %v", err)
	}
}

func TestNamedDestroyNeedsApprovalWithoutConfirmedAbsence(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{Approvals: true, GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	const base = `{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","fields":{"state":"missing","destroy":"already absent"}}`
	const unknown = `{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","name":"work","fields":{"state":"unknown","destroy":"unknown"}}`
	const absent = `{"schema_version":2,"targets":[` + base + `]}`
	const absentWithRow = `{"schema_version":2,"targets":[` + base + `,` +
		`{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","name":"work","fields":{"state":"missing","destroy":"already absent"}}]}`
	for _, tc := range []struct {
		name, file, value string
	}{
		{"foreign stopped VM", "ubuntu-server-amd64-work", "stopped"},
		{"non-zero listing exit", "destroy-list-exit", "1"},
		{"malformed listing", "destroy-list-output", `{"schema_version":2,"targets":[`},
		{"failed named discovery", "destroy-list-output", "warning: cannot discover named VM instances: provider unavailable\n" + absent},
		// Domain-only discovery cannot exclude a leftover managed disk.
		{"QEMU managed disk may be unlisted", "destroy-list-output", absent},
		{"multiple documents", "destroy-list-output", absent + "\n" + absent},
		{"unknown target", "destroy-list-output", `{"schema_version":2,"targets":[` + base + "," + unknown + `]}`},
		{"duplicate base", "destroy-list-output", `{"schema_version":2,"targets":[` + base + "," + base + `]}`},
		{"UTM registration may be unlisted", "destroy-list-output", `{"schema_version":2,"targets":[` + strings.Replace(base, "qemu", "utm", 1) + `]}`},
		// Otherwise conclusive output that was truncated or redacted proves nothing.
		{"truncated listing", "destroy-list-output", absentWithRow + "\n" + strings.Repeat("x", 1<<20) + "\n"},
		{"redacted listing", "destroy-list-output", "diagnostic ***\n" + absentWithRow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(h.FakeStateDir, tc.file)
			if err := os.WriteFile(file, []byte(tc.value), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(file); err != nil {
					t.Error(err)
				}
			})
			var view gateway.JobView
			mustCall(t, session, "vm_destroy", args, &view)
			if view.State != gateway.JobPendingApproval || view.Tier != "approval" ||
				len(view.Risk) != 1 || view.Risk[0] != "VM_NOT_CREATED_BY_GATEWAY" {
				t.Fatalf("expected foreign-VM approval: %+v", view)
			}
			h.Deny(t, view.ID)
			if got := waitJob(t, session, view.ID); got.State != gateway.JobDenied {
				t.Fatalf("denied destroy: %+v", got)
			}
		})
	}
}

func TestNamedDeletionObservedByListTargetsRevokesOwnership(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	var view gateway.JobView
	mustCall(t, session, "vm_create", args, &view)
	if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
		t.Fatal(got)
	}
	state := filepath.Join(h.FakeStateDir, "ubuntu-server-amd64-work")
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state + ".instance"); err != nil {
		t.Fatal(err)
	}
	// This public tool must reconcile ownership, not just the startup refresh.
	var listing gateway.ListTargetsOutput
	mustCall(t, session, "list_targets", map[string]any{"command": "create"}, &listing)
	data, err := os.ReadFile(filepath.Join(h.StateDir, "owned_vms.json"))
	if err != nil || strings.Contains(string(data), "ubuntu/server/amd64/work") {
		t.Fatalf("stale ownership: %s %v", data, err)
	}
	// Model macOS recreation, where no provider instance ID can disprove a grant.
	if err := os.WriteFile(state, []byte("running"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := call(t, session, "vm_info", args, nil); err == nil || !strings.Contains(err.Error(), "not created by this gateway") {
		t.Fatalf("replacement was authorized: %v", err)
	}
}

func TestNamedDiscoveryFailureKeepsCatalogAndFailsFreshListing(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	var view gateway.JobView
	mustCall(t, session, "vm_create", args, &view)
	if got := waitJob(t, session, view.ID); got.State != gateway.JobSucceeded {
		t.Fatal(got)
	}
	var listing gateway.ListTargetsOutput
	mustCall(t, session, "list_targets", map[string]any{"command": "create"}, &listing)
	if !listsName(listing.Targets, "work") {
		t.Fatalf("seed listing lacks work: %+v", listing.Targets)
	}

	marker := filepath.Join(h.FakeStateDir, "named-discovery-failure")
	if err := os.WriteFile(marker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Defaults-only JSON with exit 0 must not pass as a fresh listing.
	err := call(t, session, "list_targets", map[string]any{"command": "create"}, &listing)
	if err == nil || !strings.Contains(err.Error(), "could not discover named VM instances") {
		t.Fatalf("fresh listing accepted failed discovery: %v", err)
	}
	h.Gateway.RefreshTargets(context.Background())
	var info gateway.GatewayInfo
	mustCall(t, session, "gateway_info", map[string]any{}, &info)
	if !strings.Contains(info.TargetErrors["create"], "could not discover named VM instances") {
		t.Fatalf("refresh did not record the discovery error: %v", info.TargetErrors)
	}
	data, err := os.ReadFile(filepath.Join(h.StateDir, "owned_vms.json"))
	if err != nil || !strings.Contains(string(data), "ubuntu/server/amd64/work") {
		t.Fatalf("failed discovery reconciled ownership away: %s %v", data, err)
	}

	// Once discovery recovers, the retained name is listed again.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	mustCall(t, session, "list_targets", map[string]any{"command": "create"}, &listing)
	if !listsName(listing.Targets, "work") {
		t.Fatalf("recovered listing lacks work: %+v", listing.Targets)
	}
}

func listsName(targets []gateway.Target, name string) bool {
	for _, target := range targets {
		if target.Name == name {
			return true
		}
	}
	return false
}

func TestNamedTartDestroyAbsenceUsesExactIdentity(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{Approvals: true, GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	const tartAbsent = `{"schema_version":2,"targets":[{"os":"ubuntu","type":"server","arch":"amd64","engine":"tart","fields":{"state":"missing","destroy":"already absent"}}]}`
	write := func(t *testing.T, name, value string) {
		t.Helper()
		file := filepath.Join(h.FakeStateDir, name)
		if err := os.WriteFile(file, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(file); err != nil {
				t.Error(err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		files  map[string]string
		absent bool
	}{
		{name: "identity confirms absence", files: map[string]string{"identity-engine": "tart"}, absent: true},
		{name: "identity reports the VM", files: map[string]string{"identity-engine": "tart", "ubuntu-server-amd64-work": "stopped"}},
		{name: "identity fails", files: map[string]string{"identity-exit": "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, "destroy-list-output", tartAbsent)
			for name, value := range tc.files {
				write(t, name, value)
			}
			var view gateway.JobView
			mustCall(t, session, "vm_destroy", args, &view)
			if tc.absent {
				if view.State != gateway.JobSucceeded || view.Tier != "safe" {
					t.Fatalf("confirmed absence was not a no-op: %+v", view)
				}
				return
			}
			if view.State != gateway.JobPendingApproval || len(view.Risk) != 1 || view.Risk[0] != "VM_NOT_CREATED_BY_GATEWAY" {
				t.Fatalf("expected foreign-VM approval: %+v", view)
			}
			h.Deny(t, view.ID)
			if got := waitJob(t, session, view.ID); got.State != gateway.JobDenied {
				t.Fatalf("denied destroy: %+v", got)
			}
		})
	}
}

// SW-127 review F-05: a Hyper-V default row that destroy would refuse
// (`owned elsewhere`, `manual removal needed`) still proves that an unlisted
// named instance is absent, while a listed named VM keeps needing approval.
// Neither case runs a destroy command.
func TestNamedHypervDestroyWithBlockedDefaultRow(t *testing.T) {
	h := gatewaytest.Start(t, gatewaytest.Options{Approvals: true, GateForeignVMs: true})
	session := h.Connect(t)
	args := map[string]any{"os": "ubuntu", "type": "server", "arch": "amd64", "name": "work"}
	row := func(name, state, destroy string) string {
		return `{"os":"ubuntu","type":"server","arch":"amd64","engine":"hyperv","name":"` + name +
			`","fields":{"state":"` + state + `","destroy":"` + destroy + `"}}`
	}
	const note = "note: Hyper-V VM \"linux-ubuntu-server-packer\" belongs to app data dir C:\\gw\\app, not to this one\n"
	for _, blocked := range []string{"owned elsewhere", "manual removal needed"} {
		for _, tc := range []struct {
			name    string
			rows    []string
			present bool
		}{
			{"named VM absent", []string{row("", "exists", blocked)}, false},
			{"named VM present", []string{row("", "exists", blocked), row("work", "exists", "ready to destroy")}, true},
		} {
			t.Run(blocked+"/"+tc.name, func(t *testing.T) {
				override := filepath.Join(h.FakeStateDir, "destroy-list-output")
				listing := note + `{"schema_version":2,"targets":[` + strings.Join(tc.rows, ",") + `]}`
				if err := os.WriteFile(override, []byte(listing), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(override) })
				before := len(h.Invocations(t))
				var view gateway.JobView
				mustCall(t, session, "vm_destroy", args, &view)
				if tc.present {
					if view.State != gateway.JobPendingApproval || len(view.Risk) != 1 || view.Risk[0] != "VM_NOT_CREATED_BY_GATEWAY" {
						t.Fatalf("expected foreign-VM approval: %+v", view)
					}
					h.Deny(t, view.ID)
					if got := waitJob(t, session, view.ID); got.State != gateway.JobDenied {
						t.Fatalf("denied destroy: %+v", got)
					}
				} else if view.State != gateway.JobSucceeded || view.Tier != "safe" {
					t.Fatalf("expected a safe no-op: %+v", view)
				}
				for _, inv := range h.Invocations(t)[before:] {
					if len(inv.Argv) >= 2 && inv.Argv[0] == "destroy" && inv.Argv[1] != "list" {
						t.Fatalf("ran a destroy command: %v", inv.Argv)
					}
				}
			})
		}
	}
}
