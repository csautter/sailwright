package cmd

import (
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
)

// SW-061 review F-06: `destroy list` inspects every Hyper-V target inside the
// listing scope, so they share one `vagrant box list` instead of one per target.
func TestDestroyListInspectsHypervTargetsInsideBoxListCache(t *testing.T) {
	_, run, _ := destroyStateDirTestEnv(t)
	oldInspector, oldNetwork, oldCredentials, oldJSON := inspectDestroyTarget, inspectGuestNetwork, inspectGuestCredentials, listOutputJSON
	t.Cleanup(func() {
		inspectDestroyTarget, inspectGuestNetwork, inspectGuestCredentials, listOutputJSON = oldInspector, oldNetwork, oldCredentials, oldJSON
	})
	inspectGuestNetwork = func(alchemy_build.VirtualMachineConfig, bool) alchemy_deploy.NetworkMode {
		return alchemy_deploy.NetworkMode{Mode: "nat", Detail: "test"}
	}
	inspectGuestCredentials = func(alchemy_build.VirtualMachineConfig) (string, bool, error) { return "user", true, nil }

	var hyperv, outsideCache []string
	inspectDestroyTarget = func(vm alchemy_build.VirtualMachineConfig) (alchemy_deploy.DestroyTargetState, error) {
		if vm.VirtualizationEngine == alchemy_build.VirtualizationEngineHyperv {
			hyperv = append(hyperv, alchemy_build.InstanceName(vm))
			if !alchemy_deploy.VagrantBoxListCacheActive() {
				outsideCache = append(outsideCache, alchemy_build.InstanceName(vm))
			}
		}
		return alchemy_deploy.DestroyTargetState{}, nil
	}

	if err := run("destroy", "list", "--json"); err != nil {
		t.Fatalf("destroy list: %v", err)
	}
	if len(hyperv) < 2 {
		t.Fatalf("expected several Hyper-V destroy targets on a Windows host, got %v", hyperv)
	}
	if len(outsideCache) != 0 {
		t.Fatalf("Hyper-V targets inspected outside the vagrant box list cache: %v", outsideCache)
	}
	if alchemy_deploy.VagrantBoxListCacheActive() {
		t.Fatal("the listing left the vagrant box list cache active")
	}
}
