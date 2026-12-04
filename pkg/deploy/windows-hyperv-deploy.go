package deploy

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/csautter/dev-alchemy/internal/operationlock"
	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

const (
	windowsHypervVagrantBoxName = "win11-packer"
	hypervVagrantBoxNameEnvVar  = "VAGRANT_BOX_NAME"
	hypervVagrantVMNameEnvVar   = "VAGRANT_VM_NAME"
	hypervVagrantDotfileEnvVar  = "VAGRANT_DOTFILE_PATH"
	hypervVagrantCpuEnvVar      = "VAGRANT_VM_CPUS"
	hypervVagrantMemoryEnvVar   = "VAGRANT_VM_MEMORY_MB"
	// hypervNestedVirtualizationEnvVar=false keeps virtualization extensions
	// hidden from the guest (read by the Hyper-V Vagrantfiles).
	hypervNestedVirtualizationEnvVar = "VAGRANT_HYPERV_NESTED_VIRTUALIZATION"
	// hypervNestedUnsupportedMarker, in the VM's Vagrant dotfile directory,
	// remembers that Hyper-V refused nested virtualization for the VM, so later
	// starts skip the attempt that is bound to fail.
	hypervNestedUnsupportedMarker = "sailwright-nested-virtualization-unsupported"
	hypervVagrantUpTimeout        = 60 * time.Minute
)

var (
	runHypervVagrantCommandWithEnv     = runCommandWithStreamingLogsWithEnv
	runHypervCommandWithCombinedOutput = runCommandWithCombinedOutput
	inspectHypervVagrantStartCmdTarget = inspectHypervVagrantStartTarget
	inspectHypervVagrantStopTarget     = inspectHypervVagrantStartTarget
	hypervVagrantMachineExistsChecker  = hypervVagrantMachineExists
	hypervVagrantBoxInstalledChecker   = hypervVagrantBoxInstalled
	hypervVMFilePathsLookup            = hypervVMFilePaths
	hypervListingVMFilePathsLookup     = func(workingDir string, vmName string) ([]string, error) {
		return hypervVMFilePathsWithin(workingDir, vmName, hypervListingOwnerLookupTimeout)
	}
	hypervDestroyVMIDsProbe        = hypervVMIDsForDestroy
	hypervDestroyStateStat         = os.Stat
	hypervVagrantStopSettleTimeout = 15 * time.Second
	hypervVagrantStopPollInterval  = 500 * time.Millisecond
	hypervBoxLockTimeout           = 45 * time.Minute
)

type hypervVagrantDeploySettings struct {
	BoxName    string
	BoxPath    string
	VagrantDir string
	VagrantEnv []string
}

type HypervVagrantExecutionSettings struct {
	VagrantDir string
	VagrantEnv []string
}

func isHypervVagrantTarget(config alchemy_build.VirtualMachineConfig) bool {
	return config.HostOs == alchemy_build.HostOsWindows &&
		config.VirtualizationEngine == alchemy_build.VirtualizationEngineHyperv &&
		config.Arch == "amd64" &&
		(config.OS == "windows11" || config.OS == "ubuntu")
}

func RunHypervVagrantDeployOnWindows(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isHypervVagrantTarget(config) {
		return fmt.Errorf("hyper-v vagrant deploy is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return err
	}
	if config.Name != "" && config.OS == "ubuntu" && !alchemy_build.HasLinuxCloneIdentity(settings.BoxPath) {
		return fmt.Errorf("named Hyper-V Ubuntu instances require an image prepared for unique first-boot machine IDs; rebuild with `sailwright build ubuntu --type %s --arch %s --no-cache`", config.UbuntuType, config.Arch)
	}

	releaseBox, err := acquireHypervBoxLock(settings.BoxName, "register box", hypervBoxLockTimeout)
	if err != nil {
		return err
	}
	defer releaseBox()
	if err := runCommandWithStreamingLogs(
		projectDir,
		45*time.Minute,
		"vagrant",
		[]string{"box", "add", settings.BoxName, settings.BoxPath, "--provider", "hyperv", "--force"},
		fmt.Sprintf("%s:%s:%s:box-add", config.OS, config.UbuntuType, config.Arch),
	); err != nil {
		return fmt.Errorf("failed to add Vagrant box for %s:%s:%s: %w", config.OS, config.UbuntuType, config.Arch, err)
	}

	if err := runHypervVagrantUp(config, settings); err != nil {
		return fmt.Errorf("failed to start Vagrant VM for %s:%s:%s: %w", config.OS, config.UbuntuType, config.Arch, err)
	}

	return nil
}

// runHypervVagrantUp runs `vagrant up`. When Hyper-V refuses to start the VM
// because the host cannot offer nested virtualization (Windows itself runs in
// a VM), it turns the extensions off for that VM and tries once more.
//
// The fallback is remembered in the VM's Vagrant dotfile directory, so later
// starts go without the extensions right away. An explicit
// VAGRANT_HYPERV_NESTED_VIRTUALIZATION in the environment always wins.
func runHypervVagrantUp(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings) error {
	logPrefix := fmt.Sprintf("%s:%s:%s:vagrant-up", config.OS, config.UbuntuType, config.Arch)
	upArgs := []string{"up", "--provider", "hyperv"}
	marker := hypervNestedUnsupportedMarkerPath(settings.VagrantEnv)
	_, explicit := os.LookupEnv(hypervNestedVirtualizationEnvVar)
	if !explicit && marker != "" {
		if _, statErr := os.Stat(marker); statErr == nil {
			log.Printf("Hyper-V refused nested virtualization for this VM before; starting it without virtualization extensions (delete %s to try again)", marker)
			env := append(append([]string(nil), settings.VagrantEnv...), hypervNestedVirtualizationEnvVar+"=false")
			return runHypervVagrantCommandWithEnv(settings.VagrantDir, hypervVagrantUpTimeout, "vagrant", upArgs, env, logPrefix)
		}
	}
	err := runHypervVagrantCommandWithEnv(settings.VagrantDir, hypervVagrantUpTimeout, "vagrant", upArgs, settings.VagrantEnv, logPrefix)
	if err == nil {
		return nil
	}
	disabled, probeErr := hypervDisableUnsupportedNestedVirtualization(settings.VagrantDir, settings.VagrantEnv)
	if probeErr != nil {
		log.Printf("could not check whether nested virtualization blocked the Hyper-V start: %v", probeErr)
		return err
	}
	if !disabled {
		return err
	}
	log.Printf("Hyper-V cannot offer nested virtualization on this host; retrying without exposing virtualization extensions to the VM (set %s=false to skip this attempt)", hypervNestedVirtualizationEnvVar)
	retryEnv := append(append([]string(nil), settings.VagrantEnv...), hypervNestedVirtualizationEnvVar+"=false")
	if retryErr := runHypervVagrantCommandWithEnv(settings.VagrantDir, hypervVagrantUpTimeout, "vagrant", upArgs, retryEnv, logPrefix); retryErr != nil {
		return fmt.Errorf("%w; retry without nested virtualization: %v", err, retryErr)
	}
	if marker != "" {
		if markErr := writeHypervNestedUnsupportedMarker(marker); markErr != nil {
			log.Printf("could not remember that nested virtualization is unsupported for this VM: %v", markErr)
		}
	}
	return nil
}

// hypervNestedUnsupportedMarkerPath returns the marker file in the Vagrant
// dotfile directory named by env, or "" when env names none.
func hypervNestedUnsupportedMarkerPath(env []string) string {
	const prefix = hypervVagrantDotfileEnvVar + "="
	for _, entry := range env {
		if dir, ok := strings.CutPrefix(entry, prefix); ok && strings.TrimSpace(dir) != "" {
			return filepath.Join(strings.TrimSpace(dir), hypervNestedUnsupportedMarker)
		}
	}
	return ""
}

func writeHypervNestedUnsupportedMarker(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	content := "Hyper-V refused to start this VM with nested virtualization on " + time.Now().UTC().Format(time.RFC3339) + ".\n" +
		"Sailwright starts it without virtualization extensions. Delete this file to try again.\n"
	return os.WriteFile(path, []byte(content), 0o600)
}

// hypervNestedVirtualizationScript turns off virtualization extensions on a
// stopped VM, but only right after Hyper-V logged for that VM that the platform
// does not support nested virtualization (Worker-Admin event 3108). The event
// text names no VM; its user is the VM's worker account NT VIRTUAL
// MACHINE\<VM id>, whose SID S-1-5-83-1-a-b-c-d holds the id's four 32-bit parts.
const hypervNestedVirtualizationScript = `$vm = Get-VM -Name %s -ErrorAction SilentlyContinue
if ($null -eq $vm -or $vm.State -ne 'Off') { 'unchanged'; exit 0 }
if (-not (Get-VMProcessor -VM $vm).ExposeVirtualizationExtensions) { 'unchanged'; exit 0 }
$idBytes = $vm.Id.ToByteArray()
$vmSid = 'S-1-5-83-1-' + ((0..3 | ForEach-Object { [BitConverter]::ToUInt32($idBytes, $_ * 4) }) -join '-')
$refused = Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-Hyper-V-Worker-Admin'; Id=3108; StartTime=(Get-Date).AddMinutes(-15)} -ErrorAction SilentlyContinue |
  Where-Object { $_.UserId -and $_.UserId.Value -eq $vmSid }
if (-not $refused) { 'unchanged'; exit 0 }
Set-VMProcessor -VM $vm -ExposeVirtualizationExtensions $false -ErrorAction Stop
'disabled'`

func hypervDisableUnsupportedNestedVirtualization(workingDir string, env []string) (bool, error) {
	vmName, err := hypervVagrantVMName(env)
	if err != nil {
		return false, err
	}
	output, err := runHypervCommandWithCombinedOutput(
		workingDir,
		time.Minute,
		"powershell",
		[]string{"-NoProfile", "-NonInteractive", "-Command", fmt.Sprintf(hypervNestedVirtualizationScript, powershellSingleQuote(vmName))},
	)
	if err != nil {
		return false, fmt.Errorf("%w; output: %s", err, strings.TrimSpace(output))
	}
	return strings.TrimSpace(output) == "disabled", nil
}

func RunHypervVagrantDestroyOnWindows(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isHypervVagrantTarget(config) {
		return fmt.Errorf("hyper-v vagrant destroy is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return err
	}

	vmName := alchemy_build.InstanceName(config)
	dotfile := hypervVagrantDotfilePath(vmName)
	if !hypervDestroyDotfileAbsolute(runtime.GOOS, dotfile) {
		return nonAbsoluteHypervDotfileError(vmName, dotfile)
	}
	idPath := hypervDotfileInstanceIDPath(dotfile)

	vmIDs, err := hypervDestroyVMIDsProbe(settings.VagrantDir, settings.VagrantEnv)
	if err != nil {
		return err
	}
	// Nothing addressed by name or by a single machine id can tell VMs that
	// share the name apart, so refuse for default and named instances alike.
	if len(vmIDs) > 1 {
		return ambiguousHypervVMError(config, vmIDs, idPath, false)
	}
	if len(vmIDs) == 1 {
		hasState, err := hypervDestroyInstanceStateExists(idPath)
		if err != nil {
			return err
		}
		if !hasState {
			if config.Name != "" {
				return runNamedHypervAction(config, "destroy")
			}
			// vagrant destroy would print "VM not created" and exit 0 without
			// touching the VM, which another app data dir owns.
			return foreignHypervVMError(config, settings, dotfile)
		}
		// Vagrant destroys the VM recorded in its machine id, not the one
		// with this name. Only destroy a default instance when both agree.
		if config.Name == "" {
			if err := verifyHypervVagrantMachineID(config, vmIDs[0], idPath); err != nil {
				return err
			}
		}
		if err := runHypervVagrantCommandWithEnv(
			settings.VagrantDir,
			20*time.Minute,
			"vagrant",
			[]string{"destroy", "-f"},
			settings.VagrantEnv,
			fmt.Sprintf("%s:%s:%s:vagrant-destroy", config.OS, config.UbuntuType, config.Arch),
		); err != nil {
			return fmt.Errorf("failed to destroy Vagrant VM for %s:%s:%s: %w", config.OS, config.UbuntuType, config.Arch, err)
		}
		remainingIDs, err := hypervDestroyVMIDsProbe(settings.VagrantDir, settings.VagrantEnv)
		if err != nil {
			return fmt.Errorf("vagrant destroy finished, but checking whether the Hyper-V VM is gone failed: %w", err)
		}
		if len(remainingIDs) > 1 {
			return ambiguousHypervVMError(config, remainingIDs, idPath, true)
		}
		if len(remainingIDs) == 1 {
			return survivingHypervVMError(config, settings, dotfile)
		}
	}

	if config.Name != "" {
		return nil
	}
	releaseBox, err := acquireHypervBoxLock(settings.BoxName, "remove box", hypervBoxLockTimeout)
	if err != nil {
		return err
	}
	defer releaseBox()
	boxInstalled, err := hypervVagrantBoxInstalledChecker(projectDir, settings.BoxName)
	if err != nil {
		return err
	}
	if boxInstalled {
		if err := runCommandWithStreamingLogs(
			projectDir,
			5*time.Minute,
			"vagrant",
			[]string{"box", "remove", settings.BoxName, "--provider", "hyperv", "--force"},
			fmt.Sprintf("%s:%s:%s:box-remove", config.OS, config.UbuntuType, config.Arch),
		); err != nil {
			return fmt.Errorf("failed to remove Vagrant box for %s:%s:%s: %w", config.OS, config.UbuntuType, config.Arch, err)
		}
	}

	return nil
}

// verifyHypervVagrantMachineID refuses a default-instance destroy unless the
// local Vagrant machine id in idPath names vmID, the one Hyper-V VM with the
// instance's name. A stale id (the local VM was renamed and another app data
// dir created a VM with the original name) would make vagrant destroy remove
// the wrong VM.
func verifyHypervVagrantMachineID(config alchemy_build.VirtualMachineConfig, vmID string, idPath string) error {
	vmName := alchemy_build.InstanceName(config)
	refuse := func(reason string) error {
		return fmt.Errorf(
			"Hyper-V VM %q exists, but %s; sailwright did not run vagrant destroy and did not remove the VM or its box. "+
				"Inspect the VM in PowerShell with `Get-VM -Name %s | Format-List Name, Id, ConfigurationLocation` and compare it with %s before removing anything",
			vmName, reason, powershellSingleQuote(vmName), idPath,
		)
	}
	content, err := os.ReadFile(idPath) // #nosec G304 -- path inside sailwright's own Vagrant state directory.
	if err != nil {
		return refuse(fmt.Sprintf("its local Vagrant machine id could not be read (%v)", err))
	}
	localID := strings.TrimSpace(string(content))
	if localID == "" {
		return refuse(fmt.Sprintf("the local Vagrant machine id in %s is empty", idPath))
	}
	if !isGUID(localID) {
		return refuse(fmt.Sprintf("the local Vagrant machine id %q in %s is not a valid VM id", localID, idPath))
	}
	if !strings.EqualFold(localID, vmID) {
		return refuse(fmt.Sprintf(
			"it has id %s while the local Vagrant state in %s records id %s; the VM with this name is not the one this app data dir created (for example, another app data dir created it after the local VM was renamed or removed)",
			vmID, idPath, localID,
		))
	}
	return nil
}

// ambiguousHypervVMError refuses to act on, or give removal advice for, a VM
// name that several Hyper-V VMs share: nothing addressed by name could tell
// them apart. It lists the ids with read-only inspection commands.
func ambiguousHypervVMError(config alchemy_build.VirtualMachineConfig, vmIDs []string, idPath string, survivedDestroy bool) error {
	vmName := alchemy_build.InstanceName(config)
	inspect := make([]string, 0, len(vmIDs))
	for _, id := range vmIDs {
		inspect = append(inspect, fmt.Sprintf("`Get-VM -Id %s | Format-List Name, Id, ConfigurationLocation`", powershellSingleQuote(id)))
	}
	state := "sailwright did not run vagrant destroy and did not remove any VM or its box"
	if survivedDestroy {
		state = "they still exist after vagrant destroy finished; sailwright did not remove any of them or the box"
	}
	return fmt.Errorf(
		"Hyper-V VM %q is ambiguous: %d Hyper-V VMs have that name (ids %s), so the local Vagrant machine (id file %s) cannot be matched to one of them; %s. "+
			"Inspect each VM in PowerShell with %s and compare its id and files with the local Vagrant state before changing anything",
		vmName, len(vmIDs), strings.Join(vmIDs, ", "), idPath, state, strings.Join(inspect, " and "),
	)
}

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isGUID(value string) bool {
	return guidPattern.MatchString(value)
}

// hypervVMIDsForDestroyScript prints one "present <id>" line per Hyper-V VM
// with exactly the given name, or a single "missing" line. Any provider error
// terminates the script with a non-zero exit code, so a failed query is never
// read as an absent VM.
const hypervVMIDsForDestroyScript = `$ErrorActionPreference = 'Stop'
try {
  $name = %s
  $vms = @(Get-VM -ErrorAction Stop | Where-Object { $_.Name -eq $name })
  if ($vms.Count -eq 0) { 'sailwright-vm-probe: missing' }
  foreach ($vm in $vms) { 'sailwright-vm-probe: present ' + $vm.Id.ToString() }
} catch {
  [Console]::Error.WriteLine($_.ToString())
  exit 1
}`

const hypervVMProbeMarker = "sailwright-vm-probe:"

// hypervVMIDsForDestroy returns the ids of the Hyper-V VMs named like the
// Vagrant VM, or none when Hyper-V explicitly reported no such VM. Unlike the
// listing probe it fails on provider errors and on empty or unexpected output.
func hypervVMIDsForDestroy(workingDir string, env []string) ([]string, error) {
	vmName, err := hypervVagrantVMName(env)
	if err != nil {
		return nil, err
	}
	output, err := runHypervCommandWithCombinedOutput(
		workingDir,
		time.Minute,
		"powershell",
		[]string{"-NoProfile", "-NonInteractive", "-Command", fmt.Sprintf(hypervVMIDsForDestroyScript, powershellSingleQuote(vmName))},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect Hyper-V VM %q in %q: %w; output: %s", vmName, workingDir, err, strings.TrimSpace(output))
	}
	ids, err := hypervVMIDsFromProbeOutput(output)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect Hyper-V VM %q in %q: %w", vmName, workingDir, err)
	}
	return ids, nil
}

func hypervVMIDsFromProbeOutput(output string) ([]string, error) {
	var ids []string
	missing := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		result, ok := strings.CutPrefix(line, hypervVMProbeMarker)
		if !ok {
			return nil, fmt.Errorf("unexpected Hyper-V output %q", strings.TrimSpace(output))
		}
		result = strings.TrimSpace(result)
		if result == "missing" {
			missing = true
			continue
		}
		id, ok := strings.CutPrefix(result, "present ")
		if !ok || !isGUID(strings.TrimSpace(id)) {
			return nil, fmt.Errorf("unexpected Hyper-V output %q", strings.TrimSpace(output))
		}
		ids = append(ids, strings.TrimSpace(id))
	}
	switch {
	case missing && len(ids) == 0:
		return nil, nil
	case !missing && len(ids) > 0:
		return ids, nil
	default:
		return nil, fmt.Errorf("Hyper-V did not report whether the VM exists; output: %q", strings.TrimSpace(output))
	}
}

// foreignHypervVMError explains that the Hyper-V VM of a default instance is
// not managed by this app data dir's Vagrant state, and where to destroy it.
// A failed owner lookup only drops the owner from the message.
func foreignHypervVMError(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings, expectedDotfile string) error {
	return hypervVMOwnershipError(config, settings, expectedDotfile, false)
}

// survivingHypervVMError explains that a VM still exists in Hyper-V after
// vagrant destroy succeeded. This app data dir had Vagrant state for it, so the
// VM is only blamed on another app data dir when its files say so.
func survivingHypervVMError(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings, expectedDotfile string) error {
	return hypervVMOwnershipError(config, settings, expectedDotfile, true)
}

// appDataDirEnvAssignment renders the PowerShell assignment that points
// sailwright at another app data dir, with the path quoted. While a
// DEV_ALCHEMY_VAGRANT_DIR override is active it also clears the override,
// which would otherwise keep selecting the current Vagrant state dir.
func appDataDirEnvAssignment(appDataDir string) string {
	assignment := "$env:" + hypervAppDataDirEnvVar + " = " + powershellSingleQuote(appDataDir)
	if hypervVagrantDirOverride() != "" {
		return "$env:" + hypervVagrantDirEnvVar + " = $null; " + assignment
	}
	return assignment
}

// vagrantDirEnvAssignment renders the PowerShell assignment that selects a
// custom Vagrant state root, with the path quoted.
func vagrantDirEnvAssignment(vagrantDir string) string {
	return "$env:" + hypervVagrantDirEnvVar + " = " + powershellSingleQuote(vagrantDir)
}

func hypervVagrantDirOverride() string {
	return strings.TrimSpace(os.Getenv(hypervVagrantDirEnvVar))
}

const (
	hypervAppDataDirEnvVar = "DEV_ALCHEMY_APP_DATA_DIR"
	hypervVagrantDirEnvVar = "DEV_ALCHEMY_VAGRANT_DIR"
)

// overrideNote explains why a retry command clears DEV_ALCHEMY_VAGRANT_DIR.
func overrideNote() string {
	if override := hypervVagrantDirOverride(); override != "" {
		return fmt.Sprintf(" (%s is set to %s here and would keep selecting this Vagrant state dir, so the command clears it)", hypervVagrantDirEnvVar, override)
	}
	return ""
}

// hypervVMOwner is where the files of a Hyper-V VM say it belongs.
type hypervVMOwner struct {
	// dotfile and appDataDir name another owner; both are empty when the VM's
	// files are under this run's dotfile (here) or the owner is unknown.
	// appDataDir is also empty when the owner overrode the Vagrant directory.
	dotfile, appDataDir string
	here                bool
	lookupErr           error
}

// lookupHypervVMOwner reads the VM's file paths from Hyper-V with lookup. A
// failed lookup is logged and leaves the owner unknown.
func lookupHypervVMOwner(lookup func(string, string) ([]string, error), settings hypervVagrantDeploySettings, vmName string, expectedDotfile string) hypervVMOwner {
	paths, err := lookup(settings.VagrantDir, vmName)
	if err != nil {
		log.Printf("could not look up the files of Hyper-V VM %q to find the app data dir that owns it: %v", vmName, err)
		return hypervVMOwner{lookupErr: err}
	}
	var owner hypervVMOwner
	owner.dotfile, owner.appDataDir = hypervVMOwnerFromPaths(paths, vmName)
	if owner.dotfile != "" && strings.EqualFold(filepath.Clean(owner.dotfile), filepath.Clean(expectedDotfile)) {
		return hypervVMOwner{here: true}
	}
	return owner
}

// inspectHypervDestroyTarget is the listing counterpart of
// RunHypervVagrantDestroyOnWindows. destroy refuses a default instance whose
// VM exists in Hyper-V while this app data dir has no Vagrant machine id for
// it, so the listing reports that target as blocked instead of ready. Named
// instances are destroyed by provider name and are never blocked here.
func inspectHypervDestroyTarget(config alchemy_build.VirtualMachineConfig) (DestroyTargetState, error) {
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return DestroyTargetState{}, err
	}
	machineExists, err := hypervVagrantMachineExistsChecker(settings.VagrantDir, settings.VagrantEnv)
	if err != nil {
		return DestroyTargetState{}, err
	}
	boxInstalled, err := hypervVagrantBoxInstalledChecker(projectDir, settings.BoxName)
	if err != nil {
		return DestroyTargetState{}, err
	}
	state := DestroyTargetState{Exists: machineExists || boxInstalled}
	if !machineExists || config.Name != "" {
		return state, nil
	}

	vmName := alchemy_build.InstanceName(config)
	dotfile := hypervVagrantDotfilePath(vmName)
	if !hypervDestroyDotfileAbsolute(runtime.GOOS, dotfile) {
		return DestroyTargetState{}, fmt.Errorf(
			"the Vagrant state dir %s for Hyper-V VM %q is not an absolute path, so destroy would refuse the VM; set %s to an absolute path",
			dotfile, vmName, hypervVagrantDirEnvVar,
		)
	}
	hasState, err := hypervDestroyInstanceStateExists(hypervDotfileInstanceIDPath(dotfile))
	if err != nil {
		return DestroyTargetState{}, err
	}
	if hasState {
		return state, nil
	}

	state.Blocked, state.Note = hypervDestroyListingNote(config, settings, dotfile)
	return state, nil
}

// hypervDestroyListingNote explains why destroy refuses a default VM without a
// local machine id. Unlike the destroy error it runs while listing, so it only
// suggests read-only inspection or commands for the identified owner: the VM
// may change before the operator acts, and several VMs can share its name.
func hypervDestroyListingNote(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings, dotfile string) (string, string) {
	vmName := alchemy_build.InstanceName(config)
	quotedVMName := powershellSingleQuote(vmName)
	args := startCommandArguments(config)
	appDataDir := alchemy_build.GetDirectoriesInstance().AppDataDir
	owner := lookupHypervVMOwner(hypervListingVMFilePathsLookup, settings, vmName, dotfile)
	switch {
	case owner.appDataDir != "" && strings.EqualFold(filepath.Clean(owner.appDataDir), filepath.Clean(appDataDir)):
		return DestroyBlockedOwnedElsewhere, fmt.Sprintf(
			"Hyper-V VM %q has its Vagrant files in %s, the default Vagrant state dir of this app data dir, but %s selects %s instead; "+
				"destroy it with the default Vagrant state dir: in PowerShell run `%s; sailwright destroy %s`",
			vmName, owner.dotfile, hypervVagrantDirEnvVar, dotfile, appDataDirEnvAssignment(owner.appDataDir), args,
		)
	case owner.appDataDir != "":
		return DestroyBlockedOwnedElsewhere, fmt.Sprintf(
			"Hyper-V VM %q belongs to app data dir %s, not to this one (%s); destroy it there: in PowerShell run `%s; sailwright destroy %s`%s",
			vmName, owner.appDataDir, appDataDir, appDataDirEnvAssignment(owner.appDataDir), args, overrideNote(),
		)
	case owner.dotfile != "":
		vagrantRoot := pathPrefixThrough(owner.dotfile, max(strings.LastIndexAny(owner.dotfile, `\/`), 0))
		return DestroyBlockedOwnedElsewhere, fmt.Sprintf(
			"Hyper-V VM %q has its Vagrant files in %s, under the Vagrant state dir %s, which this run does not use; destroy it with that Vagrant state dir: %s",
			vmName, owner.dotfile, vagrantRoot, customVagrantRootRetry(vagrantRoot, args, appDataDir),
		)
	case owner.here:
		return DestroyBlockedManualRemoval, fmt.Sprintf(
			"Hyper-V VM %q has files under %s, but Vagrant has no machine id for it (for example after an interrupted `vagrant up`), so sailwright cannot destroy it. "+
				"Inspect it without changing anything: in PowerShell run "+
				"`Get-VM -Name %s -ErrorAction Stop | Format-List Id, ConfigurationLocation` and "+
				"`Get-VM -Name %s -ErrorAction Stop | Get-VMHardDiskDrive -ErrorAction Stop | Format-List VMId, Path`. "+
				"Several VMs can share the name, and one VM can have files in other app data dirs too; "+
				"remove a VM in Hyper-V only once you know which one it is and that no other VM or app data dir uses its files",
			vmName, dotfile, quotedVMName, quotedVMName,
		)
	default:
		reason := "its files are not in a Vagrant state dir layout sailwright recognizes"
		if owner.lookupErr != nil {
			// The full error, with the PowerShell script and its output, is logged above.
			reason = "looking up its files in Hyper-V failed, see the log line above"
		}
		return DestroyBlockedOwnedElsewhere, fmt.Sprintf(
			"Hyper-V VM %q exists, but this app data dir (%s) has no Vagrant machine for it, and sailwright could not tell which app data dir owns it (%s); "+
				"it may be the sailwright-gateway one. Inspect its files without changing anything: in PowerShell run %s. "+
				"Files under <app data dir>\\.vagrant\\%s belong to that app data dir, files under <Vagrant state dir>\\%s to that custom %s root",
			vmName, appDataDir, reason, hypervVMInspectCommands(quotedVMName), vmName, vmName, hypervVagrantDirEnvVar,
		)
	}
}

// hypervVMInspectCommands are read-only PowerShell commands that show where a
// VM's files are.
func hypervVMInspectCommands(quotedVMName string) string {
	return fmt.Sprintf("`Get-VMHardDiskDrive -VMName %s` and `(Get-VM -Name %s).ConfigurationLocation`", quotedVMName, quotedVMName)
}

// customVagrantRootRetry is the destroy command for a VM whose Vagrant state
// is in another Vagrant state root. The per-target lock lives in the app data
// dir, so the operator also selects the app data dir that created the VM.
func customVagrantRootRetry(vagrantRoot string, args string, appDataDir string) string {
	return fmt.Sprintf(
		"in PowerShell run `%s; sailwright destroy %s` (also set %s to the app data dir that created it, if that differs from %s)",
		vagrantDirEnvAssignment(vagrantRoot), args, hypervAppDataDirEnvVar, appDataDir,
	)
}

// expectedDotfile is the absolute Vagrant dotfile directory this run uses.
func hypervVMOwnershipError(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings, expectedDotfile string, survivedDestroy bool) error {
	vmName := alchemy_build.InstanceName(config)
	quotedVMName := powershellSingleQuote(vmName)
	dirs := alchemy_build.GetDirectoriesInstance()
	args := startCommandArguments(config)
	var msg string
	if survivedDestroy {
		msg = fmt.Sprintf(
			"Hyper-V VM %q still exists in Hyper-V after vagrant destroy finished (app data dir %s, Vagrant state in %s); sailwright did not remove the VM or its box. ",
			vmName, dirs.AppDataDir, expectedDotfile,
		)
	} else {
		msg = fmt.Sprintf(
			"Hyper-V VM %q exists in Hyper-V, but this app data dir has no Vagrant machine for it (app data dir %s, expected Vagrant state in %s); sailwright did not remove the VM. ",
			vmName, dirs.AppDataDir, expectedDotfile,
		)
	}

	owner := lookupHypervVMOwner(hypervVMFilePathsLookup, settings, vmName, expectedDotfile)
	ownerDotfile, ownerAppData, ownedHere, lookupErr := owner.dotfile, owner.appDataDir, owner.here, owner.lookupErr
	inspect := hypervVMInspectCommands(quotedVMName)

	switch {
	case ownerAppData != "":
		msg += fmt.Sprintf(
			"Its files are in %s, so it belongs to app data dir %s. Destroy it there: in PowerShell run `%s; sailwright destroy %s`%s",
			ownerDotfile, ownerAppData, appDataDirEnvAssignment(ownerAppData), args, overrideNote(),
		)
	case ownerDotfile != "":
		vagrantRoot := pathPrefixThrough(ownerDotfile, max(strings.LastIndexAny(ownerDotfile, `\/`), 0))
		msg += fmt.Sprintf(
			"Its Vagrant files are in %s, under the Vagrant state dir %s, which this run does not use. "+
				"Destroy it with that Vagrant state dir: %s",
			ownerDotfile, vagrantRoot, customVagrantRootRetry(vagrantRoot, args, dirs.AppDataDir),
		)
	case ownedHere && survivedDestroy:
		msg += fmt.Sprintf(
			"This app data dir manages the VM (its files are under %s), but it survived vagrant destroy; see the Vagrant output above. "+
				"Run `sailwright destroy %s` again or remove the VM manually in Hyper-V (`Remove-VM -Name %s -Force`)",
			expectedDotfile, args, quotedVMName,
		)
	case ownedHere:
		msg += fmt.Sprintf(
			"Its files are already under %s, but Vagrant has no machine id for it (for example after an interrupted `vagrant up`). "+
				"Remove the VM manually in Hyper-V (`Remove-VM -Name %s -Force`, then delete its files), then run `sailwright destroy %s` again",
			expectedDotfile, quotedVMName, args,
		)
	default:
		reason := "its files are not in a Vagrant state dir layout sailwright recognizes"
		if lookupErr != nil {
			reason = fmt.Sprintf("looking up its files failed: %v", lookupErr)
		}
		local := fmt.Sprintf("this app data dir manages it and it survived vagrant destroy; see the Vagrant output above and run `sailwright destroy %s` again", args)
		if !survivedDestroy {
			msg += "It may belong to another app data dir, for example the sailwright-gateway one (%LOCALAPPDATA%\\sailwright-gateway\\app). "
			local = fmt.Sprintf("this app data dir created it, but Vagrant has no machine id for it (for example after an interrupted `vagrant up`); remove the VM manually in Hyper-V, then run `sailwright destroy %s` again", args)
		}
		msg += fmt.Sprintf(
			"sailwright could not determine which app data dir owns it (%s). Inspect it before removing anything: in PowerShell run %s. "+
				"If its files are under %s, %s. "+
				"If they are under <app data dir>\\.vagrant\\%s (the conventional layout), set %s to that app data dir: run `%s; sailwright destroy %s`%s; "+
				"if they are under another <Vagrant state dir>\\%s (a custom %s root), set %s to that root: run `%s; sailwright destroy %s`",
			reason, inspect, expectedDotfile, local,
			vmName, hypervAppDataDirEnvVar, appDataDirEnvAssignment("<app data dir>"), args, overrideNote(),
			vmName, hypervVagrantDirEnvVar, hypervVagrantDirEnvVar, vagrantDirEnvAssignment("<Vagrant state dir>"), args,
		)
	}
	return errors.New(msg)
}

// hypervVMFilePathsScript prints each path as ASCII Base64 of its UTF-8
// bytes, so the console output encoding cannot alter non-ASCII characters.
const hypervVMFilePathsScript = `$vm = Get-VM -Name %s -ErrorAction SilentlyContinue
if ($null -eq $vm) { exit 0 }
$paths = @($vm.ConfigurationLocation) + @(Get-VMHardDiskDrive -VM $vm | ForEach-Object { $_.Path })
foreach ($p in $paths) { if ($p) { [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes([string]$p)) } }`

// hypervVMFilePaths lists the configuration location and hard disk paths of a
// Hyper-V VM, decoded from one Base64 line each.
func hypervVMFilePaths(workingDir string, vmName string) ([]string, error) {
	return hypervVMFilePathsWithin(workingDir, vmName, time.Minute)
}

// hypervListingOwnerLookupTimeout bounds the owner lookup of one listing row.
// A listing runs its rows one after another within the gateway's deadline, and
// the row is already known to be blocked, so a timeout only drops the owner.
const hypervListingOwnerLookupTimeout = 15 * time.Second

func hypervVMFilePathsWithin(workingDir string, vmName string, timeout time.Duration) ([]string, error) {
	output, err := runHypervCommandWithCombinedOutput(
		workingDir,
		timeout,
		"powershell",
		[]string{"-NoProfile", "-NonInteractive", "-Command", fmt.Sprintf(hypervVMFilePathsScript, powershellSingleQuote(vmName))},
	)
	if err != nil {
		return nil, fmt.Errorf("%w; output: %s", err, strings.TrimSpace(output))
	}
	var paths []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(line)
		if err != nil || !utf8.Valid(decoded) {
			return nil, fmt.Errorf("unexpected Hyper-V output %q", strings.TrimSpace(output))
		}
		paths = append(paths, string(decoded))
	}
	return paths, nil
}

// hypervVMOwnerFromPaths finds the Vagrant dotfile directory that imported a
// VM: the Hyper-V provider keeps the VM's files under
// <dotfile>\machines\<machine>\hyperv, and sailwright names the dotfile
// directory after the VM. appDataDir is the parent of the dotfile's
// ".vagrant" directory, or "" when the Vagrant directory was overridden.
func hypervVMOwnerFromPaths(paths []string, vmName string) (dotfile string, appDataDir string) {
	for _, path := range paths {
		type segment struct {
			name string
			end  int
		}
		var segments []segment
		start := 0
		for i := 0; i <= len(path); i++ {
			if i == len(path) || path[i] == '\\' || path[i] == '/' {
				segments = append(segments, segment{name: path[start:i], end: i})
				start = i + 1
			}
		}
		for i := 1; i+3 < len(segments); i++ {
			if !strings.EqualFold(segments[i].name, vmName) ||
				!strings.EqualFold(segments[i+1].name, "machines") ||
				!strings.EqualFold(segments[i+3].name, "hyperv") {
				continue
			}
			dotfile = path[:segments[i].end]
			if i >= 2 && strings.EqualFold(segments[i-1].name, ".vagrant") {
				appDataDir = pathPrefixThrough(path, segments[i-2].end)
			}
			return dotfile, appDataDir
		}
	}
	return "", ""
}

// pathPrefixThrough returns path[:end], the directory whose name ends at end.
// A drive root ("D:") or file system root ("") keeps its separator, since
// "D:" alone means the drive's current directory.
func pathPrefixThrough(path string, end int) string {
	prefix := path[:end]
	if end < len(path) && (prefix == "" || (len(prefix) == 2 && prefix[1] == ':')) {
		return path[:end+1]
	}
	return prefix
}

func acquireHypervBoxLock(boxName, operation string, timeout time.Duration) (func(), error) {
	hostCache, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("resolve host-global Vagrant box lock directory: %w", err)
	}
	return operationlock.AcquireWithin(filepath.Join(hostCache, "sailwright", "provider-box-locks"), boxName, operation, timeout)
}

func RunHypervVagrantStartOnWindows(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isHypervVagrantTarget(config) {
		return fmt.Errorf("hyper-v vagrant start is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	state, err := inspectHypervVagrantStartCmdTarget(config)
	if err != nil {
		return err
	}
	if !state.Exists {
		return fmt.Errorf("Hyper-V VM for %s does not exist. Run `sailwright create %s` first", startCommandArguments(config), startCommandArguments(config))
	}
	if state.Running {
		return nil
	}

	if config.Name != "" && !hasHypervVagrantInstanceState(config) {
		return runNamedHypervAction(config, "start")
	}
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return err
	}

	if err := runHypervVagrantUp(config, settings); err != nil {
		return fmt.Errorf("failed to start Vagrant VM for %s:%s:%s: %w", config.OS, config.UbuntuType, config.Arch, err)
	}

	return nil
}

func RunHypervVagrantStopOnWindows(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isHypervVagrantTarget(config) {
		return fmt.Errorf("hyper-v vagrant stop is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	state, err := inspectHypervVagrantStopTarget(config)
	if err != nil {
		return err
	}
	if !state.Exists {
		return nil
	}
	if !state.Running {
		return nil
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return err
	}

	gracefulErr := runHypervVagrantGracefulStop(config, settings)

	stopped, waitErr := waitForHypervVagrantStop(config, hypervVagrantStopSettleTimeout)
	if waitErr == nil && stopped {
		return nil
	}
	if gracefulErr == nil {
		gracefulErr = fmt.Errorf("graceful stop completed but VM is still running after %s", hypervVagrantStopSettleTimeout)
	}

	if config.Name != "" && !hasHypervVagrantInstanceState(config) {
		return runNamedHypervAction(config, "stop")
	}
	forceErr := runHypervVagrantCommandWithEnv(
		settings.VagrantDir,
		20*time.Minute,
		"vagrant",
		[]string{"halt", "--force"},
		settings.VagrantEnv,
		fmt.Sprintf("%s:%s:%s:vagrant-halt-force", config.OS, config.UbuntuType, config.Arch),
	)
	if forceErr == nil {
		stopped, waitErr = waitForHypervVagrantStop(config, hypervVagrantStopSettleTimeout)
		if waitErr == nil && stopped {
			return nil
		}
	}

	if waitErr != nil {
		return fmt.Errorf(
			"failed to stop Vagrant VM for %s:%s:%s: graceful stop failed: %v; forced halt failed: %v; failed verifying final state: %w",
			config.OS,
			config.UbuntuType,
			config.Arch,
			gracefulErr,
			forceErr,
			waitErr,
		)
	}
	if forceErr != nil {
		return fmt.Errorf(
			"failed to stop Vagrant VM for %s:%s:%s: graceful stop failed: %v; forced halt failed: %w",
			config.OS,
			config.UbuntuType,
			config.Arch,
			gracefulErr,
			forceErr,
		)
	}
	return fmt.Errorf(
		"failed to stop Vagrant VM for %s:%s:%s: graceful stop failed: %v; forced halt completed but VM is still running",
		config.OS,
		config.UbuntuType,
		config.Arch,
		gracefulErr,
	)
}

func runHypervVagrantGracefulStop(config alchemy_build.VirtualMachineConfig, settings hypervVagrantDeploySettings) error {
	if config.OS == "ubuntu" {
		return runHypervUbuntuGuestShutdown(settings.VagrantDir, settings.VagrantEnv)
	}

	return runHypervVagrantCommandWithEnv(
		settings.VagrantDir,
		20*time.Minute,
		"vagrant",
		[]string{"halt"},
		settings.VagrantEnv,
		fmt.Sprintf("%s:%s:%s:vagrant-halt", config.OS, config.UbuntuType, config.Arch),
	)
}

func runHypervUbuntuGuestShutdown(workingDir string, env []string) error {
	vmName, err := hypervVagrantVMName(env)
	if err != nil {
		return err
	}

	output, err := runHypervCommandWithCombinedOutput(
		workingDir,
		2*time.Minute,
		"powershell",
		[]string{
			"-NoProfile",
			"-NonInteractive",
			"-Command",
			fmt.Sprintf(
				"Import-Module Hyper-V -ErrorAction Stop; Stop-VM -Name %s -Confirm:$false -ErrorAction Stop | Out-Null",
				powershellSingleQuote(vmName),
			),
		},
	)
	if err != nil {
		return fmt.Errorf("failed to request graceful Hyper-V shutdown for VM %q: %w; output: %s", vmName, err, strings.TrimSpace(output))
	}

	return nil
}

func waitForHypervVagrantStop(config alchemy_build.VirtualMachineConfig, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		state, err := inspectHypervVagrantStopTarget(config)
		if err != nil {
			return false, err
		}
		if !state.Exists || !state.Running {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		time.Sleep(hypervVagrantStopPollInterval)
	}
}

func resolveHypervVagrantDeploySettings(config alchemy_build.VirtualMachineConfig, projectDir string) (hypervVagrantDeploySettings, error) {
	config.VirtualizationEngine = alchemy_build.VirtualizationEngineHyperv
	switch config.OS {
	case "windows11":
		boxName := windowsHypervVagrantBoxName
		vmName := alchemy_build.InstanceName(config)
		return hypervVagrantDeploySettings{
			BoxName:    boxName,
			BoxPath:    getHypervWindowsBoxPath(config),
			VagrantDir: filepath.Join(projectDir, "deployments", "vagrant", "ansible-windows"),
			VagrantEnv: append([]string{
				hypervVagrantBoxNameEnvVar + "=" + boxName,
				hypervVagrantVMNameEnvVar + "=" + vmName,
				hypervVagrantDotfileEnvVar + "=" + hypervVagrantDotfilePath(vmName),
			}, buildHypervVagrantResourceEnv(config)...),
		}, nil
	case "ubuntu":
		ubuntuType := config.UbuntuType
		if ubuntuType == "" {
			ubuntuType = "server"
		}
		boxName := fmt.Sprintf("linux-ubuntu-%s-packer", ubuntuType)
		vmName := alchemy_build.InstanceName(config)
		return hypervVagrantDeploySettings{
			BoxName:    boxName,
			BoxPath:    getHypervUbuntuBoxPath(config),
			VagrantDir: filepath.Join(projectDir, "deployments", "vagrant", "linux-ubuntu-hyperv"),
			VagrantEnv: append([]string{
				hypervVagrantBoxNameEnvVar + "=" + boxName,
				hypervVagrantVMNameEnvVar + "=" + vmName,
				hypervVagrantDotfileEnvVar + "=" + hypervVagrantDotfilePath(vmName),
			}, buildHypervVagrantResourceEnv(config)...),
		}, nil
	default:
		return hypervVagrantDeploySettings{}, fmt.Errorf(
			"hyper-v vagrant deploy is not implemented for OS=%s type=%s arch=%s",
			config.OS,
			config.UbuntuType,
			config.Arch,
		)
	}
}

func ResolveHypervVagrantExecutionSettings(config alchemy_build.VirtualMachineConfig) (HypervVagrantExecutionSettings, error) {
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return HypervVagrantExecutionSettings{}, err
	}

	return HypervVagrantExecutionSettings{
		VagrantDir: settings.VagrantDir,
		VagrantEnv: append([]string(nil), settings.VagrantEnv...),
	}, nil
}

func hypervVagrantDotfilePath(vmName string) string {
	return alchemy_build.GetDirectoriesInstance().VagrantPath(vmName)
}

func buildHypervVagrantResourceEnv(config alchemy_build.VirtualMachineConfig) []string {
	env := []string{
		hypervVagrantCpuEnvVar + "=" + strconv.Itoa(alchemy_build.GetVmCpuCount(config)),
		hypervVagrantMemoryEnvVar + "=" + strconv.Itoa(alchemy_build.GetVmMemoryMB(config)),
	}
	if config.Name != "" {
		env = append(env, "VAGRANT_INSTANCE_HOSTNAME="+alchemy_build.InstanceHostname(config))
	}
	return env
}

func hypervVagrantMachineExists(vagrantDir string, env []string) (bool, error) {
	state, err := hypervVMState(vagrantDir, env)
	if err != nil {
		return false, err
	}

	return state != "missing", nil
}

func inspectHypervVagrantStartTarget(config alchemy_build.VirtualMachineConfig) (StartTargetState, error) {
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	settings, err := resolveHypervVagrantDeploySettings(config, projectDir)
	if err != nil {
		return StartTargetState{}, err
	}

	state, err := hypervVMState(settings.VagrantDir, settings.VagrantEnv)
	if err != nil {
		return StartTargetState{}, err
	}

	return hypervStartTargetStateFromVMState(state), nil
}

func hypervVMState(workingDir string, env []string) (string, error) {
	vmName, err := hypervVagrantVMName(env)
	if err != nil {
		return "", err
	}

	output, err := runCommandWithCombinedOutput(
		workingDir,
		time.Minute,
		"powershell",
		[]string{
			"-NoProfile",
			"-NonInteractive",
			"-Command",
			fmt.Sprintf(
				"$vm = Get-VM -Name %s -ErrorAction SilentlyContinue; if ($null -eq $vm) { Write-Output missing } else { Write-Output $vm.State }",
				powershellSingleQuote(vmName),
			),
		},
	)
	if err != nil {
		return "", fmt.Errorf("failed to inspect Hyper-V VM %q in %q: %w; output: %s", vmName, workingDir, err, strings.TrimSpace(output))
	}

	return hypervVMStateFromOutput(output), nil
}

func hypervVagrantVMName(env []string) (string, error) {
	const prefix = hypervVagrantVMNameEnvVar + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			vmName := strings.TrimSpace(strings.TrimPrefix(entry, prefix))
			if vmName == "" {
				break
			}
			return vmName, nil
		}
	}

	return "", fmt.Errorf("missing %s in Vagrant environment", hypervVagrantVMNameEnvVar)
}

func hypervVMStateFromOutput(output string) string {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return "missing"
	}

	lines := strings.Split(trimmed, "\n")
	return strings.ToLower(strings.TrimSpace(lines[len(lines)-1]))
}

func hypervStartTargetStateFromVMState(state string) StartTargetState {
	switch state {
	case "", "missing":
		return StartTargetState{State: "missing"}
	case "running":
		return StartTargetState{Exists: true, Running: true, State: state}
	default:
		return StartTargetState{Exists: true, State: state}
	}
}

func hypervVagrantBoxInstalled(projectDir string, boxName string) (bool, error) {
	output, err := vagrantBoxList(projectDir)
	if err != nil {
		return false, fmt.Errorf("failed to list Vagrant boxes: %w; output: %s", err, strings.TrimSpace(output))
	}

	return vagrantBoxListIncludes(output, boxName, "hyperv"), nil
}

func vagrantMachineExistsInStatusOutput(output string) bool {
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) < 4 {
			continue
		}
		if fields[2] != "state" {
			continue
		}
		state := strings.TrimSpace(fields[3])
		if state != "" && state != "not_created" {
			return true
		}
	}

	return false
}

func startTargetStateFromVagrantStatusOutput(output string) StartTargetState {
	state := vagrantMachineStateFromStatusOutput(output)
	switch state {
	case "", "not_created":
		return StartTargetState{State: "missing"}
	case "running":
		return StartTargetState{Exists: true, Running: true, State: state}
	default:
		return StartTargetState{Exists: true, State: state}
	}
}

func vagrantMachineStateFromStatusOutput(output string) string {
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) < 4 {
			continue
		}
		if fields[2] != "state" {
			continue
		}
		return strings.TrimSpace(fields[3])
	}

	return ""
}

func vagrantBoxListIncludes(output string, boxName string, provider string) bool {
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		name, remainder, ok := strings.Cut(line, " (")
		if !ok || name != boxName {
			continue
		}

		providerValue, _, ok := strings.Cut(remainder, ",")
		if !ok {
			continue
		}
		if strings.TrimSpace(providerValue) == provider {
			return true
		}
	}

	return false
}

func getHypervWindowsBoxPath(config alchemy_build.VirtualMachineConfig) string {
	if len(config.ExpectedBuildArtifacts) > 0 && config.ExpectedBuildArtifacts[0] != "" {
		return config.ExpectedBuildArtifacts[0]
	}
	return filepath.Join(alchemy_build.GetDirectoriesInstance().CacheDir, "windows11", "hyperv-windows11-amd64.box")
}

func getHypervUbuntuBoxPath(config alchemy_build.VirtualMachineConfig) string {
	if len(config.ExpectedBuildArtifacts) > 0 && config.ExpectedBuildArtifacts[0] != "" {
		return config.ExpectedBuildArtifacts[0]
	}

	ubuntuType := config.UbuntuType
	if ubuntuType == "" {
		ubuntuType = "server"
	}
	return filepath.Join(alchemy_build.GetDirectoriesInstance().CacheDir, "ubuntu", fmt.Sprintf("hyperv-ubuntu-%s-amd64.box", ubuntuType))
}
