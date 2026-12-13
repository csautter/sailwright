package main

import (
	"context"
	"slices"
	"testing"

	"github.com/csautter/dev-alchemy/pkg/oci"
)

func TestRunPublicationGate(t *testing.T) {
	const (
		revision      = "0123456789abcdef0123456789abcdef01234567"
		otherRevision = "abcdef0123456789abcdef0123456789abcdef01"
		workflow      = "csautter/sailwright/.github/workflows/test-build-linux.yml"
		gateError     = "Ubuntu publication requires a main push or manual Linux workflow in the original repository"
		shaError      = "checked-out source does not match GITHUB_SHA "
	)
	env := map[string]string{
		"GITHUB_SHA":          revision,
		"GITHUB_RUN_ID":       "101",
		"GITHUB_RUN_NUMBER":   "10",
		"GITHUB_RUN_ATTEMPT":  "2",
		"GITHUB_REPOSITORY":   "csautter/sailwright",
		"GITHUB_REF":          "refs/heads/main",
		"GITHUB_WORKFLOW_REF": workflow + "@refs/heads/main",
		"GITHUB_EVENT_NAME":   "push",
		"GITHUB_ACTOR":        "test-actor",
		"GHCR_TOKEN":          "test-registry-token",
		"GH_TOKEN":            "test-api-token",
		"PUBLISH_VERSION":     "",
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	wantID := oci.UbuntuBuildIdentity{Revision: revision, RunID: 101, RunNumber: 10, Attempt: 2}
	wantCredentials := oci.RegistryOptions{Username: env["GITHUB_ACTOR"], Password: env["GHCR_TOKEN"], DisableDockerCredentials: true}

	tests := []struct {
		name      string
		env       map[string]string
		wantError string
		versioned bool
	}{
		{name: "main push"},
		{name: "push ignores opt-in", env: map[string]string{"PUBLISH_VERSION": "true"}},
		{name: "dispatch defaults to movable tag", env: map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch"}},
		{name: "dispatch requires literal true", env: map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "PUBLISH_VERSION": "TRUE"}},
		{name: "dispatch opts in to permanent tag", env: map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "PUBLISH_VERSION": "true"}, versioned: true},
		{name: "pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, wantError: gateError},
		{name: "schedule", env: map[string]string{"GITHUB_EVENT_NAME": "schedule"}, wantError: gateError},
		{name: "fork", env: map[string]string{"GITHUB_REPOSITORY": "fork/sailwright"}, wantError: gateError},
		{name: "branch", env: map[string]string{"GITHUB_REF": "refs/heads/feature"}, wantError: gateError},
		{name: "different workflow", env: map[string]string{"GITHUB_WORKFLOW_REF": "csautter/sailwright/.github/workflows/other.yml@refs/heads/main"}, wantError: gateError},
		{name: "workflow from a branch", env: map[string]string{"GITHUB_WORKFLOW_REF": workflow + "@refs/heads/feature"}, wantError: gateError},
		{name: "different source SHA", env: map[string]string{"GITHUB_SHA": otherRevision}, wantError: shaError + otherRevision},
		{name: "missing source SHA", env: map[string]string{"GITHUB_SHA": ""}, wantError: shaError},
		{name: "missing registry actor", env: map[string]string{"GITHUB_ACTOR": ""}, wantError: "missing GitHub registry credentials"},
		{name: "missing registry token", env: map[string]string{"GHCR_TOKEN": ""}, wantError: "missing GitHub registry credentials"},
		{name: "missing API token", env: map[string]string{"GH_TOKEN": ""}, wantError: "missing GH_TOKEN for live main verification"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for name, value := range tt.env {
				t.Setenv(name, value)
			}
			output := func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name {
				case "git":
					if !slices.Equal(args, []string{"rev-parse", "HEAD"}) {
						t.Fatalf("unexpected git arguments %q", args)
					}
				case "gh":
					if !slices.Equal(args, []string{"api", "repos/csautter/sailwright/git/ref/heads/main", "--jq", ".object.sha"}) {
						t.Fatalf("unexpected gh arguments %q", args)
					}
				default:
					t.Fatalf("unexpected command %q %q", name, args)
				}
				return []byte(revision + "\n"), nil
			}
			calls := 0
			publish := func(ctx context.Context, id oci.UbuntuBuildIdentity, variant, arch string, versioned bool, credentials oci.RegistryOptions, checkMain func(context.Context) error) error {
				calls++
				if id != wantID || variant != "server" || arch != "amd64" || versioned != tt.versioned {
					t.Errorf("unexpected publication for %+v, %s-%s, versioned=%t", id, variant, arch, versioned)
				}
				if credentials != wantCredentials {
					t.Error("publisher did not receive the expected explicit registry credentials")
				}
				if checkMain == nil {
					t.Fatal("publisher did not receive a live main check")
				}
				return checkMain(ctx)
			}
			err := run(t.Context(), []string{"publish", "server", "amd64"}, output, publish)
			if tt.wantError != "" {
				if err == nil || err.Error() != tt.wantError {
					t.Errorf("run() error = %v, want %q", err, tt.wantError)
				}
				if calls != 0 {
					t.Errorf("publisher called %d times for rejected run", calls)
				}
				return
			}
			if err != nil || calls != 1 {
				t.Errorf("run() error = %v, publisher calls = %d, want no error and one call", err, calls)
			}
		})
	}
}
