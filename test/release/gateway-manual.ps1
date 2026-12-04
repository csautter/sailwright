<#
Starts a gateway for the manual approval checks of the release kit (GW-30) in
the foreground, so its approval console can take `approve <id>`.

    powershell -NoProfile -ExecutionPolicy Bypass -File test\release\gateway-manual.ps1 [-AppData <dir>] [-Legacy]

It uses the gateway and CLI under dist\ (or -BinDir), a new empty state directory
outside the checkout (or -StateDir), and prints the settings an MCP client needs.
With -Legacy the state directory gets a data\app directory and no
state_isolation setting, as a gateway from before shared state left it, so the
gateway selects legacy isolated mode. Stop it with Ctrl+C.
#>
param(
    [string]$BinDir,
    [string]$StateDir,
    [string]$AppData = $env:RT_APPDATA,
    [string]$Port = $(if ($env:RT_GATEWAY_PORT) { $env:RT_GATEWAY_PORT } else { '7399' }),
    [switch]$Legacy,
    [switch]$PrintOnly
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'lib\rt.ps1')

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
if (-not $BinDir) { $BinDir = Join-Path $script:RtRepoRoot "dist\windows-$arch" }
$BinDir = (Resolve-Path -LiteralPath $BinDir).Path
$Bin = Join-Path $BinDir 'sailwright.exe'
$Gw = Join-Path $BinDir 'sailwright-gateway.exe'
foreach ($file in $Bin, $Gw) { if (-not (Test-Path -LiteralPath $file)) { throw "missing $file; run the kit phase first or pass -BinDir" } }

if (-not $StateDir) { $StateDir = Join-Path $env:LOCALAPPDATA ('sailwright-release-test\manual-' + (Get-Date -Format yyyyMMdd-HHmmss)) }
$problem = Get-RtAbsolutePathProblem StateDir $StateDir
if ($problem) { throw $problem }
if (Test-RtPathUnder $StateDir @($script:RtRepoRoot)) { throw "the gateway refuses a state directory inside the checkout: $StateDir" }
$Agent = Join-Path $StateDir 'agent'
$State = Join-Path $StateDir 'state'
if (Test-Path -LiteralPath $State) { Write-Host "note: reusing $State; earlier ownership records and grants still apply" }
New-Item -ItemType Directory -Force -Path $State, $Agent | Out-Null
$config = Join-Path $State 'gateway.yaml'
# Quoted YAML scalars in UTF-8 without BOM keep any directory name intact.
$yaml = "agent_dir: $(ConvertTo-RtYamlString $Agent)`nlisten: $(ConvertTo-RtYamlString "127.0.0.1:$Port")`n"
if ($Legacy) { New-Item -ItemType Directory -Force -Path (Join-Path $State 'data\app') | Out-Null } else { $yaml = "state_isolation: shared`n$yaml" }
[IO.File]::WriteAllText($config, $yaml, (New-Object Text.UTF8Encoding $false))

# An older `go install` copy earlier on PATH answers the ProxyCommand of the
# tunnel and may lack `vm tunnel`; the kit's own binaries go first.
$onPath = @(Get-Command sailwright-gateway -All -ErrorAction SilentlyContinue | ForEach-Object Source)
$other = @($onPath | Where-Object { -not (Test-RtPathUnder $_ @($BinDir)) })
if ($other.Count) { Write-Warning "other sailwright-gateway on PATH: $($other -join ', '). Put $BinDir first, as shown below." }

$appDataLine = ''
if ($AppData -and $AppData -ne 'default') {
    $problem = Get-RtAbsolutePathProblem AppData $AppData
    if ($problem) { throw $problem }
    $appDataLine = "`$env:DEV_ALCHEMY_APP_DATA_DIR = $(ConvertTo-RtPsLiteral $AppData)"
}

$mode = if ($Legacy) { 'legacy isolated (data\app)' } else { 'shared' }
@"
Manual gateway for GW-30 ($mode)
  gateway:   $Gw
  CLI:       $Bin
  state dir: $State
  audit log: $State\audit.jsonl

In a second PowerShell, for the CLI and an MCP client (stdio server: sailwright-gateway connect):

  `$env:Path = $(ConvertTo-RtPsLiteral "$BinDir;") + `$env:Path
  `$env:SAILWRIGHT_GATEWAY_URL = 'http://127.0.0.1:$Port/mcp'
  `$env:SAILWRIGHT_GATEWAY_DIR = $(ConvertTo-RtPsLiteral $Agent)
  $appDataLine
  sailwright-gateway connect --check --ready

Expected refusals (both are approved here in the console with: approve <id>):
  - vm_info on a VM the CLI created: "was not created by this gateway" (risk VM_NOT_CREATED_BY_GATEWAY)
  - a tunnel after the CLI destroyed and recreated the VM: "VM was recreated outside this gateway"
    until vm_info is approved again; check once with list_targets in between and once without.
Destroy the test VM with the CLI afterwards and delete $StateDir.
"@ | Write-Host

if ($PrintOnly) { return }
if ($AppData -and $AppData -ne 'default') { $env:DEV_ALCHEMY_APP_DATA_DIR = $AppData }
# Pin the hash shown above instead of asking: this script runs exactly that binary.
# .NET instead of Get-FileHash: a Windows PowerShell started from pwsh can miss
# that module.
$stream = [IO.File]::OpenRead($Bin)
try { $hash = -join ([Security.Cryptography.SHA256]::Create().ComputeHash($stream) | ForEach-Object { $_.ToString('x2') }) } finally { $stream.Dispose() }
& $Gw --state-dir $State serve --config $config --binary $Bin --binary-sha256 $hash
