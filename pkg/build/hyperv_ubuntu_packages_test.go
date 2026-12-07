package build

import (
	"slices"
	"strings"
	"testing"
)

// The QEMU templates leave the Hyper-V guest tools out; the Hyper-V Ubuntu
// build must keep installing them through its autoinstall package list.
func TestUbuntuHypervUserDataKeepsHypervGuestTools(t *testing.T) {
	t.Parallel()

	for _, variant := range []string{"server", "desktop"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()

			userData := readRepoFile(t, ubuntuQemuSeedDir+"/hyperv-"+variant+"/user-data")
			packages := autoinstallPackages(userData)
			for _, want := range []string{"linux-cloud-tools-virtual", "linux-cloud-tools-common", "linux-tools-virtual"} {
				if !slices.Contains(packages, want) {
					t.Errorf("Hyper-V %s autoinstall packages %v lack %s", variant, packages, want)
				}
			}
		})
	}
}

// autoinstallPackages returns the items of the autoinstall "packages:" list.
func autoinstallPackages(userData string) []string {
	var packages []string
	inList := false
	indent := ""
	for line := range strings.SplitSeq(userData, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "packages:" {
			inList = true
			indent = line[:len(line)-len(strings.TrimLeft(line, " "))]
			continue
		}
		if !inList {
			continue
		}
		item, ok := strings.CutPrefix(trimmed, "- ")
		if !ok || !strings.HasPrefix(line, indent+"  ") {
			break
		}
		packages = append(packages, strings.TrimSpace(item))
	}
	return packages
}
