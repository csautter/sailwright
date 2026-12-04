# Release test kit: helpers for deterministic, batched host checks on Windows.
# PowerShell 5.1 and 7 compatible. Dot-source from a phase script:
#
#   . "$PSScriptRoot\lib\rt.ps1"
#   Initialize-RtPhase cli
#   Invoke-RtCheck -Id CLI-02 -Desc '--version' -Match 'local-' -File $Bin -Arguments '--version'
#   Complete-RtPhase
#
# Each check writes <phase>\logs\<ID>.log and one line to <phase>\results.tsv
# (ID, STATUS, SECONDS, DESCRIPTION, DETAIL). Logs are redacted: JSON
# "password" values and `vm info` password lines never reach them.

$script:RtKitDir = Split-Path -Parent $PSScriptRoot
$script:RtRepoRoot = (Resolve-Path (Join-Path $script:RtKitDir '..\..')).Path

function Get-RtHost { ($env:COMPUTERNAME).ToLowerInvariant() }

function Initialize-RtPhase([string]$Phase) {
    if (-not $env:RT_RUN_DIR) {
        $env:RT_RUN_DIR = Join-Path $script:RtKitDir ("out\{0}-{1}" -f (Get-RtHost), (Get-Date -Format yyyyMMdd))
    }
    $script:RtPhase = $Phase
    $script:RtPhaseDir = Join-Path $env:RT_RUN_DIR $Phase
    $script:RtResults = Join-Path $script:RtPhaseDir 'results.tsv'
    New-Item -ItemType Directory -Force -Path (Join-Path $script:RtPhaseDir 'logs') | Out-Null
    Set-Content -Path $script:RtResults -Value $null -Encoding UTF8
    $script:RtStarted = Get-Date
    Write-Host "== phase $Phase  (results: $script:RtPhaseDir)"
}

function Add-RtResult([string]$Id, [string]$Status, [int]$Seconds, [string]$Desc, [string]$Detail = '') {
    $detail = ($Detail -replace "[`t`r`n]", ' ')
    if ($detail.Length -gt 300) { $detail = $detail.Substring(0, 300) }
    Add-Content -Path $script:RtResults -Value ("{0}`t{1}`t{2}`t{3}`t{4}" -f $Id, $Status, $Seconds, $Desc, $detail) -Encoding UTF8
    $suffix = if ($detail) { "  -- $($detail.Substring(0, [Math]::Min(160, $detail.Length)))" } else { '' }
    Write-Host ("  {0,-8} {1,-6} {2,4}s  {3}{4}" -f $Id, $Status, $Seconds, $Desc, $suffix)
}

function Protect-RtText([string]$Text) {
    if ($null -eq $Text) { return '' }
    $Text = [regex]::Replace($Text, '("password"\s*:\s*")[^"]*"', '$1***"')
    $Text = [regex]::Replace($Text, '(?m)^(Password: )[^*].*$', '$1***REDACTED***')
    [regex]::Replace($Text, '(ansible_password[=:]\s*)\S+', '$1***')
}

# ConvertTo-RtArgString quotes arguments the way CommandLineToArgvW parses them.
function ConvertTo-RtArgString([string[]]$Arguments) {
    $parts = foreach ($arg in $Arguments) {
        if ($arg -ne '' -and $arg -notmatch '[\s"]') { $arg; continue }
        $builder = New-Object System.Text.StringBuilder
        [void]$builder.Append('"')
        $backslashes = 0
        foreach ($ch in $arg.ToCharArray()) {
            if ($ch -eq '\') { $backslashes++; continue }
            if ($ch -eq '"') { [void]$builder.Append('\' * ($backslashes * 2 + 1)); [void]$builder.Append('"') }
            else { [void]$builder.Append('\' * $backslashes); [void]$builder.Append($ch) }
            $backslashes = 0
        }
        [void]$builder.Append('\' * ($backslashes * 2))
        [void]$builder.Append('"')
        $builder.ToString()
    }
    $parts -join ' '
}

# Invoke-RtProcess runs File with Arguments and Env (hashtable), stdin closed.
# TimeoutSec may be fractional. Returns @{ ExitCode; Stdout; Stderr; TimedOut }.
function Invoke-RtProcess([string]$File, [string[]]$Arguments = @(), [hashtable]$Env = @{}, [double]$TimeoutSec = 900) {
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $File
    $psi.Arguments = ConvertTo-RtArgString $Arguments
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.RedirectStandardInput = $true
    $psi.CreateNoWindow = $true
    $psi.WorkingDirectory = $script:RtRepoRoot
    foreach ($key in $Env.Keys) { $psi.EnvironmentVariables[$key] = [string]$Env[$key] }
    $process = [System.Diagnostics.Process]::Start($psi)
    $process.StandardInput.Close()
    $stdout = $process.StandardOutput.ReadToEndAsync()
    $stderr = $process.StandardError.ReadToEndAsync()
    $timedOut = -not $process.WaitForExit([int][Math]::Ceiling($TimeoutSec * 1000))
    if ($timedOut) {
        & taskkill.exe /T /F /PID $process.Id 2>$null | Out-Null
        $process.WaitForExit(30000) | Out-Null
    }
    $process.WaitForExit()
    @{ ExitCode = if ($timedOut) { 124 } else { $process.ExitCode }; Stdout = $stdout.Result; Stderr = $stderr.Result; TimedOut = $timedOut }
}

# Wait-RtGatewayReady returns whether the gateway Process serves VM tools. The
# gateway listens at once and asks agents to retry VM tools until its targets are
# loaded; `Gw connect --check --ready` fails until then, and also while its status
# cannot be read. Older gateways listed the targets before they listened (about
# 75 s on a Hyper-V host), so the default limit is long. RT_GATEWAY_START_TIMEOUT
# (whole seconds, default 300) is one deadline, to the millisecond, for the whole
# wait including the probes; a probe that times out is killed, which can delay the
# failure by the cleanup wait of Invoke-RtProcess.
function Wait-RtGatewayReady([System.Diagnostics.Process]$Process, [string]$Gw) {
    $timeout = 300
    if ($env:RT_GATEWAY_START_TIMEOUT -match '^\d+$') { $timeout = [int]$env:RT_GATEWAY_START_TIMEOUT }
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($true) {
        $remaining = $timeout - $clock.Elapsed.TotalSeconds
        if ($remaining -le 0 -or $Process.HasExited) { return $false }
        $probe = Invoke-RtProcess -File $Gw -Arguments @('connect', '--check', '--ready') -TimeoutSec ([Math]::Min(30.0, $remaining))
        if ($probe.ExitCode -eq 0) { return ($clock.Elapsed.TotalSeconds -lt $timeout) }
        $remaining = $timeout - $clock.Elapsed.TotalSeconds
        if ($remaining -gt 0) { Start-Sleep -Milliseconds ([int][Math]::Ceiling([Math]::Min(1000, $remaining * 1000))) }
    }
}

# Invoke-RtCheck writes nothing to the pipeline; $script:RtLastPassed tells
# whether the check passed. -ExpectExit N (default 0) | -AnyExit | -NonZero, -Match/-NoMatch
# regexes (.NET, multiline), -Json { param($d) ... } over the parsed stdout.
function Invoke-RtCheck {
    param(
        [Parameter(Mandatory)] [string]$Id,
        [Parameter(Mandatory)] [string]$Desc,
        [Parameter(Mandatory)] [string]$File,
        [string[]]$Arguments = @(),
        [hashtable]$Env = @{},
        [int]$ExpectExit = 0,
        [switch]$AnyExit,
        [switch]$NonZero,
        [string[]]$Match = @(),
        [string[]]$NoMatch = @(),
        [scriptblock]$Json,
        [int]$TimeoutSec = 900
    )
    if ($Arguments -contains '--show-password') {
        Add-RtResult $Id FAIL 0 $Desc 'refusing to log a command with --show-password'
        $script:RtLastPassed = $false
        return
    }
    $started = Get-Date
    $result = Invoke-RtProcess -File $File -Arguments $Arguments -Env $Env -TimeoutSec $TimeoutSec
    $all = "$($result.Stdout)`n$($result.Stderr)"
    $log = Join-Path $script:RtPhaseDir "logs\$Id.log"
    $header = "> $File $(ConvertTo-RtArgString $Arguments)`n# exit $($result.ExitCode)`n--- stdout`n"
    Set-Content -Path $log -Encoding UTF8 -Value ($header + (Protect-RtText $result.Stdout) + "`n--- stderr`n" + (Protect-RtText $result.Stderr))
    $problems = New-Object System.Collections.Generic.List[string]
    if ($result.TimedOut) { $problems.Add("timed out after ${TimeoutSec}s") }
    elseif (-not $AnyExit) {
        if ($NonZero) { if ($result.ExitCode -eq 0) { $problems.Add('expected a non-zero exit') } }
        elseif ($result.ExitCode -ne $ExpectExit) { $problems.Add("exit $($result.ExitCode), expected $ExpectExit") }
    }
    foreach ($re in $Match) { if ($all -notmatch "(?m)$re") { $problems.Add("missing /$re/") } }
    foreach ($re in $NoMatch) { if ($all -match "(?m)$re") { $problems.Add("unexpected /$re/") } }
    if ($Json) {
        try {
            $d = $result.Stdout | ConvertFrom-Json
            if (-not (& $Json $d)) { $problems.Add("json check failed: $Json") }
        } catch { $problems.Add("json check failed: $($_.Exception.Message)") }
    }
    $seconds = [int]((Get-Date) - $started).TotalSeconds
    $script:RtLastPassed = ($problems.Count -eq 0)
    if ($script:RtLastPassed) { Add-RtResult $Id PASS $seconds $Desc; return }
    Add-RtResult $Id FAIL $seconds $Desc ("{0} (log: logs\{1}.log)" -f ($problems -join '; '), $Id)
}

# Invoke-RtScript runs a PowerShell script block in a child powershell.exe so that
# Windows cmdlets (Get-VM, Get-Service) get the same logging and timeout handling.
function Invoke-RtScript {
    param([Parameter(Mandatory)] [string]$Id, [Parameter(Mandatory)] [string]$Desc, [Parameter(Mandatory)] [string]$Script,
        [string[]]$Match = @(), [string[]]$NoMatch = @(), [switch]$AnyExit, [int]$TimeoutSec = 900, [hashtable]$Env = @{})
    $shell = (Get-Process -Id $PID).Path
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes("`$ErrorActionPreference='Stop'; $Script"))
    Invoke-RtCheck -Id $Id -Desc $Desc -File $shell -Arguments @('-NoProfile', '-NonInteractive', '-EncodedCommand', $encoded) `
        -Match $Match -NoMatch $NoMatch -AnyExit:$AnyExit -TimeoutSec $TimeoutSec -Env $Env
}

function Add-RtPass([string]$Id, [string]$Desc, [string]$Detail = '') { Add-RtResult $Id PASS 0 $Desc $Detail }
function Add-RtFail([string]$Id, [string]$Desc, [string]$Detail = '') { Add-RtResult $Id FAIL 0 $Desc $Detail }
function Add-RtSkip([string]$Id, [string]$Desc, [string]$Reason) { Add-RtResult $Id SKIP 0 $Desc $Reason }
function Add-RtManual([string]$Id, [string]$Desc, [string]$Instructions) {
    Add-RtResult $Id MANUAL 0 $Desc $Instructions
    Add-Content -Path (Join-Path $script:RtPhaseDir 'manual.txt') -Value "${Id}: $Desc`n$Instructions`n" -Encoding UTF8
}
function Write-RtNote([string]$Text) {
    Write-Host "  note: $Text"
    Add-Content -Path (Join-Path $script:RtPhaseDir 'notes.txt') -Value $Text -Encoding UTF8
}

function Assert-RtDisposable {
    if ($env:RT_DISPOSABLE -ne '1') {
        throw 'This phase changes the machine beyond the test directories. Run it only on a disposable VM, with RT_DISPOSABLE=1 in release.env.ps1.'
    }
}

# Invoke-RtE2E runs deterministic E2E scenarios and keeps their reports.
function Invoke-RtE2E([string]$Id, [string]$Desc, [string]$Run, [hashtable]$Env = @{}, [string]$Test = 'TestScenarios') {
    $out = Join-Path $script:RtPhaseDir "e2e-$Id"
    New-Item -ItemType Directory -Force -Path $out | Out-Null
    $Env['SAILWRIGHT_E2E_OUT'] = $out
    $timeout = if ($env:RT_E2E_TIMEOUT) { [int]$env:RT_E2E_TIMEOUT } else { 86400 }
    Invoke-RtCheck -Id $Id -Desc $Desc -File (Get-Command go).Source -Arguments @('test', '-tags', 'e2e', './test/e2e', '-run', $Run, '-count=1', "-timeout=${timeout}s", '-v') `
        -Env $Env -TimeoutSec $timeout -Match @('^ok\s', "--- PASS: $Test") -NoMatch @('--- FAIL')
}

# ---------------------------------------------------------------- pure helpers (tests/rt.Tests.ps1)

# Get-RtAbsolutePathProblem explains why a kit path setting is unusable, or returns
# ''. Checks run with the repository root as working directory while the kit itself
# resolves paths against the shell's location, so a relative or drive-relative path
# (C:out) would name two different directories.
function Get-RtAbsolutePathProblem([string]$Name, [string]$Path) {
    if (-not $Path) { return '' }
    if ($Path -match '^[A-Za-z]:[\\/]' -or $Path -match '^[\\/]{2}[^\\/]') { return '' }
    "$Name must be an absolute path (for example C:\rt\run1), got '$Path'"
}

# Get-RtOpenSshClientProblem returns '' when TestVMAccess finds an ssh.exe and
# scp.exe that belong together: both in Dir (System32\OpenSSH), or else the ssh on
# PATH (PathSsh) with scp.exe next to it, as resolveWindowsSSHClient picks them. A
# host with only the OpenSSH server capability has scp.exe without ssh.exe in
# System32\OpenSSH.
function Get-RtOpenSshClientProblem([string]$Dir, [string]$PathSsh = '') {
    $missing = @(foreach ($exe in 'ssh.exe', 'scp.exe') { if (-not (Test-Path -LiteralPath (Join-Path $Dir $exe) -PathType Leaf)) { $exe } })
    if (-not $missing.Count) { return '' }
    if ($PathSsh -and (Test-Path -LiteralPath (Join-Path (Split-Path -Parent $PathSsh) 'scp.exe') -PathType Leaf)) { return '' }
    "missing $($missing -join ' and ') in $Dir and no ssh.exe with scp.exe next to it on PATH; install the Windows OpenSSH client from an elevated PowerShell: Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0"
}

# Get-RtVagrantBoxes parses `vagrant box list` into objects with Name and Provider.
function Get-RtVagrantBoxes([string]$Output) {
    foreach ($line in ($Output -split "`r?`n")) {
        if ($line -match '^(\S+)\s+\(([^,\s)]+)') { [pscustomobject]@{ Name = $Matches[1]; Provider = $Matches[2] } }
    }
}

# Get-RtHypervDefaultName is the Hyper-V VM and Vagrant box name of a default
# (unnamed) instance, as pkg/build InstanceName and the deploy box settings use it.
function Get-RtHypervDefaultName($Target) {
    if ($Target.os -eq 'windows11') { return 'win11-packer' }
    if ($Target.os -eq 'ubuntu') { $type = if ($Target.type) { $Target.type } else { 'server' }; return "linux-ubuntu-$type-packer" }
    ''
}

# Get-RtBoxOnlyTargets returns the Hyper-V targets of a `destroy list --json`
# listing that only exist because their Vagrant box is still registered: default
# instance, box listed for the hyperv provider, no Hyper-V VM of that name. Without
# a VM list (null, e.g. not elevated) nothing is classified.
function Get-RtBoxOnlyTargets($Listing, [string]$BoxList, [string[]]$VmNames) {
    if ($null -eq $VmNames) { return }
    $boxes = @(Get-RtVagrantBoxes $BoxList | Where-Object Provider -eq 'hyperv' | ForEach-Object Name)
    foreach ($t in @($Listing.targets)) {
        if ($t.engine -ne 'hyperv' -or $t.name -or $t.fields.state -eq 'missing') { continue }
        $name = Get-RtHypervDefaultName $t
        if ($name -and $boxes -contains $name -and $VmNames -notcontains $name) {
            [pscustomobject]@{ Target = ('{0}/{1}/{2}' -f $t.os, $t.type, $t.arch); Box = $name }
        }
    }
}

# Test-RtPathUnder tells whether Path lies inside one of Roots (case-insensitive,
# whole path components only).
function Test-RtPathUnder([string]$Path, [string[]]$Roots) {
    if (-not $Path) { return $false }
    $full = [IO.Path]::GetFullPath($Path).TrimEnd('\', '/')
    foreach ($root in $Roots) {
        if (-not $root) { continue }
        $r = [IO.Path]::GetFullPath($root).TrimEnd('\', '/')
        if ($full.Equals($r, [StringComparison]::OrdinalIgnoreCase) -or $full.StartsWith("$r\", [StringComparison]::OrdinalIgnoreCase)) { return $true }
    }
    $false
}

# Select-RtRunVMs returns the VMs that a run demonstrably created: every
# configuration, checkpoint and disk path lies inside Roots, the VM was created
# after the run started (Since), and its id is not in the inventory the run
# recorded before it created VMs (Before). Without such an inventory nothing is
# selected. VMs are objects with Id, Name, CreationTime, Paths (string[]).
function Select-RtRunVMs($VMs, [string[]]$Roots, [datetime]$Since, $Before) {
    if ($null -eq $Before) { return }
    $known = @($Before | ForEach-Object { ([string]$_).ToLowerInvariant() })
    foreach ($vm in @($VMs)) {
        $paths = @($vm.Paths | Where-Object { $_ })
        if (-not $paths.Count -or $vm.CreationTime -lt $Since) { continue }
        if ($known -contains ([string]$vm.Id).ToLowerInvariant()) { continue }
        if (@($paths | Where-Object { -not (Test-RtPathUnder $_ $Roots) }).Count -eq 0) { $vm }
    }
}

# Select-RtDescendants returns the processes below RootId in Processes (objects
# with ProcessId, ParentProcessId, CreationDate), and below any of Known (objects
# with ProcessId and CreationDate that were descendants before, so a process
# whose parents ended keeps its children counted). A child counts only if it
# started after its parent, so a reused parent id does not adopt strangers.
function Select-RtDescendants($Processes, [int]$RootId, [datetime]$RootStart, $Known = @()) {
    $children = @{}
    foreach ($p in @($Processes)) {
        $key = [int]$p.ParentProcessId
        if (-not $children.ContainsKey($key)) { $children[$key] = New-Object System.Collections.Generic.List[object] }
        $children[$key].Add($p)
    }
    $queue = New-Object System.Collections.Generic.Queue[object]
    $queue.Enqueue([pscustomobject]@{ ProcessId = $RootId; CreationDate = $RootStart })
    $seen = @{ $RootId = $true }
    foreach ($k in $(if ($null -ne $Known) { $Known } else { @() })) {
        $alive = @($Processes | Where-Object { $_.ProcessId -eq $k.ProcessId -and $_.CreationDate -eq $k.CreationDate })
        if ($alive.Count -and -not $seen.ContainsKey([int]$k.ProcessId)) { $seen[[int]$k.ProcessId] = $true; $queue.Enqueue($alive[0]) }
    }
    while ($queue.Count) {
        $parent = $queue.Dequeue()
        if (-not $children.ContainsKey([int]$parent.ProcessId)) { continue }
        foreach ($child in $children[[int]$parent.ProcessId]) {
            if ($seen.ContainsKey([int]$child.ProcessId) -or -not $child.CreationDate -or $child.CreationDate -lt $parent.CreationDate) { continue }
            $seen[[int]$child.ProcessId] = $true
            $child
            $queue.Enqueue($child)
        }
    }
}

# Format-RtProcessRecord is the line a recorder writes for a process: id, name and
# start time (round-trip format), separated by tabs.
function Format-RtProcessRecord($Process) { "{0}`t{1}`t{2}" -f $Process.ProcessId, $Process.Name, $Process.CreationDate.ToString('o') }

# Select-RtRecordedProcesses returns the processes in Processes that a recorder
# saw as descendants of the kit (Lines from Format-RtProcessRecord): same id,
# same start time, and a name in Names (wildcards allowed).
function Select-RtRecordedProcesses($Processes, [string[]]$Lines, [string[]]$Names) {
    $recorded = @{}
    foreach ($line in @($Lines)) {
        $fields = ([string]$line).Split("`t")
        if ($fields.Count -eq 3) { $recorded["$($fields[0])`t$($fields[2])"] = $true }
    }
    foreach ($p in @($Processes)) {
        if (-not $p.CreationDate) { continue }
        if (-not @($Names | Where-Object { $p.Name -like $_ }).Count) { continue }
        if ($recorded.ContainsKey("$($p.ProcessId)`t$($p.CreationDate.ToString('o'))")) { $p }
    }
}

# Start-RtProcessRecorder starts a job that appends, every few seconds, every new
# descendant of the process RootId to File. A process that outlives its parents
# (Packer after a cancelled build) stays recorded, so cleanup can prove it
# belongs to the run.
function Start-RtProcessRecorder([string]$File, [int]$RootId, [int]$IntervalSec = 3) {
    $lib = Join-Path $PSScriptRoot 'rt.ps1'
    $rootStart = (Get-Process -Id $RootId).StartTime
    Start-Job -ScriptBlock {
        . $using:lib
        $file = $using:File; $root = $using:RootId; $start = $using:rootStart; $interval = $using:IntervalSec
        $known = @{}
        $found = New-Object System.Collections.Generic.List[object]
        while ($true) {
            try {
                foreach ($p in @(Select-RtDescendants @(Get-CimInstance Win32_Process -ErrorAction Stop) $root $start $found.ToArray())) {
                    $line = Format-RtProcessRecord $p
                    if ($known.ContainsKey($line)) { continue }
                    # Written first: a failed write is retried at the next sample.
                    Add-Content -LiteralPath $file -Value $line -Encoding ASCII -ErrorAction Stop
                    $known[$line] = $true
                    $found.Add([pscustomobject]@{ ProcessId = $p.ProcessId; CreationDate = $p.CreationDate })
                }
            } catch { Add-Content -LiteralPath "$file.errors" -Value "$(Get-Date -Format HH:mm:ss) $($_.Exception.Message)" }
            Start-Sleep -Seconds $interval
        }
    }
}

# Get-DiskChain returns the Paths of Disks with all parents of differencing disks
# (ISO images have none), and Complete = false when a disk is missing or cannot
# be read.
function Get-DiskChain([string[]]$Disks) {
    $seen = @{}
    $paths = New-Object System.Collections.Generic.List[string]
    $complete = $true
    $queue = New-Object System.Collections.Generic.Queue[string]
    foreach ($disk in $Disks) { if ($disk) { $queue.Enqueue($disk) } }
    while ($queue.Count) {
        $disk = $queue.Dequeue()
        if ($seen.ContainsKey($disk.ToLowerInvariant())) { continue }
        $seen[$disk.ToLowerInvariant()] = $true
        $paths.Add($disk)
        if (-not (Test-Path -LiteralPath $disk -PathType Leaf)) { $complete = $false; continue }
        if ($disk -notmatch '\.(a?vhdx?)$') { continue }
        try {
            $parent = (Get-VHD -Path $disk -ErrorAction Stop).ParentPath
            if ($parent) { $queue.Enqueue($parent) }
        } catch { $complete = $false }
    }
    [pscustomobject]@{ Paths = $paths.ToArray(); Complete = $complete }
}

# ConvertFrom-RtRgb565 turns a Hyper-V console thumbnail (16-bit RGB565 pixels,
# row by row) into a System.Drawing.Bitmap.
function ConvertFrom-RtRgb565([byte[]]$Data, [int]$Width, [int]$Height) {
    Add-Type -AssemblyName System.Drawing
    if ($Data.Length -lt $Width * $Height * 2) { throw "thumbnail has $($Data.Length) bytes, expected $($Width * $Height * 2)" }
    $bmp = New-Object System.Drawing.Bitmap $Width, $Height, ([System.Drawing.Imaging.PixelFormat]::Format16bppRgb565)
    $bits = $bmp.LockBits((New-Object System.Drawing.Rectangle 0, 0, $Width, $Height), [System.Drawing.Imaging.ImageLockMode]::WriteOnly, $bmp.PixelFormat)
    try {
        for ($y = 0; $y -lt $Height; $y++) {
            [Runtime.InteropServices.Marshal]::Copy($Data, $y * $Width * 2, [IntPtr]($bits.Scan0.ToInt64() + $y * $bits.Stride), $Width * 2)
        }
    } finally { $bmp.UnlockBits($bits) }
    $bmp
}

# Get-RtHyperVThumbnail returns the console of a running Hyper-V VM (by id) as
# RGB565 bytes. Needs an elevated shell or the Hyper-V Administrators group.
function Get-RtHyperVThumbnail([string]$VmId, [int]$Width, [int]$Height) {
    $ns = 'root\virtualization\v2'
    $svc = Get-CimInstance -Namespace $ns -ClassName Msvm_VirtualSystemManagementService -ErrorAction Stop
    $settings = @(Get-CimInstance -Namespace $ns -ClassName Msvm_VirtualSystemSettingData -Filter "VirtualSystemIdentifier = '$VmId' AND VirtualSystemType = 'Microsoft:Hyper-V:System:Realized'" -ErrorAction Stop)
    if ($settings.Count -ne 1) { throw "no realized settings for VM $VmId" }
    $result = Invoke-CimMethod -InputObject $svc -MethodName GetVirtualSystemThumbnailImage -Arguments @{ TargetSystem = $settings[0]; WidthPixels = [uint16]$Width; HeightPixels = [uint16]$Height } -ErrorAction Stop
    if ($result.ReturnValue -ne 0) { throw "GetVirtualSystemThumbnailImage returned $($result.ReturnValue)" }
    [byte[]]$result.ImageData
}

# Start-RtConsoleSampler starts a job that saves, until it is stopped, a PNG of the console of
# every running VM not in KnownIds whose configuration lies in Roots (the run's
# build VM) whenever it changes (at most Max images), into
# Dir. Errors go to Dir\errors.log. Runs inside a job, so it dot-sources Lib.
function Start-RtConsoleSampler([string]$Dir, [string[]]$KnownIds, [string[]]$Roots, [int]$IntervalSec = 10, [int]$Max = 300) {
    New-Item -ItemType Directory -Force -Path $Dir | Out-Null
    $lib = Join-Path $PSScriptRoot 'rt.ps1'
    $known = @($KnownIds)
    Start-Job -ScriptBlock {
        $lib = $using:lib; $dir = $using:Dir; $known = $using:known; $roots = $using:Roots; $interval = $using:IntervalSec; $max = $using:Max
        . $lib
        $last = @{}
        $saved = 0
        $sha = [Security.Cryptography.SHA1]::Create()
        while ($saved -lt $max) {
            foreach ($vm in @(Get-VM -ErrorAction SilentlyContinue | Where-Object { $_.State -eq 'Running' -and $known -notcontains $_.Id.Guid -and (Test-RtPathUnder $_.ConfigurationLocation $roots) })) {
                try {
                    $data = Get-RtHyperVThumbnail $vm.Id.Guid 1024 768
                    $hash = [Convert]::ToBase64String($sha.ComputeHash($data))
                    if ($last[$vm.Id.Guid] -eq $hash) { continue }
                    $last[$vm.Id.Guid] = $hash
                    $bmp = ConvertFrom-RtRgb565 $data 1024 768
                    try { $bmp.Save((Join-Path $dir ('{0}-{1}.png' -f ($vm.Name -replace '[^\w.-]', '_'), (Get-Date -Format HHmmss))), [System.Drawing.Imaging.ImageFormat]::Png) } finally { $bmp.Dispose() }
                    $saved++
                } catch { Add-Content -LiteralPath (Join-Path $dir 'errors.log') -Value "$(Get-Date -Format HH:mm:ss) $($vm.Name): $($_.Exception.Message)" }
            }
            Start-Sleep -Seconds $interval
        }
    }
}

# ConvertFrom-RtVmInventory reads the VM inventory a run recorded before it created
# VMs: the ids, or $null unless the JSON has an "ids" list of GUIDs (an empty list
# is valid). $null means no proof, so no VM is selected.
function ConvertFrom-RtVmInventory([string]$Json) {
    if (-not $Json) { return $null }
    try { $data = $Json | ConvertFrom-Json -ErrorAction Stop } catch { return $null }
    if ($null -eq $data -or -not ($data.PSObject.Properties.Name -contains 'ids')) { return $null }
    $raw = $data.ids
    if ($null -eq $raw -or -not ($raw -is [array])) { return $null }
    $ids = New-Object System.Collections.Generic.List[string]
    foreach ($id in $raw) {
        $guid = [guid]::Empty
        if (-not ($id -is [string]) -or -not [guid]::TryParse($id, [ref]$guid)) { return $null }
        $ids.Add($guid.Guid)
    }
    , $ids.ToArray()
}

# Get-RtTempReferences returns the VMs that still use a file below Dir, one of
# their own files (Paths) or an inserted image (Media), so the directory must stay.
function Get-RtTempReferences($VMs, [string]$Dir) {
    foreach ($vm in @($VMs)) {
        $used = @($vm.Paths) + @($vm.Media)
        if (@($used | Where-Object { $_ -and (Test-RtPathUnder $_ @($Dir)) }).Count) { $vm }
    }
}

# Get-RtSummaryField reads a "- <Field>: value" line of a phase summary ('' when
# the summary has none, for example from an older kit; 'none' counts as '').
function Get-RtSummaryField([string]$Summary, [string]$Field) {
    $prefix = "- ${Field}: "
    $line = @(Get-Content -LiteralPath $Summary -Encoding UTF8 -ErrorAction SilentlyContinue | Where-Object { $_.StartsWith($prefix) }) | Select-Object -First 1
    $value = if ($line) { $line.Substring($prefix.Length).Trim() } else { '' }
    if ($value -in 'none', 'unknown') { '' } else { $value }
}

# Get-RtFileIdentity is a short SHA-256 of the files that exist among Paths, in
# order ('' when none exists), so a summary names the binaries it tested.
function Get-RtFileIdentity([string[]]$Paths) {
    $sha = [Security.Cryptography.SHA256]::Create()
    $parts = @(foreach ($path in $Paths) {
            if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { continue }
            $stream = [IO.File]::OpenRead($path)
            try { -join ($sha.ComputeHash($stream) | ForEach-Object { $_.ToString('x2') }) } finally { $stream.Dispose() }
        })
    if (-not $parts.Count) { return '' }
    (-join ($sha.ComputeHash([Text.Encoding]::ASCII.GetBytes($parts -join "`n")) | ForEach-Object { $_.ToString('x2') })).Substring(0, 16)
}

# Select-RtPhaseSummaries picks, for each phase, the summary of the last run
# directory in RunDirs that has one with the expected Provenance (product tree
# and target) and the expected Binary identity. Only a phase in NoBinary (by
# default preflight, which can run before the kit phase builds the binaries) may
# lack a binary identity. Earlier matching summaries of the phase are returned with
# Superseded = true; other summaries, or any without provenance, are returned
# with Counted = false and never supersede. An empty Provenance counts nothing.
function Select-RtPhaseSummaries([string[]]$RunDirs, [string]$Provenance, [string]$Binary = '', [string[]]$NoBinary = @('preflight')) {
    $latest = [ordered]@{}
    $all = New-Object System.Collections.Generic.List[object]
    foreach ($run in $RunDirs) {
        foreach ($dir in @(Get-ChildItem -Directory -LiteralPath $run -ErrorAction SilentlyContinue | Sort-Object Name)) {
            $summary = Join-Path $dir.FullName 'summary.md'
            if (-not (Test-Path -LiteralPath $summary)) { continue }
            $found = Get-RtSummaryField $summary provenance
            $bin = Get-RtSummaryField $summary binary
            $binaryOk = if ($bin) { $bin -eq $Binary } else { $NoBinary -contains $dir.Name }
            $counted = [bool]($Provenance -and $found -eq $Provenance -and $binaryOk)
            $entry = [pscustomobject]@{ Phase = $dir.Name; RunDir = $run; Summary = $summary; Results = (Join-Path $dir.FullName 'results.tsv')
                Provenance = $found; Binary = $bin; Counted = $counted; Superseded = $false }
            if ($entry.Counted) {
                if ($latest.Contains($dir.Name)) { $latest[$dir.Name].Superseded = $true }
                $latest[$dir.Name] = $entry
            }
            $all.Add($entry)
        }
    }
    $all
}

# ConvertTo-RtPsLiteral quotes Value as a PowerShell single-quoted literal. Each
# single-quote character, ASCII or typographic (PowerShell treats U+2018..U+201B
# like '), is doubled.
function ConvertTo-RtPsLiteral([string]$Value) {
    foreach ($quote in "'", [string][char]0x2018, [string][char]0x2019, [string][char]0x201A, [string][char]0x201B) {
        $Value = $Value.Replace($quote, $quote + $quote)
    }
    "'" + $Value + "'"
}

# ConvertTo-RtYamlString quotes Value as a single-quoted YAML scalar.
function ConvertTo-RtYamlString([string]$Value) { "'" + $Value.Replace("'", "''") + "'" }

# Get-RtOrNone runs Block and returns its text, or 'none' when there is no block
# or it returns nothing.
function Get-RtOrNone([scriptblock]$Block) {
    $value = if ($Block) { [string](& $Block) } else { '' }
    if ($value) { $value } else { 'none' }
}

function Complete-RtPhase {
    if ($script:RtProcessJob) { Stop-Job $script:RtProcessJob; Remove-Job $script:RtProcessJob; $script:RtProcessJob = $null }
    $rows = @(Get-Content -Path $script:RtResults -Encoding UTF8 | Where-Object { $_ } | ForEach-Object { , ($_ -split "`t") })
    $count = { param($s) @($rows | Where-Object { $_[1] -eq $s }).Count }
    $pass = & $count PASS; $fail = & $count FAIL; $skip = & $count SKIP; $manual = & $count MANUAL
    $lines = @("# Phase $script:RtPhase on $(Get-RtHost)", '',
        "- finished: $(Get-Date -Format 'yyyy-MM-dd HH:mm:ss zzz'), duration $([int]((Get-Date) - $script:RtStarted).TotalSeconds)s",
        "- result: $pass passed, $fail failed, $skip skipped, $manual manual",
        "- provenance: $(Get-RtOrNone $script:RtProvenance)",
        "- binary: $(Get-RtOrNone $script:RtBinary)", '',
        '| ID | Status | s | Check | Detail |', '| --- | --- | --- | --- | --- |')
    foreach ($row in $rows) { $lines += ('| ' + (($row | ForEach-Object { $_ -replace '\|', '\|' }) -join ' | ') + ' |') }
    $manualFile = Join-Path $script:RtPhaseDir 'manual.txt'
    if (Test-Path $manualFile) { $lines += @('', '## Manual steps', '', '```text') + (Get-Content $manualFile) + '```' }
    $summary = Join-Path $script:RtPhaseDir 'summary.md'
    Set-Content -Path $summary -Value $lines -Encoding UTF8
    Write-Host "== phase ${script:RtPhase}: $pass passed, $fail failed, $skip skipped, $manual manual  -> $summary"
    $script:RtPhaseFailed = ($fail -ne 0)
}
