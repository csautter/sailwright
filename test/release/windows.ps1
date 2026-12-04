<#
Release test phases for Windows hosts. See test/release/README.md.

    powershell -NoProfile -ExecutionPolicy Bypass -File test\release\windows.ps1 <phase> [<phase>...]

Run from an elevated PowerShell in the checkout (Hyper-V cmdlets need it).
Each phase is one approval: read it once, run it, then read
test\release\out\<host>-<date>\<phase>\summary.md. Settings come from
test\release\release.env.ps1 (copy release.env.ps1.example). Phases never
print guest passwords and never touch VMs that existed before the run.
#>
param([Parameter(ValueFromRemainingArguments = $true)] [string[]]$Phases)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'lib\rt.ps1')
$envFile = Join-Path $PSScriptRoot 'release.env.ps1'
if (Test-Path $envFile) { . $envFile }

function Get-Setting([string]$Name, [string]$Default = '') {
    $value = [Environment]::GetEnvironmentVariable($Name)
    if ($value) { $value } else { $Default }
}

$HostArch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$Repo = $script:RtRepoRoot
$Commit = (& git -C $Repo rev-parse --short HEAD 2>$null)
$Version = Get-Setting RT_VERSION "local-$Commit"
$BinDir = Get-Setting RT_BIN_DIR (Join-Path $Repo "dist\windows-$HostArch")
$Bin = Join-Path $BinDir 'sailwright.exe'
$Gw = Join-Path $BinDir 'sailwright-gateway.exe'
if (-not $env:RT_RUN_DIR) { $env:RT_RUN_DIR = Join-Path $script:RtKitDir ("out\{0}-{1}" -f (Get-RtHost), (Get-Date -Format yyyyMMdd)) }
$RunDir = $env:RT_RUN_DIR
# Checks run in the repository root, the kit in the caller's location: a relative
# path would name two directories. Refuse it before anything is written.
$pathProblem = Get-RtAbsolutePathProblem RT_RUN_DIR $RunDir
if (-not $pathProblem -and $env:RT_APPDATA -notin @('', 'default', 'reuse')) { $pathProblem = Get-RtAbsolutePathProblem RT_APPDATA $env:RT_APPDATA }
if ($pathProblem) { Write-Error $pathProblem; exit 2 }
$AppData = Get-Setting RT_APPDATA (Join-Path $RunDir 'appdata')
# Packer and Vagrant put Hyper-V scratch VMs and disks under TEMP. The kit points
# TEMP into the run directory, so leftovers of an aborted build belong to the run
# and the cleanup phase can find them without guessing.
$RunTemp = Join-Path $RunDir 'tmp'
$Target = Get-Setting RT_TARGET 'ubuntu/server/amd64'
$GatewayPort = Get-Setting RT_GATEWAY_PORT '7399'
$Parts = $Target.Split('/')
$TOs, $TType, $TArch = $Parts[0], $Parts[1], $Parts[2]
$TargetArgs = @($TOs, '--arch', $TArch)
if ($TType) { $TargetArgs += @('--type', $TType) }
$HyperVName = Get-Setting RT_HYPERV_VM_NAME ("linux-{0}-{1}-packer" -f $TOs, $TType)
$Insecure = if ((Get-Setting RT_ALLOW_INSECURE_CREDENTIALS) -eq '1') { @('--allow-insecure-credentials') } else { @() }

function Get-AppDataEnv {
    New-Item -ItemType Directory -Force -Path $RunTemp | Out-Null
    $envs = @{ TEMP = $RunTemp; TMP = $RunTemp }
    if ($AppData -ne 'default') { $envs['DEV_ALCHEMY_APP_DATA_DIR'] = $AppData }
    $envs
}
# Get-AppDataRoot is the app data directory the CLI uses in the phases. With
# RT_APPDATA=default the CLI keeps an inherited DEV_ALCHEMY_APP_DATA_DIR.
function Get-AppDataRoot {
    if ($AppData -ne 'default') { return $AppData }
    if ($env:DEV_ALCHEMY_APP_DATA_DIR) { return $env:DEV_ALCHEMY_APP_DATA_DIR }
    Join-Path $env:LOCALAPPDATA 'dev-alchemy'
}

# The provenance of every phase summary: the product tree of the checkout (all of
# HEAD except test/ and docs/, which may differ from the candidate) and the target.
# The report combines only summaries with the same provenance.
$ProductTree = ''
$tree = @(& git -C $Repo ls-tree HEAD 2>$null | Where-Object { $_ -notmatch "`t(test|docs)$" })
if ($tree.Count) {
    $sha = [Security.Cryptography.SHA256]::Create()
    $ProductTree = (-join ($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($tree -join "`n")) | ForEach-Object { $_.ToString('x2') })).Substring(0, 16)
}
# Without a product tree nothing can be matched, so the summaries say 'none'.
$script:RtProvenance = { if ($ProductTree) { "product $ProductTree, target $Target" } else { '' } }
# The binaries under test, read when a phase completes (the kit phase builds them).
$script:RtBinary = { Get-RtFileIdentity @($Bin, $Gw) }

# Test-TargetBuilt tells whether the app data dir AppDir holds a usable build
# artifact of the target (complete, or unverified from an older version). 'default'
# probes with the phases' own environment.
function Test-TargetBuilt([string]$AppDir) {
    $envs = if ($AppDir -eq 'default') { @{} } else { @{ DEV_ALCHEMY_APP_DATA_DIR = $AppDir } }
    $result = Invoke-RtProcess -File $Bin -Arguments @('build', 'list', '--json') -Env $envs -TimeoutSec 600
    try {
        foreach ($t in ($result.Stdout | ConvertFrom-Json).targets) {
            if ($t.os -eq $TOs -and ([string]$t.type) -eq $TType -and $t.arch -eq $TArch) { return ([string]$t.fields.build -in @('exists', 'unverified')) }
        }
    } catch { Write-Verbose "build list of $AppDir unreadable: $($_.Exception.Message)" }
    $false
}

# Find-BuiltAppData lists the app data dirs of other run directories next to this
# one that hold a complete build of the target, newest first.
function Find-BuiltAppData {
    $parent = Split-Path -Parent $RunDir
    foreach ($run in @(Get-ChildItem -Directory -LiteralPath $parent -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)) {
        $dir = Join-Path $run.FullName 'appdata'
        if ($run.FullName -ne $RunDir -and (Test-Path -LiteralPath $dir) -and (Test-TargetBuilt $dir)) { $dir }
    }
}

# RT_APPDATA=reuse takes the app data of the newest other run directory that built
# the target, so a rerun of vm or gateway in a fresh run directory finds the
# artifact without copying paths around.
if ($AppData -eq 'reuse') {
    if (-not (Test-Path $Bin)) { Write-Error "RT_APPDATA=reuse needs the binary under test ($Bin); run the kit phase first."; exit 2 }
    $AppData = @(Find-BuiltAppData)[0]
    if (-not $AppData) { Write-Error "RT_APPDATA=reuse: no run directory next to $RunDir holds a build of $Target; run the build phase or set RT_APPDATA to an app data path."; exit 2 }
    Write-Host "RT_APPDATA=reuse: using $AppData"
}

# Assert-TargetBuilt records whether the selected app data holds the build of the
# target. Without it every VM check fails with a Vagrant error about a missing .box,
# so the vm and gateway phases stop at once and name the run directories that
# have one.
function Assert-TargetBuilt([string]$Id) {
    $appDir = Get-AppDataRoot
    if (Test-TargetBuilt $(if ($AppData -eq 'default') { 'default' } else { $appDir })) { Add-RtPass $Id "build artifact of $Target in the app data" $appDir; return $true }
    $found = @(Find-BuiltAppData)
    $hint = if ($found.Count) { "set RT_APPDATA=reuse or RT_APPDATA=$($found[0])" } else { 'run the build phase first' }
    Add-RtFail $Id "build artifact of $Target in the app data" "none in $appDir; $hint"
    $false
}

# Sw runs a CLI check with the selected app data.
function Sw([string]$Id, [string]$Desc, [string[]]$Arguments, [hashtable]$Extra = @{}, [int]$TimeoutSec = 3600, [string[]]$Match = @(), [string[]]$NoMatch = @(), [switch]$NonZero, [switch]$AnyExit, [scriptblock]$Json) {
    $envs = Get-AppDataEnv
    foreach ($key in $Extra.Keys) { $envs[$key] = $Extra[$key] }
    Invoke-RtCheck -Id $Id -Desc $Desc -File $Bin -Arguments $Arguments -Env $envs -TimeoutSec $TimeoutSec -Match $Match -NoMatch $NoMatch -NonZero:$NonZero -AnyExit:$AnyExit -Json $Json
}

function Get-TargetField([string]$Command, [string]$Field) {
    $envs = Get-AppDataEnv
    $result = Invoke-RtProcess -File $Bin -Arguments @($Command, 'list', '--json') -Env $envs -TimeoutSec 600
    try {
        $listing = $result.Stdout | ConvertFrom-Json
        foreach ($t in $listing.targets) {
            if ($t.os -eq $TOs -and ([string]$t.type) -eq $TType -and $t.arch -eq $TArch) { return [string]$t.fields.$Field }
        }
    } catch { Write-Verbose "$Command list unreadable: $($_.Exception.Message)" }
    ''
}

function Get-InstanceId {
    $result = Invoke-RtProcess -File $Bin -Arguments (@('vm', 'identity') + $TargetArgs) -Env (Get-AppDataEnv) -TimeoutSec 600
    try { [string]($result.Stdout | ConvertFrom-Json).instance_id } catch { '' }
}

function Get-E2EEnv {
    $envs = Get-AppDataEnv
    $envs['SAILWRIGHT_E2E_BIN'] = $Bin
    $envs['SAILWRIGHT_E2E_TARGET'] = $Target
    if ($env:RT_PULL_REF) { $envs['SAILWRIGHT_E2E_PULL_REF'] = $env:RT_PULL_REF }
    if ($Insecure.Count) { $envs['SAILWRIGHT_E2E_ALLOW_INSECURE_CREDENTIALS'] = '1' }
    $envs
}

function Assert-Bin { if (-not (Test-Path $Bin) -or -not (Test-Path $Gw)) { throw "Missing $Bin or $Gw; run the kit phase first (or set RT_BIN_DIR)." } }

function Test-Elevated {
    ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

# Save-VmInventory records, once per run directory, which Hyper-V VMs existed
# before the first phase that creates VMs. cleanup removes only VMs created later.
function Save-VmInventory {
    $file = Join-Path $RunDir 'vm-inventory-before.json'
    if (Test-Path -LiteralPath $file) { return }
    if (-not (Test-Elevated)) { Write-RtNote 'not elevated: no VM inventory recorded, cleanup will not remove VMs of this run'; return }
    try {
        $ids = @(Get-VM -ErrorAction Stop | ForEach-Object { $_.Id.Guid })
        ConvertTo-Json -InputObject @{ recorded = (Get-Date).ToString('o'); ids = $ids } | Set-Content -LiteralPath $file -Encoding UTF8
    } catch { Write-RtNote "Get-VM failed, no VM inventory recorded: $($_.Exception.Message)" }
}

# Start-RunRecorder records, for the rest of the phase, every process the kit
# starts, with its start time, in <run dir>\processes-started.tsv. A Packer
# process that outlives a cancelled build is then provably the run's.
function Start-RunRecorder {
    try { $script:RtProcessJob = Start-RtProcessRecorder (Join-Path $RunDir 'processes-started.tsv') $PID }
    catch { Write-RtNote "no process record: $($_.Exception.Message)" }
}


# ---------------------------------------------------------------- preflight
function Invoke-PhasePreflight {
    Initialize-RtPhase preflight
    Invoke-RtScript PRE-01 'Windows edition and build' 'Get-CimInstance Win32_OperatingSystem | Format-List Caption,Version,BuildNumber,OSArchitecture'
    Invoke-RtScript PRE-02 'hardware' 'Get-CimInstance Win32_ComputerSystem | Format-List Model,NumberOfLogicalProcessors,TotalPhysicalMemory,HypervisorPresent; Get-CimInstance Win32_Processor | Format-List Name,NumberOfCores,VirtualizationFirmwareEnabled'
    if (Test-Elevated) { Add-RtPass PRE-03 'elevated PowerShell' } else { Add-RtFail PRE-03 'elevated PowerShell' 'Hyper-V checks need an elevated shell' }
    Invoke-RtScript PRE-04 'Hyper-V service and Default Switch (informational)' -AnyExit 'Get-Service vmms | Format-List Name,Status; Get-VMSwitch | Format-Table Name,SwitchType; Get-NetIPAddress -InterfaceAlias "vEthernet (Default Switch)" -AddressFamily IPv4 | Format-Table IPAddress,PrefixLength'
    Invoke-RtScript PRE-05 'existing Hyper-V VMs (the kit never touches them)' -AnyExit 'Get-VM | Format-Table Name,State,Generation'
    Invoke-RtScript PRE-06 'free disk' 'Get-PSDrive -PSProvider FileSystem | Format-Table Name,Used,Free'
    Invoke-RtCheck -Id PRE-07 -Desc 'checkout commit' -File (Get-Command git).Source -Arguments @('-C', $Repo, 'log', '-1', '--format=%H %d %s')
    # The candidate is the unreleased origin/main; a branch based on it may differ in test/ and docs/ only.
    $git = (Get-Command git).Source
    Invoke-RtCheck -Id PRE-08 -Desc 'fetch origin/main' -File $git -Arguments @('-C', $Repo, 'fetch', '--quiet', 'origin', 'main') -TimeoutSec 120
    Invoke-RtCheck -Id PRE-08b -Desc 'checkout contains the current origin/main' -File $git -Arguments @('-C', $Repo, 'merge-base', '--is-ancestor', 'origin/main', 'HEAD')
    Invoke-RtCheck -Id PRE-08c -Desc 'product code equals origin/main (only test/ and docs/ may differ)' -File $git -Arguments @('-C', $Repo, 'diff', '--name-only', 'origin/main', 'HEAD', '--', '.', ':(exclude)test', ':(exclude)docs') -NoMatch @('.')
    Invoke-RtCheck -Id PRE-08f -Desc 'no uncommitted product changes (the binary is built from the working tree)' -File $git -Arguments @('-C', $Repo, 'status', '--porcelain', '--', '.', ':(exclude)test', ':(exclude)docs') -NoMatch @('.')
    Invoke-RtCheck -Id PRE-08d -Desc 'origin/main is unreleased (commits since the latest tag)' -File $git -Arguments @('-C', $Repo, 'describe', '--tags', '--long', 'origin/main') -Match @('-[1-9][0-9]*-g[0-9a-f]+\s*$')
    if ($env:RT_EXPECT_COMMIT) {
        Invoke-RtCheck -Id PRE-08e -Desc 'origin/main is still the commit all plans of this round test' -File $git -Arguments @('-C', $Repo, 'rev-parse', 'origin/main') -Match @("^$($env:RT_EXPECT_COMMIT)")
    } else { Write-RtNote "RT_EXPECT_COMMIT not set: testing origin/main at $(& git -C $Repo rev-parse --short origin/main)" }
    foreach ($tool in 'go', 'git', 'python', 'packer', 'vagrant', 'choco', 'ssh', 'oscdimg', 'cosign') {
        $cmd = Get-Command $tool -ErrorAction SilentlyContinue
        if ($cmd) { Add-RtPass "PRE-T-$tool" "tool $tool" $cmd.Source } else { Add-RtSkip "PRE-T-$tool" "tool $tool" 'not on PATH' }
    }
    if ($env:CYGWIN_BASH_PATH) { Add-RtPass PRE-09 'Cygwin bash for WinRM tests' $env:CYGWIN_BASH_PATH } else { Add-RtSkip PRE-09 'Cygwin bash for WinRM tests' 'CYGWIN_BASH_PATH not set' }
    if (Test-Path $Bin) {
        Invoke-RtScript PRE-10 'binary under test' "Get-FileHash '$Bin','$Gw' -Algorithm SHA256 | Format-Table Hash,Path; & '$Bin' version"
        # A registered Hyper-V Vagrant box makes its target "exist" without a VM. Report
        # it apart (PRE-11b), so PRE-11 names only real VMs.
        $vagrant = Get-Command vagrant -ErrorAction SilentlyContinue
        $boxList = if ($vagrant) { (Invoke-RtProcess -File $vagrant.Source -Arguments @('box', 'list') -TimeoutSec 300).Stdout } else { '' }
        $vmNames = $null
        if (Test-Elevated) { try { $vmNames = @(Get-VM -ErrorAction Stop | ForEach-Object Name) } catch { Write-RtNote "Get-VM failed, registered boxes are not told apart: $($_.Exception.Message)" } }
        $script:BoxOnly = @()
        $script:BoxList = $boxList
        $script:VmNames = $vmNames
        foreach ($mode in 'default', 'isolated') {
            $envs = if ($mode -eq 'isolated') { Get-AppDataEnv } else { @{} }
            Invoke-RtCheck -Id "PRE-11-$mode" -Desc "no managed VM exists ($mode app data)" -File $Bin -Arguments @('destroy', 'list', '--json') -Env $envs `
                -Json {
                    param($d)
                    $boxOnly = @(Get-RtBoxOnlyTargets $d $script:BoxList $script:VmNames)
                    $script:BoxOnly += $boxOnly
                    $skip = @($boxOnly | ForEach-Object Target)
                    -not ($d.targets | Where-Object { $_.fields.state -ne 'missing' -and -not ($_.engine -eq 'hyperv' -and -not $_.name -and $skip -contains ('{0}/{1}/{2}' -f $_.os, $_.type, $_.arch)) })
                }
        }
        $boxes = @($script:BoxOnly | Sort-Object Box -Unique)
        if ($boxes.Count) {
            $names = ($boxes | ForEach-Object { "$($_.Box) ($($_.Target))" }) -join ', '
            Add-RtFail PRE-11b 'no Hyper-V Vagrant box registered without its VM' "registered box without a VM: $names. Create and build checks treat the target as existing. Check with 'vagrant box list'; if nobody else uses it, remove it with 'vagrant box remove <name> --provider hyperv'"
        } elseif ($null -eq $vmNames) {
            Add-RtSkip PRE-11b 'no Hyper-V Vagrant box registered without its VM' 'needs an elevated shell for Get-VM'
        } else { Add-RtPass PRE-11b 'no Hyper-V Vagrant box registered without its VM' }
    } else { Add-RtSkip PRE-10 'binary under test' 'run the kit phase first' }
    if ($env:RT_DISPOSABLE -eq '1') { Add-RtPass PRE-12 'operator declared this machine disposable' } else { Write-RtNote 'RT_DISPOSABLE is not set: host-modifying phases will refuse to run' }
    $pathSsh = Get-Command ssh -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty Source
    $sshProblem = Get-RtOpenSshClientProblem (Join-Path $env:SystemRoot 'System32\OpenSSH') $pathSsh
    if ($sshProblem) { Add-RtFail PRE-13 'OpenSSH client: ssh.exe and scp.exe together (GW-06)' $sshProblem } else { Add-RtPass PRE-13 'OpenSSH client: ssh.exe and scp.exe together (GW-06)' }
    # An ignored vendor/ left from an older checkout breaks every go build with
    # "inconsistent vendoring", which the kit phase reports only as six failures.
    if (Test-Path -LiteralPath (Join-Path $Repo 'vendor')) {
        $go = Get-Command go -ErrorAction SilentlyContinue
        if ($go) {
            Invoke-RtCheck -Id PRE-14 -Desc 'vendor/ matches go.mod (else move the ignored vendor/ out of the checkout)' -File $go.Source -Arguments @('list', './cmd/...') -TimeoutSec 600 -NoMatch @('inconsistent vendoring')
        } else { Add-RtSkip PRE-14 'vendor/ matches go.mod' 'go not on PATH' }
    } else { Add-RtPass PRE-14 'no vendor/ directory in the checkout' }
    Add-RtPass PRE-15 'run directory is absolute' $RunDir
    Complete-RtPhase
}

# ---------------------------------------------------------------- kit
function Invoke-PhaseKit {
    Initialize-RtPhase kit
    New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
    $go = (Get-Command go).Source
    Invoke-RtCheck -Id KIT-01 -Desc "build CLI $Version" -File $go -TimeoutSec 1800 -Arguments @('build', '-trimpath', '-ldflags', "-s -w -X github.com/csautter/dev-alchemy/cmd/cmd.version=$Version", '-o', $Bin, './cmd/main.go')
    Invoke-RtCheck -Id KIT-02 -Desc "build gateway $Version" -File $go -TimeoutSec 1800 -Arguments @('build', '-trimpath', '-ldflags', "-s -w -X main.version=$Version", '-o', $Gw, './cmd/sailwright-gateway')
    Invoke-RtCheck -Id KIT-03 -Desc 'CLI reports the version' -File $Bin -Arguments @('--version') -Match @([regex]::Escape($Version))
    Invoke-RtCheck -Id KIT-04 -Desc 'unit tests' -File $go -TimeoutSec 3600 -Arguments @('test', './cmd/...', './internal/...', './pkg/...', '-count=1')
    Invoke-RtCheck -Id KIT-05 -Desc 'E2E runner self-tests (fake CLI)' -File $go -TimeoutSec 1800 -Arguments @('test', './test/e2e/...', '-count=1')
    $python = Get-Command python -ErrorAction SilentlyContinue
    if ($python) {
        Invoke-RtCheck -Id KIT-06 -Desc 'self-update fixture tests on Windows (install.ps1, local release server)' -File $python.Source -TimeoutSec 1800 -Arguments @('-I', '-m', 'unittest', 'discover', '-s', 'test/selfupdate', '-v')
    } else { Add-RtSkip KIT-06 'self-update fixture tests' 'python not on PATH' }
    if (Get-Module -ListAvailable Pester | Where-Object { $_.Version.Major -ge 5 }) {
        Invoke-RtScript KIT-07 'install.ps1 Pester tests' "Invoke-Pester -Path '$Repo\test\install\install.Tests.ps1' -CI"
    } else { Add-RtSkip KIT-07 'install.ps1 Pester tests' 'Pester 5 not installed (Install-Module Pester -Scope CurrentUser)' }
    Invoke-RtScript KIT-08 'binary checksums' "Get-FileHash '$Bin','$Gw' -Algorithm SHA256 | Format-Table Hash,Path"
    Complete-RtPhase
}

# ---------------------------------------------------------------- cli (read-only)
function Invoke-PhaseCli {
    Assert-Bin
    Initialize-RtPhase cli
    $cfg = Join-Path $script:RtPhaseDir 'config'
    Remove-Item -Recurse -Force $cfg, (Join-Path $script:RtPhaseDir 'gateway-state') -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force -Path $cfg | Out-Null
    $c = @{ DEV_ALCHEMY_CONFIG_DIR = $cfg }
    Invoke-RtE2E CLI-01 'E2E smoke and cli-readonly scenarios' 'TestScenarios/(smoke|cli-readonly)$' @{ SAILWRIGHT_E2E_BIN = $Bin }
    Invoke-RtCheck -Id CLI-02 -Desc '--version prints the build version' -File $Bin -Arguments @('--version') -Match @([regex]::Escape($Version))
    Invoke-RtCheck -Id CLI-03 -Desc 'development build refuses self-update' -File $Bin -Arguments @('update', '--check') -ExpectExit 1 -Match @('development builds cannot self-update')
    Invoke-RtCheck -Id CLI-04 -Desc 'auto-check can be enabled' -File $Bin -Arguments @('update', '--auto-check', 'on') -Env $c
    Invoke-RtCheck -Id CLI-04b -Desc 'version shows enabled checks' -File $Bin -Arguments @('version') -Env $c -Match @('Automatic update checks: true')
    Invoke-RtCheck -Id CLI-05 -Desc 'interval below 15m is rejected' -File $Bin -Arguments @('update', '--auto-check-interval', '5m') -Env $c -NonZero -Match @('15m')
    Set-Content -Path (Join-Path $cfg 'update.json') -Value '{not json' -Encoding ASCII
    Invoke-RtCheck -Id CLI-07 -Desc 'invalid update.json is reported' -File $Bin -Arguments @('version') -Env $c -Match @('invalid settings')
    Invoke-RtCheck -Id CLI-08 -Desc 'auto-check off repairs invalid settings' -File $Bin -Arguments @('update', '--auto-check', 'off') -Env $c
    Invoke-RtCheck -Id CLI-08b -Desc 'version shows disabled checks' -File $Bin -Arguments @('version') -Env $c -Match @('Automatic update checks: false')
    Invoke-RtCheck -Id CLI-09 -Desc 'update source override outside loopback is refused' -File $Bin -Arguments @('update', '--check') -Env @{ DEV_ALCHEMY_CONFIG_DIR = $cfg; SAILWRIGHT_UPDATE_BASE_URL = 'https://example.com' } -NonZero
    Set-Content -Path (Join-Path $cfg 'config.yaml') -Value "security:`n  allow_insecure_credentials: maybe" -Encoding ASCII
    Invoke-RtCheck -Id CLI-10 -Desc 'invalid config.yaml blocks start even with the override (missing VM)' -File $Bin -Arguments (@('start') + $TargetArgs + '--allow-insecure-credentials') `
        -Env @{ DEV_ALCHEMY_CONFIG_DIR = $cfg; DEV_ALCHEMY_APP_DATA_DIR = (Join-Path $script:RtPhaseDir 'appdata') } -NonZero -Match @('config\.yaml')
    Remove-Item (Join-Path $cfg 'config.yaml')
    Invoke-RtCheck -Id CLI-11 -Desc 'build listing shows NET and CREDS columns' -File $Bin -Arguments @('build', 'list') -Match @('NET', 'CREDS')
    Invoke-RtCheck -Id CLI-12 -Desc 'install help documents opt-in Hyper-V and Vagrant' -File $Bin -Arguments @('install', '--help') -Match @('--hyperv', '--vagrant')
    $gws = Join-Path $script:RtPhaseDir 'gateway-state'
    Invoke-RtCheck -Id CLI-13 -Desc 'gateway token is created' -File $Gw -Arguments @('--state-dir', $gws, 'token')
    Invoke-RtScript CLI-14 'token ACL grants only the current user and SYSTEM/Administrators' "icacls '$gws\token'" -NoMatch @('Everyone', 'BUILTIN\\Users', 'Authenticated Users')
    Invoke-RtCheck -Id CLI-15 -Desc 'connect --check without a gateway fails clearly' -File $Gw -Arguments @('connect', '--check') -Env @{ SAILWRIGHT_GATEWAY_URL = 'http://127.0.0.1:9/mcp'; SAILWRIGHT_GATEWAY_DIR = (Join-Path $script:RtPhaseDir 'none') } -NonZero
    Invoke-RtCheck -Id CLI-16 -Desc 'gateway metadata reports lock protocol 2' -File $Bin -Arguments @('--gateway-metadata') -Match @('"lock_version":2')
    # The sudo password options belong to macOS and Linux; local Windows provisioning refuses them before it does anything.
    $becomeRefusal = 'ask-become-pass and --no-ask-become-pass are not supported for local Windows provisioning'
    Invoke-RtCheck -Id CLI-17 -Desc 'provision local --no-ask-become-pass is refused on Windows' -File $Bin -Arguments @('provision', 'local', '--check', '--no-ask-become-pass') -NonZero -Match @([regex]::Escape($becomeRefusal))
    Invoke-RtCheck -Id CLI-18 -Desc 'provision local -K is refused on Windows' -File $Bin -Arguments @('provision', 'local', '--check', '-K') -NonZero -Match @([regex]::Escape($becomeRefusal))
    Complete-RtPhase
}

# ---------------------------------------------------------------- selfupdate
function Install-ReleaseInto([string]$Tag, [string]$Dir) {
    # install.ps1 adds its directory to the user PATH; restore the PATH afterwards.
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $url = "https://github.com/csautter/sailwright/releases/download/$Tag/install.ps1"
    Invoke-RtScript "SU-install-$Tag" "install.ps1 installs $Tag into $Dir" "& ([scriptblock]::Create((Invoke-RestMethod '$url'))) -Version '$Tag' -InstallDir '$Dir'" -TimeoutSec 900
    [Environment]::SetEnvironmentVariable('Path', $userPath, 'User')
}

function Invoke-PhaseSelfupdate {
    Assert-Bin
    Initialize-RtPhase selfupdate
    $c = @{ DEV_ALCHEMY_CONFIG_DIR = (Join-Path $script:RtPhaseDir 'config') }
    if ($env:RT_RELEASE_TAG) {
        $dir = Join-Path $script:RtPhaseDir 'release-install'
        Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
        Install-ReleaseInto $env:RT_RELEASE_TAG $dir
        Invoke-RtCheck -Id SU-02 -Desc 'installed release reports its version' -File "$dir\sailwright.exe" -Arguments @('--version') -Match @([regex]::Escape($env:RT_RELEASE_TAG.TrimStart('v')))
        Invoke-RtCheck -Id SU-04 -Desc 'update --check: 0 up to date or 2 newer' -File "$dir\sailwright.exe" -Arguments @('update', '--check') -Env $c -AnyExit -Match @('is up to date|→')
    } else { Add-RtSkip SU-01 'install released version' 'RT_RELEASE_TAG not set (pre-release run)' }
    if ($env:RT_UPDATE_FROM) {
        $old = Join-Path $script:RtPhaseDir 'update-from'
        Remove-Item -Recurse -Force $old -ErrorAction SilentlyContinue
        Install-ReleaseInto $env:RT_UPDATE_FROM $old
        Invoke-RtCheck -Id SU-11 -Desc 'update --check reports an available update (exit 2)' -File "$old\sailwright.exe" -Arguments @('update', '--check') -Env $c -ExpectExit 2
        # A running gateway keeps its executable locked; the updater must cope and say so.
        $state = Join-Path $script:RtPhaseDir 'old-gateway-state'
        $gwProcess = Start-Process -FilePath "$old\sailwright-gateway.exe" -ArgumentList @('--state-dir', $state, 'serve', '--binary', "$old\sailwright.exe", '--bypass-approvals', '--listen', "127.0.0.1:$GatewayPort") -PassThru -WindowStyle Hidden
        Start-Sleep -Seconds 5
        Invoke-RtCheck -Id SU-14 -Desc 'update --yes while the old gateway runs' -File "$old\sailwright.exe" -Arguments @('update', '--yes') -Env $c -TimeoutSec 900 -Match @('Installed Sailwright', 'restart it')
        Stop-Process -Id $gwProcess.Id -Force -ErrorAction SilentlyContinue
        Invoke-RtCheck -Id SU-15 -Desc 'updated CLI reports a newer version' -File "$old\sailwright.exe" -Arguments @('--version') -NoMatch @([regex]::Escape($env:RT_UPDATE_FROM.TrimStart('v')) + '\s*$')
        Invoke-RtCheck -Id SU-16 -Desc 'update --check is current afterwards' -File "$old\sailwright.exe" -Arguments @('update', '--check') -Env $c -ExpectExit 0
        Invoke-RtScript SU-17 '.old backups are removed on a later run' "Get-ChildItem '$old' -Filter *.old | Select-Object -ExpandProperty Name" -NoMatch @('\.old')
    } else { Add-RtSkip SU-10 'real update from an older release' 'RT_UPDATE_FROM not set; needs a release that already has update (>= v0.27.0)' }
    Complete-RtPhase
}

# ---------------------------------------------------------------- install (opt-in Hyper-V/Vagrant)
function Invoke-PhaseInstall {
    Assert-Bin
    Initialize-RtPhase install
    if ($env:RT_DISPOSABLE -ne '1' -and $env:RT_ALLOW_INSTALL -ne '1') { throw 'install changes the host: set RT_DISPOSABLE=1 (VM) or RT_ALLOW_INSTALL=1 (physical test host)' }
    Invoke-RtCheck -Id INS-01 -Desc 'non-interactive install skips Hyper-V and Vagrant with a hint' -File $Bin -Arguments @('install') -TimeoutSec 7200 -Match @('--hyperv', '--vagrant')
    Invoke-RtCheck -Id INS-02 -Desc 'second install is idempotent' -File $Bin -Arguments @('install', '--hyperv=false', '--vagrant=false') -TimeoutSec 7200
    Invoke-RtCheck -Id INS-03 -Desc 'Cygwin with Ansible is found' -File $Bin -Arguments @('provision', 'local', '--check', '--yes') -TimeoutSec 3600 -AnyExit -NoMatch @('(?i)cygwin.*not found')
    if ($env:RT_WITH_HYPERV -eq '1') {
        # Mirror the installer's pre-check (Assert-HyperVCapableProcessor): with a
        # hypervisor present (always inside a VM) Windows hides the processor flags and
        # the installer cannot refuse, so only a bare host without VT-x/AMD-V can show
        # the refusal.
        $hypervisorPresent = [bool](Get-CimInstance Win32_ComputerSystem).HypervisorPresent
        $incapable = @(Get-CimInstance Win32_Processor | Where-Object { -not $_.VMMonitorModeExtensions -or -not $_.VirtualizationFirmwareEnabled })
        if (-not $hypervisorPresent -and $incapable.Count) {
            Invoke-RtCheck -Id INS-10 -Desc 'install --hyperv --vagrant refuses without hardware virtualization, before package installs' -File $Bin -Arguments @('install', '--hyperv', '--vagrant') -TimeoutSec 1800 -NonZero `
                -Match @('needs hardware virtualization') -NoMatch @('Chocolatey (is already installed|not found)')
        } else {
            Invoke-RtCheck -Id INS-10 -Desc 'install --hyperv --vagrant enables Hyper-V (may request a restart)' -File $Bin -Arguments @('install', '--hyperv', '--vagrant') -TimeoutSec 7200 -Match @('(?i)hyper-v')
            $why = if ($hypervisorPresent) { 'a hypervisor is present (always true in a VM), so the installer skips the processor check' } else { 'the processor exposes hardware virtualization' }
            Add-RtSkip INS-10r 'refusal without hardware virtualization' "not reachable on this host: $why"
        }
        Invoke-RtScript INS-11 'ADK installer signature was checked' "Get-Content '$($script:RtPhaseDir)\logs\INS-10.log'" -AnyExit -Match @('(?i)signature|authenticode|oscdimg')
        Add-RtManual INS-12 'restart, then verify' 'If INS-10 reported a pending restart: restart Windows, open an elevated PowerShell and run: test\release\windows.ps1 hyperv-verify'
    } else { Add-RtSkip INS-10 'opt-in Hyper-V setup' 'RT_WITH_HYPERV not set' }
    Complete-RtPhase
}

function Invoke-PhaseHypervVerify {
    Assert-Bin
    Initialize-RtPhase hyperv-verify
    Invoke-RtCheck -Id HV-01 -Desc 'install --hyperv verifies the active setup' -File $Bin -Arguments @('install', '--hyperv', '--vagrant') -TimeoutSec 7200 -Match @('(?i)vmms|management service', '(?i)default switch')
    Invoke-RtScript HV-02 'vmms runs and the Default Switch exists' '(Get-Service vmms).Status; (Get-VMSwitch -Name "Default Switch").SwitchType' -Match @('Running', 'Internal')
    Invoke-RtScript HV-03 'oscdimg on the machine PATH (new process)' '$env:Path = [Environment]::GetEnvironmentVariable("Path","Machine"); (Get-Command oscdimg).Source' -Match @('oscdimg')
    Invoke-RtScript HV-04 'oscdimg carries a valid Microsoft signature' '$env:Path = [Environment]::GetEnvironmentVariable("Path","Machine"); $s = Get-AuthenticodeSignature (Get-Command oscdimg).Source; $s.Status; $s.SignerCertificate.Subject' -Match @('Valid', 'Microsoft')
    Invoke-RtScript HV-05 'Vagrant installed in the pinned version' '$env:Path = [Environment]::GetEnvironmentVariable("Path","Machine"); vagrant --version' -Match @('Vagrant 2\.')
    Complete-RtPhase
}

# ---------------------------------------------------------------- provision-local
function Invoke-RecapCheck([string]$Id, [string]$Desc, [string]$Kind, [string[]]$Arguments) {
    $python = (Get-Command python).Source
    Invoke-RtCheck -Id $Id -Desc $Desc -File $Bin -Arguments $Arguments -TimeoutSec 10800 -AnyExit
    $log = Join-Path $script:RtPhaseDir "logs\$Id.log"
    Invoke-RtCheck -Id "$Id-recap" -Desc "$Desc (recap)" -File $python -Arguments @('-I', "$Repo\test\localprovision\scripts\check_recap.py", $log, $Kind)
}

function Invoke-PhaseProvisionLocal {
    Assert-RtDisposable
    Assert-Bin
    Initialize-RtPhase provision-local
    $playbook = Get-Setting RT_PLAYBOOK "$Repo\playbooks\setup.yml"
    Invoke-RecapCheck PL-01 'WinRM: setup in check mode' check @('provision', 'local', '--check', '--yes', '--playbook', $playbook)
    Invoke-RecapCheck PL-02 'WinRM: setup' apply @('provision', 'local', '--yes', '--playbook', $playbook)
    Invoke-RecapCheck PL-03 'WinRM: second run changes nothing' idempotency @('provision', 'local', '--yes', '--playbook', $playbook)
    Invoke-RecapCheck PL-04 'SSH transport in check mode, with forced cleanup' check @('provision', 'local', '--proto', 'ssh', '--check', '--yes', '--force-ssh-uninstall', '--playbook', $playbook)
    Invoke-RtScript PL-05 'WinRM and transient SSH setup removed afterwards' '(Get-Service sshd -ErrorAction SilentlyContinue).Status; Get-NetFirewallRule -DisplayName "*OpenSSH*" -ErrorAction SilentlyContinue | Format-Table DisplayName,Enabled' -AnyExit
    Add-RtManual PL-06 'interactive confirmation without --yes' "In a normal (non-elevated) PowerShell: & '$Bin' provision local --check ; expected: the confirmation prompt explains the host change, UAC appears, the run ends with failed=0."
    Complete-RtPhase
}

# ---------------------------------------------------------------- build (physical Hyper-V host)
function Invoke-PhaseBuild {
    Assert-Bin
    Initialize-RtPhase build
    Save-VmInventory
    Start-RunRecorder
    $sampler = Join-Path $script:RtPhaseDir 'logs\BLD-02.samples.log'
    $job = Start-Job -ScriptBlock { while ($true) { Get-Process vmconnect, VirtualBox, packer, vagrant -ErrorAction SilentlyContinue | ForEach-Object { "$(Get-Date -Format HH:mm:ss) $($_.ProcessName) $($_.Id)" } | Add-Content $using:sampler; Start-Sleep 10 } }
    Sw BLD-01 "full headless Hyper-V build of $Target" (@('build') + $TargetArgs + @('--engine', 'hyperv', '--headless')) -TimeoutSec 21600
    Stop-Job $job; Remove-Job $job
    Invoke-RtScript BLD-02 'headless: no vmconnect window during the build' "Get-Content '$sampler' -ErrorAction SilentlyContinue" -AnyExit -NoMatch @('vmconnect')
    $state = Get-TargetField build build
    if ($state -eq 'exists') { Add-RtPass BLD-03 'artifact is complete' } else { Add-RtFail BLD-03 'artifact is complete' "build state: $state" }
    Invoke-RtScript BLD-04 'staged .box promoted with a completion marker, no pending marker' "Get-ChildItem -Recurse '$(Get-AppDataRoot)' -Include '*.box','*.sailwright-complete','*.sailwright-pending*' | Select-Object -ExpandProperty FullName" -Match @('\.box', 'sailwright-complete') -NoMatch @('sailwright-pending')
    Sw BLD-05 'unchanged second build is skipped' (@('build') + $TargetArgs + @('--engine', 'hyperv', '--headless')) -TimeoutSec 1800
    if ((Get-TargetField build build) -eq 'exists') { Add-RtPass BLD-06 'artifact still complete after the skipped build' } else { Add-RtFail BLD-06 'artifact still complete after the skipped build' }
    $cancel = Get-Setting RT_CANCEL_TARGET 'ubuntu/desktop/amd64/hyperv'
    $envs = Get-AppDataEnv; $envs['SAILWRIGHT_E2E_BIN'] = $Bin; $envs['SAILWRIGHT_E2E_TARGET'] = $cancel
    # Console screenshots of the build VM show where the cancelled installer was
    # (for example a language screen that autoinstall should have skipped).
    $screens = Join-Path $script:RtPhaseDir 'logs\BLD-07.screens'
    $screenJob = $null
    if (Test-Elevated) {
        try { $screenJob = Start-RtConsoleSampler $screens @(Get-VM -ErrorAction Stop | ForEach-Object { $_.Id.Guid }) @($RunDir) } catch { Write-RtNote "no console screenshots: $($_.Exception.Message)" }
    }
    Invoke-RtE2E BLD-07 "E2E build-cancel on $cancel (direct executor)" 'TestScenarios/build-cancel$' $envs
    if ($screenJob) {
        Stop-Job $screenJob; Remove-Job $screenJob
        $shots = @(Get-ChildItem -LiteralPath $screens -Filter '*.png' -ErrorAction SilentlyContinue)
        $errors = Join-Path $screens 'errors.log'
        if ($shots.Count) { Add-RtManual BLD-07s 'console screenshots of the cancelled build: check which installer screen it stopped at' "$($shots.Count) images in $screens" }
        else { Add-RtFail BLD-07s 'console screenshots of the cancelled build' "none saved; $(if (Test-Path -LiteralPath $errors) { (Get-Content -LiteralPath $errors | Select-Object -Last 1) } else { 'no running VM seen' })" }
    } else { Add-RtSkip BLD-07s 'console screenshots of the cancelled build' 'needs an elevated shell for Hyper-V' }
    Invoke-RtScript BLD-08 'processes left by the cancelled build (known Windows limitation: no Job Object)' 'Get-Process packer*, vagrant, ruby -ErrorAction SilentlyContinue | Format-Table ProcessName,Id,StartTime' -AnyExit
    if ($env:RT_WITH_WINDOWS -eq '1') {
        Sw BLD-10 'windows11 Hyper-V build reaches WinRM within the 4 h window (OOBE, DVD key press)' @('build', 'windows11', '--arch', 'amd64', '--engine', 'hyperv', '--headless') -TimeoutSec 21600
        Invoke-RtScript BLD-11 'windows11 .box has a completion marker' "Get-ChildItem -Recurse '$(Get-AppDataRoot)' -Include '*windows11*.sailwright-complete' | Select-Object -ExpandProperty FullName" -Match @('sailwright-complete')
    } else { Add-RtSkip BLD-10 'windows11 Hyper-V build' 'RT_WITH_WINDOWS not set' }
    Complete-RtPhase
}

# ---------------------------------------------------------------- vm (physical Hyper-V host)
function Invoke-PhaseVm {
    Assert-Bin
    Initialize-RtPhase vm
    Save-VmInventory
    Start-RunRecorder
    if (-not (Assert-TargetBuilt VM-00)) { Complete-RtPhase; return }
    Invoke-RtE2E VM-01 'E2E vm-access-cli: identity, info, two create/destroy cycles' 'TestScenarios/vm-access-cli$' (Get-E2EEnv)
    Invoke-RtE2E VM-02 'E2E vm-lifecycle and destroy-idempotent' 'TestScenarios/(vm-lifecycle|destroy-idempotent)$' (Get-E2EEnv)

    Sw VM-10 'create for identity checks' (@('create') + $TargetArgs + $Insecure)
    $id1 = Get-InstanceId
    Invoke-RtScript VM-11 'identity equals (Get-VM).Id while stopped' "(Get-VM -Name '$HyperVName').Id.Guid" -Match @("^$id1")
    Invoke-RtScript VM-12 'virtualization extensions exposed by default' "(Get-VMProcessor -VMName '$HyperVName').ExposeVirtualizationExtensions" -AnyExit -Match @('True|False')
    Sw VM-13 'start' (@('start') + $TargetArgs + $Insecure)
    Invoke-RtScript VM-14 'identity unchanged while running' "(Get-VM -Name '$HyperVName').Id.Guid" -Match @("^$id1")
    Sw VM-15 'vm info: host-reachable IPv4 on the Default Switch, NAT, masked password' (@('vm', 'info') + $TargetArgs) -TimeoutSec 600 -Match @('Network: nat', 'Port: 22', 'Password: \*{8}', 'Address: \d+\.\d+\.\d+\.\d+')
    Invoke-RtScript VM-16 'guest address is inside the Default Switch subnet' @"
`$info = & '$Bin' vm info $($TargetArgs -join ' ') | Select-String '^Address: (.+)$' | ForEach-Object { `$_.Matches[0].Groups[1].Value }
`$hostIp = Get-NetIPAddress -InterfaceAlias 'vEthernet (Default Switch)' -AddressFamily IPv4
`$mask = [uint32]([math]::Pow(2, 32) - [math]::Pow(2, 32 - `$hostIp.PrefixLength))
function ToInt([string]`$a) { `$b = ([Net.IPAddress]`$a).GetAddressBytes(); [Array]::Reverse(`$b); [BitConverter]::ToUInt32(`$b, 0) }
"guest `$info host `$(`$hostIp.IPAddress)/`$(`$hostIp.PrefixLength)"
if (((ToInt `$info) -band `$mask) -ne ((ToInt `$hostIp.IPAddress) -band `$mask)) { throw 'guest is outside the Default Switch subnet' }
"@ -Env (Get-AppDataEnv)
    $nested = Join-Path (Get-AppDataRoot) 'vagrant'
    Invoke-RtScript VM-17 'nested-virtualization fallback marker (present only if Hyper-V refused nested virtualization)' "Get-ChildItem -Recurse '$nested' -Filter 'sailwright-nested-virtualization-unsupported' -ErrorAction SilentlyContinue | Select-Object -ExpandProperty FullName; 'checked'" -AnyExit
    # Lock contention between two CLI processes.
    $stopLog = Join-Path $script:RtPhaseDir 'logs\VM-20.stop.log'
    $envBackup = $env:DEV_ALCHEMY_APP_DATA_DIR
    if ($AppData -ne 'default') { $env:DEV_ALCHEMY_APP_DATA_DIR = $AppData }
    $stop = Start-Process -FilePath $Bin -ArgumentList (@('stop') + $TargetArgs) -PassThru -NoNewWindow -RedirectStandardOutput $stopLog -RedirectStandardError "$stopLog.err"
    # Without an opened handle, Windows PowerShell 5.1 reports an empty ExitCode.
    $null = $stop.Handle
    $env:DEV_ALCHEMY_APP_DATA_DIR = $envBackup
    # Start the competing command only once stop holds the target lock: its holder
    # record (lock protocol 2 keeps it readable) names the stop process. A stop that
    # finishes before that is seen proves nothing either way.
    $locks = Join-Path (Get-AppDataRoot) 'locks'
    $held = $false
    $deadline = (Get-Date).AddSeconds(60)
    while (-not $stop.HasExited -and (Get-Date) -lt $deadline) {
        $holders = Get-ChildItem -File $locks -ErrorAction SilentlyContinue | ForEach-Object { Get-Content -Raw -LiteralPath $_.FullName -ErrorAction SilentlyContinue }
        if ($holders -match ('"pid":' + $stop.Id + ',')) { $held = $true; break }
        Start-Sleep -Milliseconds 50
    }
    if ($held) {
        Sw VM-20 'concurrent start is refused while stop holds the lock (lock protocol 2)' (@('start') + $TargetArgs + $Insecure) -Extra @{ SAILWRIGHT_LOCK_TIMEOUT = '0s' } -NonZero -Match @('resource busy', 'held by pid \d+')
    } else {
        Add-RtSkip VM-20 'concurrent start is refused while stop holds the lock (lock protocol 2)' "INCONCLUSIVE: stop finished before its lock was observed (exited: $($stop.HasExited)); lock contention not tested"
    }
    $stop.WaitForExit()
    if ($stop.ExitCode -eq 0) { Add-RtPass VM-21 'stop finished normally' } else { Add-RtFail VM-21 'stop finished normally' "exit $($stop.ExitCode)" }
    Sw VM-22 'destroy' (@('destroy') + $TargetArgs)
    Invoke-RtScript VM-23 'Hyper-V VM is gone' "if (Get-VM -Name '$HyperVName' -ErrorAction SilentlyContinue) { throw 'still exists' }; 'gone'"
    Sw VM-24 'recreate with VAGRANT_HYPERV_NESTED_VIRTUALIZATION=false' (@('create') + $TargetArgs + $Insecure) -Extra @{ VAGRANT_HYPERV_NESTED_VIRTUALIZATION = 'false' }
    $id2 = Get-InstanceId
    if ($id2 -and $id2 -ne $id1) { Add-RtPass VM-25 'instance id changed after recreate' "$id1 -> $id2" } else { Add-RtFail VM-25 'instance id changed after recreate' "'$id1' -> '$id2'" }
    Invoke-RtScript VM-26 'virtualization extensions are off when nested virtualization is disabled' "(Get-VMProcessor -VMName '$HyperVName').ExposeVirtualizationExtensions" -Match @('False')
    Sw VM-27 'cleanup destroy' (@('destroy') + $TargetArgs)
    if ((Get-TargetField destroy state) -eq 'missing') { Add-RtPass VM-28 'target is missing at the end' } else { Add-RtFail VM-28 'target is missing at the end' }
    if ($env:RT_FULL_MATRIX -eq '1') {
        $envs = Get-AppDataEnv; $envs['SAILWRIGHT_E2E_BIN'] = $Bin
        Invoke-RtE2E VM-30 'E2E vm-lifecycle-windows: every VM option of this host' 'TestScenarios/vm-lifecycle-windows' $envs
    } else { Add-RtSkip VM-30 'full per-host lifecycle matrix' 'RT_FULL_MATRIX not set' }
    Complete-RtPhase
}

# ---------------------------------------------------------------- gateway (physical Hyper-V host)
$script:GwProcess = $null
# The gateway refuses a state dir inside a git checkout (the run dir is inside it),
# and its agent dir must not overlap the state dir. Keep both outside the checkout
# and copy the evidence back into the phase dir afterwards (Complete-RtGateway).
function Get-RtGatewayRoot { Join-Path $env:LOCALAPPDATA ('sailwright-release-test\' + (Split-Path -Leaf $RunDir)) }
function Get-RtGatewayState { Join-Path (Get-RtGatewayRoot) 'state' }
function Get-RtGatewayAgent { Join-Path (Get-RtGatewayRoot) 'agent' }
function Start-RtGateway([string]$Mode, [string]$Log) {
    $state = Get-RtGatewayState
    $agent = Get-RtGatewayAgent
    New-Item -ItemType Directory -Force -Path $state, $agent | Out-Null
    # Quoted YAML scalars in UTF-8 without BOM keep any directory name intact.
    [IO.File]::WriteAllText("$state\gateway.yaml", "state_isolation: shared`nagent_dir: $(ConvertTo-RtYamlString $agent)`nlisten: $(ConvertTo-RtYamlString "127.0.0.1:$GatewayPort")`n", (New-Object Text.UTF8Encoding $false))
    $gwArgs = @('--state-dir', "`"$state`"", 'serve', '--config', "`"$state\gateway.yaml`"", '--binary', "`"$Bin`"")
    # Without a terminal the binary cannot be confirmed interactively, so pin its hash.
    if ($Mode -ne '--bypass-approvals') { $gwArgs += @('--binary-sha256', (Get-FileHash -Algorithm SHA256 -LiteralPath $Bin).Hash.ToLowerInvariant()) }
    # The gateway and the builds it starts inherit the app data and the run's TEMP.
    $backup = @{}
    foreach ($entry in (Get-AppDataEnv).GetEnumerator()) {
        $backup[$entry.Key] = [Environment]::GetEnvironmentVariable($entry.Key)
        [Environment]::SetEnvironmentVariable($entry.Key, $entry.Value)
    }
    try {
        $script:GwProcess = Start-Process -FilePath $Gw -ArgumentList ($gwArgs + $Mode) `
            -PassThru -NoNewWindow -RedirectStandardOutput $Log -RedirectStandardError "$Log.err"
        $null = $script:GwProcess.Handle
    } finally {
        foreach ($entry in $backup.GetEnumerator()) { [Environment]::SetEnvironmentVariable($entry.Key, $entry.Value) }
    }
    $env:SAILWRIGHT_GATEWAY_DIR = $agent
    $env:SAILWRIGHT_GATEWAY_URL = "http://127.0.0.1:$GatewayPort/mcp"
    Wait-RtGatewayReady -Process $script:GwProcess -Gw $Gw
}
function Stop-RtGateway {
    # A console gateway without a window ignores a plain taskkill. Stop the whole
    # tree, so no job keeps the pinned binary open, and wait for the exit before the
    # next gateway pins into the same state dir.
    if ($script:GwProcess -and -not $script:GwProcess.HasExited) {
        & taskkill.exe /PID $script:GwProcess.Id /T /F 2>$null | Out-Null
        if (-not $script:GwProcess.WaitForExit(30000)) { Write-Warning "gateway pid $($script:GwProcess.Id) did not exit within 30 s" }
    }
    $script:GwProcess = $null
}
function Complete-RtGateway {
    Stop-RtGateway
    $root = Get-RtGatewayRoot
    if (Test-Path $root) {
        $evidence = Join-Path $script:RtPhaseDir 'gateway-evidence'
        New-Item -ItemType Directory -Force -Path $evidence | Out-Null
        # Keep the only copy of the audit log when copying it fails.
        try {
            Copy-Item -Recurse -Force -Path (Join-Path (Get-RtGatewayState) '*') -Destination $evidence -Exclude 'bin' -ErrorAction Stop
            Remove-Item -Recurse -Force $root -ErrorAction SilentlyContinue
        } catch {
            Write-RtNote "gateway evidence not copied ($($_.Exception.Message)); kept $root"
        }
    }
}

function Invoke-PhaseGateway {
    Assert-Bin
    Initialize-RtPhase gateway
    Save-VmInventory
    Start-RunRecorder
    if (-not (Assert-TargetBuilt GW-00)) { Complete-RtPhase; return }
    $state = Get-RtGatewayState
    Remove-Item -Recurse -Force (Get-RtGatewayRoot) -ErrorAction SilentlyContinue
    $env:Path = "$BinDir;$env:Path"
    try {
        $log = Join-Path $script:RtPhaseDir 'logs\GW-serve-bypass.log'
        if (-not (Start-RtGateway '--bypass-approvals' $log)) { Add-RtFail GW-01 'gateway starts with --bypass-approvals' "see $log"; return }
        Add-RtPass GW-01 'gateway serves with --bypass-approvals (isolated state dir)'
        Invoke-RtScript GW-02 'banner shows bypassed approvals' "Get-Content '$log'" -Match @('approvals:\s+BYPASSED')
        Invoke-RtScript GW-04 'audit records gateway_started with the binary hash' "Get-Content '$state\audit.jsonl'" -Match @('"gateway_started"', '[0-9a-f]{64}')
        Invoke-RtE2E GW-05 'E2E smoke, cli-readonly, destroy-idempotent through the gateway' 'TestScenarios/(smoke|cli-readonly|destroy-idempotent)$' @{ SAILWRIGHT_E2E_EXECUTOR = 'gateway'; SAILWRIGHT_E2E_TARGET = $Target }
        Invoke-RtE2E GW-06 'TestVMAccess natively on Windows (OpenSSH, SSH_ASKPASS)' '^TestVMAccess$' @{ SAILWRIGHT_VM_ACCESS_E2E = '1'; SAILWRIGHT_E2E_TARGET = $Target } 'TestVMAccess'
        Invoke-RtScript GW-07 'audit: vm_info and paired tunnels with traffic both ways' @"
`$events = Get-Content '$state\audit.jsonl' | Where-Object { `$_ } | ForEach-Object { `$_ | ConvertFrom-Json }
`$opened = @(`$events | Where-Object event -eq 'tunnel_opened').Count
`$closed = @(`$events | Where-Object event -eq 'tunnel_closed')
`$moved = @(`$closed | Where-Object { `$_.params.bytes_to_vm -gt 0 -and `$_.params.bytes_from_vm -gt 0 }).Count
"opened=`$opened closed=`$(`$closed.Count) moved=`$moved"
if (`$opened -lt 1 -or `$opened -ne `$closed.Count -or `$moved -lt 1) { throw 'tunnel audit incomplete' }
"@
        Invoke-RtScript GW-08 'ownership record has no VMs after cleanup' "`$f = '$state\owned_vms.json'; if (Test-Path `$f) { `$o = Get-Content `$f | ConvertFrom-Json; if (`$o.vms.PSObject.Properties.Count) { throw 'VMs left' } }; 'empty'"
        $own = Get-AppDataEnv; $own['SAILWRIGHT_VM_OWNERSHIP_E2E'] = '1'; $own['SAILWRIGHT_E2E_TARGET'] = $Target; $own['SAILWRIGHT_E2E_BIN'] = $Bin
        Invoke-RtE2E GW-09 'TestVMOwnership: CLI-created VM, approval, recreate invalidates access, lock contention' '^TestVMOwnership$' $own 'TestVMOwnership'
        if ($env:RT_WITH_WINDOWS -eq '1' -and $env:CYGWIN_BASH_PATH) {
            Invoke-RtE2E GW-10 'TestWindowsVMAccess: WinRM listener, PowerShell in the guest, SSH port refused' '^TestWindowsVMAccess$' @{ SAILWRIGHT_VM_ACCESS_E2E = '1'; SAILWRIGHT_E2E_TARGET = 'windows11//amd64'; CYGWIN_BASH_PATH = $env:CYGWIN_BASH_PATH } 'TestWindowsVMAccess'
        } else { Add-RtSkip GW-10 'TestWindowsVMAccess (#303)' 'needs RT_WITH_WINDOWS=1, a windows11 Hyper-V image and CYGWIN_BASH_PATH' }
        $cancel = Get-Setting RT_CANCEL_TARGET 'ubuntu/desktop/amd64/hyperv'
        Invoke-RtE2E GW-11 "E2E build-cancel through the gateway on $cancel" 'TestScenarios/build-cancel$' @{ SAILWRIGHT_E2E_EXECUTOR = 'gateway'; SAILWRIGHT_E2E_TARGET = $cancel }
        Stop-RtGateway
        Invoke-RtScript GW-12 'gateway logs and audit contain no guest password' "Get-Content '$state\audit.jsonl', '$state\logs\*.log' -ErrorAction SilentlyContinue" -AnyExit -NoMatch @('"password":"[^*]', 'P@ssw0rd!')

        $log = Join-Path $script:RtPhaseDir 'logs\GW-serve-noapprovals.log'
        if (Start-RtGateway '--no-approvals' $log) {
            Invoke-RtScript GW-20 'banner shows the safe set only' "Get-Content '$log'" -Match @('disabled \(safe set only\)')
            Sw GW-21 'CLI creates a VM outside the gateway' (@('create') + $TargetArgs + $Insecure)
            Sw GW-21b 'CLI starts it' (@('start') + $TargetArgs + $Insecure)
            Invoke-RtCheck -Id GW-22 -Desc 'tunnel to a VM the gateway did not create is refused' -File $Gw -Arguments @('vm', 'tunnel', $Target, '22') -NonZero -TimeoutSec 300 -Match @('not created by this gateway|403')
            Invoke-RtCheck -Id GW-23 -Desc 'provision_local is refused without an approval console (scenario skips with the gateway reason)' -File (Get-Command go).Source -Arguments @('test', '-tags', 'e2e', './test/e2e', '-run', 'TestScenarios/local-check$', '-count=1', '-v') `
                -Env @{ SAILWRIGHT_E2E_EXECUTOR = 'gateway'; SAILWRIGHT_E2E_OUT = (Join-Path $script:RtPhaseDir 'e2e-GW-23') } -TimeoutSec 600 -Match @('no approval console', 'SKIP: TestScenarios/local-check')
            Sw GW-24 'cleanup CLI VM' (@('destroy') + $TargetArgs)
            Stop-RtGateway
        } else { Add-RtFail GW-20 'gateway starts with --no-approvals' "see $log" }
        $appArg = " -BinDir $(ConvertTo-RtPsLiteral $BinDir) -Port $(ConvertTo-RtPsLiteral $GatewayPort)" + $(if ($AppData -ne 'default') { " -AppData $(ConvertTo-RtPsLiteral $AppData)" } else { '' })
        Add-RtManual GW-30 'approval console: CLI-created VM via MCP vm_info' "In an elevated PowerShell in $Repo run: & .\test\release\gateway-manual.ps1$appArg (new empty state dir, no bypass, binaries from $BinDir) and set the printed variables in a second terminal. Create the VM with the CLI. Ask the agent to call vm_info for ${Target}: the console shows vm_access_decision with VM_NOT_CREATED_BY_GATEWAY ('was not created by this gateway'); type approve <id>; tunnels work. Destroy/recreate with the CLI (once with list_targets between, once without): the tunnel answers 'VM was recreated outside this gateway' until vm_info is approved again. -Legacy repeats it with a legacy isolated state dir."
    } finally {
        Complete-RtGateway
        Remove-Item Env:SAILWRIGHT_GATEWAY_DIR, Env:SAILWRIGHT_GATEWAY_URL -ErrorAction SilentlyContinue
    }
    Complete-RtPhase
}

# ---------------------------------------------------------------- cleanup and report
function Invoke-PhaseCleanup {
    Assert-Bin
    Initialize-RtPhase cleanup
    # Leftovers first: a stuck Packer or Vagrant process would otherwise hold the VMs
    # that CL-01 lists.
    Invoke-RunLeftovers
    foreach ($mode in 'default', 'isolated') {
        $envs = if ($mode -eq 'isolated') { Get-AppDataEnv } else { @{} }
        Invoke-RtCheck -Id "CL-01-$mode" -Desc "no managed VM left ($mode app data)" -File $Bin -Arguments @('destroy', 'list', '--json') -Env $envs `
            -Json { param($d) -not ($d.targets | Where-Object { $_.fields.state -ne 'missing' }) }
    }
    # CL-01 points TEMP into the run again; keep CL-06's result true.
    if ($script:TempRemoved -eq $RunTemp -and (Test-Path -LiteralPath $RunTemp) -and -not @(Get-ChildItem -Force -LiteralPath $RunTemp).Count) { Remove-Item -LiteralPath $RunTemp }
    Invoke-RtScript CL-02 'no kit gateway left' "Get-CimInstance Win32_Process | Where-Object { `$_.CommandLine -like '*$($RunDir -replace "'", "''")*' } | Select-Object ProcessId,CommandLine" -NoMatch @('sailwright-gateway')
    Invoke-RtScript CL-03 'run directory size (delete appdata after reporting)' "'{0:N1} GB' -f ((Get-ChildItem -Recurse -File '$RunDir' -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum / 1GB)" -AnyExit
    Complete-RtPhase
}

# Resolve-CleanupSource is the run directory whose leftovers cleanup looks for:
# RT_CLEANUP_SOURCE (absolute, or a name next to this run) or this run. The
# evidence of cleanup is always written to this run.
function Resolve-CleanupSource {
    $source = Get-Setting RT_CLEANUP_SOURCE
    if (-not $source) { return $RunDir }
    $path = if (Get-RtAbsolutePathProblem RT_CLEANUP_SOURCE $source) { Join-Path (Split-Path -Parent $RunDir) $source } else { $source }
    if (-not (Test-Path -LiteralPath $path -PathType Container)) { throw "RT_CLEANUP_SOURCE: no run directory $path" }
    (Resolve-Path -LiteralPath $path).Path
}

# Get-HyperVInventory lists all Hyper-V VMs. Paths are the files that make up the
# VM: the configuration, checkpoint and paging locations, the hard disks of the VM
# and of each checkpoint, and every parent of a differencing disk. Media are the
# DVD images it has inserted, which it uses but does not own (the installer ISO
# lies in a shared cache). It throws when Get-VM fails. Complete is false for a VM
# whose storage could not be read completely (a missing disk or image, an
# unreadable chain), so its dependencies are unknown.
function Get-HyperVInventory {
    @(Get-VM -ErrorAction Stop | ForEach-Object {
            $vm = $_
            $complete = $true
            $disks = @(); $media = @()
            try {
                $snapshots = @(Get-VMSnapshot -VM $vm -ErrorAction Stop)
                $disks = @(Get-VMHardDiskDrive -VM $vm -ErrorAction Stop | ForEach-Object Path) +
                    @($snapshots | ForEach-Object { Get-VMHardDiskDrive -VMSnapshot $_ -ErrorAction Stop | ForEach-Object Path })
                $media = @(Get-VMDvdDrive -VM $vm -ErrorAction Stop | ForEach-Object Path) +
                    @($snapshots | ForEach-Object { Get-VMDvdDrive -VMSnapshot $_ -ErrorAction Stop | ForEach-Object Path })
            } catch { $complete = $false }
            $chain = Get-DiskChain @($disks | Where-Object { $_ })
            $images = Get-DiskChain @($media | Where-Object { $_ })
            [pscustomobject]@{ Id = $vm.Id.Guid; Name = $vm.Name; CreationTime = $vm.CreationTime; Complete = ($complete -and $chain.Complete -and $images.Complete)
                Paths = @($vm.ConfigurationLocation, $vm.CheckpointFileLocation, $vm.SmartPagingFilePath) + @($chain.Paths); Media = @($images.Paths) }
        })
}

# Invoke-RunLeftovers finds what an aborted build or VM check of the source run
# (Resolve-CleanupSource) left, and only that. A resource belongs to the run when
# the run recorded it or it is tied to the run directory and younger than it:
# - Packer, Vagrant or Ruby processes that the run recorded as started by the kit
#   (processes-started.tsv, same id and start time) and that still run (CL-04);
# - Hyper-V VMs whose files all lie in the run directory, created after it and
#   missing from the inventory the run recorded before its first VM phase (CL-05);
# - VM disks and Hyper-V scratch dirs in the run's TEMP (CL-06).
# The default or an outside app data is shared and never counts. It only reports
# unless RT_CLEANUP_APPLY=1; then it stops those processes, turns off and removes
# those VMs by id and, once no VM at all uses the run's TEMP, deletes it.
function Invoke-RunLeftovers {
    $source = Resolve-CleanupSource
    $roots = @($source)
    $since = (Get-Item -LiteralPath $source).CreationTime
    $sourceTemp = Join-Path $source 'tmp'
    $apply = (Get-Setting RT_CLEANUP_APPLY) -eq '1'
    if ($source -ne $RunDir) { Write-RtNote "cleanup looks for leftovers of $source (created $since)" }

    # Processes count only when the run recorded them as its own descendants
    # (Start-RunRecorder); a command line or start time alone proves nothing.
    $filter = "Name LIKE 'packer%' OR Name = 'vagrant.exe' OR Name = 'ruby.exe' OR Name = 'vmconnect.exe'"
    $recordFile = Join-Path $source 'processes-started.tsv'
    $records = @(Get-Content -LiteralPath $recordFile -ErrorAction SilentlyContinue)
    try {
        $candidates = @(Get-CimInstance Win32_Process -Filter $filter -ErrorAction Stop)
        $procs = @(Select-RtRecordedProcesses $candidates $records @('packer*', 'vagrant.exe', 'ruby.exe', 'vmconnect.exe'))
        # Started after the run directory but not recorded: the recorder can miss a
        # process whose parent ended between two samples, and a run without a
        # record proves nothing. These are reported, never stopped.
        $unproven = @($candidates | Where-Object { $_.CreationDate -ge $since -and $procs.ProcessId -notcontains $_.ProcessId })
        $list = ($procs | ForEach-Object { "$($_.Name) $($_.ProcessId)" }) -join ', '
        if (-not $procs.Count) { Add-RtPass CL-04 'no Packer, Vagrant, Ruby or VM console process of the run left' }
        elseif (-not $apply) { Add-RtFail CL-04 'no Packer, Vagrant, Ruby or VM console process of the run left' "$list; rerun cleanup with RT_CLEANUP_APPLY=1 to stop them" }
        else {
            $failed = @()
            foreach ($p in $procs) {
                # The process id may have been reused since the query: kill only the
                # same id with the same start time.
                $same = @(Get-CimInstance Win32_Process -Filter "ProcessId = $($p.ProcessId)" -ErrorAction Stop | Where-Object { $_.CreationDate -eq $p.CreationDate })
                if (-not $same.Count) { continue }
                # No /T: every process to stop is checked; children are recorded too.
                $out = & taskkill.exe /PID $p.ProcessId /F 2>&1
                # 128: the process ended on its own in the meantime.
                if ($LASTEXITCODE -notin 0, 128) { $failed += "$($p.Name) $($p.ProcessId): $out" }
            }
            # A process id is reused; only the same id with the same start time is ours.
            $left = @(foreach ($p in $procs) {
                    $now = @(Get-CimInstance Win32_Process -Filter "ProcessId = $($p.ProcessId)" -ErrorAction Stop)
                    if (@($now | Where-Object { $_.CreationDate -eq $p.CreationDate }).Count) { $p }
                })
            if ($left.Count) { $failed += "still running: $(($left | ForEach-Object { "$($_.Name) $($_.ProcessId)" }) -join ', ')" }
            if ($failed.Count) { Add-RtFail CL-04 'processes of the run stopped' ($failed -join '; ') } else { Add-RtPass CL-04 'processes of the run stopped' $list }
        }
        $what = 'no unrecorded Packer, Vagrant, Ruby or VM console process started since the run'
        if ($unproven.Count) {
            $why = if ($records.Count) { 'not in the process record' } else { "the run has no process record ($recordFile)" }
            Add-RtFail CL-04b $what "$(($unproven | ForEach-Object { "$($_.Name) $($_.ProcessId) ($($_.CreationDate.ToString('HH:mm:ss')))" }) -join ', '): $why; the kit cannot prove they are the run's, check and stop them by hand"
        } else { Add-RtPass CL-04b $what }
    } catch { Add-RtFail CL-04 'no Packer, Vagrant, Ruby or VM console process of the run left' "process query failed: $($_.Exception.Message)" }

    # VMs first: the run's TEMP may hold their disks, so it is deleted only once a
    # fresh inventory shows that no VM uses it.
    $tempFree = $false
    $inventoryFile = Join-Path $source 'vm-inventory-before.json'
    $before = $null
    if (Test-Path -LiteralPath $inventoryFile) {
        $before = ConvertFrom-RtVmInventory (Get-Content -Raw -LiteralPath $inventoryFile -ErrorAction SilentlyContinue)
    }
    if (-not (Test-Elevated)) { Add-RtSkip CL-05 'no Hyper-V VM of the run left' 'needs an elevated shell for Get-VM' }
    else {
        try {
            $vms = Get-HyperVInventory
            $ours = @(Select-RtRunVMs $vms $roots $since $before)
            $names = ($ours | ForEach-Object { "$($_.Name) ($($_.Id))" }) -join ', '
            $candidates = @($vms | Where-Object { @($_.Paths | Where-Object { $_ }).Count -and @($_.Paths | Where-Object { $_ -and -not (Test-RtPathUnder $_ $roots) }).Count -eq 0 })
            if ($null -eq $before -and $candidates.Count) {
                Add-RtFail CL-05 'no Hyper-V VM of the run left' "$(($candidates | ForEach-Object { "$($_.Name) ($($_.Id))" }) -join ', ') use files in $source, but the run recorded no VM inventory ($inventoryFile), so the kit cannot prove it created them; remove them by hand"
            } elseif (-not $ours.Count) { Add-RtPass CL-05 'no Hyper-V VM of the run left' }
            elseif (-not $apply) { Add-RtFail CL-05 'no Hyper-V VM of the run left' "$names; rerun cleanup with RT_CLEANUP_APPLY=1 to remove them" }
            else {
                $failed = @()
                foreach ($vm in $ours) {
                    try {
                        $live = Get-VM -Id $vm.Id -ErrorAction Stop
                        if ($live.State -ne 'Off') { Stop-VM -VM $live -TurnOff -Force -ErrorAction Stop }
                        Remove-VM -VM $live -Force -ErrorAction Stop
                    } catch { $failed += "$($vm.Name) ($($vm.Id)): $($_.Exception.Message)" }
                }
                if ($failed.Count) { Add-RtFail CL-05 'Hyper-V VMs of the run removed' ($failed -join '; ') } else { Add-RtPass CL-05 'Hyper-V VMs of the run removed' $names }
            }
            $after = Get-HyperVInventory
            $users = @(Get-RtTempReferences $after $sourceTemp)
            $unknown = @($after | Where-Object { -not $_.Complete })
            if ($users.Count) { Write-RtNote "VMs still using $($sourceTemp): $(($users | ForEach-Object Name) -join ', ')" }
            elseif ($unknown.Count) { Write-RtNote "storage of $(($unknown | ForEach-Object Name) -join ', ') could not be read completely; keeping $sourceTemp" }
            else { $tempFree = $true }
        } catch { Add-RtFail CL-05 'no Hyper-V VM of the run left' "Hyper-V inventory failed: $($_.Exception.Message)" }
    }

    # Disks and Hyper-V scratch directories in the run's TEMP mean an aborted build;
    # other files there (installer logs, Go build files) are harmless.
    $items = @(Get-ChildItem -Force -LiteralPath $sourceTemp -ErrorAction SilentlyContinue)
    $heavy = @(Get-ChildItem -Recurse -Force -LiteralPath $sourceTemp -Include '*.vhd', '*.vhdx', '*.avhdx', '*.vmcx', '*.vmgs' -ErrorAction SilentlyContinue) + @($items | Where-Object { $_.PSIsContainer -and $_.Name -like 'hyperv*' })
    if (-not $items.Count) { Add-RtPass CL-06 'run TEMP has no build leftovers' }
    elseif (-not $apply) {
        if ($heavy.Count) { Add-RtFail CL-06 'run TEMP has no build leftovers' "$($heavy.Count) VM disks or scratch dirs in $sourceTemp; rerun cleanup with RT_CLEANUP_APPLY=1 to delete them" }
        else { Add-RtPass CL-06 'run TEMP has no build leftovers' "$($items.Count) other entries in $sourceTemp" }
    } elseif (-not $tempFree) {
        Add-RtSkip CL-06 'run TEMP removed' "kept ${sourceTemp}: only a complete elevated Hyper-V inventory without a VM using it allows deleting it"
    } else {
        Remove-Item -Recurse -Force -LiteralPath $sourceTemp -ErrorAction SilentlyContinue
        if (Test-Path -LiteralPath $sourceTemp) { Add-RtFail CL-06 'run TEMP removed' "$sourceTemp still exists (a file is in use?)" } else { Add-RtPass CL-06 'run TEMP removed' $sourceTemp; $script:TempRemoved = $sourceTemp }
    }
}

$PhaseOrder = @('preflight', 'kit', 'cli', 'selfupdate', 'install', 'hyperv-verify', 'provision-local', 'build', 'vm', 'gateway', 'cleanup')

# Resolve-ReportRuns turns RT_REPORT_RUNS (run directories separated by ';',
# oldest first, absolute or names next to this run) into paths. This run comes
# last unless it is listed.
function Resolve-ReportRuns {
    $parent = Split-Path -Parent $RunDir
    $runs = @(foreach ($item in ((Get-Setting RT_REPORT_RUNS) -split ';')) {
            $item = $item.Trim()
            if (-not $item) { continue }
            $path = if (Get-RtAbsolutePathProblem RT_REPORT_RUNS $item) { Join-Path $parent $item } else { $item }
            if (-not (Test-Path -LiteralPath $path -PathType Container)) { throw "RT_REPORT_RUNS: no run directory $path" }
            (Resolve-Path -LiteralPath $path).Path
        })
    if (-not ($runs | Where-Object { $_ -eq $RunDir })) { $runs += $RunDir }
    $runs
}

function Invoke-PhaseReport {
    $report = Join-Path $RunDir 'report.md'
    $runs = @(Resolve-ReportRuns)
    $provenance = & $script:RtProvenance
    $binary = & $script:RtBinary
    $entries = @(Select-RtPhaseSummaries $runs $provenance $binary)
    $current = @($entries | Where-Object { $_.Counted -and -not $_.Superseded } | Sort-Object { $i = [array]::IndexOf($PhaseOrder, $_.Phase); if ($i -lt 0) { 99 } else { $i } })
    $lines = @("# Release test report: $(Get-Setting RT_PLAN 'unspecified') on $(Get-RtHost)", '', "- commit: $(& git -C $Repo rev-parse HEAD)", "- binary version: $Version", "- target: $Target", "- provenance: $(Get-RtOrNone $script:RtProvenance)", "- binary: $(Get-RtOrNone $script:RtBinary)", "- app data: $AppData", '')
    if ($runs.Count -gt 1) {
        $lines += @('## Runs', '', 'The last run of a phase counts; earlier runs of it are listed as superseded.', '', '| Phase | Run | Superseded runs |', '| --- | --- | --- |')
        foreach ($e in $current) {
            $older = @($entries | Where-Object { $_.Superseded -and $_.Phase -eq $e.Phase } | ForEach-Object { Split-Path -Leaf $_.RunDir })
            $lines += "| $($e.Phase) | $(Split-Path -Leaf $e.RunDir) | $($older -join ', ') |"
        }
        $lines += ''
    }
    # Summaries of another product tree or target (or from an older kit) would mix
    # candidates in one report.
    $other = @($entries | Where-Object { -not $_.Counted })
    if ($other.Count) {
        $lines += @('## Not counted', '', "Only summaries with provenance ``$provenance`` count.", '', '| Phase | Run | Provenance |', '| --- | --- | --- |')
        foreach ($e in $other) { $lines += "| $($e.Phase) | $(Split-Path -Leaf $e.RunDir) | $(if ($e.Provenance) { $e.Provenance } else { 'none' }) |" }
        $lines += ''
    }
    foreach ($e in $current) {
        $title = if ($runs.Count -gt 1) { " (run $(Split-Path -Leaf $e.RunDir))" } else { '' }
        $lines += (Get-Content $e.Summary | ForEach-Object { if ($_ -match '^# ') { ($_ -replace '^# ', '## ') + $title } else { $_ } }) + ''
    }
    Set-Content -Path $report -Value $lines -Encoding UTF8
    Write-Host "report: $report"
    foreach ($e in $current) {
        if (Test-Path -LiteralPath $e.Results) { Get-Content $e.Results | Where-Object { ($_ -split "`t")[1] -eq 'FAIL' } | ForEach-Object { "$($e.Phase): $_" } }
    }
}

if (-not $Phases) {
    Get-Help $PSCommandPath | Out-String | Write-Host
    Write-Host 'phases: preflight kit cli selfupdate install hyperv-verify provision-local build vm gateway cleanup report'
    exit 2
}
$failed = $false
foreach ($phase in $Phases) {
    $script:RtPhaseFailed = $false
    switch ($phase) {
        'preflight' { Invoke-PhasePreflight }
        'kit' { Invoke-PhaseKit }
        'cli' { Invoke-PhaseCli }
        'selfupdate' { Invoke-PhaseSelfupdate }
        'install' { Invoke-PhaseInstall }
        'hyperv-verify' { Invoke-PhaseHypervVerify }
        'provision-local' { Invoke-PhaseProvisionLocal }
        'build' { Invoke-PhaseBuild }
        'vm' { Invoke-PhaseVm }
        'gateway' { Invoke-PhaseGateway }
        'cleanup' { Invoke-PhaseCleanup }
        'report' { Invoke-PhaseReport }
        default { Write-Error "unknown phase: $phase"; exit 2 }
    }
    if ($script:RtPhaseFailed) { $failed = $true }
}
if ($failed) { exit 1 }
exit 0
