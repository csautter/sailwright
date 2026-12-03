package deploy

import (
	"errors"
	"sync"
	"testing"
)

const testBoxList = "win11-packer (hyperv, 0)\nlinux-ubuntu-server-packer (hyperv, 0)\n"

func stubVagrantBoxList(t *testing.T, output string, err error) *map[string]int {
	t.Helper()
	original := runVagrantBoxList
	calls := map[string]int{}
	var mu sync.Mutex
	runVagrantBoxList = func(projectDir string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls[projectDir]++
		return output, err
	}
	t.Cleanup(func() { runVagrantBoxList = original })
	return &calls
}

func TestVagrantBoxListCacheSharesOneCallPerProjectDirInScope(t *testing.T) {
	calls := stubVagrantBoxList(t, testBoxList, nil)

	err := WithVagrantBoxListCache(func() error {
		for _, box := range []string{"win11-packer", "linux-ubuntu-server-packer", "linux-ubuntu-desktop-packer"} {
			if _, err := hypervVagrantBoxInstalled("/project", box); err != nil {
				return err
			}
		}
		installed, err := hypervVagrantBoxInstalled("/project", "win11-packer")
		if err != nil || !installed {
			t.Fatalf("expected the cached listing to report win11-packer, got %v, %v", installed, err)
		}
		missing, err := hypervVagrantBoxInstalled("/project", "linux-ubuntu-desktop-packer")
		if err != nil || missing {
			t.Fatalf("expected the cached listing to miss linux-ubuntu-desktop-packer, got %v, %v", missing, err)
		}
		// A nested scope keeps the outer result.
		return WithVagrantBoxListCache(func() error {
			_, err := hypervVagrantBoxInstalled("/project", "win11-packer")
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := (*calls)["/project"]; got != 1 {
		t.Fatalf("expected one vagrant box list per listing, got %d", got)
	}
}

func TestVagrantBoxListCacheKeysByProjectDir(t *testing.T) {
	calls := stubVagrantBoxList(t, testBoxList, nil)

	_ = WithVagrantBoxListCache(func() error {
		_, _ = hypervVagrantBoxInstalled("/a", "win11-packer")
		_, _ = hypervVagrantBoxInstalled("/b", "win11-packer")
		_, _ = hypervVagrantBoxInstalled("/a", "win11-packer")
		return nil
	})
	if (*calls)["/a"] != 1 || (*calls)["/b"] != 1 {
		t.Fatalf("expected one call per project dir, got %v", *calls)
	}
}

func TestVagrantBoxListReadsFreshOutsideScope(t *testing.T) {
	calls := stubVagrantBoxList(t, testBoxList, nil)

	// Lifecycle commands add and remove boxes between checks.
	_, _ = hypervVagrantBoxInstalled("/project", "win11-packer")
	_, _ = hypervVagrantBoxInstalled("/project", "win11-packer")
	if got := (*calls)["/project"]; got != 2 {
		t.Fatalf("expected a fresh vagrant box list per check outside a listing, got %d", got)
	}

	// A finished scope does not leak its result into later checks.
	_ = WithVagrantBoxListCache(func() error {
		_, err := hypervVagrantBoxInstalled("/project", "win11-packer")
		return err
	})
	_, _ = hypervVagrantBoxInstalled("/project", "win11-packer")
	if got := (*calls)["/project"]; got != 4 {
		t.Fatalf("expected a fresh vagrant box list after the scope ended, got %d", got)
	}
}

func TestVagrantBoxListCacheSharesFailure(t *testing.T) {
	calls := stubVagrantBoxList(t, "vagrant: boom", errors.New("exit status 1"))

	_ = WithVagrantBoxListCache(func() error {
		for range 3 {
			if _, err := hypervVagrantBoxInstalled("/project", "win11-packer"); err == nil {
				t.Fatal("expected the listing error for every target")
			}
		}
		return nil
	})
	if got := (*calls)["/project"]; got != 1 {
		t.Fatalf("expected a failed vagrant box list to run once per listing, got %d", got)
	}
}
