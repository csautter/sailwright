# Offline tests for the pure helpers of the Windows release kit (lib/rt.ps1).
#   Invoke-Pester -Path test/release/tests/rt.Tests.ps1

BeforeAll {
    . (Join-Path $PSScriptRoot '..\lib\rt.ps1')
}

Describe 'Get-RtAbsolutePathProblem' {
    It 'accepts drive and UNC paths' {
        Get-RtAbsolutePathProblem RT_RUN_DIR 'C:\rt\run1' | Should -BeNullOrEmpty
        Get-RtAbsolutePathProblem RT_RUN_DIR 'D:/rt/run1' | Should -BeNullOrEmpty
        Get-RtAbsolutePathProblem RT_RUN_DIR '\\server\share\run' | Should -BeNullOrEmpty
        Get-RtAbsolutePathProblem RT_RUN_DIR '' | Should -BeNullOrEmpty
    }
    It 'refuses relative, drive-relative and rooted-without-drive paths' {
        foreach ($path in 'out\run1', '.\run1', 'C:run1', '\rt\run1') {
            Get-RtAbsolutePathProblem RT_RUN_DIR $path | Should -Match 'RT_RUN_DIR must be an absolute path'
        }
    }
}

Describe 'Get-RtOpenSshClientProblem' {
    It 'passes with ssh.exe and scp.exe together' {
        New-Item -ItemType File -Force -Path "$TestDrive\full\ssh.exe", "$TestDrive\full\scp.exe" | Out-Null
        Get-RtOpenSshClientProblem "$TestDrive\full" | Should -BeNullOrEmpty
    }
    It 'names the missing ssh.exe of a server-only installation' {
        New-Item -ItemType File -Force -Path "$TestDrive\server\scp.exe", "$TestDrive\server\sshd.exe" | Out-Null
        $problem = Get-RtOpenSshClientProblem "$TestDrive\server"
        $problem | Should -Match 'missing ssh\.exe in'
        $problem | Should -Not -Match 'missing ssh\.exe and scp'
        $problem | Should -Match 'OpenSSH\.Client'
    }
    It 'accepts the ssh on PATH with scp.exe next to it, as TestVMAccess does' {
        New-Item -ItemType File -Force -Path "$TestDrive\srv\scp.exe", "$TestDrive\pf\ssh.exe", "$TestDrive\pf\scp.exe", "$TestDrive\lone\ssh.exe" | Out-Null
        Get-RtOpenSshClientProblem "$TestDrive\srv" "$TestDrive\pf\ssh.exe" | Should -BeNullOrEmpty
        Get-RtOpenSshClientProblem "$TestDrive\srv" "$TestDrive\lone\ssh.exe" | Should -Match 'missing ssh\.exe in'
    }
    It 'names both when the directory is missing' {
        Get-RtOpenSshClientProblem "$TestDrive\none" | Should -Match 'missing ssh\.exe and scp\.exe'
    }
}

Describe 'Get-RtBoxOnlyTargets' {
    BeforeAll {
        $script:listing = @'
{"schema_version":2,"targets":[
 {"name":"","os":"ubuntu","type":"server","arch":"amd64","engine":"hyperv","fields":{"state":"exists"}},
 {"name":"","os":"ubuntu","type":"desktop","arch":"amd64","engine":"hyperv","fields":{"state":"exists"}},
 {"name":"","os":"windows11","type":"","arch":"amd64","engine":"hyperv","fields":{"state":"missing"}},
 {"name":"dev","os":"ubuntu","type":"server","arch":"amd64","engine":"hyperv","fields":{"state":"exists"}},
 {"name":"","os":"ubuntu","type":"server","arch":"amd64","engine":"virtualbox","fields":{"state":"exists"}}
]}
'@ | ConvertFrom-Json
        $script:boxes = "linux-ubuntu-server-packer (hyperv, 0)`r`nlinux-ubuntu-desktop-packer (hyperv, 0, (amd64))`r`nwin11-packer (hyperv, 0)`r`nother (virtualbox, 1)"
    }
    It 'parses vagrant box list' {
        $parsed = @(Get-RtVagrantBoxes $script:boxes)
        $parsed.Count | Should -Be 4
        $parsed[1].Name | Should -Be 'linux-ubuntu-desktop-packer'
        $parsed[3].Provider | Should -Be 'virtualbox'
        @(Get-RtVagrantBoxes 'There are no installed boxes! Use `vagrant box add` to add some.').Count | Should -Be 0
    }
    It 'reports default Hyper-V targets whose box is registered without a VM' {
        $found = @(Get-RtBoxOnlyTargets $script:listing $script:boxes @('linux-ubuntu-desktop-packer'))
        $found.Count | Should -Be 1
        $found[0].Target | Should -Be 'ubuntu/server/amd64'
        $found[0].Box | Should -Be 'linux-ubuntu-server-packer'
    }
    It 'classifies nothing without a VM list' {
        @(Get-RtBoxOnlyTargets $script:listing $script:boxes $null).Count | Should -Be 0
    }
    It 'needs the box for the hyperv provider' {
        @(Get-RtBoxOnlyTargets $script:listing 'linux-ubuntu-server-packer (virtualbox, 0)' @()).Count | Should -Be 0
    }
}

Describe 'run ownership' {
    It 'matches whole path components only' {
        Test-RtPathUnder 'C:\rt\run1\tmp\x.vhdx' @('C:\rt\run1') | Should -BeTrue
        Test-RtPathUnder 'c:\RT\run1' @('C:\rt\run1\') | Should -BeTrue
        Test-RtPathUnder 'C:\rt\run10\x.vhdx' @('C:\rt\run1') | Should -BeFalse
        Test-RtPathUnder '' @('C:\rt\run1') | Should -BeFalse
    }
    It 'matches command lines that name a run directory' {
        Test-RtCommandLineNames '"C:\tools\packer.exe" build -var temp=C:\rt\run1\tmp x.pkr.hcl' @('C:\rt\run1') | Should -BeTrue
        Test-RtCommandLineNames 'packer.exe build "C:\rt\run1"' @('C:\rt\run1') | Should -BeTrue
        Test-RtCommandLineNames 'packer.exe build C:\rt\run1' @('C:\rt\run1') | Should -BeTrue
        Test-RtCommandLineNames 'packer.exe build C:\rt\run1b\tmp' @('C:\rt\run1') | Should -BeFalse
        Test-RtCommandLineNames $null @('C:\rt\run1') | Should -BeFalse
    }
    It 'selects only VMs whose files all lie in the run directories' {
        $vms = @(
            [pscustomobject]@{ Id = 1; Name = 'ours'; Paths = @('C:\rt\run1\tmp\hyperv1', 'C:\appdata\disk.vhdx') }
            [pscustomobject]@{ Id = 2; Name = 'mixed'; Paths = @('C:\rt\run1\tmp\hyperv2', 'D:\vms\disk.vhdx') }
            [pscustomobject]@{ Id = 3; Name = 'operator'; Paths = @('C:\ProgramData\Microsoft\Windows\Hyper-V') }
            [pscustomobject]@{ Id = 4; Name = 'nopaths'; Paths = @($null, '') }
        )
        $picked = @(Select-RtRunVMs $vms @('C:\rt\run1', 'C:\appdata'))
        $picked.Count | Should -Be 1
        $picked[0].Name | Should -Be 'ours'
    }
}

Describe 'Select-RtPhaseSummaries' {
    BeforeAll {
        function New-Summary([string]$Run, [string]$Phase) {
            New-Item -ItemType Directory -Force -Path "$TestDrive\$Run\$Phase" | Out-Null
            Set-Content -Path "$TestDrive\$Run\$Phase\summary.md" -Value "# Phase $Phase"
        }
        New-Summary a preflight; New-Summary a kit; New-Summary a gateway
        New-Summary b gateway
        New-Item -ItemType Directory -Force -Path "$TestDrive\b\appdata" | Out-Null
        New-Summary c gateway; New-Summary c cleanup
    }
    It 'keeps the last run of each phase and marks earlier ones as superseded' {
        $entries = @(Select-RtPhaseSummaries @("$TestDrive\a", "$TestDrive\b", "$TestDrive\c"))
        $current = @($entries | Where-Object { -not $_.Superseded })
        ($current | ForEach-Object { "$($_.Phase)@$(Split-Path -Leaf $_.RunDir)" } | Sort-Object) -join ',' |
            Should -Be 'cleanup@c,gateway@c,kit@a,preflight@a'
        @($entries | Where-Object { $_.Superseded -and $_.Phase -eq 'gateway' }).Count | Should -Be 2
        @($entries | Where-Object Phase -eq 'appdata').Count | Should -Be 0
    }
}
