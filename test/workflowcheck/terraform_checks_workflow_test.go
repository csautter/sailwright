package workflowcheck

import (
	"maps"
	"strings"
	"testing"
)

func TestTerraformChecksInstallsTflintPluginsWithReadOnlyToken(t *testing.T) {
	t.Parallel()

	wf := loadWorkflow(t, "terraform-checks.yml")
	validate := wf.job(t, "validate")

	if !maps.Equal(wf.Permissions, map[string]string{"contents": "read"}) {
		t.Errorf("workflow permissions must be exactly {contents: read}; got %v", wf.Permissions)
	}
	if len(validate.Permissions) != 0 {
		t.Errorf("job validate must not set job-level permissions; got %v", validate.Permissions)
	}
	if _, ok := wf.Env["GITHUB_TOKEN"]; ok {
		t.Error("workflow env must not define GITHUB_TOKEN")
	}
	if _, ok := validate.Env["GITHUB_TOKEN"]; ok {
		t.Error("job validate env must not define GITHUB_TOKEN")
	}

	initSteps := make([]int, 0, len(validate.Steps))
	for i, s := range validate.Steps {
		if strings.Contains(s.Run, "tflint --init") {
			initSteps = append(initSteps, i)
		}
	}
	if len(initSteps) != 1 {
		t.Fatalf("expected exactly one step running tflint --init, found %d", len(initSteps))
	}
	initIndex := initSteps[0]
	token := validate.Steps[initIndex].Env["GITHUB_TOKEN"]
	if token != "${{ github.token }}" && token != "${{ secrets.GITHUB_TOKEN }}" {
		t.Errorf("the tflint --init step must set GITHUB_TOKEN from the workflow token; got %q", token)
	}

	checkIndex := validate.stepIndex(func(s step) bool { return strings.Contains(s.Run, "deployments/terraform/scripts/check.sh") })
	if checkIndex == -1 {
		t.Fatal("expected a step running deployments/terraform/scripts/check.sh")
	}
	if initIndex >= checkIndex {
		t.Errorf("tflint --init step %d must run before the check.sh step %d", initIndex, checkIndex)
	}
	toolsIndex := validate.stepIndex(func(s step) bool { return strings.Contains(s.Run, "install-check-tools.sh") })
	if toolsIndex == -1 {
		t.Fatal("expected a step running install-check-tools.sh")
	}
	if initIndex <= toolsIndex {
		t.Errorf("tflint --init step %d must run after the tool install step %d", initIndex, toolsIndex)
	}

	for i, s := range validate.Steps {
		if i == initIndex {
			continue
		}
		if _, ok := s.Env["GITHUB_TOKEN"]; ok {
			t.Errorf("step %q (index %d) must not set GITHUB_TOKEN", s.Name, i)
		}
	}
}
