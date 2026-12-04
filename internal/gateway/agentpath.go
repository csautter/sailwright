package gateway

import (
	"path"
	"runtime"
	"strings"
	"unicode/utf8"
)

// windowsAgentPaths lets agents on a Windows gateway host name their directories
// with drive paths (C:\work\roles). A native Windows agent sees the host paths
// themselves; a devcontainer agent still uses slash paths. Tests switch it.
var windowsAgentPaths = runtime.GOOS == "windows"

// isWindowsDrivePath reports whether p starts with a drive letter, a colon and a
// separator.
func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// windowsReservedNames are device names that Windows resolves in any directory,
// with or without an extension.
var windowsReservedNames = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}

func init() {
	for _, prefix := range []string{"COM", "LPT"} {
		for _, digit := range []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³"} {
			windowsReservedNames[prefix+digit] = true
		}
	}
}

// plainWindowsComponent reports whether a path component names an ordinary file
// or directory: no stream or drive colon, no control character, no trailing dot
// or space (Windows strips them, so two spellings would name one file), no
// wildcard and no device name.
func plainWindowsComponent(component string) bool {
	if component == "" || !utf8.ValidString(component) || strings.ContainsAny(component, `:*?"<>|`) {
		return false
	}
	for _, r := range component {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	if strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
		return false
	}
	base := component
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	return !windowsReservedNames[strings.ToUpper(strings.TrimRight(base, " "))]
}

// parseAgentPath cleans an absolute agent path. Slash paths are cleaned with
// path.Clean. On a Windows gateway, drive paths are cleaned the same way and kept
// with backslashes and an upper-case drive letter (C:\work\roles); a drive path
// with a component that is not an ordinary name (NUL, a:b, "x.") is refused, so
// it is neither mapped into a workspace nor rewritten into a snapshot. ok is false
// for relative paths and for drive paths on other hosts.
func parseAgentPath(raw string) (cleaned string, ok bool) {
	if strings.HasPrefix(raw, "/") {
		return path.Clean(raw), true
	}
	if !windowsAgentPaths || !isWindowsDrivePath(raw) {
		return "", false
	}
	rest := path.Clean(strings.ReplaceAll(raw[2:], `\`, "/"))
	if rest != "/" {
		for _, component := range strings.Split(rest[1:], "/") {
			if !plainWindowsComponent(component) {
				return "", false
			}
		}
	}
	return strings.ToUpper(raw[:1]) + ":" + strings.ReplaceAll(rest, "/", `\`), true
}

// isAgentRoot reports whether a cleaned agent path is a filesystem root.
func isAgentRoot(p string) bool {
	return p == "/" || isWindowsDrivePath(p) && len(p) == 3
}

// agentComponents splits a cleaned agent path into the components that are
// compared, and tells whether they compare case-insensitively (drive paths).
func agentComponents(p string) ([]string, bool) {
	if isWindowsDrivePath(p) {
		return strings.Split(strings.TrimSuffix(strings.ReplaceAll(p, `\`, "/"), "/"), "/"), true
	}
	return strings.Split(strings.TrimSuffix(p, "/"), "/"), false
}

// foldAgentComponent is the one equivalence used for drive paths, in comparisons
// and map keys alike: Windows compares names by their upper-case form.
func foldAgentComponent(component string) string {
	return strings.ToUpper(component)
}

// agentPathRel returns the slash-separated path of p below root ("" for root
// itself). Both are cleaned agent paths. Whole components are compared; drive
// paths compare their upper-case forms, as Windows does, slash paths compare
// exactly. The returned suffix keeps the spelling of p.
func agentPathRel(p, root string) (string, bool) {
	pc, pFold := agentComponents(p)
	rc, rFold := agentComponents(root)
	if pFold != rFold || len(pc) < len(rc) {
		return "", false
	}
	for i, component := range rc {
		if component != pc[i] && (!rFold || foldAgentComponent(component) != foldAgentComponent(pc[i])) {
			return "", false
		}
	}
	return strings.Join(pc[len(rc):], "/"), true
}

// sameAgentPath reports whether two cleaned agent paths name the same directory.
func sameAgentPath(a, b string) bool {
	rel, ok := agentPathRel(a, b)
	return ok && rel == ""
}

// agentPathKey identifies a cleaned agent path in maps, with the same
// equivalence as agentPathRel.
func agentPathKey(p string) string {
	components, fold := agentComponents(p)
	if !fold {
		return p
	}
	for i, component := range components {
		components[i] = foldAgentComponent(component)
	}
	return strings.Join(components, "/")
}

// CleanAgentPath cleans an agent path given on the command line the way the
// gateway stores it.
func CleanAgentPath(raw string) string { return cleanAgentPath(raw) }

// SameAgentPath reports whether two agent paths, cleaned with CleanAgentPath,
// name the same agent directory.
func SameAgentPath(a, b string) bool { return sameAgentPath(a, b) }
