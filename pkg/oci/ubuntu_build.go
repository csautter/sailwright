package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/csautter/dev-alchemy/pkg/build"
	"github.com/opencontainers/go-digest"
)

const UbuntuQualificationFile = "qualification.json"

var (
	ubuntuPointRelease = regexp.MustCompile(`^24\.04\.(0|[1-9][0-9]*)$`)
	gitCommitSHA       = regexp.MustCompile(`^[a-f0-9]{40}$`)
)

type UbuntuBuildIdentity struct {
	Revision  string `json:"revision"`
	RunID     uint64 `json:"run_id"`
	RunNumber uint64 `json:"run_number"`
	Attempt   uint64 `json:"attempt"`
}

func (id UbuntuBuildIdentity) valid() bool {
	return gitCommitSHA.MatchString(id.Revision) && id.RunID > 0 && id.RunNumber > 0 && id.Attempt > 0
}

type UbuntuGuest struct {
	Release string `json:"release"`
	Type    string `json:"type"`
	Arch    string `json:"arch"`
}

type ubuntuQualification struct {
	UbuntuBuildIdentity
	UbuntuGuest
	QualifiedAt time.Time     `json:"qualified_at"`
	DiskDigest  digest.Digest `json:"disk_digest"`
}

func ubuntuVM(variant, arch string) (build.VirtualMachineConfig, error) {
	if (variant != "server" && variant != "desktop") || (arch != "amd64" && arch != "arm64") {
		return build.VirtualMachineConfig{}, fmt.Errorf("unknown Ubuntu variant %s-%s", variant, arch)
	}
	return build.VirtualMachineConfig{
		OS: "ubuntu", UbuntuType: variant, Arch: arch,
		HostOs: build.HostOsLinux, VirtualizationEngine: build.VirtualizationEngineQemu,
	}, nil
}

// QualifyUbuntuBuild binds evidence downloaded by Packer to the completed
// artifact in the normal build cache, after Packer's disk has been promoted.
func QualifyUbuntuBuild(ctx context.Context, id UbuntuBuildIdentity, variant, arch, guestReport string) error {
	if !id.valid() {
		return errors.New("invalid GitHub build identity")
	}
	vm, err := ubuntuVM(variant, arch)
	if err != nil {
		return err
	}
	var guest UbuntuGuest
	if err := readOCIJSON(guestReport, &guest); err != nil {
		return fmt.Errorf("read Packer guest report: %w", err)
	}
	if guest.Type != variant || guest.Arch != arch || !ubuntuPointRelease.MatchString(guest.Release) {
		return fmt.Errorf("unexpected Packer guest identity: %+v", guest)
	}
	state, err := build.BuildArtifactState(vm)
	if err != nil {
		return err
	}
	if state != build.ArtifactStateExists {
		return fmt.Errorf("local Ubuntu build artifact is %s", state)
	}
	files, err := ArtifactFiles(vm)
	if err != nil {
		return err
	}
	if len(files) != 1 || files[0].MediaType != MediaTypeQCOW2 {
		return errors.New("expected exactly one Ubuntu QCOW2")
	}
	disk := files[0].Path
	if err := checkStandaloneQCOW2(ctx, disk); err != nil {
		return err
	}
	// #nosec G304 -- disk is the build-cache QCOW2 path that ArtifactFiles returns for the validated artifact of this build.
	diskFile, err := os.Open(disk)
	if err != nil {
		return err
	}
	defer diskFile.Close()
	diskDigest, err := digest.FromReader(diskFile)
	if err != nil {
		return err
	}
	q := ubuntuQualification{
		UbuntuBuildIdentity: id, UbuntuGuest: guest, QualifiedAt: time.Now().UTC().Truncate(time.Second), DiskDigest: diskDigest,
	}
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	fmt.Printf("Qualified Ubuntu %s %s-%s %s\n", guest.Release, variant, arch, diskDigest)
	return os.WriteFile(filepath.Join(filepath.Dir(disk), UbuntuQualificationFile), body, 0600)
}

func checkStandaloneQCOW2(ctx context.Context, path string) error {
	// #nosec G204 -- the executable is the fixed qemu-img CLI; path is the build-cache QCOW2 of the validated artifact.
	info, err := exec.CommandContext(ctx, "qemu-img", "info", "--output=json", path).Output()
	if err != nil {
		return fmt.Errorf("inspect the finished QCOW2: %w", err)
	}
	if err := validateQCOW2Info(info); err != nil {
		return err
	}
	// #nosec G204 -- the executable is the fixed qemu-img CLI; path is the build-cache QCOW2 of the validated artifact.
	if out, err := exec.CommandContext(ctx, "qemu-img", "check", "-f", "qcow2", path).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img check failed: %w: %s", err, out)
	}
	return nil
}

func validateQCOW2Info(info []byte) error {
	var image struct {
		Format          string `json:"format"`
		VirtualSize     int64  `json:"virtual-size"`
		BackingFile     string `json:"backing-filename"`
		FullBackingFile string `json:"full-backing-filename"`
		Dirty           bool   `json:"dirty-flag"`
		FormatSpecific  struct {
			Type string `json:"type"`
			Data struct {
				DataFile string `json:"data-file"`
				Corrupt  *bool  `json:"corrupt"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(info, &image); err != nil {
		return err
	}
	if image.Format != "qcow2" || image.VirtualSize <= 0 || image.BackingFile != "" || image.FullBackingFile != "" ||
		image.Dirty || image.FormatSpecific.Type != "qcow2" || image.FormatSpecific.Data.DataFile != "" ||
		image.FormatSpecific.Data.Corrupt == nil || *image.FormatSpecific.Data.Corrupt {
		return errors.New("the finished disk is not a standalone healthy QCOW2")
	}
	return nil
}

func readOCIJSON(path string, value any) error {
	// #nosec G304 -- callers pass build-cache artifact paths and report or baseline paths chosen by the workflow and operator.
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	const maxJSON = 4 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSON {
		return fmt.Errorf("JSON file %s exceeds %d bytes", path, maxJSON)
	}
	return json.Unmarshal(data, value)
}
