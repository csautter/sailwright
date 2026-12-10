package build

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cloudimgReuseConfig(t *testing.T, hostOs HostOsType, source string) (VirtualMachineConfig, string) {
	t.Helper()
	artifact := filepath.Join(t.TempDir(), "qemu-ubuntu-server-packer-amd64.qcow2")
	return VirtualMachineConfig{OS: "ubuntu", UbuntuType: "server", Arch: "amd64", HostOs: hostOs,
		VirtualizationEngine: VirtualizationEngineQemu, InstallSource: source,
		ExpectedBuildArtifacts: []string{artifact}}, artifact
}

// captureBuildLog runs fn with the standard logger writing to a buffer. Callers
// must not run in parallel.
func captureBuildLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(previous)
	fn()
	return buf.String()
}

func TestRequestedCloudimgUpgrade(t *testing.T) {
	t.Parallel()

	cloud, _ := cloudimgReuseConfig(t, HostOsLinux, InstallSourceCloudImage)
	legacy := cloud
	legacy.LegacyBuildDefaults = true
	installer, _ := cloudimgReuseConfig(t, HostOsLinux, InstallSourceInstaller)
	darwin, _ := cloudimgReuseConfig(t, HostOsDarwin, InstallSourceCloudImage)
	for _, tc := range []struct {
		name    string
		config  VirtualMachineConfig
		env     map[string]string
		mode    string
		tracked bool
	}{
		{name: "resolver default", config: cloud, mode: "batch", tracked: true},
		{name: "exported mode wins", config: cloud, env: map[string]string{cloudimgUpgradeEnvVar: "off"}, mode: "off", tracked: true},
		{name: "opt-out uses the template default", config: legacy, mode: "batch", tracked: true},
		{name: "installer is not tracked", config: installer, env: map[string]string{cloudimgUpgradeEnvVar: "off"}},
		{name: "other hosts are not tracked", config: darwin, env: map[string]string{cloudimgUpgradeEnvVar: "off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mode, tracked := requestedCloudimgUpgrade(tc.config, envOf(tc.env))
			if mode != tc.mode || tracked != tc.tracked {
				t.Errorf("requestedCloudimgUpgrade = %q, %v; want %q, %v", mode, tracked, tc.mode, tc.tracked)
			}
		})
	}
}

func TestBuildReusesCloudImageOnlyWithRequestedUpgradeMode(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recorded  string
		requested map[string]string
		reuse     bool
		logLine   string
	}{
		{name: "same default mode", recorded: "batch", reuse: true},
		{name: "same exported mode", recorded: "off", requested: map[string]string{cloudimgUpgradeEnvVar: "off"}, reuse: true},
		{name: "off rebuilt for the default", recorded: "off",
			logLine: "was built with cloud image upgrade mode off, but batch is requested; rebuilding."},
		{name: "batch rebuilt for unattended", recorded: "batch", requested: map[string]string{cloudimgUpgradeEnvVar: "unattended"},
			logLine: "was built with cloud image upgrade mode batch, but unattended is requested; rebuilding."},
		{name: "unknown mode rebuilt", recorded: "",
			logLine: "has no recorded cloud image upgrade mode, but batch is requested; rebuilding."},
		{name: "empty override with a mode-less marker", recorded: "", requested: map[string]string{cloudimgUpgradeEnvVar: ""},
			logLine: `Invalid cloud image upgrade mode ""; running the build to validate it.`},
		{name: "invalid override with a matching marker", recorded: "invalid", requested: map[string]string{cloudimgUpgradeEnvVar: "invalid"},
			logLine: `Invalid cloud image upgrade mode "invalid"; running the build to validate it.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, artifact := cloudimgReuseConfig(t, HostOsLinux, InstallSourceCloudImage)
			writeTestFile(t, artifact, "image")
			if err := markBuildArtifactsCompleteWithBuildInputs([]string{artifact}, false, InstallSourceCloudImage, tc.recorded); err != nil {
				t.Fatal(err)
			}
			var reuse bool
			var err error
			output := captureBuildLog(t, func() { reuse, err = checkIfBuildArtifactsExistWithEnv(config, envOf(tc.requested)) })
			if err != nil {
				t.Fatal(err)
			}
			if reuse != tc.reuse {
				t.Errorf("build reuses the artifact = %v, want %v", reuse, tc.reuse)
			}
			if tc.logLine != "" && !strings.Contains(output, tc.logLine) {
				t.Errorf("log lacks %q:\n%s", tc.logLine, output)
			}
		})
	}
}

func TestCloudimgUpgradeModeIsIgnoredOutsideLinuxCloudBuilds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		hostOs HostOsType
		source string
	}{
		{name: "linux installer", hostOs: HostOsLinux, source: InstallSourceInstaller},
		{name: "macOS cloud image", hostOs: HostOsDarwin, source: InstallSourceCloudImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config, artifact := cloudimgReuseConfig(t, tc.hostOs, tc.source)
			writeTestFile(t, artifact, "image")
			if err := markBuildArtifactsCompleteWithInstallSource([]string{artifact}, false, tc.source); err != nil {
				t.Fatal(err)
			}
			reuse, err := checkIfBuildArtifactsExistWithEnv(config, envOf(map[string]string{cloudimgUpgradeEnvVar: "off"}))
			if err != nil || !reuse {
				t.Errorf("build reuses the artifact = %v, %v; want true", reuse, err)
			}
		})
	}
}

func TestInstallerMarkerRecordsNoCloudimgUpgrade(t *testing.T) {
	t.Parallel()

	artifact := filepath.Join(t.TempDir(), "installer.qcow2")
	writeTestFile(t, artifact, "image")
	if err := markBuildArtifactsCompleteWithBuildInputs([]string{artifact}, false, InstallSourceInstaller, "batch"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(artifactCompletionMarkerPath(artifact))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "cloudimg_upgrade") || strings.Contains(string(data), "install_source") {
		t.Errorf("installer marker records cloud image inputs: %s", data)
	}
}

// A rebuild records the requested mode, so the next identical request reuses it.
func TestCloudImageRebuildRecordsTheUpgradeModeForTheNextBuild(t *testing.T) {
	t.Parallel()

	base, artifact := cloudimgReuseConfig(t, HostOsLinux, InstallSourceCloudImage)
	writeTestFile(t, artifact, "previous image")
	// A cloud image built before the mode was recorded.
	if err := markBuildArtifactsCompleteWithInstallSource([]string{artifact}, false, InstallSourceCloudImage); err != nil {
		t.Fatal(err)
	}
	config, err := withStagedBuildArtifacts(base)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{cloudimgUpgradeEnvVar + "=unattended"}
	reuse, finish, err := prepareBuildArtifactsForBuild(config, env...)
	if err != nil || reuse {
		t.Fatalf("prepare rebuild: reuse=%v err=%v", reuse, err)
	}
	staged, _ := firstStagedBuildArtifact(config)
	writeTestFile(t, staged, "rebuilt image")
	if err := finish(true); err != nil {
		t.Fatal(err)
	}
	marker, err := readArtifactCompletionMarker(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if marker.InstallSource != InstallSourceCloudImage || marker.CloudimgUpgrade != "unattended" {
		t.Errorf("marker records %q/%q, want cloudimg/unattended", marker.InstallSource, marker.CloudimgUpgrade)
	}
	if reuse, err := checkIfBuildArtifactsExist(base, env...); err != nil || !reuse {
		t.Errorf("identical request after the rebuild reuses = %v, %v; want true", reuse, err)
	}
	if reuse, err := checkIfBuildArtifactsExist(base, cloudimgUpgradeEnvVar+"=batch"); err != nil || reuse {
		t.Errorf("request for another mode reuses = %v, %v; want false", reuse, err)
	}
}
