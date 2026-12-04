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
    It 'selects only new VMs whose files all lie in the run directory' {
        $start = [datetime]'2026-12-04T10:00:00'
        $vms = @(
            [pscustomobject]@{ Id = 'A1'; Name = 'ours'; CreationTime = $start.AddHours(1); Paths = @('C:\rt\run1\tmp\hyperv1', 'C:\rt\run1\tmp\disk.vhdx') }
            [pscustomobject]@{ Id = 'A2'; Name = 'mixed'; CreationTime = $start.AddHours(1); Paths = @('C:\rt\run1\tmp\hyperv2', 'D:\vms\disk.vhdx') }
            [pscustomobject]@{ Id = 'A3'; Name = 'operator'; CreationTime = $start.AddHours(1); Paths = @('C:\ProgramData\Microsoft\Windows\Hyper-V') }
            [pscustomobject]@{ Id = 'A4'; Name = 'nopaths'; CreationTime = $start.AddHours(1); Paths = @($null, '') }
            [pscustomobject]@{ Id = 'A5'; Name = 'older'; CreationTime = $start.AddHours(-1); Paths = @('C:\rt\run1\tmp\hyperv5') }
            [pscustomobject]@{ Id = 'A6'; Name = 'before'; CreationTime = $start.AddHours(1); Paths = @('C:\rt\run1\tmp\hyperv6') }
        )
        $picked = @(Select-RtRunVMs $vms @('C:\rt\run1') $start @('a6'))
        ($picked | ForEach-Object Name) -join ',' | Should -Be 'ours'
    }
    It 'selects no VM without an inventory from before the run' {
        $vm = [pscustomobject]@{ Id = 'A1'; Name = 'ours'; CreationTime = [datetime]'2026-12-05'; Paths = @('C:\rt\run1\tmp\hyperv1') }
        @(Select-RtRunVMs @($vm) @('C:\rt\run1') ([datetime]'2026-12-04') $null).Count | Should -Be 0
    }
    It 'names the VMs that still use the run TEMP' {
        $vms = @(
            [pscustomobject]@{ Name = 'uses'; Paths = @('D:\vms\a.vmcx', 'C:\rt\run1\tmp\d.vhdx') }
            [pscustomobject]@{ Name = 'free'; Paths = @('D:\vms\b.vmcx'); Media = @('D:\cache\ubuntu.iso') }
            [pscustomobject]@{ Name = 'iso'; Paths = @('D:\vms\c.vmcx'); Media = @('C:\rt\run1\tmp\seed.iso') }
        )
        (@(Get-RtTempReferences $vms 'C:\rt\run1\tmp') | ForEach-Object Name) -join ',' | Should -Be 'uses,iso'
    }
    It 'owns a build VM whose installer ISO lies in a shared cache' {
        # Host run: the cancelled build VM has its files in the run's TEMP and the
        # Ubuntu ISO from the Packer cache inserted.
        $vm = [pscustomobject]@{ Id = 'A1'; Name = 'build'; CreationTime = [datetime]'2026-12-05'
            Paths = @('C:\rt\run1\tmp\hyperv1\build', 'C:\rt\run1\tmp\hyperv1\build.vhdx'); Media = @('C:\cache\ubuntu.iso', 'C:\rt\run1\tmp\packer1.iso') }
        (@(Select-RtRunVMs @($vm) @('C:\rt\run1') ([datetime]'2026-12-04') @()) | ForEach-Object Name) -join ',' | Should -Be 'build'
    }
}

Describe 'Select-RtPhaseSummaries' {
    BeforeAll {
        function New-Summary([string]$Run, [string]$Phase, [string]$Provenance = 'product p1, target t') {
            New-Item -ItemType Directory -Force -Path "$TestDrive\$Run\$Phase" | Out-Null
            $lines = @("# Phase $Phase", '')
            if ($Provenance) { $lines += "- provenance: $Provenance"; $lines += '- binary: b0' }
            Set-Content -Path "$TestDrive\$Run\$Phase\summary.md" -Value $lines
        }
        New-Summary a preflight; New-Summary a kit; New-Summary a gateway
        New-Summary b gateway
        New-Item -ItemType Directory -Force -Path "$TestDrive\b\appdata" | Out-Null
        New-Summary c gateway; New-Summary c cleanup
        New-Summary d gateway 'product p2, target t'
        New-Summary e kit ''
    }
    It 'keeps the last matching run of each phase and marks earlier ones as superseded' {
        $entries = @(Select-RtPhaseSummaries @("$TestDrive\a", "$TestDrive\b", "$TestDrive\c", "$TestDrive\d", "$TestDrive\e") 'product p1, target t' 'b0')
        $current = @($entries | Where-Object { $_.Counted -and -not $_.Superseded })
        ($current | ForEach-Object { "$($_.Phase)@$(Split-Path -Leaf $_.RunDir)" } | Sort-Object) -join ',' |
            Should -Be 'cleanup@c,gateway@c,kit@a,preflight@a'
        @($entries | Where-Object { $_.Superseded -and $_.Phase -eq 'gateway' }).Count | Should -Be 2
        @($entries | Where-Object Phase -eq 'appdata').Count | Should -Be 0
    }
    It 'does not count summaries of another product or without provenance' {
        $entries = @(Select-RtPhaseSummaries @("$TestDrive\c", "$TestDrive\d", "$TestDrive\e") 'product p1, target t' 'b0')
        (@($entries | Where-Object { -not $_.Counted }) | ForEach-Object { "$($_.Phase)@$(Split-Path -Leaf $_.RunDir)=$($_.Provenance)" } | Sort-Object) -join ',' |
            Should -Be 'gateway@d=product p2, target t,kit@e='
        @($entries | Where-Object { $_.Phase -eq 'gateway' -and $_.Superseded }).Count | Should -Be 0
    }
}

Describe 'summary identity' {
    BeforeAll {
        function New-BinSummary([string]$Run, [string]$Phase, [string]$Binary) {
            New-Item -ItemType Directory -Force -Path "$TestDrive\$Run\$Phase" | Out-Null
            Set-Content -Path "$TestDrive\$Run\$Phase\summary.md" -Value @("# Phase $Phase", '', '- provenance: product p1, target t', "- binary: $Binary")
        }
        New-BinSummary f preflight none
        New-BinSummary f gateway b1
        New-BinSummary g gateway b2
        New-BinSummary g vm b1
    }
    It 'counts only summaries of the binary under test, or written before it existed' {
        $entries = @(Select-RtPhaseSummaries @("$TestDrive\f", "$TestDrive\g") 'product p1, target t' 'b1')
        (@($entries | Where-Object { $_.Counted -and -not $_.Superseded }) | ForEach-Object { "$($_.Phase)@$(Split-Path -Leaf $_.RunDir)" } | Sort-Object) -join ',' |
            Should -Be 'gateway@f,preflight@f,vm@g'
    }
    It 'does not let a later summary without a binary identity supersede a matching one' {
        New-BinSummary h gateway none
        $entries = @(Select-RtPhaseSummaries @("$TestDrive\f", "$TestDrive\h") 'product p1, target t' 'b1')
        $gateway = @($entries | Where-Object { $_.Phase -eq 'gateway' -and $_.Counted -and -not $_.Superseded })
        $gateway.Count | Should -Be 1
        Split-Path -Leaf $gateway[0].RunDir | Should -Be 'f'
    }
    It 'counts nothing without a product provenance' {
        @(Select-RtPhaseSummaries @("$TestDrive\f") '' 'b1' | Where-Object Counted).Count | Should -Be 0
    }
    It 'hashes the existing binaries only' {
        Set-Content -Path "$TestDrive\a.exe" -Value 'one'
        $one = Get-RtFileIdentity @("$TestDrive\a.exe", "$TestDrive\missing.exe")
        $one | Should -Match '^[0-9a-f]{16}$'
        Set-Content -Path "$TestDrive\a.exe" -Value 'two'
        Get-RtFileIdentity @("$TestDrive\a.exe") | Should -Not -Be $one
        Get-RtFileIdentity @("$TestDrive\missing.exe") | Should -Be ''
    }
}

Describe 'ConvertFrom-RtVmInventory' {
    It 'returns the recorded ids, including none' {
        $ids = ConvertFrom-RtVmInventory '{"recorded":"x","ids":["6f1c2a1e-0000-4000-8000-000000000001","6F1C2A1E-0000-4000-8000-000000000002"]}'
        $ids.Count | Should -Be 2
        $ids[1] | Should -Be '6f1c2a1e-0000-4000-8000-000000000002'
        $none = ConvertFrom-RtVmInventory '{"ids":[]}'
        $null -eq $none | Should -BeFalse
        @($none).Count | Should -Be 0
    }
    It 'refuses an inventory that proves nothing' {
        foreach ($json in '', 'not json', '{}', '{"recorded":"x"}', '{"ids":null}', '{"ids":"6f1c2a1e-0000-4000-8000-000000000001"}', '{"ids":["vm1"]}', '{"ids":[1]}', 'null') {
            $null -eq (ConvertFrom-RtVmInventory $json) | Should -BeTrue -Because $json
        }
    }
}

Describe 'quoting' {
    It 'quotes PowerShell literals with every single-quote form doubled' {
        ConvertTo-RtPsLiteral 'C:\a b\$x`y' | Should -Be "'C:\a b\`$x``y'"
        ConvertTo-RtPsLiteral "C:\it's" | Should -Be "'C:\it''s'"
        $typo = [string][char]0x2019
        ConvertTo-RtPsLiteral "C:\it${typo}s" | Should -Be "'C:\it$typo${typo}s'"
        $parsed = [scriptblock]::Create("Write-Output $(ConvertTo-RtPsLiteral "C:\it${typo}s and 'more'")").Invoke()
        $parsed | Should -Be "C:\it${typo}s and 'more'"
    }
    It 'quotes YAML scalars' {
        ConvertTo-RtYamlString "C:\x 'y': #z" | Should -Be "'C:\x ''y'': #z'"
    }
}

Describe 'ConvertFrom-RtRgb565' {
    It 'turns RGB565 rows into a bitmap' {
        # red, blue (little endian), then a second row: green, white
        [byte[]]$data = 0x00, 0xF8, 0x1F, 0x00, 0xE0, 0x07, 0xFF, 0xFF
        $bmp = ConvertFrom-RtRgb565 $data 2 2
        try {
            $red = $bmp.GetPixel(0, 0); $blue = $bmp.GetPixel(1, 0); $green = $bmp.GetPixel(0, 1); $white = $bmp.GetPixel(1, 1)
            ($red.R -gt 240 -and $red.G -lt 10 -and $red.B -lt 10) | Should -BeTrue
            ($blue.B -gt 240 -and $blue.R -lt 10) | Should -BeTrue
            ($green.G -gt 240 -and $green.R -lt 10) | Should -BeTrue
            ($white.R -gt 240 -and $white.G -gt 240 -and $white.B -gt 240) | Should -BeTrue
        } finally { $bmp.Dispose() }
    }
    It 'refuses too little data' {
        { ConvertFrom-RtRgb565 ([byte[]](0, 0)) 2 2 } | Should -Throw '*expected 8*'
    }
}

Describe 'process records' {
    BeforeAll {
        $t0 = [datetime]'2026-12-04T22:00:00'
        $script:procs = @(
            [pscustomobject]@{ ProcessId = 10; ParentProcessId = 1; Name = 'go.exe'; CreationDate = $t0.AddSeconds(1) }
            [pscustomobject]@{ ProcessId = 11; ParentProcessId = 10; Name = 'sailwright.exe'; CreationDate = $t0.AddSeconds(2) }
            [pscustomobject]@{ ProcessId = 12; ParentProcessId = 11; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(3) }
            # parent id 1 reused: started before the kit, not a descendant
            [pscustomobject]@{ ProcessId = 20; ParentProcessId = 1; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(-5) }
            [pscustomobject]@{ ProcessId = 21; ParentProcessId = 99; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(3) }
        )
    }
    It 'follows the process tree from the kit and skips reused parent ids' {
        (@(Select-RtDescendants $script:procs 1 $t0) | ForEach-Object ProcessId | Sort-Object) -join ',' | Should -Be '10,11,12'
    }
    It 'keeps following a recorded process after its parents ended' {
        # sailwright (11) ended; packer (12) started a plugin (13) afterwards
        $later = @(
            [pscustomobject]@{ ProcessId = 12; ParentProcessId = 11; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(3) }
            [pscustomobject]@{ ProcessId = 13; ParentProcessId = 12; Name = 'packer-plugin-hyperv.exe'; CreationDate = $t0.AddSeconds(9) }
        )
        $known = @([pscustomobject]@{ ProcessId = 12; CreationDate = $t0.AddSeconds(3) })
        (@(Select-RtDescendants $later 1 $t0 $known) | ForEach-Object ProcessId) -join ',' | Should -Be '13'
        @(Select-RtDescendants $later 1 $t0).Count | Should -Be 0
    }
    It 'selects only recorded processes with the same start time and a matching name' {
        $lines = @(Select-RtDescendants $script:procs 1 $t0 | ForEach-Object { Format-RtProcessRecord $_ })
        # Packer outlived its parents; a process that reuses id 11 later is not ours.
        $now = @(
            [pscustomobject]@{ ProcessId = 12; ParentProcessId = 11; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(3) }
            [pscustomobject]@{ ProcessId = 11; ParentProcessId = 5; Name = 'packer.exe'; CreationDate = $t0.AddMinutes(9) }
            [pscustomobject]@{ ProcessId = 21; ParentProcessId = 99; Name = 'packer.exe'; CreationDate = $t0.AddSeconds(3) }
        )
        (@(Select-RtRecordedProcesses $now $lines @('packer*', 'vagrant.exe')) | ForEach-Object ProcessId) -join ',' | Should -Be '12'
        @(Select-RtRecordedProcesses $now @() @('packer*')).Count | Should -Be 0
    }
}

Describe 'Get-DiskChain' {
    It 'keeps every path and marks a missing disk as incomplete' {
        Set-Content -Path "$TestDrive\seed.iso" -Value 'iso'
        $chain = Get-DiskChain @("$TestDrive\seed.iso", "$TestDrive\gone.vhdx", "$TestDrive\SEED.iso")
        $chain.Paths.Count | Should -Be 2
        $chain.Complete | Should -BeFalse
    }
    It 'is complete for readable non-VHD images' {
        Set-Content -Path "$TestDrive\seed2.iso" -Value 'iso'
        (Get-DiskChain @("$TestDrive\seed2.iso")).Complete | Should -BeTrue
        (Get-DiskChain @()).Complete | Should -BeTrue
    }
}
