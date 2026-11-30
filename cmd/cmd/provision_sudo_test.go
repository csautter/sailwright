package cmd

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_provision "github.com/csautter/dev-alchemy/pkg/provision"
)

// TestMain keeps every test in this package away from the real sudo: by default the
// detection sees root, so local runs need no password unless a test says otherwise.
func TestMain(m *testing.M) {
	localBecome = localBecomeProbe{
		isRoot:            func() bool { return true },
		sudoPasswordless:  func() bool { panic("tests must not run sudo") },
		rolesMayUseBecome: func([]string) (bool, string, error) { return true, "stub", nil },
	}
	os.Exit(m.Run())
}

type fakeBecomeProbe struct {
	root, passwordless, rolesBecome bool
	rolesErr                        error
	sudoCalls, roleCalls            int
}

func (f *fakeBecomeProbe) probe() localBecomeProbe {
	return localBecomeProbe{
		isRoot: func() bool { return f.root },
		sudoPasswordless: func() bool {
			f.sudoCalls++
			return f.passwordless
		},
		rolesMayUseBecome: func(roles []string) (bool, string, error) {
			f.roleCalls++
			name := ""
			if len(roles) > 0 {
				name = roles[0]
			}
			return f.rolesBecome, name, f.rolesErr
		},
	}
}

func TestResolveLocalBecomePassword(t *testing.T) {
	tests := []struct {
		name      string
		in        becomeDecisionInput
		probe     fakeBecomeProbe
		wantAsk   bool
		wantErr   []string
		wantBasis string
		wantSudo  int
	}{
		{name: "root", in: becomeDecisionInput{interactive: false}, probe: fakeBecomeProbe{root: true}, wantBasis: "running as root"},
		{name: "passwordless sudo", in: becomeDecisionInput{}, probe: fakeBecomeProbe{passwordless: true}, wantBasis: "passwordless", wantSudo: 1},
		{name: "password with terminal", in: becomeDecisionInput{interactive: true}, wantAsk: true, wantBasis: "as with -K", wantSudo: 1},
		{name: "password without terminal", in: becomeDecisionInput{}, wantErr: []string{"-K", "--ask-become-pass", "-- --become-password-file <path>", "approve-sudo"}, wantSudo: 1},
		{name: "-K already set", in: becomeDecisionInput{askBecomePass: true}, wantAsk: true},
		{name: "password file after --", in: becomeDecisionInput{extraArgs: []string{"--become-password-file=/tmp/pw"}}, wantBasis: "after --"},
		{name: "ask-become-pass after --", in: becomeDecisionInput{extraArgs: []string{"--diff", "--ask-become-pass"}}, wantBasis: "after --"},
		{name: "-K after --", in: becomeDecisionInput{extraArgs: []string{"-K"}}, wantBasis: "after --"},
		{name: "roles without become", in: becomeDecisionInput{roles: []string{"k9s"}}, wantBasis: "use no become"},
		{name: "roles with become", in: becomeDecisionInput{roles: []string{"java"}, interactive: true}, probe: fakeBecomeProbe{rolesBecome: true}, wantAsk: true, wantBasis: `role "java"`, wantSudo: 1},
		{name: "roles with custom inventory stay conservative", in: becomeDecisionInput{roles: []string{"k9s"}, inventoryPath: "inv.yml", interactive: true}, wantAsk: true, wantBasis: "--inventory-path", wantSudo: 1},
		{name: "roles with become passthrough stay conservative", in: becomeDecisionInput{roles: []string{"k9s"}, extraArgs: []string{"-vb"}, interactive: true}, wantAsk: true, wantSudo: 1},
		{name: "role lookup error", in: becomeDecisionInput{roles: []string{"nope"}}, probe: fakeBecomeProbe{rolesErr: errors.New("unknown role")}, wantErr: []string{"unknown role"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			probe := tc.probe
			ask, basis, err := resolveLocalBecomePassword(tc.in, probe.probe())
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatal("expected an error")
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error %q does not name %q", err, want)
					}
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if ask != tc.wantAsk {
				t.Fatalf("ask = %t, want %t", ask, tc.wantAsk)
			}
			if !strings.Contains(basis, tc.wantBasis) {
				t.Fatalf("basis %q does not contain %q", basis, tc.wantBasis)
			}
			if probe.sudoCalls != tc.wantSudo {
				t.Fatalf("sudo probed %d times, want %d", probe.sudoCalls, tc.wantSudo)
			}
		})
	}
}

func TestExtraArgsMayChangeBecome(t *testing.T) {
	for _, args := range [][]string{{"-b"}, {"-vvb"}, {"--become"}, {"-e", "x=1"}, {"-ex=1"}, {"--extra-vars=@f.yml"}, {"-i", "inv"}, {"--inventory=inv"}, {"--become-user", "x"}} {
		if !extraArgsMayChangeBecome(args) {
			t.Fatalf("expected %q to count as changing become", args)
		}
	}
	for _, args := range [][]string{nil, {"--diff"}, {"-vvv"}, {"--tags", "java"}, {"--limit", "host"}} {
		if extraArgsMayChangeBecome(args) {
			t.Fatalf("expected %q not to count as changing become", args)
		}
	}
}

// useBecomeProbe replaces the detection probe for one test.
func useBecomeProbe(t *testing.T, probe localBecomeProbe) {
	t.Helper()
	previous := localBecome
	localBecome = probe
	t.Cleanup(func() { localBecome = previous })
}

func TestProvisionLocalAsksForSudoPasswordWithoutK(t *testing.T) {
	fake := &fakeBecomeProbe{rolesBecome: true}
	useBecomeProbe(t, fake.probe())
	options, err := executeLocalLinuxProvision(t, "local")
	if err != nil {
		t.Fatal(err)
	}
	if !options.AskBecomePass {
		t.Fatal("expected the detection to set AskBecomePass in a terminal")
	}
}

func TestProvisionLocalStopsWithoutTerminalWhenSudoNeedsPassword(t *testing.T) {
	fake := &fakeBecomeProbe{rolesBecome: true}
	useBecomeProbe(t, fake.probe())
	restoreAskBecomePassState(t)
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	currentHostLocalProvisionVirtualMachineFunc = linuxLocalProvisionVirtualMachine
	ran := false
	runProvisionFunc = func(alchemy_build.VirtualMachineConfig, alchemy_provision.ProvisionOptions) error {
		ran = true
		return nil
	}
	provisionCmd.SetIn(devNull)
	err = provisionCmd.RunE(provisionCmd, []string{"local"})
	if err == nil || !strings.Contains(err.Error(), "-K") || !strings.Contains(err.Error(), "--become-password-file <path>") {
		t.Fatalf("expected an early abort naming -K and the password file, got: %v", err)
	}
	if ran {
		t.Fatal("Ansible must not start when the sudo password is missing")
	}
}

func TestProvisionLocalPasswordFileSkipsDetection(t *testing.T) {
	fake := &fakeBecomeProbe{rolesBecome: true}
	useBecomeProbe(t, fake.probe())
	options, err := executeLocalLinuxProvision(t, "local", "--", "--become-password-file", "/tmp/pw")
	if err != nil {
		t.Fatal(err)
	}
	if options.AskBecomePass || fake.sudoCalls != 0 {
		t.Fatalf("expected no prompt and no sudo probe, got ask=%t sudo=%d", options.AskBecomePass, fake.sudoCalls)
	}
}

func TestProvisionLocalWindowsSkipsDetection(t *testing.T) {
	fake := &fakeBecomeProbe{rolesBecome: true}
	useBecomeProbe(t, fake.probe())
	restoreAskBecomePassState(t)
	currentHostLocalProvisionVirtualMachineFunc = func() (alchemy_build.VirtualMachineConfig, bool) {
		return alchemy_build.VirtualMachineConfig{OS: "local", Arch: "-", HostOs: alchemy_build.HostOsWindows, VirtualizationEngine: localProvisionVirtualizationEngine}, true
	}
	var captured alchemy_provision.ProvisionOptions
	runProvisionFunc = func(_ alchemy_build.VirtualMachineConfig, options alchemy_provision.ProvisionOptions) error {
		captured = options
		return nil
	}
	previousYes := assumeYes
	assumeYes = true
	t.Cleanup(func() { assumeYes = previousYes })
	var out bytes.Buffer
	provisionCmd.SetOut(&out)
	t.Cleanup(func() { provisionCmd.SetOut(nil) })
	if err := provisionCmd.RunE(provisionCmd, []string{"local"}); err != nil {
		t.Fatal(err)
	}
	if captured.AskBecomePass || fake.sudoCalls != 0 || fake.roleCalls != 0 || strings.Contains(out.String(), "sudo password") {
		t.Fatalf("expected Windows to skip the sudo detection, got ask=%t sudo=%d roles=%d", captured.AskBecomePass, fake.sudoCalls, fake.roleCalls)
	}
}
