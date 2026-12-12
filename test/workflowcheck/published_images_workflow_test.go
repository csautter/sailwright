package workflowcheck

import (
	"slices"
	"strings"
	"testing"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_oci "github.com/csautter/dev-alchemy/pkg/oci"
)

const (
	pullPublishedImagesWorkflow = "test-pull-published-images.yml"
	repositoryOwnerExpression   = "${{ github.repository_owner }}"
	publishedRepositoryOwner    = "csautter"
)

// Released CLIs offer alchemy_oci.PublishedUbuntuReference in `sailwright build`,
// so the publish job must keep producing exactly those references.
func TestLinuxBuildWorkflowPublishesPrebuiltOfferReferences(t *testing.T) {
	t.Parallel()

	publish := loadWorkflow(t, linuxBuildWorkflow).job(t, linuxPublishJob)
	published := map[string]bool{}
	for _, step := range publish.Steps {
		if step.Uses == ubuntuPublishAction {
			published[step.With["type"]+"-"+step.With["arch"]] = true
		}
	}
	for _, vm := range alchemy_build.AvailableVirtualMachineConfigs() {
		offered := vm.OS == "ubuntu" &&
			(vm.HostOs == alchemy_build.HostOsLinux && vm.VirtualizationEngine == alchemy_build.VirtualizationEngineQemu ||
				vm.HostOs == alchemy_build.HostOsDarwin && vm.VirtualizationEngine == alchemy_build.VirtualizationEngineUtm)
		if offered && !published[vm.UbuntuType+"-"+vm.Arch] {
			t.Errorf("publish job must include %s, which the CLI offers on %s hosts",
				alchemy_oci.PublishedUbuntuReference(vm.UbuntuType, vm.Arch), vm.HostOs)
		}
	}
}

func TestPullPublishedImagesWorkflowRunsOnPullDependencies(t *testing.T) {
	t.Parallel()

	wf := loadWorkflow(t, pullPublishedImagesWorkflow)
	required := []string{
		"pkg/oci/**",
		"pkg/build/**",
		"cmd/cmd/oci.go",
		"cmd/cmd/build_prebuilt.go",
		"cmd/cmd/vm_listing.go",
		"go.mod",
		"go.sum",
		".github/workflows/" + pullPublishedImagesWorkflow,
	}
	for event, paths := range map[string][]string{"push": wf.On.Push.Paths, "pull_request": wf.On.PullRequest.Paths} {
		for _, path := range required {
			if !slices.Contains(paths, path) {
				t.Errorf("workflow %s trigger must include %s", event, path)
			}
		}
	}

	if image := strings.ReplaceAll(wf.Env["OCI_UBUNTU_REPOSITORY"], repositoryOwnerExpression, publishedRepositoryOwner); "ghcr.io/"+image != alchemy_oci.PublishedUbuntuRepository {
		t.Errorf("OCI_UBUNTU_REPOSITORY resolves to ghcr.io/%s, but the CLI offers %s", image, alchemy_oci.PublishedUbuntuRepository)
	}
}
