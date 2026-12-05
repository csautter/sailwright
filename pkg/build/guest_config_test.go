package build

import "testing"

func TestWindowsAmd64AutounattendInstallsQxlDriverFromVirtioIso(t *testing.T) {
	t.Parallel()

	autounattendPath := "build/packer/windows/qemu-amd64/autounattend.xml"
	assertContainsAll(t, autounattendPath, readRepoFile(t, autounattendPath),
		`C:\QXLDriverInstall.log`,
		`Starting QXL DOD driver install/stage during first logon.`,
		`qxldod\w10\amd64\qxldod.inf`,
		`pnputil.exe /add-driver`,
	)
}
