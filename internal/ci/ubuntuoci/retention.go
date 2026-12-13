package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/csautter/dev-alchemy/pkg/oci"
)

const retentionWorkflow = "ubuntu-oci-retention.yml"

func retention(ctx context.Context) error {
	if err := requireRetentionContext(); err != nil {
		return err
	}
	credentials, err := githubRegistryCredentials()
	if err != nil {
		return err
	}
	packageToken := os.Getenv("UBUNTU_OCI_PACKAGE_READ_TOKEN")
	if packageToken == "" {
		packageToken = os.Getenv("GH_TOKEN")
	}
	var baselinePath string
	var baselineCreatedAt time.Time
	if createdAt := os.Getenv("BASELINE_CREATED_AT"); createdAt != "" {
		baselineCreatedAt, err = time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return err
		}
		baselinePath = os.Getenv("BASELINE_PATH")
		if baselinePath == "" {
			return errors.New("missing baseline inventory path")
		}
	}
	report, err := oci.PreviewUbuntuRetention(ctx, packageToken, credentials, baselinePath, baselineCreatedAt)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	// #nosec G703 -- REPORT_PATH is set by this repository's retention workflow on the runner, not by untrusted input.
	if err := os.WriteFile(os.Getenv("REPORT_PATH"), data, 0600); err != nil {
		return err
	}
	candidates := 0
	for _, v := range report.Versions {
		action := "KEEP"
		if v.Candidate {
			action = "CANDIDATE"
			candidates++
		}
		variant := v.Variant
		if variant == "" {
			variant = "unknown"
		}
		fmt.Printf("%s ID %d %s %s — %s\n", action, v.ID, v.Digest, variant, strings.Join(v.Reasons, ", "))
	}
	fmt.Printf("Read-only preview of %d versions: %d candidates, %d kept\n", len(report.Versions), candidates, len(report.Versions)-candidates)
	return nil
}

func requireRetentionContext() error {
	event := os.Getenv("GITHUB_EVENT_NAME")
	workflow := oci.UbuntuPublicationRepository + "/.github/workflows/" + retentionWorkflow + "@refs/heads/main"
	if os.Getenv("GITHUB_WORKFLOW_REF") != workflow || os.Getenv("GITHUB_REPOSITORY") != oci.UbuntuPublicationRepository ||
		os.Getenv("GITHUB_REF") != "refs/heads/main" || (event != "schedule" && event != "workflow_dispatch") {
		return errors.New("Ubuntu retention preview requires the original repository's retention workflow on main")
	}
	return nil
}

func retentionBaseline(ctx context.Context) error {
	if err := requireRetentionContext(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	now := time.Now().UTC()
	cutoff := now.Add(-oci.UbuntuRetentionAge)
	var runs []struct {
		ID      uint64 `json:"databaseId"`
		Attempt uint64 `json:"attempt"`
	}
	// A bounded history search can miss an older snapshot, in which case all
	// untagged versions remain protected until a suitable snapshot is available.
	if err := readGH(ctx, &runs, "run", "list", "--repo", oci.UbuntuPublicationRepository, "--workflow", retentionWorkflow,
		"--branch", "main", "--status", "success", "--limit", "50",
		"--created", cutoff.AddDate(0, 0, -46).Format("2006-01-02")+".."+cutoff.Format("2006-01-02"),
		"--json", "databaseId,attempt"); err != nil {
		return err
	}
	for _, run := range runs {
		if run.ID == 0 || run.Attempt == 0 {
			return errors.New("unexpected retention workflow run identity from the Actions API")
		}
		if run.ID == githubNumber("GITHUB_RUN_ID") {
			continue
		}
		name := fmt.Sprintf("ubuntu-oci-retention-%d-%d", run.ID, run.Attempt)
		var listing struct {
			Total     int `json:"total_count"`
			Artifacts []struct {
				ID        uint64    `json:"id"`
				Name      string    `json:"name"`
				Digest    string    `json:"digest"`
				CreatedAt time.Time `json:"created_at"`
				Expired   *bool     `json:"expired"`
			} `json:"artifacts"`
		}
		endpoint := fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?name=%s", oci.UbuntuPublicationRepository, run.ID, name)
		if err := readGH(ctx, &listing, "api", endpoint); err != nil {
			return err
		}
		if listing.Artifacts == nil || listing.Total != len(listing.Artifacts) || listing.Total > 1 {
			return fmt.Errorf("incomplete or ambiguous retention baseline listing for run %d", run.ID)
		}
		if listing.Total == 0 {
			continue
		}
		a := listing.Artifacts[0]
		if a.Name != name || a.ID == 0 || a.Expired == nil || a.Digest == "" || a.CreatedAt.IsZero() || a.CreatedAt.After(now) {
			return fmt.Errorf("invalid retention baseline artifact metadata for run %d", run.ID)
		}
		if *a.Expired || a.CreatedAt.After(cutoff) {
			continue
		}
		// #nosec G703 -- GITHUB_OUTPUT is the Actions runner's output file, provided by the runner and workflow, not by untrusted input.
		out, err := os.OpenFile(os.Getenv("GITHUB_OUTPUT"), os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = fmt.Fprintf(out, "run-id=%d\nartifact-id=%d\ncreated-at=%s\n", run.ID, a.ID, a.CreatedAt.Format(time.RFC3339))
		return err
	}
	fmt.Println("No successful inventory artifact at least 14 days old. This preview will keep all untagged versions.")
	return nil
}

func readGH(ctx context.Context, value any, args ...string) error {
	// #nosec G204 -- the executable is the fixed "gh" CLI; callers build the arguments from repository constants, numeric run identities and date ranges.
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("read GitHub Actions inventory: %w", err)
	}
	return json.Unmarshal(data, value)
}
