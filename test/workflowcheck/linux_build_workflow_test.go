package workflowcheck

import (
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	linuxBuildJob         = "test-packer-build"
	linuxBootstrapJob     = "test-cold-cache-dependency-bootstrap"
	linuxInstallerJob     = "test-installer-build"
	linuxPublishJob       = "publish-ubuntu-oci-artifacts"
	ubuntuOCIArtifactName = "ubuntu-oci-${{ github.run_id }}-${{ github.run_attempt }}-${{ matrix.ubuntu_type }}-${{ matrix.arch }}"
	ubuntuPublishAction   = "./.github/actions/publish-ubuntu-oci"
	ubuntuMutationGroup   = "ubuntu-24-oci-mutation"
)

func TestLinuxBuildWorkflowMatrixFieldsMatchTestNames(t *testing.T) {
	t.Parallel()

	jobs := loadWorkflow(t, linuxBuildWorkflow).buildJobs(t)
	for _, jobID := range sortedKeys(jobs) {
		for _, entry := range jobs[jobID].Strategy.Matrix.Include {
			testName := entry["go_test_name"]
			if entry["arch"] != entry.arch() {
				t.Errorf("job %q matrix entry %s has arch %q", jobID, testName, entry["arch"])
			}

			switch {
			case strings.HasPrefix(testName, "TestBuildQemuWindows11"):
				if entry["vm_os"] != "windows11" {
					t.Errorf("job %q matrix entry %s must set vm_os: windows11", jobID, testName)
				}
			case strings.HasPrefix(testName, "TestBuildQemuUbuntu"):
				if entry["vm_os"] != "ubuntu" {
					t.Errorf("job %q matrix entry %s must set vm_os: ubuntu", jobID, testName)
				}
				wantType := "server"
				if strings.Contains(testName, "Desktop") {
					wantType = "desktop"
				}
				if entry["ubuntu_type"] != wantType {
					t.Errorf("job %q matrix entry %s must set ubuntu_type: %s", jobID, testName, wantType)
				}
			default:
				t.Errorf("job %q matrix entry %s is neither an Ubuntu nor a Windows 11 QEMU build", jobID, testName)
			}
		}
	}
}

func TestLinuxBuildWorkflowProbesWindowsAndFullyBuildsUbuntu(t *testing.T) {
	t.Parallel()

	jobs := loadWorkflow(t, linuxBuildWorkflow).buildJobs(t)
	for _, jobID := range sortedKeys(jobs) {
		for _, entry := range jobs[jobID].Strategy.Matrix.Include {
			want := "false"
			if entry["vm_os"] == "windows11" {
				want = "true"
			}
			if entry["packer_start_only"] != want {
				t.Errorf("job %q matrix entry %s must set packer_start_only: %q", jobID, entry["go_test_name"], want)
			}
		}
	}
}

func TestLinuxBuildWorkflowRunnersMatchArchitecture(t *testing.T) {
	t.Parallel()

	build := loadWorkflow(t, linuxBuildWorkflow).job(t, linuxBuildJob)
	for _, entry := range build.Strategy.Matrix.Include {
		if isArmRunner := strings.HasSuffix(entry["runs_on"], "-arm"); isArmRunner != (entry.arch() == "arm64") {
			t.Errorf("matrix entry %s runs on %q, which does not match its %s architecture", entry["go_test_name"], entry["runs_on"], entry.arch())
		}
	}
}

func TestLinuxBuildWorkflowGrantsPackagesWriteOnlyToPublishJob(t *testing.T) {
	t.Parallel()

	wf := loadWorkflow(t, linuxBuildWorkflow)
	if wf.Permissions["packages"] == "write" {
		t.Error("workflow must not grant packages: write at workflow scope")
	}
	for _, jobID := range sortedKeys(wf.Jobs) {
		grantsWrite := wf.Jobs[jobID].Permissions["packages"] == "write"
		if grantsWrite != (jobID == linuxPublishJob) {
			t.Errorf("job %q: packages: write must be granted to %q and no other job", jobID, linuxPublishJob)
		}
	}
}

func TestLinuxBuildWorkflowPublishesUbuntuOCIArtifactsOnlyFromMain(t *testing.T) {
	t.Parallel()

	wf := loadWorkflow(t, linuxBuildWorkflow)
	if !slices.Equal(wf.On.Push.Branches, []string{"main"}) {
		t.Fatal("only main may trigger push builds")
	}
	for _, paths := range [][]string{wf.On.Push.Paths, wf.On.PullRequest.Paths} {
		for _, path := range []string{"pkg/oci/**", "internal/ci/ubuntuoci/**", ".github/actions/publish-ubuntu-oci/**"} {
			if !slices.Contains(paths, path) {
				t.Errorf("missing Ubuntu OCI trigger path %q", path)
			}
		}
	}
	if input := wf.On.WorkflowDispatch.Inputs["publish_ubuntu_version"]; input["type"] != "boolean" || input["default"] != "false" {
		t.Fatal("permanent tags must be an explicit manual opt-in")
	}
	const event = "(github.event_name == 'push' || (github.event_name == 'workflow_dispatch' && inputs.enable_linux_qemu))"
	const originalMain = "github.repository == 'csautter/sailwright' && github.ref == 'refs/heads/main'"
	build := wf.job(t, linuxBuildJob)
	if build.If != "github.event_name == 'push' || github.event_name == 'pull_request' || (github.event_name == 'workflow_dispatch' && inputs.enable_linux_qemu)" {
		t.Errorf("routine Linux builds must exclude both schedules, got %s", build.If)
	}
	publish := wf.job(t, linuxPublishJob)
	if publish.Concurrency != (workflowConcurrency{Group: ubuntuMutationGroup, CancelInProgress: "false"}) ||
		len(publish.Strategy.Matrix.Include) != 0 {
		t.Error("all variants must be published under one non-cancelling package lock")
	}

	buildStep := build.stepByID(t, linuxBuildJob, "packer_build")
	for _, needle := range []string{"PKR_VAR_perf_validate=true", "PKR_VAR_perf_validate_strict=true", `rm -f -- "$PKR_VAR_oci_guest_report"`} {
		if !strings.Contains(buildStep.Run, needle) {
			t.Errorf("build step must contain %q", needle)
		}
	}
	qualify := build.stepByID(t, linuxBuildJob, "ubuntu_qualification")
	const wantQualify = "steps.dependency_reconciliation.outcome == 'success' && steps.packer_build.outcome == 'success' && matrix.vm_os == 'ubuntu'"
	if qualify.If != wantQualify || !strings.Contains(qualify.Run, "ubuntuoci qualify") {
		t.Errorf("qualification must require successful Packer and dependency checks, got %s", qualify.If)
	}
	for id, j := range wf.Jobs {
		for _, s := range j.stepsUsing("actions/upload-artifact") {
			if !strings.HasPrefix(s.With["name"], "ubuntu-oci-") {
				continue
			}
			wantUpload := "steps.ubuntu_qualification.outcome == 'success' && matrix.vm_os == 'ubuntu' && " + originalMain + " && " + event
			if id != linuxBuildJob || s.With["name"] != ubuntuOCIArtifactName || strings.TrimSpace(s.If) != wantUpload ||
				s.With["if-no-files-found"] != "error" || s.With["include-hidden-files"] != "true" ||
				!strings.Contains(s.With["path"], ".qcow2\n") || !strings.Contains(s.With["path"], "/qualification.json") {
				t.Errorf("the upload must contain the qualified disk and evidence from the exact run attempt, got %+v", s)
			}
		}
		if id != linuxPublishJob && j.stepIndex(func(s step) bool { return s.Uses == ubuntuPublishAction }) != -1 {
			t.Errorf("job %s can invoke the registry writer", id)
		}
	}
	if build.stepIndex(func(s step) bool { return s.With["name"] == ubuntuOCIArtifactName }) <= build.stepIndex(func(s step) bool { return s.ID == qualify.ID }) {
		t.Error("qualification must precede the upload")
	}
	lookup := publish.stepByID(t, linuxPublishJob, "artifacts")
	for _, needle := range []string{"/actions/runs/$GITHUB_RUN_ID/artifacts", "--paginate", "ubuntu-oci-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$variant", "expired == false", "sha256:"} {
		if !strings.Contains(lookup.Run, needle) {
			t.Errorf("publisher artifact preflight must check %q", needle)
		}
	}
	variants := map[string]bool{}
	for _, s := range publish.Steps {
		if s.Uses != ubuntuPublishAction {
			continue
		}
		variant := s.With["type"] + "-" + s.With["arch"]
		if variants[variant] || s.With["artifact-id"] != "${{ steps.artifacts.outputs."+variant+" }}" ||
			s.With["versioned"] != "${{ inputs.publish_ubuntu_version == true }}" {
			t.Errorf("publisher must use the verified ID and opt-in for each variant, got %+v", s.With)
		}
		variants[variant] = true
	}
	expected := map[string]bool{"server-amd64": true, "server-arm64": true, "desktop-amd64": true, "desktop-arm64": true}
	if !maps.Equal(variants, expected) {
		t.Errorf("publisher must cover all four CLI variants, got %v", variants)
	}
	raw, err := os.ReadFile(repoPath(t, ".github/actions/publish-ubuntu-oci/action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []step `yaml:"steps"`
		} `yaml:"runs"`
	}
	if err := yaml.Unmarshal(raw, &action); err != nil {
		t.Fatal(err)
	}
	steps := action.Runs.Steps
	if len(steps) != 2 || !usesAction(steps[0], "actions/download-artifact") ||
		steps[0].With["artifact-ids"] != "${{ inputs.artifact-id }}" || steps[0].With["run-id"] != "${{ github.run_id }}" ||
		steps[0].With["digest-mismatch"] != "error" || !strings.Contains(steps[1].Run, `"$RUNNER_TEMP/ubuntuoci" publish`) ||
		steps[1].Env["GHCR_TOKEN"] != "${{ inputs.token }}" {
		t.Fatal("publishing must follow a digest-checked download by artifact ID, with credentials supplied by the publisher job")
	}
}

func TestLinuxBuildWorkflowPublicationWaitsForSelectedJobs(t *testing.T) {
	t.Parallel()

	wf := loadWorkflow(t, linuxBuildWorkflow)
	publish := wf.job(t, linuxPublishJob)
	jobs := []string{linuxBuildJob, linuxBootstrapJob, linuxInstallerJob}
	if !slices.Equal(publish.Needs, jobs) {
		t.Fatalf("publication must wait for %v, got %v", jobs, publish.Needs)
	}
	for _, tc := range []struct {
		name, event, schedule string
		repository, ref       string
		linux, installer      bool
		selected              []string
		wantPublish           bool
	}{
		{name: "main push", event: "push", selected: jobs[:1], wantPublish: true},
		{name: "linux dispatch", event: "workflow_dispatch", linux: true, selected: jobs[:2], wantPublish: true},
		{name: "linux and installer dispatch", event: "workflow_dispatch", linux: true, installer: true, selected: jobs, wantPublish: true},
		{name: "installer only", event: "workflow_dispatch", installer: true, selected: []string{linuxInstallerJob}},
		{name: "no linux input", event: "workflow_dispatch"},
		{name: "branch dispatch", event: "workflow_dispatch", linux: true, ref: "refs/heads/topic", selected: jobs[:2]},
		{name: "fork push", event: "push", repository: "someone/sailwright", selected: jobs[:1]},
		{name: "pull request", event: "pull_request", selected: jobs[:1]},
		{name: "nightly", event: "schedule", schedule: "30 3 * * *", selected: []string{linuxBootstrapJob}},
		{name: "weekly", event: "schedule", schedule: "15 4 * * 0", selected: []string{linuxInstallerJob}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, ref := tc.repository, tc.ref
			if repo == "" {
				repo = "csautter/sailwright"
			}
			if ref == "" {
				ref = "refs/heads/main"
			}
			event := []string{
				"github.event_name", strconv.Quote(tc.event),
				"github.event.schedule", strconv.Quote(tc.schedule),
				"github.repository", strconv.Quote(repo),
				"github.ref", strconv.Quote(ref),
				"inputs.enable_linux_qemu", strconv.FormatBool(tc.linux),
				"inputs.enable_installer_builds", strconv.FormatBool(tc.installer),
				"needs.detect-cold-cache-changes.outputs.relevant", `""`,
			}
			statuses := make(map[string]string)
			for _, id := range jobs {
				selected := evalLinuxJobCondition(t, wf.job(t, id).If, append(event, "cancelled()", "false"))
				if selected != slices.Contains(tc.selected, id) {
					t.Errorf("job %s selected = %v, want selected jobs %v", id, selected, tc.selected)
				}
				statuses[id] = "skipped"
				if selected {
					statuses[id] = "success"
				}
			}
			canPublish := func(t *testing.T, cancelled bool) bool {
				t.Helper()
				values := append(slices.Clone(event), "cancelled()", strconv.FormatBool(cancelled))
				for _, id := range jobs {
					values = append(values, "needs."+id+".result", strconv.Quote(statuses[id]))
				}
				return evalLinuxJobCondition(t, publish.If, values)
			}
			if got := canPublish(t, false); got != tc.wantPublish {
				t.Errorf("publication = %v, want %v with job results %v", got, tc.wantPublish, statuses)
			}
			if !tc.wantPublish {
				return
			}
			if canPublish(t, true) {
				t.Error("cancelled workflow can publish")
			}
			for _, id := range jobs {
				expected := statuses[id]
				for _, result := range []string{"success", "failure", "cancelled", "skipped", ""} {
					statuses[id] = result
					if canPublish(t, false) != (result == expected) {
						t.Errorf("publication must require result %q for %s, got %q", expected, id, result)
					}
				}
				statuses[id] = expected
			}
		})
	}
}

func evalLinuxJobCondition(t *testing.T, condition string, values []string) bool {
	t.Helper()
	// With the contexts replaced by typed literals, these conditions use the
	// boolean operators and equality shared by Go and Actions expressions.
	condition = strings.ReplaceAll(condition, "'", `"`)
	expr := strings.NewReplacer(values...).Replace(condition)
	value, err := types.Eval(token.NewFileSet(), nil, token.NoPos, strings.Join(strings.Fields(expr), " "))
	if err != nil || value.Value == nil || value.Value.Kind() != constant.Bool {
		t.Fatalf("cannot evaluate job condition %q: %v", expr, err)
	}
	return constant.BoolVal(value.Value)
}

func TestUbuntuOCIRetentionIsReadOnlyAndSharesPublisherLock(t *testing.T) {
	t.Parallel()
	wf := loadWorkflow(t, "ubuntu-oci-retention.yml")
	if len(wf.On.Schedule) != 1 || wf.On.Schedule[0].Cron != "30 5 * * 1" ||
		wf.Concurrency != (workflowConcurrency{Group: ubuntuMutationGroup, CancelInProgress: "false"}) {
		t.Fatal("Ubuntu retention must run weekly under the package mutation lock")
	}
	wantPermissions := map[string]string{"actions": "read", "contents": "read", "packages": "read"}
	if !maps.Equal(wf.Permissions, wantPermissions) {
		t.Errorf("retention workflow permissions: %v, want %v", wf.Permissions, wantPermissions)
	}
	j := wf.job(t, "preview")
	if len(wf.Jobs) != 1 || len(j.Permissions) != 0 ||
		j.If != "github.repository == 'csautter/sailwright' && github.ref == 'refs/heads/main' && (github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')" {
		t.Error("only the original main workflow may run the read-only preview")
	}
	downloads := j.stepsUsing("actions/download-artifact")
	if len(downloads) != 1 || downloads[0].With["digest-mismatch"] != "error" ||
		downloads[0].With["run-id"] != "${{ steps.baseline.outputs.run-id }}" ||
		downloads[0].With["artifact-ids"] != "${{ steps.baseline.outputs.artifact-id }}" {
		t.Error("retention must verify the digest of the pinned prior inventory artifact")
	}
	// A failed or incomplete inventory must never become a later baseline:
	// the report is uploaded only after every earlier step succeeded.
	uploads := j.stepsUsing("actions/upload-artifact")
	if len(uploads) != 1 || uploads[0].If != "" || uploads[0].With["if-no-files-found"] != "error" ||
		uploads[0].With["path"] != "${{ runner.temp }}/inventory.json" {
		t.Error("retention must upload its inventory only after a successful preview")
	}
}
