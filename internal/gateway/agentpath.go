package gateway

import (
	"path"
	"runtime"
	"strings"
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

// parseAgentPath cleans an absolute agent path. Slash paths are cleaned with
// path.Clean. On a Windows gateway, drive paths are cleaned the same way and kept
// with backslashes and an upper-case drive letter (C:\work\roles). ok is false for
// relative paths and for drive paths on other hosts.
func parseAgentPath(raw string) (cleaned string, ok bool) {
	if strings.HasPrefix(raw, "/") {
		return path.Clean(raw), true
	}
	if !windowsAgentPaths || !isWindowsDrivePath(raw) {
		return "", false
	}
	rest := path.Clean(strings.ReplaceAll(raw[2:], `\`, "/"))
	return strings.ToUpper(raw[:1]) + ":" + strings.ReplaceAll(rest, "/", `\`), true
}

// agentSlash is the slash form of a cleaned agent path, used for comparisons.
func agentSlash(p string) string {
	if isWindowsDrivePath(p) {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return p
}

// isAgentRoot reports whether a cleaned agent path is a filesystem root.
func isAgentRoot(p string) bool {
	return p == "/" || isWindowsDrivePath(p) && len(p) == 3
}

// agentPathRel returns the slash-separated path of p below root ("" for root
// itself). Both are cleaned agent paths. Drive paths compare case-insensitively,
// as Windows does; slash paths compare exactly.
func agentPathRel(p, root string) (string, bool) {
	ps, rs := agentSlash(p), agentSlash(root)
	equal := func(a, b string) bool { return a == b }
	if isWindowsDrivePath(root) {
		equal = strings.EqualFold
	}
	if len(ps) == len(rs) && equal(ps, rs) {
		return "", true
	}
	if len(ps) > len(rs) && equal(ps[:len(rs)], rs) && ps[len(rs)] == '/' {
		return ps[len(rs)+1:], true
	}
	return "", false
}

// sameAgentPath reports whether two cleaned agent paths name the same directory.
func sameAgentPath(a, b string) bool {
	rel, ok := agentPathRel(a, b)
	return ok && rel == ""
}

// agentPathKey identifies a cleaned agent path in maps.
func agentPathKey(p string) string {
	if isWindowsDrivePath(p) {
		return strings.ToLower(agentSlash(p))
	}
	return p
}
