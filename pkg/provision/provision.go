package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	alchemy_build "github.com/csautter/dev-alchemy/pkg/build"
	alchemy_deploy "github.com/csautter/dev-alchemy/pkg/deploy"
)

const (
	cygwinSSHPassPreflightTimeout = 30 * time.Second

	hypervWindowsAnsibleUserEnvVar           = "HYPERV_WINDOWS_ANSIBLE_USER"
	hypervWindowsAnsiblePasswordEnvVar       = "HYPERV_WINDOWS_ANSIBLE_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	hypervWindowsAnsibleConnectionEnvVar     = "HYPERV_WINDOWS_ANSIBLE_CONNECTION"
	hypervWindowsAnsibleWinrmTransportEnvVar = "HYPERV_WINDOWS_ANSIBLE_WINRM_TRANSPORT"
	hypervWindowsAnsiblePortEnvVar           = "HYPERV_WINDOWS_ANSIBLE_PORT"

	utmWindowsAnsibleUserEnvVar           = "UTM_WINDOWS_ANSIBLE_USER"
	utmWindowsAnsiblePasswordEnvVar       = "UTM_WINDOWS_ANSIBLE_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	utmWindowsAnsibleConnectionEnvVar     = "UTM_WINDOWS_ANSIBLE_CONNECTION"
	utmWindowsAnsibleWinrmTransportEnvVar = "UTM_WINDOWS_ANSIBLE_WINRM_TRANSPORT"
	utmWindowsAnsiblePortEnvVar           = "UTM_WINDOWS_ANSIBLE_PORT"

	libvirtWindowsAnsibleUserEnvVar           = "LIBVIRT_WINDOWS_ANSIBLE_USER"
	libvirtWindowsAnsiblePasswordEnvVar       = "LIBVIRT_WINDOWS_ANSIBLE_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	libvirtWindowsAnsibleConnectionEnvVar     = "LIBVIRT_WINDOWS_ANSIBLE_CONNECTION"
	libvirtWindowsAnsibleWinrmTransportEnvVar = "LIBVIRT_WINDOWS_ANSIBLE_WINRM_TRANSPORT"
	libvirtWindowsAnsiblePortEnvVar           = "LIBVIRT_WINDOWS_ANSIBLE_PORT"

	hypervUbuntuAnsibleUserEnvVar           = "HYPERV_UBUNTU_ANSIBLE_USER"
	hypervUbuntuAnsiblePasswordEnvVar       = "HYPERV_UBUNTU_ANSIBLE_PASSWORD"        // #nosec G101 -- environment variable name, not an embedded credential.
	hypervUbuntuAnsibleBecomePasswordEnvVar = "HYPERV_UBUNTU_ANSIBLE_BECOME_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	hypervUbuntuAnsibleConnectionEnvVar     = "HYPERV_UBUNTU_ANSIBLE_CONNECTION"
	hypervUbuntuAnsibleSshCommonArgsEnvVar  = "HYPERV_UBUNTU_ANSIBLE_SSH_COMMON_ARGS"
	hypervUbuntuAnsibleSshTimeoutEnvVar     = "HYPERV_UBUNTU_ANSIBLE_SSH_TIMEOUT"
	hypervUbuntuAnsibleSshRetriesEnvVar     = "HYPERV_UBUNTU_ANSIBLE_SSH_RETRIES"

	utmUbuntuAnsibleUserEnvVar           = "UTM_UBUNTU_ANSIBLE_USER"
	utmUbuntuAnsiblePasswordEnvVar       = "UTM_UBUNTU_ANSIBLE_PASSWORD"        // #nosec G101 -- environment variable name, not an embedded credential.
	utmUbuntuAnsibleBecomePasswordEnvVar = "UTM_UBUNTU_ANSIBLE_BECOME_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	utmUbuntuAnsibleConnectionEnvVar     = "UTM_UBUNTU_ANSIBLE_CONNECTION"
	utmUbuntuAnsibleSshCommonArgsEnvVar  = "UTM_UBUNTU_ANSIBLE_SSH_COMMON_ARGS"
	utmUbuntuAnsibleSshTimeoutEnvVar     = "UTM_UBUNTU_ANSIBLE_SSH_TIMEOUT"
	utmUbuntuAnsibleSshRetriesEnvVar     = "UTM_UBUNTU_ANSIBLE_SSH_RETRIES"

	libvirtUbuntuAnsibleUserEnvVar           = "LIBVIRT_UBUNTU_ANSIBLE_USER"
	libvirtUbuntuAnsiblePasswordEnvVar       = "LIBVIRT_UBUNTU_ANSIBLE_PASSWORD"        // #nosec G101 -- environment variable name, not an embedded credential.
	libvirtUbuntuAnsibleBecomePasswordEnvVar = "LIBVIRT_UBUNTU_ANSIBLE_BECOME_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	libvirtUbuntuAnsibleConnectionEnvVar     = "LIBVIRT_UBUNTU_ANSIBLE_CONNECTION"
	libvirtUbuntuAnsibleSshCommonArgsEnvVar  = "LIBVIRT_UBUNTU_ANSIBLE_SSH_COMMON_ARGS"
	libvirtUbuntuAnsibleSshTimeoutEnvVar     = "LIBVIRT_UBUNTU_ANSIBLE_SSH_TIMEOUT"
	libvirtUbuntuAnsibleSshRetriesEnvVar     = "LIBVIRT_UBUNTU_ANSIBLE_SSH_RETRIES"

	tartMacOSAnsibleUserEnvVar           = "TART_MACOS_ANSIBLE_USER"
	tartMacOSAnsiblePasswordEnvVar       = "TART_MACOS_ANSIBLE_PASSWORD"        // #nosec G101 -- environment variable name, not an embedded credential.
	tartMacOSAnsibleBecomePasswordEnvVar = "TART_MACOS_ANSIBLE_BECOME_PASSWORD" // #nosec G101 -- environment variable name, not an embedded credential.
	tartMacOSAnsibleConnectionEnvVar     = "TART_MACOS_ANSIBLE_CONNECTION"
	tartMacOSAnsibleSshCommonArgsEnvVar  = "TART_MACOS_ANSIBLE_SSH_COMMON_ARGS"
	tartMacOSAnsibleSshTimeoutEnvVar     = "TART_MACOS_ANSIBLE_SSH_TIMEOUT"
	tartMacOSAnsibleSshRetriesEnvVar     = "TART_MACOS_ANSIBLE_SSH_RETRIES"
	tartMacOSVMNameEnvVar                = "TART_MACOS_VM_NAME"
	tartMacOSDefaultVMName               = "tahoe-base-alchemy"
	tartMacOSIPv4DiscoveryRetryWindow    = 5 * time.Minute
	tartMacOSIPv4DiscoveryRetryInterval  = 2 * time.Second
	tartMacOSCommandTimeout              = time.Minute

	// UTM guest IPv4 discovery leaves headroom within the ~120s gateway deadline.
	// Bridged guests get extra time because DHCP on the physical LAN can take
	// longer than DHCP on UTM's Shared NAT network.
	// `arp -an` skips slow reverse DNS lookups and finishes in milliseconds, so 5s
	// absorbs host scheduling spikes without risking a stalled subprocess. Probing
	// targets private IPv4 subnets on eligible interfaces on one TCP port. The
	// kernel resolves ARP before sending the SYN, even if the port is closed.
	utmIPv4DiscoveryBudget          = 30 * time.Second
	utmBridgedIPv4DiscoveryBudget   = 45 * time.Second
	utmIPv4DiscoveryRetryInterval   = 2 * time.Second
	utmIPv4ARPCommandTimeout        = 5 * time.Second
	utmIPv4ProbeDialTimeout         = 150 * time.Millisecond
	utmIPv4CandidateProbeTimeout    = 500 * time.Millisecond
	utmIPv4ProbeWorkerCount         = 64
	utmIPv4ProbePort                = 5985
	utmIPv4ProbeSubnetPrefixMinimum = 24
	utmDHCPDLeasesPath              = "/var/db/dhcpd_leases"

	linuxLibvirtIPv4DiscoveryRetryWindow   = 2 * time.Minute
	linuxLibvirtIPv4DiscoveryRetryInterval = 3 * time.Second
	linuxLibvirtIPv4CommandTimeout         = time.Minute
	linuxLibvirtGuestClockSyncTimeout      = 30 * time.Second
	linuxLibvirtDomifaddrSourceAgent       = "agent"
	linuxLibvirtDomifaddrSourceLease       = "lease"

	defaultAnsibleSSHCommonArgs   = "-o StrictHostKeyChecking=no -o ServerAliveInterval=10 -o ServerAliveCountMax=3 -o ControlMaster=no -o ControlPersist=no"
	defaultAnsibleVerbosity       = 3
	maxAnsibleVerbosity           = 4
	defaultProvisionPlaybook      = "./playbooks/role-sources-test.yml"
	bundledSetupProvisionPlaybook = "./playbooks/setup.yml"
	defaultUbuntuGuestPassword    = "P@ssw0rd!" // #nosec G101 -- documented default credential for disposable local/test Ubuntu guests.
	defaultWindowsGuestUser       = "Administrator"
	defaultWindowsGuestPassword   = "P@ssw0rd!" // #nosec G101 -- credential baked into the Windows Packer autounattend.xml files for disposable guests.
	defaultTartGuestUser          = "admin"
	defaultTartGuestPassword      = "admin" // #nosec G101 -- documented default Tart guest credential for local testing.

	localUnixInventoryPath   = "./inventory/localhost.yaml"
	localUnixInventoryTarget = "localhost"
)

type LocalWindowsProvisionProtocol string

const (
	LocalWindowsProvisionProtocolWinRM LocalWindowsProvisionProtocol = "winrm"
	LocalWindowsProvisionProtocolSSH   LocalWindowsProvisionProtocol = "ssh"
)

var (
	windowsIPv4Regex   = regexp.MustCompile(`(?mi)IPv4 Address[^:]*:\s*((?:\d{1,3}\.){3}\d{1,3})`)
	linuxIPv4Regex     = regexp.MustCompile(`(?m)\b((?:\d{1,3}\.){3}\d{1,3})\b`)
	sshConfigHostRegex = regexp.MustCompile(`(?mi)^\s*HostName\s+([^\s#]+)\s*$`)
	utmMacAddressRegex = regexp.MustCompile(`(?s)<key>MacAddress</key>\s*<string>([^<]+)</string>`)
	arpEntryRegex      = regexp.MustCompile(`(?i)\((\d{1,3}(?:\.\d{1,3}){3})\)\s+at\s+(\(incomplete\)|<incomplete>|[0-9a-f:-]+)`)
	loopbackAddressSet = map[string]struct{}{
		"127.0.0.1": {},
		"0.0.0.0":   {},
	}
)

type ProvisionOptions struct {
	Check                           bool
	AskBecomePass                   bool
	Verbosity                       int
	PlaybookPath                    string
	PlaybookPathExplicit            bool
	InventoryPath                   string
	ExtraArgs                       []string
	LocalWindowsProtocol            LocalWindowsProvisionProtocol
	LocalWindowsForceWinRMUninstall bool
	LocalWindowsForceSSHUninstall   bool
	// skipGuestNetworkReadiness skips the Tart guest network check for
	// internal plays that need no network, such as setting the hostname.
	skipGuestNetworkReadiness bool
}

type windowsAnsibleConnectionConfig struct {
	User                 string
	Password             string
	Connection           string
	WinrmTransport       string
	Port                 string
	WinrmScheme          string
	ServerCertValidation string
	// WinrmOperationTimeoutSec and WinrmReadTimeoutSec map to
	// ansible_winrm_operation_timeout_sec / ansible_winrm_read_timeout_sec.
	// Empty keeps the Ansible defaults (20s / 30s). The read timeout must be
	// greater than the operation timeout.
	WinrmOperationTimeoutSec string
	WinrmReadTimeoutSec      string
}

type windowsAnsibleConnectionEnvVars struct {
	User           string
	Password       string
	Connection     string
	WinrmTransport string
	Port           string
}

type sshAnsibleConnectionConfig struct {
	User            string
	Password        string
	BecomePassword  string
	Connection      string
	Port            string
	SshCommonArgs   string
	SshTimeout      string
	SshRetries      string
	PrivateKeyFile  string
	ShellType       string
	ShellExecutable string
}

type sshAnsibleConnectionEnvVars struct {
	User           string
	Password       string
	BecomePassword string
	Connection     string
	SshCommonArgs  string
	SshTimeout     string
	SshRetries     string
}

type utmIPv4DiscoveryOptions struct {
	readFile              func(string) ([]byte, error)
	runCommand            func(string, time.Duration, string, []string) (string, error)
	listInterfaces        func() ([]utmHostInterface, error)
	now                   func() time.Time
	sleep                 func(time.Duration)
	primeARPCache         func(context.Context) ([]string, error)
	dial                  func(context.Context, string, string) (net.Conn, error)
	dhcpLeasesPath        string
	discoveryBudget       time.Duration
	retryInterval         time.Duration
	maxAttempts           int
	arpCommandTimer       time.Duration
	candidateProbeTimeout time.Duration
	waitForService        bool
}

type utmHostInterface struct {
	Name  string
	Flags net.Flags
	Addrs []net.Addr
}

type utmProbeTargets struct {
	CheckedInterfaces []string
	CandidateIPs      []string
}

type tartIPv4DiscoveryOptions struct {
	runCommand     func(string, time.Duration, string, []string) (string, error)
	sleep          func(time.Duration)
	retryInterval  time.Duration
	maxAttempts    int
	commandTimeout time.Duration
}

type linuxLibvirtIPv4DiscoveryOptions struct {
	runCommand     func(string, time.Duration, string, []string) (string, error)
	sleep          func(time.Duration)
	retryInterval  time.Duration
	maxAttempts    int
	commandTimeout time.Duration
}

type tartProvisionAvailabilityOptions struct {
	localVMExists func(string, string) (bool, error)
	discoverIPv4  func(string, string) (string, error)
}

var inspectProvisionTarget = alchemy_deploy.InspectStartTarget
var ensureTartGuestNetworkForProvision = alchemy_deploy.EnsureTartGuestNetworkWithOptions
var validateTartGuestNetworkConfig = alchemy_deploy.ValidateTartGuestNetworkConfig
var discoverTartProvisionAddress = DiscoverTartAddress
var waitForTartProvisionSSHPort = waitForSSHPort
var runProvisionCommandWithCombinedOutputWithEnv = runCommandWithCombinedOutputWithEnv
var runAnsibleProvisionCommandFunc = runAnsibleProvisionCommand
var lookPathProvisionCommand = exec.LookPath

func DefaultProvisionPlaybookPath() string {
	return defaultProvisionPlaybook
}

func DefaultLocalWindowsProvisionProtocol() LocalWindowsProvisionProtocol {
	return LocalWindowsProvisionProtocolWinRM
}

func RunProvision(vm alchemy_build.VirtualMachineConfig, check bool) error {
	return RunProvisionWithOptions(vm, ProvisionOptions{
		Check:                check,
		Verbosity:            defaultAnsibleVerbosity,
		PlaybookPath:         defaultProvisionPlaybook,
		LocalWindowsProtocol: DefaultLocalWindowsProvisionProtocol(),
	})
}

func ValidateProvisionVerbosity(verbosity int) error {
	if verbosity < 0 || verbosity > maxAnsibleVerbosity {
		return fmt.Errorf("ansible verbosity must be between 0 and %d: %d", maxAnsibleVerbosity, verbosity)
	}

	return nil
}

func ValidateLocalWindowsProvisionProtocol(protocol LocalWindowsProvisionProtocol) error {
	switch normalizeLocalWindowsProvisionProtocol(protocol) {
	case LocalWindowsProvisionProtocolWinRM, LocalWindowsProvisionProtocolSSH:
		return nil
	default:
		return fmt.Errorf("local windows provision protocol must be one of %q or %q: %q", LocalWindowsProvisionProtocolWinRM, LocalWindowsProvisionProtocolSSH, protocol)
	}
}

func RunProvisionWithOptions(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := alchemy_build.ValidateInstance(vm); err != nil {
		return err
	}
	options = normalizeProvisionOptions(options)

	if err := ValidateProvisionVerbosity(options.Verbosity); err != nil {
		return err
	}
	if err := ValidateLocalWindowsProvisionProtocol(options.LocalWindowsProtocol); err != nil {
		return err
	}

	if isLocalProvisionTarget(vm) {
		return runLocalProvision(vm, options)
	}
	if isHypervWindows11Amd64ProvisionTarget(vm) {
		return runHypervWindows11Provision(vm, options)
	}
	if isUtmWindows11ProvisionTarget(vm) {
		return runUtmWindows11Provision(vm, options)
	}
	if isLinuxQemuWindows11ProvisionTarget(vm) {
		return runLinuxQemuWindows11Provision(vm, options)
	}
	if isUtmUbuntuProvisionTarget(vm) {
		return runUtmUbuntuProvision(vm, options)
	}
	if isLinuxQemuUbuntuProvisionTarget(vm) {
		return runLinuxQemuUbuntuProvision(vm, options)
	}
	if isTartMacOSProvisionTarget(vm) {
		return runTartMacOSProvision(vm, options)
	}
	if isHypervUbuntuAmd64ProvisionTarget(vm) {
		return runHypervUbuntuProvision(vm, options)
	}

	return fmt.Errorf(
		"provision is not implemented for OS=%s type=%s arch=%s host_os=%s virtualization_engine=%s",
		vm.OS,
		vm.UbuntuType,
		vm.Arch,
		vm.HostOs,
		vm.VirtualizationEngine,
	)
}

func isLocalProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "local"
}

func isHypervWindows11Amd64ProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "windows11" &&
		vm.Arch == "amd64" &&
		vm.HostOs == alchemy_build.HostOsWindows &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineHyperv
}

func isHypervUbuntuAmd64ProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "ubuntu" &&
		vm.Arch == "amd64" &&
		vm.HostOs == alchemy_build.HostOsWindows &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineHyperv
}

func isUtmUbuntuProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "ubuntu" &&
		(vm.Arch == "amd64" || vm.Arch == "arm64") &&
		vm.HostOs == alchemy_build.HostOsDarwin &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineUtm
}

func isLinuxQemuUbuntuProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "ubuntu" &&
		(vm.UbuntuType == "server" || vm.UbuntuType == "desktop") &&
		(vm.Arch == "amd64" || vm.Arch == "arm64") &&
		vm.HostOs == alchemy_build.HostOsLinux &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineQemu
}

func isLinuxQemuWindows11ProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "windows11" &&
		(vm.Arch == "amd64" || vm.Arch == "arm64") &&
		vm.HostOs == alchemy_build.HostOsLinux &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineQemu
}

func isUtmWindows11ProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "windows11" &&
		(vm.Arch == "amd64" || vm.Arch == "arm64") &&
		vm.HostOs == alchemy_build.HostOsDarwin &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineUtm
}

func isTartMacOSProvisionTarget(vm alchemy_build.VirtualMachineConfig) bool {
	return vm.OS == "macos" &&
		vm.Arch == "arm64" &&
		vm.HostOs == alchemy_build.HostOsDarwin &&
		vm.VirtualizationEngine == alchemy_build.VirtualizationEngineTart
}

func runLocalProvision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	if vm.HostOs == alchemy_build.HostOsWindows {
		return runLocalWindowsProvision(projectDir, options)
	}

	args, err := buildLocalProvisionArgs(vm.HostOs, options)
	if err != nil {
		return err
	}

	if options.AskBecomePass {
		warnIfAnsibleCoreHangsOnWrongBecomePassword()
	}

	if err := runAnsibleProvisionCommandFunc(projectDir, args, 90*time.Minute, fmt.Sprintf("local:%s:provision", vm.HostOs)); err != nil {
		return fmt.Errorf("ansible provisioning failed for local host %s: %w", vm.HostOs, err)
	}

	return nil
}

func runHypervWindows11Provision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	ip, err := DiscoverHyperVAddress(vm)
	if err != nil {
		return fmt.Errorf("failed to determine vagrant VM IPv4 address: %w", err)
	}

	connectionConfig, err := loadWindowsHypervAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load hyper-v windows ansible configuration: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildWindowsProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommand(projectDir, args, 90*time.Minute, fmt.Sprintf("%s:%s:provision", vm.OS, vm.Arch))

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s: %w", vm.OS, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s: %w", vm.OS, vm.Arch, cleanupErr)
	}

	return nil
}

func runUtmWindows11Provision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	ip, err := DiscoverUTMAddress(projectDir, vm)
	if err != nil {
		return fmt.Errorf("failed to determine UTM VM IPv4 address: %w", err)
	}

	connectionConfig, err := loadWindowsUtmAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load UTM windows ansible configuration: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildWindowsProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommand(projectDir, args, 90*time.Minute, fmt.Sprintf("%s:%s:provision", vm.OS, vm.Arch))

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s: %w", vm.OS, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s: %w", vm.OS, vm.Arch, cleanupErr)
	}

	return nil
}

func runLinuxQemuWindows11Provision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	ip, err := DiscoverLibvirtAddress(projectDir, vm)
	if err != nil {
		return fmt.Errorf("failed to determine libvirt VM IPv4 address: %w", err)
	}

	connectionConfig, err := loadWindowsLibvirtAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load libvirt windows ansible configuration: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildWindowsProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommandFunc(projectDir, args, 90*time.Minute, fmt.Sprintf("%s:%s:provision", vm.OS, vm.Arch))

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s: %w", vm.OS, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s: %w", vm.OS, vm.Arch, cleanupErr)
	}

	return nil
}

func runHypervUbuntuProvision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	ip, err := DiscoverHyperVAddress(vm)
	if err != nil {
		return fmt.Errorf("failed to determine vagrant VM IPv4 address: %w", err)
	}

	connectionConfig, err := loadUbuntuHypervAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load hyper-v ubuntu ansible configuration: %w", err)
	}
	if err := ensureSSHPasswordAuthDependencies(connectionConfig); err != nil {
		return fmt.Errorf("failed to verify hyper-v ubuntu ansible dependencies: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildSSHProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommand(
		projectDir,
		args,
		90*time.Minute,
		fmt.Sprintf("%s:%s:%s:provision", vm.OS, vm.UbuntuType, vm.Arch),
	)

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.UbuntuType, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, cleanupErr)
	}

	return nil
}

func runUtmUbuntuProvision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	ip, err := DiscoverUTMAddress(projectDir, vm)
	if err != nil {
		return fmt.Errorf("failed to determine UTM VM IPv4 address: %w", err)
	}

	connectionConfig, err := loadUbuntuUtmAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load UTM ubuntu ansible configuration: %w", err)
	}
	if err := ensureSSHPasswordAuthDependencies(connectionConfig); err != nil {
		return fmt.Errorf("failed to verify UTM ubuntu ansible dependencies: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildSSHProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommand(
		projectDir,
		args,
		90*time.Minute,
		fmt.Sprintf("%s:%s:%s:provision", vm.OS, vm.UbuntuType, vm.Arch),
	)

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.UbuntuType, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, cleanupErr)
	}

	return nil
}

func runLinuxQemuUbuntuProvision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir

	ip, err := DiscoverLibvirtAddress(projectDir, vm)
	if err != nil {
		return fmt.Errorf("failed to determine libvirt VM IPv4 address: %w", err)
	}

	syncLinuxLibvirtGuestClock(projectDir, vm)

	connectionConfig, err := loadUbuntuLibvirtAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load libvirt ubuntu ansible configuration: %w", err)
	}
	if err := ensureSSHPasswordAuthDependencies(connectionConfig); err != nil {
		return fmt.Errorf("failed to verify libvirt ubuntu ansible dependencies: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildSSHProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommandFunc(
		projectDir,
		args,
		90*time.Minute,
		fmt.Sprintf("%s:%s:%s:provision", vm.OS, vm.UbuntuType, vm.Arch),
	)

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.UbuntuType, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s:%s: %w", vm.OS, vm.UbuntuType, vm.Arch, cleanupErr)
	}

	return nil
}

func runTartMacOSProvision(vm alchemy_build.VirtualMachineConfig, options ProvisionOptions) error {
	if !options.skipGuestNetworkReadiness {
		if err := validateTartGuestNetworkConfig(); err != nil {
			return err
		}
	}
	if err := ensureProvisionTargetRunning(vm); err != nil {
		return err
	}

	projectDir := alchemy_build.GetDirectoriesInstance().ProjectDir
	vmName := tartMacOSVMName(vm)

	ip, err := discoverTartProvisionAddress(projectDir, vm)
	if err != nil {
		return err
	}

	if err := waitForTartProvisionSSHPort(ip); err != nil {
		return fmt.Errorf("Tart VM %q is not ready for SSH: %w", vmName, err)
	}

	if !options.skipGuestNetworkReadiness {
		// Also covers already-running VMs, so roles never start on a guest
		// that has an IP address but no working DNS or HTTPS.
		// --check is a dry run: probes still run, but guest DNS stays as is.
		readinessOptions := alchemy_deploy.TartGuestNetworkOptions{ReadOnly: options.Check}
		if err := ensureTartGuestNetworkForProvision(projectDir, vmName, readinessOptions); err != nil {
			return fmt.Errorf("Tart VM %q is not network-ready; no Ansible roles were run: %w", vmName, err)
		}
	}

	connectionConfig, err := loadMacOSTartAnsibleConnectionConfig(projectDir)
	if err != nil {
		return fmt.Errorf("failed to load Tart macOS ansible configuration: %w", err)
	}
	if err := ensureSSHPasswordAuthDependencies(connectionConfig); err != nil {
		return fmt.Errorf("failed to verify Tart macOS ansible dependencies: %w", err)
	}

	args, cleanupExtraVarsFile, err := buildSSHProvisionArgs(projectDir, ip, connectionConfig, options)
	if err != nil {
		return fmt.Errorf("failed to build ansible arguments for discovered host %q: %w", ip, err)
	}

	runErr := runAnsibleProvisionCommandFunc(
		projectDir,
		args,
		90*time.Minute,
		fmt.Sprintf("%s:%s:provision", vm.OS, vm.Arch),
	)

	cleanupErr := cleanupExtraVarsFile()
	if runErr != nil {
		if cleanupErr != nil {
			return fmt.Errorf("ansible provisioning failed for %s:%s: %w (also failed to remove ansible extra-vars temp file: %v)", vm.OS, vm.Arch, runErr, cleanupErr)
		}
		return fmt.Errorf("ansible provisioning failed for %s:%s: %w", vm.OS, vm.Arch, runErr)
	}
	if cleanupErr != nil {
		return fmt.Errorf("failed to remove ansible extra-vars temp file for %s:%s: %w", vm.OS, vm.Arch, cleanupErr)
	}

	return nil
}

func ensureProvisionTargetRunning(vm alchemy_build.VirtualMachineConfig) error {
	state, err := inspectProvisionTarget(vm)
	if err != nil {
		return fmt.Errorf("failed to inspect VM state before provisioning: %w", err)
	}

	if !state.Exists {
		return fmt.Errorf(
			"VM for OS=%s, type=%s, arch=%s does not exist. Run `sailwright create %s` first",
			vm.OS,
			vm.UbuntuType,
			vm.Arch,
			provisionCommandTarget(vm),
		)
	}
	if !state.Running {
		currentState := state.State
		if currentState == "" {
			currentState = "stopped"
		}
		return fmt.Errorf(
			"VM for OS=%s, type=%s, arch=%s is not running (state=%s). Run `sailwright start %s` first",
			vm.OS,
			vm.UbuntuType,
			vm.Arch,
			currentState,
			provisionCommandTarget(vm),
		)
	}

	return nil
}

func provisionCommandTarget(vm alchemy_build.VirtualMachineConfig) string {
	parts := []string{vm.OS}
	if vm.UbuntuType != "" {
		parts = append(parts, "--type", vm.UbuntuType)
	}
	if vm.Arch != "" {
		parts = append(parts, "--arch", vm.Arch)
	}
	return strings.Join(parts, " ")
}

func ensureTartVMReadyForProvision(projectDir string, vmName string, options tartProvisionAvailabilityOptions) (string, error) {
	options = withDefaultTartProvisionAvailabilityOptions(options)

	exists, err := options.localVMExists(projectDir, vmName)
	if err != nil {
		return "", fmt.Errorf("failed to determine whether Tart VM %q exists: %w", vmName, err)
	}
	if !exists {
		return "", fmt.Errorf("Tart VM %q does not exist. Run `sailwright create macos --arch arm64` first", vmName)
	}

	ip, err := options.discoverIPv4(projectDir, vmName)
	if err != nil {
		return "", fmt.Errorf("Tart VM %q exists but is not running or has no IPv4 address yet. Start it with `sailwright start macos --arch arm64`: %w", vmName, err)
	}

	return ip, nil
}

func withDefaultTartProvisionAvailabilityOptions(options tartProvisionAvailabilityOptions) tartProvisionAvailabilityOptions {
	if options.localVMExists == nil {
		options.localVMExists = localTartVMExists
	}
	if options.discoverIPv4 == nil {
		options.discoverIPv4 = func(projectDir string, vmName string) (string, error) {
			return discoverTartVMIPv4WithOptions(projectDir, vmName, tartIPv4DiscoveryOptions{maxAttempts: 1})
		}
	}

	return options
}

func discoverWindowsVagrantIPv4(vagrantDir string, env []string) (string, error) {
	output, err := runProvisionCommandWithCombinedOutputWithEnv(
		vagrantDir,
		3*time.Minute,
		"vagrant",
		[]string{"winrm", "-c", "ipconfig"},
		env,
	)
	if err != nil {
		return "", fmt.Errorf("vagrant winrm call failed: %w; output: %s", err, strings.TrimSpace(output))
	}

	ip, parseErr := extractWindowsIPv4FromIPConfig(output)
	if parseErr != nil {
		return "", fmt.Errorf("could not parse IPv4 address from vagrant output: %w", parseErr)
	}
	return ip, nil
}

func discoverLinuxVagrantIPv4(vagrantDir string, env []string) (string, error) {
	sshConfigOutput, sshConfigErr := runProvisionCommandWithCombinedOutputWithEnv(
		vagrantDir,
		3*time.Minute,
		"vagrant",
		[]string{"ssh-config"},
		env,
	)
	if sshConfigErr == nil {
		ip, parseErr := extractLinuxIPv4FromSSHConfig(sshConfigOutput)
		if parseErr == nil {
			return ip, nil
		}
	}

	output, err := runProvisionCommandWithCombinedOutputWithEnv(
		vagrantDir,
		3*time.Minute,
		"vagrant",
		[]string{"ssh", "-c", "hostname -I"},
		env,
	)
	if err != nil {
		return "", fmt.Errorf("vagrant ssh call failed: %w; output: %s", err, strings.TrimSpace(output))
	}

	ip, parseErr := extractLinuxIPv4FromHostOutput(output)
	if parseErr != nil {
		return "", fmt.Errorf("could not parse IPv4 address from vagrant output: %w", parseErr)
	}
	return ip, nil
}

func extractWindowsIPv4FromIPConfig(output string) (string, error) {
	matches := windowsIPv4Regex.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", errors.New("no IPv4 address found in command output")
	}

	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		ip := strings.TrimSpace(match[1])
		if _, isLoopback := loopbackAddressSet[ip]; isLoopback {
			continue
		}
		return ip, nil
	}

	return "", errors.New("only loopback or invalid IPv4 candidates found in command output")
}

func extractLinuxIPv4FromSSHConfig(output string) (string, error) {
	matches := sshConfigHostRegex.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", errors.New("no HostName entry found in ssh-config output")
	}

	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		hostName := strings.TrimSpace(match[1])
		parsedIP := net.ParseIP(hostName)
		if parsedIP == nil {
			continue
		}
		ipv4 := parsedIP.To4()
		if ipv4 == nil {
			continue
		}
		ip := ipv4.String()
		if _, isLoopback := loopbackAddressSet[ip]; isLoopback {
			continue
		}
		return ip, nil
	}

	return "", errors.New("no non-loopback IPv4 address found in ssh-config HostName entries")
}

func extractLinuxIPv4FromHostOutput(output string) (string, error) {
	matches := linuxIPv4Regex.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", errors.New("no IPv4 address found in command output")
	}

	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		ip := strings.TrimSpace(match[1])
		if _, isLoopback := loopbackAddressSet[ip]; isLoopback {
			continue
		}
		return ip, nil
	}

	return "", errors.New("only loopback or invalid IPv4 candidates found in command output")
}

func discoverUtmVMIPv4(projectDir string, vm alchemy_build.VirtualMachineConfig) (string, error) {
	return discoverUtmVMIPv4WithOptions(projectDir, vm, utmIPv4DiscoveryOptions{})
}

func discoverLinuxLibvirtVMIPv4(projectDir string, vm alchemy_build.VirtualMachineConfig) (string, error) {
	return discoverLinuxLibvirtVMIPv4WithOptions(projectDir, vm, linuxLibvirtIPv4DiscoveryOptions{})
}

func discoverLinuxLibvirtVMIPv4WithOptions(projectDir string, vm alchemy_build.VirtualMachineConfig, options linuxLibvirtIPv4DiscoveryOptions) (string, error) {
	options = withDefaultLinuxLibvirtIPv4DiscoveryOptions(options)

	domainName := alchemy_deploy.LinuxLibvirtDomainName(vm)
	libvirtURI := alchemy_deploy.LinuxLibvirtURI()

	var lastErr error
	for attempt := 1; attempt <= options.maxAttempts; attempt++ {
		ip, err := detectLinuxLibvirtVMIPv4(projectDir, domainName, libvirtURI, options.runCommand, options.commandTimeout)
		if err == nil {
			return ip, nil
		}
		lastErr = err

		if attempt < options.maxAttempts {
			options.sleep(options.retryInterval)
		}
	}

	return "", fmt.Errorf(
		"could not determine IPv4 address for libvirt VM %q after %d attempts over %s: %w",
		domainName,
		options.maxAttempts,
		time.Duration(options.maxAttempts-1)*options.retryInterval,
		lastErr,
	)
}

// syncLinuxLibvirtGuestClock sets the guest clock to the host time through the
// QEMU guest agent. A guest that was paused, or whose host slept, resumes with
// its old time, and apt then rejects repository metadata as "not valid yet".
// Failures only warn, so guests without the agent can still be provisioned.
func syncLinuxLibvirtGuestClock(projectDir string, vm alchemy_build.VirtualMachineConfig) {
	syncLinuxLibvirtGuestClockWithRunner(projectDir, vm, runCommandWithCombinedOutput)
}

func syncLinuxLibvirtGuestClockWithRunner(
	projectDir string,
	vm alchemy_build.VirtualMachineConfig,
	runCommand func(string, time.Duration, string, []string) (string, error),
) {
	domainName := alchemy_deploy.LinuxLibvirtDomainName(vm)
	output, err := runCommand(
		projectDir,
		linuxLibvirtGuestClockSyncTimeout,
		"virsh",
		[]string{"--connect", alchemy_deploy.LinuxLibvirtURI(), "domtime", domainName, "--now"},
	)
	if err != nil {
		log.Printf("warning: could not set the clock of libvirt VM %q to the host time: %v; output: %s", domainName, err, strings.TrimSpace(output))
		return
	}
	log.Printf("set the clock of libvirt VM %q to the host time", domainName)
}

func withDefaultLinuxLibvirtIPv4DiscoveryOptions(options linuxLibvirtIPv4DiscoveryOptions) linuxLibvirtIPv4DiscoveryOptions {
	if options.runCommand == nil {
		options.runCommand = runCommandWithCombinedOutput
	}
	if options.sleep == nil {
		options.sleep = time.Sleep
	}
	if options.retryInterval <= 0 {
		options.retryInterval = linuxLibvirtIPv4DiscoveryRetryInterval
	}
	if options.maxAttempts <= 0 {
		options.maxAttempts = int(linuxLibvirtIPv4DiscoveryRetryWindow/options.retryInterval) + 1
	}
	if options.commandTimeout <= 0 {
		options.commandTimeout = linuxLibvirtIPv4CommandTimeout
	}

	return options
}

func detectLinuxLibvirtVMIPv4(
	projectDir string,
	domainName string,
	libvirtURI string,
	runCommand func(string, time.Duration, string, []string) (string, error),
	commandTimeout time.Duration,
) (string, error) {
	sources := []string{
		linuxLibvirtDomifaddrSourceAgent,
		linuxLibvirtDomifaddrSourceLease,
	}

	var failures []string
	for _, source := range sources {
		output, err := runCommand(
			projectDir,
			commandTimeout,
			"virsh",
			[]string{"--connect", libvirtURI, "domifaddr", domainName, "--source", source},
		)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s lookup failed: %v; output: %s", source, err, strings.TrimSpace(output)))
			continue
		}

		ip, parseErr := extractLinuxIPv4FromHostOutput(output)
		if parseErr == nil {
			return ip, nil
		}

		failures = append(failures, fmt.Sprintf("%s lookup returned no IPv4 address: %v; output: %s", source, parseErr, strings.TrimSpace(output)))
	}

	return "", errors.New(strings.Join(failures, "; "))
}

func discoverUtmVMIPv4WithOptions(projectDir string, vm alchemy_build.VirtualMachineConfig, options utmIPv4DiscoveryOptions) (string, error) {
	useDefaultBudget := options.discoveryBudget <= 0
	options = withDefaultUtmIPv4DiscoveryOptions(options)

	configPath, err := utmConfigPlistPath(vm)
	if err != nil {
		return "", err
	}

	startTime := options.now()
	deadline := startTime.Add(options.discoveryBudget)

	content, err := readUtmConfigXML(projectDir, configPath, deadline, options)
	if err != nil {
		return "", err
	}

	macAddress, err := extractUtmMacAddressFromConfig(string(content))
	if err != nil {
		return "", fmt.Errorf("failed to extract UTM MAC address from %q: %w", configPath, err)
	}
	bridgeAttachments := alchemy_deploy.UtmConfigBridgeInterfaces(content)
	probeMode := "bridge"
	if len(bridgeAttachments) > 0 {
		probeMode = "bridged"
		if useDefaultBudget {
			options.discoveryBudget = utmBridgedIPv4DiscoveryBudget
			deadline = startTime.Add(options.discoveryBudget)
		}
	}
	if options.primeARPCache == nil {
		listInterfaces, dial := options.listInterfaces, options.dial
		options.primeARPCache = func(ctx context.Context) ([]string, error) {
			return primeUtmARPCache(ctx, bridgeAttachments, listInterfaces, dial)
		}
	}
	var servicePort int
	if options.waitForService {
		servicePort, err = resolveUtmGuestServicePort(projectDir, vm)
		if err != nil {
			return "", fmt.Errorf("could not resolve UTM guest service port: %w", err)
		}
	}

	var (
		uuid              string
		attempts          int
		lastLookupErr     error
		lastProbeErr      error
		probeRan          bool
		checkedInterfaces []string
		checkedSet        = make(map[string]struct{})
		seenCandidates    []string
		lastAddress       string
		primeNeeded       bool
	)

	recordCheckedInterfaces := func(ifaces []string) {
		for _, iface := range ifaces {
			if _, seen := checkedSet[iface]; seen {
				continue
			}
			checkedSet[iface] = struct{}{}
			checkedInterfaces = append(checkedInterfaces, iface)
		}
		sort.Strings(checkedInterfaces)
	}

	resolveNamedCandidates := func(candidates []string, leaseNote string) (string, bool, error) {
		if options.waitForService {
			seenCandidates = orderUtmProbeCandidates(seenCandidates, candidates)
			lastAddress = candidates[0]
		}
		if len(candidates) == 1 && !options.waitForService {
			return candidates[0], false, nil
		}
		port := servicePort
		if !options.waitForService {
			var portErr error
			port, portErr = resolveUtmGuestServicePort(projectDir, vm)
			if portErr != nil {
				return "", true, fmt.Errorf("could not resolve UTM guest service port for MAC %q candidates [%s]: %w",
					macAddress, strings.Join(candidates, ", "), portErr)
			}
		}
		return probeMultipleUtmCandidates(macAddress, candidates, nil, leaseNote, port, deadline, options)
	}

	runLookup := func() (string, bool, error) {
		attempts++
		primeNeeded = true
		var networks []*net.IPNet
		if vm.Name != "" {
			interfaces, _ := options.listInterfaces()
			networks = utmSharedBridgeNetworks(interfaces)
			agentNetworks := networks
			var ambiguousAttachment bool
			if len(bridgeAttachments) > 0 {
				agentNetworks, ambiguousAttachment = utmBridgedNetworks(interfaces, bridgeAttachments)
			}
			if len(agentNetworks) > 0 {
				if uuid == "" {
					uuid = readUtmBundleUUID(projectDir, configPath, deadline, options)
				}
				addresses := readUtmGuestAddresses(projectDir, uuid, agentNetworks, deadline, options)
				if ambiguousAttachment {
					// If multiple links could carry the address, verify the
					// neighbor belongs to this VM before trusting the route.
					addresses = slices.DeleteFunc(addresses, func(ip string) bool {
						return !utmNeighborHasMAC(projectDir, ip, macAddress, deadline, options)
					})
				}
				if len(addresses) > 0 {
					primeNeeded = false
					return resolveNamedCandidates(addresses, "addresses reported by the guest agent")
				}
			}
		}
		timeout := clampDurationToRemaining(options.arpCommandTimer, deadline.Sub(options.now()))
		if timeout == 0 {
			return "", false, context.DeadlineExceeded
		}
		output, lookupErr := options.runCommand(projectDir, timeout, "arp", []string{"-an"})
		var candidates []string
		if lookupErr != nil {
			lookupErr = fmt.Errorf("arp lookup failed: %w; output: %s", lookupErr, strings.TrimSpace(output))
		} else {
			candidates, lookupErr = extractIPv4CandidatesForMacAddress(output, macAddress)
			if lookupErr != nil {
				lookupErr = fmt.Errorf("could not determine IPv4 address for UTM MAC %q from arp output: %w", macAddress, lookupErr)
			}
		}

		if vm.Name != "" {
			if options.waitForService {
				seenCandidates = orderUtmProbeCandidates(seenCandidates, candidates)
			}
			matchingLeases, leaseNote := readUtmDHCPLeaseMatches(vm, candidates, func(ip string) bool {
				return inUtmSharedBridgeSubnet(ip, networks)
			}, options)
			// A hostname lease is only a hint: a recreated VM with the same name can
			// leave an unexpired lease for an address that now belongs to another
			// machine. Accept it only when the bundle MAC owns that address.
			verifiedLeases, rejectedLeases := verifyUtmLeaseNeighbors(projectDir, macAddress, matchingLeases, candidates, deadline, options)
			if len(rejectedLeases) > 0 {
				leaseNote = fmt.Sprintf("%s; lease address(es) [%s] not verified for MAC %q",
					leaseNote, strings.Join(rejectedLeases, ", "), macAddress)
			}
			switch {
			case len(verifiedLeases) > 0 && options.waitForService:
				primeNeeded = false
				return resolveNamedCandidates(orderUtmProbeCandidates(verifiedLeases, candidates), leaseNote)
			case len(verifiedLeases) == 1:
				return verifiedLeases[0], false, nil
			case len(candidates) > 0 || len(verifiedLeases) > 0:
				return resolveNamedCandidates(orderUtmProbeCandidates(verifiedLeases, candidates), leaseNote)
			}
		}
		if lookupErr != nil {
			return "", false, lookupErr
		}
		if len(candidates) == 1 {
			return candidates[0], false, nil
		}
		return resolveMultipleUtmARPCandidates(projectDir, vm, macAddress, candidates, deadline, options)
	}

	ip, terminal, lookupErr := runLookup()
	if lookupErr == nil {
		return ip, nil
	}
	if terminal {
		return "", lookupErr
	}
	lastLookupErr = lookupErr

	for options.maxAttempts <= 0 || attempts < options.maxAttempts {
		remaining := deadline.Sub(options.now())
		if remaining <= 0 {
			break
		}

		if primeNeeded {
			probeRan = true
			probeCtx, cancelProbe := context.WithDeadline(context.Background(), deadline)
			probedIfaces, probeErr := options.primeARPCache(probeCtx)
			cancelProbe()
			recordCheckedInterfaces(probedIfaces)
			lastProbeErr = probeErr
		}

		remaining = deadline.Sub(options.now())
		if remaining <= 0 {
			break
		}

		canContinueAfterLookup := remaining > options.retryInterval
		if canContinueAfterLookup {
			options.sleep(options.retryInterval)
			remaining = deadline.Sub(options.now())
			if remaining <= 0 {
				break
			}
		}

		ip, terminal, lookupErr := runLookup()
		if lookupErr == nil {
			return ip, nil
		}
		if terminal {
			return "", lookupErr
		}
		lastLookupErr = lookupErr

		if !canContinueAfterLookup {
			break
		}
	}

	if options.waitForService {
		if lastAddress == "" {
			lastAddress = "none"
		}
		return "", fmt.Errorf("timed out waiting %s for named UTM guest %q TCP port %d (candidates [%s], last address seen %s): %w",
			options.discoveryBudget, alchemy_build.InstanceName(vm), servicePort, strings.Join(seenCandidates, ", "), lastAddress, lastLookupErr)
	}

	elapsed := options.now().Sub(startTime)
	if elapsed < 0 {
		elapsed = 0
	}

	checkedSummary := "none"
	if !probeRan {
		checkedSummary = "none (probe not run)"
	} else if len(checkedInterfaces) > 0 {
		checkedSummary = strings.Join(checkedInterfaces, ", ")
	}

	if lastProbeErr != nil {
		return "", fmt.Errorf(
			"could not determine IPv4 address for UTM MAC %q after %d attempt(s) in %s (budget %s, checked %s interfaces: %s; ARP cache probe failed: %v): %w",
			macAddress,
			attempts,
			elapsed,
			options.discoveryBudget,
			probeMode,
			checkedSummary,
			lastProbeErr,
			lastLookupErr,
		)
	}

	return "", fmt.Errorf(
		"could not determine IPv4 address for UTM MAC %q after %d attempt(s) in %s (budget %s, checked %s interfaces: %s): %w",
		macAddress,
		attempts,
		elapsed,
		options.discoveryBudget,
		probeMode,
		checkedSummary,
		lastLookupErr,
	)
}

func withDefaultUtmIPv4DiscoveryOptions(options utmIPv4DiscoveryOptions) utmIPv4DiscoveryOptions {
	if options.readFile == nil {
		options.readFile = os.ReadFile
	}
	if options.runCommand == nil {
		options.runCommand = runCommandWithCombinedOutput
	}
	if options.listInterfaces == nil {
		options.listInterfaces = listUtmHostInterfaces
	}
	if options.now == nil {
		options.now = time.Now
	}
	if options.sleep == nil {
		options.sleep = time.Sleep
	}
	if options.dial == nil {
		options.dial = (&net.Dialer{}).DialContext
	}
	if options.dhcpLeasesPath == "" {
		options.dhcpLeasesPath = utmDHCPDLeasesPath
	}
	if options.discoveryBudget <= 0 {
		options.discoveryBudget = utmIPv4DiscoveryBudget
	}
	if options.retryInterval <= 0 {
		options.retryInterval = utmIPv4DiscoveryRetryInterval
	}
	if options.arpCommandTimer <= 0 {
		options.arpCommandTimer = utmIPv4ARPCommandTimeout
	}
	if options.candidateProbeTimeout <= 0 {
		options.candidateProbeTimeout = utmIPv4CandidateProbeTimeout
	}

	return options
}

func clampDurationToRemaining(desired time.Duration, remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return 0
	}
	if desired <= 0 || desired > remaining {
		return remaining
	}
	return desired
}

func utmConfigPlistPath(vm alchemy_build.VirtualMachineConfig) (string, error) {
	bundle, err := alchemy_build.UtmVirtualMachinePath(vm)
	if err != nil {
		return "", err
	}
	return filepath.Join(bundle, "config.plist"), nil
}

func extractUtmMacAddressFromConfig(content string) (string, error) {
	match := utmMacAddressRegex.FindStringSubmatch(content)
	if len(match) < 2 {
		return "", errors.New("no MacAddress entry found in config.plist")
	}

	return normalizeMACAddress(match[1])
}

func extractIPv4ForMacAddress(output string, targetMacAddress string) (string, error) {
	candidates, err := extractIPv4CandidatesForMacAddress(output, targetMacAddress)
	if err != nil {
		return "", err
	}
	return candidates[0], nil
}

func extractIPv4CandidatesForMacAddress(output string, targetMacAddress string) ([]string, error) {
	normalizedTargetMAC, err := normalizeMACAddress(targetMacAddress)
	if err != nil {
		return nil, fmt.Errorf("invalid target MAC address %q: %w", targetMacAddress, err)
	}

	matches := arpEntryRegex.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return nil, errors.New("no ARP entries found in command output")
	}

	var candidates []string
	seen := make(map[string]struct{})
	for _, match := range matches {
		if len(match) < 3 {
			continue
		}

		ip := strings.TrimSpace(match[1])
		if _, isLoopback := loopbackAddressSet[ip]; isLoopback {
			continue
		}
		parsedIP := net.ParseIP(ip)
		if parsedIP == nil || parsedIP.To4() == nil || parsedIP.IsLoopback() || parsedIP.IsUnspecified() {
			continue
		}

		rawMAC := strings.TrimSpace(match[2])
		if strings.EqualFold(rawMAC, "(incomplete)") || strings.EqualFold(rawMAC, "<incomplete>") {
			continue
		}

		normalizedCandidateMAC, normalizeErr := normalizeMACAddress(rawMAC)
		if normalizeErr != nil {
			continue
		}
		if normalizedCandidateMAC == normalizedTargetMAC {
			if _, exists := seen[ip]; !exists {
				seen[ip] = struct{}{}
				candidates = append(candidates, ip)
			}
		}
	}

	if len(candidates) == 0 {
		return nil, errors.New("no IPv4 address found for MAC address in arp output")
	}

	return candidates, nil
}

func normalizeMACAddress(value string) (string, error) {
	cleaned := strings.TrimSpace(strings.Trim(value, "<>"))
	if cleaned == "" {
		return "", errors.New("MAC address is empty")
	}

	separator := ":"
	switch {
	case strings.Contains(cleaned, ":"):
		separator = ":"
	case strings.Contains(cleaned, "-"):
		separator = "-"
	default:
		return "", fmt.Errorf("unsupported MAC address format %q", value)
	}

	parts := strings.Split(cleaned, separator)
	if len(parts) != 6 {
		return "", fmt.Errorf("expected 6 MAC address segments, got %d", len(parts))
	}

	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 || len(part) > 2 {
			return "", fmt.Errorf("invalid MAC address segment %q", part)
		}
		octet, err := strconv.ParseUint(part, 16, 8)
		if err != nil {
			return "", fmt.Errorf("invalid MAC address segment %q: %w", part, err)
		}
		normalized = append(normalized, fmt.Sprintf("%02x", octet))
	}

	return strings.Join(normalized, ":"), nil
}

func primeUtmARPCache(
	ctx context.Context,
	attachments []string,
	listInterfaces func() ([]utmHostInterface, error),
	dial func(context.Context, string, string) (net.Conn, error),
) ([]string, error) {
	interfaces, err := listInterfaces()
	if err != nil {
		return nil, err
	}

	targets := selectUtmProbeTargets(interfaces, attachments)
	if len(targets.CandidateIPs) == 0 {
		if len(attachments) > 0 {
			return targets.CheckedInterfaces, errors.New("no private IPv4 probe candidates found on active bridged host interfaces")
		}
		return targets.CheckedInterfaces, errors.New("no private IPv4 probe candidates found on active bridge* host interfaces")
	}

	if err := probeUtmCandidateIPsWithDialer(
		ctx,
		targets.CandidateIPs,
		utmIPv4ProbeDialTimeout,
		utmIPv4ProbeWorkerCount,
		dial,
	); err != nil {
		return targets.CheckedInterfaces, err
	}

	return targets.CheckedInterfaces, nil
}

func probeUtmCandidateIPsWithDialer(
	ctx context.Context,
	candidateIPs []string,
	dialTimeout time.Duration,
	workerCount int,
	dial func(context.Context, string, string) (net.Conn, error),
) error {
	if len(candidateIPs) == 0 {
		return errors.New("no private IPv4 probe candidates found")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dialTimeout <= 0 {
		dialTimeout = utmIPv4ProbeDialTimeout
	}
	if workerCount <= 0 {
		workerCount = utmIPv4ProbeWorkerCount
	}
	if workerCount > len(candidateIPs) {
		workerCount = len(candidateIPs)
	}

	targets := make(chan string)
	var workers sync.WaitGroup

	for workerIndex := 0; workerIndex < workerCount; workerIndex++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for candidateIP := range targets {
				if ctx.Err() != nil {
					return
				}
				dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
				address := net.JoinHostPort(candidateIP, strconv.Itoa(utmIPv4ProbePort))
				conn, err := dial(dialCtx, "tcp4", address)
				cancel()
				if err == nil {
					_ = conn.Close()
				}
			}
		}()
	}

sendLoop:
	for _, candidateIP := range candidateIPs {
		select {
		case <-ctx.Done():
			break sendLoop
		case targets <- candidateIP:
		}
	}
	close(targets)
	workers.Wait()

	return ctx.Err()
}

func listUtmHostInterfaces() ([]utmHostInterface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("failed to enumerate host network interfaces: %w", err)
	}

	result := make([]utmHostInterface, 0, len(interfaces))
	for _, iface := range interfaces {
		addrs, addrErr := iface.Addrs()
		if addrErr != nil {
			continue
		}
		result = append(result, utmHostInterface{
			Name:  iface.Name,
			Flags: iface.Flags,
			Addrs: addrs,
		})
	}
	return result, nil
}

func selectUtmProbeTargets(interfaces []utmHostInterface, attachments []string) utmProbeTargets {
	checkedSet := make(map[string]struct{})
	candidateSet := make(map[string]struct{})

	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if len(attachments) > 0 {
			if !isUtmBridgedAttachment(iface.Name, attachments) {
				continue
			}
			checkedSet[iface.Name] = struct{}{}
		} else if !isUTMBridgeInterfaceName(iface.Name) {
			continue
		}

		for _, addr := range iface.Addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}

			hostIP := ipNet.IP.To4()
			if hostIP == nil || !isPrivateIPv4(hostIP) {
				continue
			}

			candidates := probeCandidatesForHostNetwork(hostIP, ipNet.Mask)
			if len(candidates) == 0 {
				continue
			}

			checkedSet[iface.Name] = struct{}{}
			for _, candidateIP := range candidates {
				candidateSet[candidateIP] = struct{}{}
			}
		}
	}

	checkedInterfaces := make([]string, 0, len(checkedSet))
	for ifaceName := range checkedSet {
		checkedInterfaces = append(checkedInterfaces, ifaceName)
	}
	sort.Strings(checkedInterfaces)

	candidates := make([]string, 0, len(candidateSet))
	for candidateIP := range candidateSet {
		candidates = append(candidates, candidateIP)
	}
	sort.Strings(candidates)

	return utmProbeTargets{
		CheckedInterfaces: checkedInterfaces,
		CandidateIPs:      candidates,
	}
}

func isUTMBridgeInterfaceName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "bridge")
}

func probeCandidatesForHostNetwork(hostIP net.IP, mask net.IPMask) []string {
	ipv4 := hostIP.To4()
	if ipv4 == nil {
		return nil
	}

	ones, bits := mask.Size()
	if bits != net.IPv4len*8 || ones <= 0 {
		return nil
	}

	if ones < utmIPv4ProbeSubnetPrefixMinimum {
		mask = net.CIDRMask(utmIPv4ProbeSubnetPrefixMinimum, net.IPv4len*8)
	}

	networkAddress := ipv4.Mask(mask)
	broadcastAddress := make(net.IP, len(networkAddress))
	copy(broadcastAddress, networkAddress)
	for index := range broadcastAddress {
		broadcastAddress[index] |= ^mask[index]
	}

	start := ipv4ToUint32(networkAddress) + 1
	end := ipv4ToUint32(broadcastAddress) - 1
	hostValue := ipv4ToUint32(ipv4)

	if end < start {
		return nil
	}

	candidates := make([]string, 0, int(end-start+1))
	for candidateValue := start; candidateValue <= end; candidateValue++ {
		if candidateValue == hostValue {
			continue
		}
		candidates = append(candidates, uint32ToIPv4(candidateValue).String())
	}

	return candidates
}

func isPrivateIPv4(ip net.IP) bool {
	ipv4 := ip.To4()
	if ipv4 == nil {
		return false
	}

	switch {
	case ipv4[0] == 10:
		return true
	case ipv4[0] == 172 && ipv4[1] >= 16 && ipv4[1] <= 31:
		return true
	case ipv4[0] == 192 && ipv4[1] == 168:
		return true
	default:
		return false
	}
}

func ipv4ToUint32(ip net.IP) uint32 {
	ipv4 := ip.To4()
	if ipv4 == nil {
		return 0
	}

	return uint32(ipv4[0])<<24 | uint32(ipv4[1])<<16 | uint32(ipv4[2])<<8 | uint32(ipv4[3])
}

func uint32ToIPv4(value uint32) net.IP {
	return net.IPv4(
		byte(value>>24), // #nosec G115 -- IPv4 octet extraction intentionally truncates to the low 8 bits.
		byte(value>>16), // #nosec G115 -- IPv4 octet extraction intentionally truncates to the low 8 bits.
		byte(value>>8),  // #nosec G115 -- IPv4 octet extraction intentionally truncates to the low 8 bits.
		byte(value),     // #nosec G115 -- IPv4 octet extraction intentionally truncates to the low 8 bits.
	).To4()
}

func buildWindowsProvisionArgs(projectDir string, ip string, connectionConfig windowsAnsibleConnectionConfig, options ProvisionOptions) ([]string, func() error, error) {
	extraVars, err := buildWindowsProvisionExtraVars(connectionConfig)
	if err != nil {
		return nil, nil, err
	}

	return buildAnsibleProvisionArgs(projectDir, ip, extraVars, options)
}

func buildWindowsProvisionExtraVars(connectionConfig windowsAnsibleConnectionConfig) ([]byte, error) {
	extraVars := map[string]string{
		"ansible_user":            connectionConfig.User,
		"ansible_password":        connectionConfig.Password,
		"ansible_connection":      connectionConfig.Connection,
		"ansible_winrm_transport": connectionConfig.WinrmTransport,
		"ansible_port":            connectionConfig.Port,
	}
	if connectionConfig.WinrmScheme != "" {
		extraVars["ansible_winrm_scheme"] = connectionConfig.WinrmScheme
	}
	if connectionConfig.ServerCertValidation != "" {
		extraVars["ansible_winrm_server_cert_validation"] = connectionConfig.ServerCertValidation
	}
	if connectionConfig.WinrmOperationTimeoutSec != "" {
		extraVars["ansible_winrm_operation_timeout_sec"] = connectionConfig.WinrmOperationTimeoutSec
	}
	if connectionConfig.WinrmReadTimeoutSec != "" {
		extraVars["ansible_winrm_read_timeout_sec"] = connectionConfig.WinrmReadTimeoutSec
	}

	return json.Marshal(extraVars)
}

func buildSSHProvisionArgs(projectDir string, ip string, connectionConfig sshAnsibleConnectionConfig, options ProvisionOptions) ([]string, func() error, error) {
	extraVars, err := buildSSHProvisionExtraVars(connectionConfig)
	if err != nil {
		return nil, nil, err
	}

	return buildAnsibleProvisionArgs(projectDir, ip, extraVars, options)
}

func buildSSHProvisionExtraVars(connectionConfig sshAnsibleConnectionConfig) ([]byte, error) {
	extraVars := map[string]string{
		"ansible_user":       connectionConfig.User,
		"ansible_connection": connectionConfig.Connection,
	}
	if connectionConfig.Password != "" {
		extraVars["ansible_password"] = connectionConfig.Password
	}
	if connectionConfig.BecomePassword != "" {
		extraVars["ansible_become_password"] = connectionConfig.BecomePassword
	}
	if connectionConfig.Port != "" {
		extraVars["ansible_port"] = connectionConfig.Port
	}
	if connectionConfig.SshCommonArgs != "" {
		extraVars["ansible_ssh_common_args"] = connectionConfig.SshCommonArgs
	}
	if connectionConfig.SshTimeout != "" {
		extraVars["ansible_ssh_timeout"] = connectionConfig.SshTimeout
	}
	if connectionConfig.SshRetries != "" {
		extraVars["ansible_ssh_retries"] = connectionConfig.SshRetries
	}
	if connectionConfig.PrivateKeyFile != "" {
		extraVars["ansible_ssh_private_key_file"] = connectionConfig.PrivateKeyFile
	}
	if connectionConfig.ShellType != "" {
		extraVars["ansible_shell_type"] = connectionConfig.ShellType
	}
	if connectionConfig.ShellExecutable != "" {
		extraVars["ansible_shell_executable"] = connectionConfig.ShellExecutable
	}

	return json.Marshal(extraVars)
}

func ensureSSHPasswordAuthDependencies(connectionConfig sshAnsibleConnectionConfig) error {
	connection := strings.ToLower(strings.TrimSpace(connectionConfig.Connection))
	if connection != "ssh" || strings.TrimSpace(connectionConfig.Password) == "" {
		return nil
	}

	if runtimeGoos() == "windows" {
		return ensureCygwinSSHPassAvailable()
	}

	if _, err := lookPathProvisionCommand("sshpass"); err != nil {
		return fmt.Errorf(
			"sshpass is required for Ansible SSH password authentication with ansible_connection=ssh; install it (Ubuntu/Debian: sudo apt install sshpass) or configure a non-password SSH connection: %w",
			err,
		)
	}

	return nil
}

// On Windows, ansible-playbook runs inside Cygwin bash, so sshpass must be
// resolvable from the Cygwin login shell rather than the Windows PATH.
func ensureCygwinSSHPassAvailable() error {
	cygwinBashExecutable, err := getCygwinBashExecutable()
	if err != nil {
		return fmt.Errorf("failed to locate cygwin bash executable for sshpass preflight: %w", err)
	}

	output, err := runProvisionCommandWithCombinedOutputWithEnv(
		"",
		cygwinSSHPassPreflightTimeout,
		cygwinBashExecutable,
		[]string{"-l", "-c", "command -v sshpass"},
		nil,
	)
	if err != nil || strings.TrimSpace(output) == "" {
		if err == nil {
			err = errors.New("command -v sshpass returned no path")
		}
		return fmt.Errorf(
			"sshpass is required for Ansible SSH password authentication with ansible_connection=ssh, but it was not found in the Cygwin environment used to run Ansible (%s); install the Cygwin sshpass package (scripts/windows/sailwright-self-setup.ps1 installs it) or configure a non-password SSH connection: %w",
			cygwinBashExecutable,
			err,
		)
	}

	return nil
}

func buildLocalProvisionArgs(hostOs alchemy_build.HostOsType, options ProvisionOptions) ([]string, error) {
	defaultInventoryPath, defaultInventoryTarget, err := localProvisionInventory(hostOs, options.LocalWindowsProtocol)
	if err != nil {
		return nil, err
	}

	inventoryPath, inventoryTarget := resolveStaticInventoryPathAndTarget(defaultInventoryPath, defaultInventoryTarget, options)

	return buildStaticInventoryProvisionArgs(inventoryPath, inventoryTarget, options)
}

func buildAnsibleProvisionArgs(projectDir string, ip string, extraVars []byte, options ProvisionOptions) ([]string, func() error, error) {
	if err := ValidateProvisionVerbosity(options.Verbosity); err != nil {
		return nil, nil, err
	}

	extraVarsFile, err := os.CreateTemp(projectDir, ".ansible-extra-vars-*.json")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create ansible extra-vars temp file: %w", err)
	}
	extraVarsFilePath := extraVarsFile.Name()
	if _, err := extraVarsFile.Write(extraVars); err != nil {
		_ = extraVarsFile.Close()
		_ = os.Remove(extraVarsFilePath)
		return nil, nil, fmt.Errorf("failed to write ansible extra-vars temp file: %w", err)
	}
	if err := extraVarsFile.Close(); err != nil {
		_ = os.Remove(extraVarsFilePath)
		return nil, nil, fmt.Errorf("failed to close ansible extra-vars temp file: %w", err)
	}

	cleanup := func() error {
		err := os.Remove(extraVarsFilePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	playbookPath, err := resolveProvisionPlaybookPath(options)
	if err != nil {
		_ = cleanup()
		return nil, nil, err
	}

	args := []string{
		playbookPath,
		"-i",
		ip + ",",
		"-l",
		ip,
		"--extra-vars",
		"@" + filepath.Base(extraVarsFilePath),
	}

	args, err = appendProvisionCommandOptions(args, options)
	if err != nil {
		_ = cleanup()
		return nil, nil, err
	}

	return args, cleanup, nil
}

func buildStaticInventoryProvisionArgsWithExtraVars(projectDir string, inventoryPath string, inventoryTarget string, extraVars []byte, options ProvisionOptions) ([]string, func() error, error) {
	if err := ValidateProvisionVerbosity(options.Verbosity); err != nil {
		return nil, nil, err
	}

	extraVarsFile, err := os.CreateTemp(projectDir, ".ansible-extra-vars-*.json")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create ansible extra-vars temp file: %w", err)
	}
	extraVarsFilePath := extraVarsFile.Name()
	if _, err := extraVarsFile.Write(extraVars); err != nil {
		_ = extraVarsFile.Close()
		_ = os.Remove(extraVarsFilePath)
		return nil, nil, fmt.Errorf("failed to write ansible extra-vars temp file: %w", err)
	}
	if err := extraVarsFile.Close(); err != nil {
		_ = os.Remove(extraVarsFilePath)
		return nil, nil, fmt.Errorf("failed to close ansible extra-vars temp file: %w", err)
	}

	cleanup := func() error {
		err := os.Remove(extraVarsFilePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	playbookPath, err := resolveProvisionPlaybookPath(options)
	if err != nil {
		_ = cleanup()
		return nil, nil, err
	}

	args := []string{
		playbookPath,
		"-i",
		inventoryPath,
	}
	if inventoryTarget != "" {
		args = append(args, "-l", inventoryTarget)
	}
	args = append(args, "--extra-vars", "@"+filepath.Base(extraVarsFilePath))

	args, err = appendProvisionCommandOptions(args, options)
	if err != nil {
		_ = cleanup()
		return nil, nil, err
	}

	return args, cleanup, nil
}

func buildStaticInventoryProvisionArgs(inventoryPath string, inventoryTarget string, options ProvisionOptions) ([]string, error) {
	playbookPath, err := resolveProvisionPlaybookPath(options)
	if err != nil {
		return nil, err
	}

	args := []string{
		playbookPath,
		"-i",
		inventoryPath,
	}
	if inventoryTarget != "" {
		args = append(args, "-l", inventoryTarget)
	}

	return appendProvisionCommandOptions(args, options)
}

func appendProvisionCommandOptions(args []string, options ProvisionOptions) ([]string, error) {
	if err := ValidateProvisionVerbosity(options.Verbosity); err != nil {
		return nil, err
	}
	if options.Verbosity > 0 {
		args = append(args, "-"+strings.Repeat("v", options.Verbosity))
	}
	if options.Check {
		args = append(args, "--check")
	}
	if options.AskBecomePass {
		// ansible-playbook prompts on /dev/tty, so this works although the command
		// runner leaves stdin detached and pipes stdout/stderr into the logs.
		args = append(args, "--ask-become-pass")
	}
	if len(options.ExtraArgs) > 0 {
		args = append(args, options.ExtraArgs...)
	}

	return args, nil
}

func resolveStaticInventoryPathAndTarget(defaultInventoryPath string, defaultInventoryTarget string, options ProvisionOptions) (string, string) {
	if inventoryPath := strings.TrimSpace(options.InventoryPath); inventoryPath != "" {
		return inventoryPath, ""
	}

	return defaultInventoryPath, defaultInventoryTarget
}

func resolveProvisionPlaybookPath(options ProvisionOptions) (string, error) {
	playbookPath := strings.TrimSpace(options.PlaybookPath)
	if playbookPath != "" && (options.PlaybookPathExplicit || playbookPath != defaultProvisionPlaybook) {
		return playbookPath, nil
	}

	directories := alchemy_build.GetDirectoriesInstance()
	projectDir := directories.ProjectDir
	if projectDir == "" {
		projectDir = directories.GetDirectories().ProjectDir
	}

	configuredPlaybookPath, ok, err := resolveConfiguredProvisionPlaybookPath(projectDir)
	if err != nil {
		return "", err
	}
	if ok {
		return configuredPlaybookPath, nil
	}

	if playbookPath != "" {
		return playbookPath, nil
	}

	return defaultProvisionPlaybook, nil
}

func localProvisionInventory(hostOs alchemy_build.HostOsType, protocol LocalWindowsProvisionProtocol) (string, string, error) {
	switch hostOs {
	case alchemy_build.HostOsWindows:
		switch normalizeLocalWindowsProvisionProtocol(protocol) {
		case LocalWindowsProvisionProtocolSSH:
			return localWindowsSSHInventoryPath, localWindowsSSHInventoryTarget, nil
		default:
			return localWindowsWinRMInventoryPath, localWindowsWinRMInventoryTarget, nil
		}
	case alchemy_build.HostOsDarwin, alchemy_build.HostOsLinux:
		return localUnixInventoryPath, localUnixInventoryTarget, nil
	default:
		return "", "", fmt.Errorf("local provision is not implemented for host OS %s", hostOs)
	}
}

func normalizeProvisionOptions(options ProvisionOptions) ProvisionOptions {
	options.LocalWindowsProtocol = normalizeLocalWindowsProvisionProtocol(options.LocalWindowsProtocol)
	return options
}

func normalizeLocalWindowsProvisionProtocol(protocol LocalWindowsProvisionProtocol) LocalWindowsProvisionProtocol {
	normalized := strings.ToLower(strings.TrimSpace(string(protocol)))
	if normalized == "" {
		return DefaultLocalWindowsProvisionProtocol()
	}

	return LocalWindowsProvisionProtocol(normalized)
}

func loadWindowsHypervAnsibleConnectionConfig(projectDir string) (windowsAnsibleConnectionConfig, error) {
	return loadWindowsAnsibleConnectionConfig(projectDir, windowsAnsibleConnectionEnvVars{
		User:           hypervWindowsAnsibleUserEnvVar,
		Password:       hypervWindowsAnsiblePasswordEnvVar,
		Connection:     hypervWindowsAnsibleConnectionEnvVar,
		WinrmTransport: hypervWindowsAnsibleWinrmTransportEnvVar,
		Port:           hypervWindowsAnsiblePortEnvVar,
	})
}

func loadWindowsUtmAnsibleConnectionConfig(projectDir string) (windowsAnsibleConnectionConfig, error) {
	return loadWindowsAnsibleConnectionConfig(projectDir, windowsAnsibleConnectionEnvVars{
		User:           utmWindowsAnsibleUserEnvVar,
		Password:       utmWindowsAnsiblePasswordEnvVar,
		Connection:     utmWindowsAnsibleConnectionEnvVar,
		WinrmTransport: utmWindowsAnsibleWinrmTransportEnvVar,
		Port:           utmWindowsAnsiblePortEnvVar,
	})
}

func loadWindowsLibvirtAnsibleConnectionConfig(projectDir string) (windowsAnsibleConnectionConfig, error) {
	return loadWindowsAnsibleConnectionConfig(projectDir, windowsAnsibleConnectionEnvVars{
		User:           libvirtWindowsAnsibleUserEnvVar,
		Password:       libvirtWindowsAnsiblePasswordEnvVar,
		Connection:     libvirtWindowsAnsibleConnectionEnvVar,
		WinrmTransport: libvirtWindowsAnsibleWinrmTransportEnvVar,
		Port:           libvirtWindowsAnsiblePortEnvVar,
	})
}

func loadWindowsAnsibleConnectionConfig(projectDir string, envVars windowsAnsibleConnectionEnvVars) (windowsAnsibleConnectionConfig, error) {
	envFilePath := filepath.Join(projectDir, ".env")
	valuesFromFile, err := parseDotEnvFile(envFilePath)
	if err != nil {
		return windowsAnsibleConnectionConfig{}, err
	}

	connectionConfig := windowsAnsibleConnectionConfig{
		User:           defaultIfEmpty(resolveEnvValue(envVars.User, valuesFromFile), defaultWindowsGuestUser),
		Password:       defaultIfEmpty(resolveEnvValue(envVars.Password, valuesFromFile), defaultWindowsGuestPassword),
		Connection:     defaultIfEmpty(resolveEnvValue(envVars.Connection, valuesFromFile), "winrm"),
		WinrmTransport: defaultIfEmpty(resolveEnvValue(envVars.WinrmTransport, valuesFromFile), "basic"),
		Port:           defaultIfEmpty(resolveEnvValue(envVars.Port, valuesFromFile), "5985"),
	}

	return connectionConfig, nil
}

func loadUbuntuHypervAnsibleConnectionConfig(projectDir string) (sshAnsibleConnectionConfig, error) {
	return loadUbuntuAnsibleConnectionConfig(projectDir, sshAnsibleConnectionEnvVars{
		User:           hypervUbuntuAnsibleUserEnvVar,
		Password:       hypervUbuntuAnsiblePasswordEnvVar,
		BecomePassword: hypervUbuntuAnsibleBecomePasswordEnvVar,
		Connection:     hypervUbuntuAnsibleConnectionEnvVar,
		SshCommonArgs:  hypervUbuntuAnsibleSshCommonArgsEnvVar,
		SshTimeout:     hypervUbuntuAnsibleSshTimeoutEnvVar,
		SshRetries:     hypervUbuntuAnsibleSshRetriesEnvVar,
	})
}

func loadUbuntuUtmAnsibleConnectionConfig(projectDir string) (sshAnsibleConnectionConfig, error) {
	return loadUbuntuAnsibleConnectionConfig(projectDir, sshAnsibleConnectionEnvVars{
		User:           utmUbuntuAnsibleUserEnvVar,
		Password:       utmUbuntuAnsiblePasswordEnvVar,
		BecomePassword: utmUbuntuAnsibleBecomePasswordEnvVar,
		Connection:     utmUbuntuAnsibleConnectionEnvVar,
		SshCommonArgs:  utmUbuntuAnsibleSshCommonArgsEnvVar,
		SshTimeout:     utmUbuntuAnsibleSshTimeoutEnvVar,
		SshRetries:     utmUbuntuAnsibleSshRetriesEnvVar,
	})
}

func loadUbuntuLibvirtAnsibleConnectionConfig(projectDir string) (sshAnsibleConnectionConfig, error) {
	return loadUbuntuAnsibleConnectionConfig(projectDir, sshAnsibleConnectionEnvVars{
		User:           libvirtUbuntuAnsibleUserEnvVar,
		Password:       libvirtUbuntuAnsiblePasswordEnvVar,
		BecomePassword: libvirtUbuntuAnsibleBecomePasswordEnvVar,
		Connection:     libvirtUbuntuAnsibleConnectionEnvVar,
		SshCommonArgs:  libvirtUbuntuAnsibleSshCommonArgsEnvVar,
		SshTimeout:     libvirtUbuntuAnsibleSshTimeoutEnvVar,
		SshRetries:     libvirtUbuntuAnsibleSshRetriesEnvVar,
	})
}

func loadUbuntuAnsibleConnectionConfig(projectDir string, envVars sshAnsibleConnectionEnvVars) (sshAnsibleConnectionConfig, error) {
	envFilePath := filepath.Join(projectDir, ".env")
	valuesFromFile, err := parseDotEnvFile(envFilePath)
	if err != nil {
		return sshAnsibleConnectionConfig{}, err
	}

	password := defaultIfEmpty(resolveEnvValue(envVars.Password, valuesFromFile), defaultUbuntuGuestPassword)
	connectionConfig := sshAnsibleConnectionConfig{
		User:           defaultIfEmpty(resolveEnvValue(envVars.User, valuesFromFile), "packer"),
		Password:       password,
		BecomePassword: defaultIfEmpty(resolveEnvValue(envVars.BecomePassword, valuesFromFile), password),
		Connection:     defaultIfEmpty(resolveEnvValue(envVars.Connection, valuesFromFile), "ssh"),
		SshCommonArgs: defaultIfEmpty(
			resolveEnvValue(envVars.SshCommonArgs, valuesFromFile),
			defaultAnsibleSSHCommonArgs,
		),
		SshTimeout: defaultIfEmpty(resolveEnvValue(envVars.SshTimeout, valuesFromFile), "120"),
		SshRetries: defaultIfEmpty(resolveEnvValue(envVars.SshRetries, valuesFromFile), "3"),
	}

	return connectionConfig, nil
}

func loadMacOSTartAnsibleConnectionConfig(projectDir string) (sshAnsibleConnectionConfig, error) {
	envFilePath := filepath.Join(projectDir, ".env")
	valuesFromFile, err := parseDotEnvFile(envFilePath)
	if err != nil {
		return sshAnsibleConnectionConfig{}, err
	}

	password := defaultIfEmpty(
		resolveEnvValue(tartMacOSAnsiblePasswordEnvVar, valuesFromFile),
		defaultTartGuestPassword,
	)
	connectionConfig := sshAnsibleConnectionConfig{
		User: defaultIfEmpty(
			resolveEnvValue(tartMacOSAnsibleUserEnvVar, valuesFromFile),
			defaultTartGuestUser,
		),
		Password:       password,
		BecomePassword: defaultIfEmpty(resolveEnvValue(tartMacOSAnsibleBecomePasswordEnvVar, valuesFromFile), password),
		Connection:     defaultIfEmpty(resolveEnvValue(tartMacOSAnsibleConnectionEnvVar, valuesFromFile), "ssh"),
		SshCommonArgs: defaultIfEmpty(
			resolveEnvValue(tartMacOSAnsibleSshCommonArgsEnvVar, valuesFromFile),
			defaultAnsibleSSHCommonArgs,
		),
		SshTimeout: defaultIfEmpty(resolveEnvValue(tartMacOSAnsibleSshTimeoutEnvVar, valuesFromFile), "120"),
		SshRetries: defaultIfEmpty(resolveEnvValue(tartMacOSAnsibleSshRetriesEnvVar, valuesFromFile), "3"),
	}

	return connectionConfig, nil
}

func parseDotEnvFile(dotEnvPath string) (map[string]string, error) {
	// #nosec G304 -- dotEnvPath is derived from the repository project directory, not arbitrary user input.
	content, err := os.ReadFile(dotEnvPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("failed to read %q: %w", dotEnvPath, err)
	}

	values := make(map[string]string)
	lines := strings.Split(string(content), "\n")
	for lineNumber, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}

		key, value, hasSeparator := strings.Cut(line, "=")
		if !hasSeparator {
			return nil, fmt.Errorf("invalid .env format at %s:%d: expected KEY=VALUE", dotEnvPath, lineNumber+1)
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" {
			return nil, fmt.Errorf("invalid .env format at %s:%d: key must not be empty", dotEnvPath, lineNumber+1)
		}

		parsedValue, parseErr := parseDotEnvValue(value)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid .env value for %q at %s:%d: %w", key, dotEnvPath, lineNumber+1, parseErr)
		}
		values[key] = parsedValue
	}

	return values, nil
}

func parseDotEnvValue(value string) (string, error) {
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		unquoted, err := strconv.Unquote(value)
		if err != nil {
			return "", err
		}
		return unquoted, nil
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return value[1 : len(value)-1], nil
	}
	return value, nil
}

func resolveEnvValue(key string, valuesFromFile map[string]string) string {
	if envValue, exists := os.LookupEnv(key); exists {
		trimmed := strings.TrimSpace(envValue)
		if trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(valuesFromFile[key])
}

func defaultIfEmpty(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func runAnsibleProvisionCommand(projectDir string, args []string, timeout time.Duration, logPrefix string) error {
	playbookPath := ""
	if len(args) > 0 {
		playbookPath = args[0]
	}

	runtimeEnv, err := ansibleRuntimeEnvForProjectPlaybook(projectDir, playbookPath)
	if err != nil {
		return fmt.Errorf("failed to prepare ansible role sources: %w", err)
	}

	// Ansible exits 0 even when no host matched at all, so inspect the
	// streamed output to fail such no-op runs.
	noHosts := &ansibleNoHostsDetector{}

	var runErr error
	if runtime.GOOS == "windows" {
		runErr = runAnsibleViaCygwinBash(projectDir, args, timeout, logPrefix, runtimeEnv, noHosts.observe)
	} else {
		runErr = runCommandWithStreamingLogsWithEnvAndObserver(
			projectDir,
			timeout,
			"ansible-playbook",
			args,
			runtimeEnv,
			logPrefix,
			noHosts.observe,
		)
	}

	if runErr != nil {
		return runErr
	}

	if noHosts.matchedNoHosts() {
		return ansibleNoHostsMatchedError(args)
	}

	return nil
}

func runAnsibleViaCygwinBash(workingDir string, ansibleArgs []string, timeout time.Duration, logPrefix string, runtimeEnv []string, onLine func(line string)) error {
	cygwinWorkingDir, err := windowsPathToCygwinPath(workingDir)
	if err != nil {
		return fmt.Errorf("failed to convert working directory to cygwin path: %w", err)
	}
	cygwinBashExecutable, err := getCygwinBashExecutable()
	if err != nil {
		return fmt.Errorf("failed to locate cygwin bash executable: %w", err)
	}

	cygwinArgs, err := ansibleArgsForCygwin(ansibleArgs)
	if err != nil {
		return err
	}

	quotedArgs := make([]string, 0, len(cygwinArgs))
	for _, arg := range cygwinArgs {
		quotedArgs = append(quotedArgs, bashSingleQuote(arg))
	}

	bashCommand := "cd " + bashSingleQuote(cygwinWorkingDir) + " && ansible-playbook " + strings.Join(quotedArgs, " ")

	return runCommandWithStreamingLogsWithEnvAndObserver(
		workingDir,
		timeout,
		cygwinBashExecutable,
		[]string{"-l", "-c", bashCommand},
		runtimeEnv,
		logPrefix,
		onLine,
	)
}

func ansibleArgsForCygwin(ansibleArgs []string) ([]string, error) {
	cygwinArgs := append([]string(nil), ansibleArgs...)
	if len(cygwinArgs) == 0 {
		return cygwinArgs, nil
	}

	if err := convertCygwinPathArgument(cygwinArgs, 0, "playbook path"); err != nil {
		return nil, err
	}

	for index, arg := range cygwinArgs {
		if index+1 >= len(cygwinArgs) {
			continue
		}
		switch arg {
		case "-i", "--inventory", "--inventory-file":
			if err := convertCygwinPathArgument(cygwinArgs, index+1, "inventory path"); err != nil {
				return nil, err
			}
		}
	}

	return cygwinArgs, nil
}

func convertCygwinPathArgument(args []string, index int, label string) error {
	if !isDriveLetterWindowsPath(args[index]) {
		return nil
	}
	convertedPath, err := windowsPathToCygwinPath(args[index])
	if err != nil {
		return fmt.Errorf("failed to convert %s to cygwin path: %w", label, err)
	}
	args[index] = convertedPath
	return nil
}

func isDriveLetterWindowsPath(path string) bool {
	trimmed := strings.TrimSpace(path)
	if len(trimmed) < 2 || trimmed[1] != ':' {
		return false
	}
	drive := trimmed[0]
	return (drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')
}

func getCygwinBashExecutable() (string, error) {
	if configuredPath := strings.TrimSpace(os.Getenv("CYGWIN_BASH_PATH")); configuredPath != "" {
		resolvedPath := resolveCygwinBashPath(configuredPath)
		if err := validateCygwinBashExecutable(resolvedPath); err != nil {
			return "", fmt.Errorf("CYGWIN_BASH_PATH is set to %q (resolved to %q), but cygwin bash is unavailable: %w", configuredPath, resolvedPath, err)
		}
		return resolvedPath, nil
	}
	if configuredTerminalPath := strings.TrimSpace(os.Getenv("CYGWIN_TERMINAL_PATH")); configuredTerminalPath != "" {
		resolvedPath := resolveCygwinBashPath(configuredTerminalPath)
		if err := validateCygwinBashExecutable(resolvedPath); err != nil {
			return "", fmt.Errorf("CYGWIN_TERMINAL_PATH is set to %q (resolved to %q), but cygwin bash is unavailable: %w", configuredTerminalPath, resolvedPath, err)
		}
		return resolvedPath, nil
	}

	candidates := []string{
		`C:\tools\cygwin\bin\bash.exe`,
		`C:\cygwin64\bin\bash.exe`,
	}
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("cygwin bash executable not found; checked %q and %q. Install Cygwin or set CYGWIN_BASH_PATH (or CYGWIN_TERMINAL_PATH) to your cygwin bash.exe", candidates[0], candidates[1])
}

func validateCygwinBashExecutable(path string) error {
	// #nosec G703 -- this validates an operator-configured executable path before use.
	fileInfo, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fileInfo.IsDir() {
		return fmt.Errorf("expected executable file but found directory")
	}
	return nil
}

func resolveCygwinBashPath(path string) string {
	cleaned := strings.TrimSpace(path)
	lastSeparatorIndex := strings.LastIndexAny(cleaned, `/\`)
	baseName := cleaned
	dirName := ""
	if lastSeparatorIndex >= 0 {
		dirName = cleaned[:lastSeparatorIndex]
		baseName = cleaned[lastSeparatorIndex+1:]
	}

	if strings.EqualFold(baseName, "mintty.exe") {
		if dirName == "" {
			return "bash.exe"
		}
		separator := `\`
		if strings.Contains(cleaned, "/") && !strings.Contains(cleaned, `\`) {
			separator = "/"
		}
		return strings.TrimRight(dirName, `/\`) + separator + "bash.exe"
	}
	return cleaned
}

func windowsPathToCygwinPath(windowsPath string) (string, error) {
	normalized := strings.TrimSpace(windowsPath)
	normalized = strings.ReplaceAll(normalized, "/", `\`)
	if len(normalized) < 2 || normalized[1] != ':' {
		return "", fmt.Errorf("expected drive-letter windows path, got %q", windowsPath)
	}

	drive := strings.ToLower(normalized[:1])
	rest := normalized[2:]
	rest = strings.TrimPrefix(rest, `\`)
	rest = strings.ReplaceAll(rest, `\`, "/")
	if rest == "" {
		return "/cygdrive/" + drive, nil
	}

	return "/cygdrive/" + drive + "/" + rest, nil
}

func bashSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func ansibleColorEnv() []string {
	return []string{
		"ANSIBLE_FORCE_COLOR=true",
		"PY_COLORS=1",
		"TERM=xterm-256color",
	}
}

func ansibleRuntimeEnv() []string {
	env := ansibleColorEnv()
	if runtime.GOOS == "darwin" {
		env = append(env, "OBJC_DISABLE_INITIALIZE_FORK_SAFETY=YES")
	}
	return env
}
