package deploy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

const (
	utmAutomationCommandTimeout = time.Minute
	utmQueryCommandTimeout      = 15 * time.Second
	utmQueryRetryInterval       = 250 * time.Millisecond
	utmQueryAttempts            = 3
	utmGracefulStopTimeout      = 45 * time.Second
	utmGracefulStopPollInterval = 2 * time.Second
)

// utmInspectionBudget bounds all UTM queries of one target inspection, so that
// a slow UTM cannot consume the whole budget of a gateway listing or VM info
// request (two minutes) before it reports anything.
const utmInspectionBudget = 40 * time.Second

// UtmListingQueryBudget bounds the UTM queries of one listing. Targets
// inspected after it is spent report an inspection error (an unknown row).
const UtmListingQueryBudget = 90 * time.Second

var utmQueryNow = time.Now

// UTM query scopes share the earliest active deadline. Each scope owns its
// own entry, so scopes can finish in either order.
var utmQueryBudgets = struct {
	sync.Mutex
	active map[time.Time]int
}{active: make(map[time.Time]int)}

// WithUtmQueryBudget runs fn with all UTM queries bounded by budget from now,
// or by an earlier active budget. Mutations are not affected.
func WithUtmQueryBudget(budget time.Duration, fn func() error) error {
	at := utmQueryNow().Add(budget)
	utmQueryBudgets.Lock()
	utmQueryBudgets.active[at]++
	utmQueryBudgets.Unlock()
	defer func() {
		utmQueryBudgets.Lock()
		defer utmQueryBudgets.Unlock()
		utmQueryBudgets.active[at]--
		if utmQueryBudgets.active[at] == 0 {
			delete(utmQueryBudgets.active, at)
		}
	}()
	return fn()
}

// utmQueryTimeout clamps a query timeout to the active budget. ok is false
// once the budget is spent.
func utmQueryTimeout(desired time.Duration) (time.Duration, bool) {
	utmQueryBudgets.Lock()
	defer utmQueryBudgets.Unlock()
	now := utmQueryNow()
	for at := range utmQueryBudgets.active {
		desired = min(desired, at.Sub(now))
	}
	return max(0, desired), desired > 0
}

var errUtmQueryBudgetExhausted = fmt.Errorf("UTM inspection time budget exhausted: %w", context.DeadlineExceeded)

var (
	runUtmDeployCommandWithEnv = runCommandWithStreamingLogsWithEnv
	runUtmAutomationCommand    = runCommandWithCombinedOutput
	sleepBeforeUtmQueryRetry   = time.Sleep
)

func RunUtmDeployOnMacOS(config alchemy_build.VirtualMachineConfig) error {
	return RunUtmDeployOnMacOSWithCredentialAcknowledgement(config, false)
}

// RunUtmDeployOnMacOSWithCredentialAcknowledgement passes the caller's
// explicit acceptance of the image credentials to the offline bundle creator.
func RunUtmDeployOnMacOSWithCredentialAcknowledgement(config alchemy_build.VirtualMachineConfig, acknowledged bool) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isUtmDeployTarget(config) {
		return fmt.Errorf("UTM deploy is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}
	networkMode, err := resolveUtmNetworkModeOverride()
	if err != nil {
		return err
	}

	// Creating the bundle is an offline operation. Defer registration repair to
	// start, which preserves this bundle while removing any stale registration.
	// Querying UTM here would launch its GUI and require Automation consent even
	// when the caller only wants to prepare a disk (including CI deploy smoke tests).
	scriptPath := path.Join(alchemy_build.GetDirectoriesInstance().ProjectDir, "deployments/utm/create-utm-vm.sh")
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	vmName := alchemy_build.GetVirtualMachineNameWithType(config)
	args := []string{"--arch", config.Arch, "--os", vmName}
	directory, err := alchemy_build.UtmVMDirectory()
	if err != nil {
		return err
	}
	if config.Name != "" {
		args = append(args, "--name", config.Name)
	}
	if networkMode != "" {
		args = append(args, "--network", strings.ToLower(networkMode))
	}
	if acknowledged {
		args = append(args, "--allow-insecure-credentials")
	}
	bundlePath, err := utmVirtualMachinePath(config)
	if err != nil {
		return err
	}
	var stage string
	if _, err := os.Lstat(bundlePath); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(directory, 0o750); err != nil {
			return fmt.Errorf("create UTM bundle parent: %w", err)
		}
		stage, err = os.MkdirTemp(directory, ".sailwright-utm-")
		if err != nil {
			return fmt.Errorf("stage UTM bundle: %w", err)
		}
		defer os.RemoveAll(stage)
		directory = stage
	} else if err != nil {
		return fmt.Errorf("check UTM bundle: %w", err)
	}

	if err := runUtmDeployCommandWithEnv(
		projectDir,
		20*time.Minute,
		"bash",
		append([]string{scriptPath}, args...),
		[]string{"SAILWRIGHT_UTM_VM_DIR=" + directory},
		fmt.Sprintf("%s:%s", vmName, config.Arch),
	); err != nil {
		return fmt.Errorf("UTM deploy failed for %s:%s: %w", vmName, config.Arch, err)
	}
	if stage != "" {
		renderedBundle := filepath.Join(stage, filepath.Base(bundlePath))
		if err := verifyRenderedUtmNetwork(filepath.Join(renderedBundle, "config.plist"), networkMode, acknowledged); err != nil {
			return fmt.Errorf("UTM deploy for %s:%s: %w", vmName, config.Arch, err)
		}
		if _, err := os.Lstat(bundlePath); err == nil {
			return fmt.Errorf("UTM bundle already exists: %q", bundlePath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check UTM bundle before publishing: %w", err)
		}
		if err := os.Rename(renderedBundle, bundlePath); err != nil {
			return fmt.Errorf("publish UTM bundle: %w", err)
		}
	}
	log.Printf("UTM deploy completed for %s:%s", vmName, config.Arch)
	return nil
}

func verifyRenderedUtmNetwork(file, requestedMode string, acknowledged bool) error {
	// #nosec G304 -- file is the config.plist in the newly staged UTM bundle.
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read rendered UTM configuration: %w", err)
	}
	adapters := utmNetworkAdapters(data)
	if len(adapters) == 0 {
		return fmt.Errorf("cannot verify rendered UTM network adapters")
	}
	for _, adapter := range adapters {
		values, valid := plistDictionary(adapter)
		mode := values["Mode"]
		if !valid || mode.XMLName.Local != "string" || len(mode.Children) != 0 {
			return fmt.Errorf("cannot verify rendered UTM adapter Mode")
		}
		if requestedMode != "" && mode.Text != requestedMode {
			return fmt.Errorf("rendered UTM adapter Mode differs from requested %s", requestedMode)
		}
	}
	if got := utmNetworkMode(data); got.Mode != "nat" && !acknowledged {
		return fmt.Errorf("rendered UTM network mode %s requires --allow-insecure-credentials", got.Mode)
	}
	return nil
}

func RunUtmDestroyOnMacOS(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isUtmDeployTarget(config) {
		return fmt.Errorf("UTM destroy is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	vmPath, err := utmVirtualMachinePath(config)
	if err != nil {
		return err
	}

	// UTM must delete its registration before we remove any remaining bundle.
	// This also cleans registrations left behind by older Sailwright versions.
	if err := removeUtmRegistrations(config, ""); err != nil {
		return err
	}

	if err := os.RemoveAll(vmPath); err != nil {
		return fmt.Errorf("failed to remove UTM VM bundle %q: %w", vmPath, err)
	}

	log.Printf("UTM VM bundle removed: %s", vmPath)
	return nil
}

func RunUtmStartOnMacOS(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isUtmDeployTarget(config) {
		return fmt.Errorf("UTM start is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	if err := ensureUtmRegistration(config); err != nil {
		return err
	}
	state, err := inspectUtmStartTarget(config)
	if err != nil {
		return err
	}
	if !state.Exists {
		return fmt.Errorf("UTM VM %q does not exist. Run `sailwright create %s` first", utmVirtualMachineName(config), startCommandArguments(config))
	}
	if state.Running {
		log.Printf("UTM VM %q is already %s", utmVirtualMachineName(config), state.State)
		return nil
	}

	if _, err := runUtmBundleAppleScript(config, runUtmAppleScript,
		[]string{
			`tell application "UTM"`,
			`set targetVM to virtual machine id "__SAILWRIGHT_UUID__"`,
			`start targetVM`,
			`end tell`,
		},
	); err != nil {
		return fmt.Errorf("failed to start UTM VM %q: %w", utmVirtualMachineName(config), err)
	}

	log.Printf("UTM VM %q start requested", utmVirtualMachineName(config))
	return nil
}

func RunUtmStopOnMacOS(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	if !isUtmDeployTarget(config) {
		return fmt.Errorf("UTM stop is not implemented for OS=%s type=%s arch=%s", config.OS, config.UbuntuType, config.Arch)
	}

	state, err := inspectUtmStartTarget(config)
	if err != nil {
		return err
	}
	if !state.Exists {
		log.Printf("UTM VM %q is already absent", utmVirtualMachineName(config))
		return nil
	}
	if !state.Running {
		log.Printf("UTM VM %q is already %s", utmVirtualMachineName(config), state.State)
		return nil
	}

	if _, err := runUtmBundleAppleScript(config, runUtmAppleScript,
		[]string{
			`tell application "UTM"`,
			`set targetVM to virtual machine id "__SAILWRIGHT_UUID__"`,
			`stop targetVM by request`,
			`end tell`,
		},
	); err != nil {
		return fmt.Errorf("failed to request graceful shutdown for UTM VM %q: %w", utmVirtualMachineName(config), err)
	}

	if err := waitForUtmStop(config, utmGracefulStopTimeout); err == nil {
		log.Printf("UTM VM %q shut down cleanly", utmVirtualMachineName(config))
		return nil
	}

	log.Printf("UTM VM %q did not stop after graceful shutdown request; forcing stop", utmVirtualMachineName(config))

	if _, err := runUtmBundleAppleScript(config, runUtmAppleScript,
		[]string{
			`tell application "UTM"`,
			`set targetVM to virtual machine id "__SAILWRIGHT_UUID__"`,
			`stop targetVM by force`,
			`end tell`,
		},
	); err != nil {
		return fmt.Errorf("failed to force stop UTM VM %q after graceful shutdown attempt: %w", utmVirtualMachineName(config), err)
	}

	log.Printf("UTM VM %q force stop requested", utmVirtualMachineName(config))
	return nil
}

func inspectUtmStartTarget(config alchemy_build.VirtualMachineConfig) (state StartTargetState, err error) {
	err = WithUtmQueryBudget(utmInspectionBudget, func() error {
		state, err = inspectUtmStartTargetWithinBudget(config)
		return err
	})
	return state, err
}

func inspectUtmStartTargetWithinBudget(config alchemy_build.VirtualMachineConfig) (StartTargetState, error) {
	vmPath, err := utmVirtualMachinePath(config)
	if err != nil {
		return StartTargetState{}, err
	}

	if _, err := os.Stat(vmPath); err != nil {
		if os.IsNotExist(err) {
			return StartTargetState{State: "missing"}, nil
		}
		return StartTargetState{}, fmt.Errorf("failed to stat UTM VM bundle %q: %w", vmPath, err)
	}

	id, _, err := inspectUtmInstanceID(config)
	if err != nil {
		return StartTargetState{}, err
	}
	ids, err := utmScriptableRegistrationIDs(config)
	if err != nil {
		return StartTargetState{}, err
	}
	if !slices.Contains(ids, id) {
		return StartTargetState{Exists: true, State: "unregistered"}, nil
	}
	status, err := utmVirtualMachineStatus(config)
	if err != nil {
		return StartTargetState{}, err
	}

	return StartTargetState{
		Exists:  true,
		Running: utmStatusIndicatesRunning(status),
		State:   utmDisplayState(status),
	}, nil
}

func isUtmDeployTarget(vm alchemy_build.VirtualMachineConfig) bool {
	_, ok := resolveUtmDeployTarget(vm)
	return ok
}

func resolveUtmDeployTarget(vm alchemy_build.VirtualMachineConfig) (alchemy_build.VirtualMachineConfig, bool) {
	for _, candidate := range alchemy_build.AvailableVirtualMachineConfigs() {
		if candidate.HostOs != alchemy_build.HostOsDarwin {
			continue
		}
		if candidate.VirtualizationEngine != alchemy_build.VirtualizationEngineUtm {
			continue
		}
		if candidate.OS != vm.OS || candidate.UbuntuType != vm.UbuntuType || candidate.Arch != vm.Arch {
			continue
		}
		if vm.HostOs != "" && vm.HostOs != candidate.HostOs {
			continue
		}
		if vm.VirtualizationEngine != "" && vm.VirtualizationEngine != candidate.VirtualizationEngine {
			continue
		}
		candidate.Name = vm.Name
		return candidate, true
	}

	return alchemy_build.VirtualMachineConfig{}, false
}

func utmVirtualMachineName(config alchemy_build.VirtualMachineConfig) string {
	return alchemy_build.InstanceName(config)
}

func utmVirtualMachinePath(config alchemy_build.VirtualMachineConfig) (string, error) {
	return alchemy_build.UtmVirtualMachinePath(config)
}

func utmVirtualMachineStatus(config alchemy_build.VirtualMachineConfig) (string, error) {
	output, err := runUtmBundleAppleScript(config, runUtmAppleScriptQuery,
		[]string{
			`tell application "UTM"`,
			`set targetVM to virtual machine id "__SAILWRIGHT_UUID__"`,
			`return (status of targetVM) as text`,
			`end tell`,
		},
	)
	if err != nil {
		return "", fmt.Errorf("failed to query status of UTM VM %q: %w", utmVirtualMachineName(config), err)
	}

	return strings.ToLower(strings.TrimSpace(output)), nil
}

func utmStatusIndicatesRunning(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "started", "starting", "resuming":
		return true
	default:
		return false
	}
}

func utmDisplayState(status string) string {
	if utmStatusIndicatesRunning(status) {
		return "running"
	}
	return strings.ToLower(status)
}

func waitForUtmStop(config alchemy_build.VirtualMachineConfig, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastState string

	for time.Now().Before(deadline) {
		status, err := utmVirtualMachineStatus(config)
		if err != nil {
			return err
		}
		lastState = status
		if !utmStatusIndicatesRunning(status) {
			return nil
		}

		time.Sleep(utmGracefulStopPollInterval)
	}

	return fmt.Errorf("UTM VM %q remained running after %s (last state=%s)", utmVirtualMachineName(config), timeout, lastState)
}

func runUtmAppleScript(lines []string) (string, error) {
	output, err := runUtmAutomationCommand(alchemy_build.GetDirectoriesInstance().ProjectDir, utmAutomationCommandTimeout, "osascript", utmAppleScriptArgs(lines))
	if err != nil {
		return "", fmt.Errorf("%w; output: %s", err, strings.TrimSpace(output))
	}
	return output, nil
}

func runUtmAppleScriptQuery(lines []string) (string, error) {
	return runUtmAutomationQuery(utmAppleScriptArgs(lines))
}

// Each attempt allows time for a cold UTM launch. Three 15-second attempts and
// two 250 ms backoffs give each query a 45.5-second timeout budget. Within an
// active query budget, attempts and backoffs are clamped to what remains.
func runUtmAutomationQuery(args []string) (string, error) {
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	for attempt := 1; ; attempt++ {
		timeout, ok := utmQueryTimeout(utmQueryCommandTimeout)
		if !ok {
			return "", errUtmQueryBudgetExhausted
		}
		output, err := runUtmAutomationCommand(projectDir, timeout, "osascript", args)
		if err == nil {
			return output, nil
		}
		if attempt == utmQueryAttempts || !isTransientUtmQueryError(output, err) {
			return "", fmt.Errorf("%w; output: %s", err, strings.TrimSpace(output))
		}
		if remaining, ok := utmQueryTimeout(utmQueryRetryInterval); !ok || remaining < utmQueryRetryInterval {
			return "", fmt.Errorf("%w; last attempt: %w; output: %s", errUtmQueryBudgetExhausted, err, strings.TrimSpace(output))
		}
		sleepBeforeUtmQueryRetry(utmQueryRetryInterval)
	}
}

func isTransientUtmQueryError(output string, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// osascript prints numeric error codes after the localized diagnostic.
	output = strings.TrimSpace(output)
	return strings.HasSuffix(output, "(-600)") || strings.HasSuffix(output, "(-609)") || strings.HasSuffix(output, "(-1712)")
}

func utmAppleScriptArgs(lines []string) []string {
	args := make([]string, 0, len(lines)*2)
	for _, line := range lines {
		args = append(args, "-e", line)
	}

	return args
}
