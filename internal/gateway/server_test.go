package gateway

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func gatewayWithListingScript(t *testing.T, script string) *Gateway {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell script")
	}
	work := t.TempDir()
	executable := filepath.Join(work, "sailwright")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	pinned, err := PinBinary(executable, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return &Gateway{
		runner:  &Runner{Binary: pinned, Env: os.Environ()},
		dirs:    ManagedDirs{Work: work},
		catalog: NewTargetCatalog(),
		console: io.Discard,
	}
}

func TestMaskedDiscoveryFailureCannotReplaceCatalogOrReconcile(t *testing.T) {
	const document = `{"schema_version":2,"targets":[{"os":"ubuntu","type":"server","arch":"amd64","engine":"qemu","exists":false}]}`
	g := gatewayWithListingScript(t, `
printf '%s\n' 'warning: cannot discover named VM instances: provider unavailable' >&2
printf '%s\n' '`+document+`'
`)
	g.redactor = NewRedactor("discover")
	g.cfg.MaxInstances = 2
	target := VMTarget{OS: "ubuntu", Type: "server", Arch: "amd64", Name: "work"}
	g.catalog.Set("create", []Target{{Name: target.Name}}, nil)
	var err error
	g.ownership, err = loadVMOwnership(true, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.ownership.created(target.Key(), "job", ""); err != nil {
		t.Fatal(err)
	}
	var reconciliations int
	g.vmResolver = namedOwnershipResolver{identify: func(string) (VMIdentity, error) {
		reconciliations++
		return VMIdentity{Exists: false}, nil
	}}

	ctx := context.Background()
	out, code, err := g.runInfo(ctx, []string{"create", "list", "--json"})
	if err != nil || code != 0 || !strings.Contains(out.text, "cannot *** named VM instances") {
		t.Fatal("fixture did not produce a redacted warning and a successful exit")
	}
	if targets, err := ParseTargetListing([]byte(out.text)); err != nil || len(targets) != 1 {
		t.Fatalf("fixture did not produce a parseable default row: %v", err)
	}

	if _, err := g.listTargets(ctx, "create"); err == nil || !strings.Contains(err.Error(), "could not discover named VM instances") {
		t.Errorf("fresh listing accepted masked discovery failure: %v", err)
	}
	g.RefreshTargets(ctx)
	if targets := g.catalog.Targets("create"); len(targets) != 1 || targets[0].Name != target.Name {
		t.Errorf("refresh discarded the cached name: %+v", targets)
	}
	if reconciliations != 0 {
		t.Errorf("incomplete create listing ran %d ownership checks", reconciliations)
	}
	if _, err := g.reserveInstance(ctx, target); err == nil || !strings.Contains(err.Error(), "provider discovery failed") {
		t.Errorf("instance limit accepted masked discovery failure: %v", err)
	}
}

func TestRefreshTargetsGivesSlowLifecycleListingsTimeToRun(t *testing.T) {
	g := gatewayWithListingScript(t, `
case "$1" in
  start|stop)
    touch "$1.ready"
    while [ ! -f release ]; do sleep 0.01; done
    ;;
  destroy)
    while [ ! -f start.ready ] || [ ! -f stop.ready ]; do sleep 0.01; done
    touch release
    ;;
esac
printf '%s\n' '{"schema_version":2,"targets":[{"os":"ubuntu","arch":"amd64","engine":"qemu"}]}'
`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	g.RefreshTargets(ctx)
	for _, command := range listCommands {
		if got := g.catalog.Targets(command); len(got) != 1 {
			t.Errorf("%s was starved by the slow listings: %v", command, g.catalog.Errors()[command])
		}
	}
}

func TestRedactingWriterCapsCapturedOutput(t *testing.T) {
	buf := limitedBuffer{limit: 4}
	writer := newLineRedactingWriter(nil, &buf)
	if _, err := io.WriteString(writer, "diagnostics\n"); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); len(got) != 4 || got != "diag" {
		t.Fatalf("buffer retained %d bytes, want the first 4", len(got))
	}
}
