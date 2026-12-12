// Command ubuntuoci runs the Ubuntu OCI qualification, publication and
// inventory checks used by this repository's workflows.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/csautter/dev-alchemy/pkg/oci"
)

type ubuntuPublisher func(ctx context.Context, id oci.UbuntuBuildIdentity, variant, arch string, versioned bool, registry oci.RegistryOptions, checkMain func(context.Context) error) error

func main() {
	output := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// #nosec G204 -- run() calls this only with the fixed executables "git" and "gh" and literal argument lists, so no untrusted input reaches the command.
		return exec.CommandContext(ctx, name, args...).Output()
	}
	if err := run(context.Background(), os.Args[1:], output, oci.PublishQualifiedUbuntu); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output func(context.Context, string, ...string) ([]byte, error), publish ubuntuPublisher) error {
	if len(args) == 1 {
		switch args[0] {
		case "retention":
			return retention(ctx)
		case "retention-baseline":
			return retentionBaseline(ctx)
		}
	}
	if len(args) != 3 || (args[0] != "qualify" && args[0] != "publish") {
		return errors.New("usage: ubuntuoci qualify|publish <server|desktop> <amd64|arm64>, or ubuntuoci retention")
	}
	id := oci.UbuntuBuildIdentity{
		Revision: os.Getenv("GITHUB_SHA"), RunID: githubNumber("GITHUB_RUN_ID"),
		RunNumber: githubNumber("GITHUB_RUN_NUMBER"), Attempt: githubNumber("GITHUB_RUN_ATTEMPT"),
	}
	head, err := output(ctx, "git", "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != id.Revision {
		return fmt.Errorf("checked-out source does not match GITHUB_SHA %s", id.Revision)
	}
	if args[0] == "qualify" {
		return oci.QualifyUbuntuBuild(ctx, id, args[1], args[2], os.Getenv("PKR_VAR_oci_guest_report"))
	}

	event := os.Getenv("GITHUB_EVENT_NAME")
	if os.Getenv("GITHUB_REPOSITORY") != oci.UbuntuPublicationRepository ||
		os.Getenv("GITHUB_REF") != "refs/heads/main" ||
		os.Getenv("GITHUB_WORKFLOW_REF") != oci.UbuntuPublicationRepository+"/"+oci.UbuntuPublicationWorkflow+"@refs/heads/main" ||
		(event != "push" && event != "workflow_dispatch") {
		return errors.New("Ubuntu publication requires a main push or manual Linux workflow in the original repository")
	}
	credentials, err := githubRegistryCredentials()
	if err != nil {
		return err
	}
	if os.Getenv("GH_TOKEN") == "" {
		return errors.New("missing GH_TOKEN for live main verification")
	}
	versioned := event == "workflow_dispatch" && os.Getenv("PUBLISH_VERSION") == "true"
	return publish(ctx, id, args[1], args[2], versioned, credentials, func(ctx context.Context) error {
		sha, err := output(ctx, "gh", "api", "repos/"+oci.UbuntuPublicationRepository+"/git/ref/heads/main", "--jq", ".object.sha")
		if err != nil {
			return fmt.Errorf("cannot verify live main: %w", err)
		}
		if main := strings.TrimSpace(string(sha)); main != id.Revision {
			return fmt.Errorf("stale Ubuntu build %s, live main is %s", id.Revision, main)
		}
		return nil
	})
}

func githubNumber(name string) uint64 {
	value := os.Getenv(name)
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != value {
		return 0
	}
	return n
}

func githubRegistryCredentials() (oci.RegistryOptions, error) {
	actor, token := os.Getenv("GITHUB_ACTOR"), os.Getenv("GHCR_TOKEN")
	if actor == "" || token == "" {
		return oci.RegistryOptions{}, errors.New("missing GitHub registry credentials")
	}
	return oci.RegistryOptions{Username: actor, Password: token, DisableDockerCredentials: true}, nil
}
