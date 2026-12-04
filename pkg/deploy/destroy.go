package deploy

import (
	"fmt"
	"os"
	"os/exec"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
)

func SupportsDestroy(config alchemy_build.VirtualMachineConfig) bool {
	switch {
	case isUtmDeployTarget(config):
		return true
	case isTartMacOSDeployTarget(config):
		return true
	case isHypervVagrantTarget(config):
		return true
	case isLinuxLibvirtTarget(config):
		return true
	default:
		return false
	}
}

func RunDestroy(config alchemy_build.VirtualMachineConfig) error {
	if err := alchemy_build.ValidateInstance(config); err != nil {
		return err
	}
	switch {
	case isUtmDeployTarget(config):
		return RunUtmDestroyOnMacOS(config)
	case isTartMacOSDeployTarget(config):
		return RunTartDestroyOnMacOS(config)
	case isHypervVagrantTarget(config):
		return RunHypervVagrantDestroyOnWindows(config)
	case isLinuxLibvirtTarget(config):
		return RunLinuxQemuDestroyOnLinux(config)
	default:
		return fmt.Errorf(
			"destroy is not implemented for OS=%s type=%s arch=%s host=%s engine=%s",
			config.OS,
			config.UbuntuType,
			config.Arch,
			config.HostOs,
			config.VirtualizationEngine,
		)
	}
}

// DestroyTargetState is the destroy readiness of a target, as `destroy list`
// shows it.
type DestroyTargetState struct {
	Exists bool
	// Blocked is set when the target exists but destroy would refuse it; it is
	// the listing's Destroy column, for example DestroyBlockedOwnedElsewhere.
	Blocked string
	// Note explains Blocked: who owns the VM and how to destroy it there.
	Note string
}

const (
	// DestroyBlockedOwnedElsewhere: the VM belongs to another app data dir or
	// Vagrant state dir, or sailwright cannot tell which one.
	DestroyBlockedOwnedElsewhere = "owned elsewhere"
	// DestroyBlockedManualRemoval: this app data dir holds the VM's files, but
	// no Vagrant machine id, so only a manual removal in the provider helps.
	DestroyBlockedManualRemoval = "manual removal needed"
)

func DestroyTargetExists(config alchemy_build.VirtualMachineConfig) (bool, error) {
	state, err := InspectDestroyTarget(config)
	return state.Exists, err
}

// InspectDestroyTarget reports whether the target exists and whether destroy
// would act on it.
func InspectDestroyTarget(config alchemy_build.VirtualMachineConfig) (DestroyTargetState, error) {
	if isHypervVagrantTarget(config) {
		if err := alchemy_build.ValidateInstanceName(config.Name); err != nil {
			return DestroyTargetState{}, err
		}
		return inspectHypervDestroyTarget(config)
	}
	exists, err := destroyTargetExists(config)
	return DestroyTargetState{Exists: exists}, err
}

// destroyTargetExists inspects the engines other than Hyper-V.
func destroyTargetExists(config alchemy_build.VirtualMachineConfig) (bool, error) {
	if err := alchemy_build.ValidateInstanceName(config.Name); err != nil {
		return false, err
	}
	switch {
	case isUtmDeployTarget(config):
		vmPath, err := utmVirtualMachinePath(config)
		if err != nil {
			return false, err
		}

		_, err = os.Stat(vmPath)
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			ids, err := utmRegistrationIDs(config)
			return len(ids) > 0, err
		}

		return false, fmt.Errorf("failed to stat UTM VM bundle %q: %w", vmPath, err)
	case isTartMacOSDeployTarget(config):
		// Without the tart executable no Tart VM can exist on this host. Report the target as
		// absent so listings keep working on hosts that never installed Tart.
		if _, err := exec.LookPath("tart"); err != nil {
			return false, nil
		}
		state, err := localTartVMState(alchemy_build.GetDirectoriesInstance().ProjectDir, tartMacOSVMName(config))
		if err != nil {
			return false, err
		}
		return state.exists, nil
	case isLinuxLibvirtTarget(config):
		state, err := inspectLinuxLibvirtStartTarget(config)
		if err != nil {
			return false, err
		}
		if state.Exists {
			return true, nil
		}

		_, err = os.Stat(linuxLibvirtDiskPath(config))
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to stat libvirt disk %q: %w", linuxLibvirtDiskPath(config), err)
	default:
		return false, fmt.Errorf(
			"destroy target inspection is not implemented for OS=%s type=%s arch=%s host=%s engine=%s",
			config.OS,
			config.UbuntuType,
			config.Arch,
			config.HostOs,
			config.VirtualizationEngine,
		)
	}
}
