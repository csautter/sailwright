package provision

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// RolesMayUseBecome reports whether any of the named catalog roles may run a task
// with become, and names the first such role. It is a cheap text scan, so it errs
// towards "may": a role counts when one of its YAML files mentions become or
// includes, imports or depends on another role whose tasks this scan does not see.
func RolesMayUseBecome(roles []string) (bool, string, error) {
	entries, err := Catalog("", false)
	if err != nil {
		return false, "", err
	}
	for _, name := range roles {
		path := ""
		for _, e := range entries {
			if e.Kind == "role" && e.Name == name {
				path = e.Path
				break
			}
		}
		if path == "" {
			return false, "", fmt.Errorf("unknown role %q; run `sailwright provision catalog`", name)
		}
		may, err := roleDirMayUseBecome(path)
		if err != nil {
			return false, "", fmt.Errorf("failed to inspect role %q for become: %w", name, err)
		}
		if may {
			return true, name, nil
		}
	}
	return false, "", nil
}

// becomeHintMarkers are the YAML fragments after which a role may escalate: become
// itself (keywords and ansible_become variables) and role inclusions whose tasks
// live in another directory.
var becomeHintMarkers = [][]byte{[]byte("become"), []byte("include_role"), []byte("import_role")}

func roleDirMayUseBecome(dir string) (bool, error) {
	may := false
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yml" && ext != ".yaml" {
			return nil
		}
		data, err := os.ReadFile(path) // #nosec G304 -- files of a role the user selected from the catalog.
		if err != nil {
			return err
		}
		lower := bytes.ToLower(data)
		for _, marker := range becomeHintMarkers {
			if bytes.Contains(lower, marker) {
				may = true
				return filepath.SkipAll
			}
		}
		if filepath.Base(filepath.Dir(path)) == "meta" && roleMetaHasDependencies(data) {
			may = true
			return filepath.SkipAll
		}
		return nil
	})
	return may, err
}

// roleMetaHasDependencies reports whether role metadata lists dependencies; an
// unreadable file counts as having them.
func roleMetaHasDependencies(data []byte) bool {
	var meta struct {
		Dependencies []any `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(data, &meta); err != nil {
		return true
	}
	return len(meta.Dependencies) > 0
}
