package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

// RemoveStaleStaging deletes snapshots and become-password files that a crashed
// gateway left in stagingRoot. Call it only once this gateway owns the listeners, so
// no other instance is using the directory.
func RemoveStaleStaging(stagingRoot string) {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "bundle-") || strings.HasPrefix(entry.Name(), "become-") {
			_ = RemoveSnapshot(filepath.Join(stagingRoot, entry.Name()))
		}
	}
}

// SnapshotLimits bound what a bundle snapshot may copy.
type SnapshotLimits struct {
	MaxBytes int64
	MaxFiles int
}

// Snapshot is a read-only, gateway-owned copy of an agent-provided bundle. Approved
// commands run against the snapshot, so editing the bundle after approval changes
// nothing.
type Snapshot struct {
	AgentRoot string `json:"agent_root"`
	HostRoot  string `json:"host_root"`
	Dir       string `json:"dir"`
	TreeHash  string `json:"tree_hash"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
}

// skippedSnapshotDirs are never copied; they are not needed to run Ansible content.
var skippedSnapshotDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true}

// TranslateAgentPath maps a path the agent sees (inside its container, or a drive
// path of a native agent on a Windows host) to the host path that backs it. Only
// configured agent workspaces are accepted.
func TranslateAgentPath(agentPath string, workspaces []WorkspaceMapping) (string, WorkspaceMapping, error) {
	translated, err := translateBundleRoot(agentPath, workspaces)
	return translated.HostRoot, translated.Mapping, err
}

// bundleTranslation is a vetted bundle_root: the cleaned agent path, the workspace
// that holds it, its slash-separated path below that workspace ("." for the
// workspace itself) and the resolved host directory.
type bundleTranslation struct {
	AgentRoot string
	Mapping   WorkspaceMapping
	Rel       string
	HostRoot  string
}

func translateBundleRoot(agentPath string, workspaces []WorkspaceMapping) (bundleTranslation, error) {
	cleaned, ok := parseAgentPath(agentPath)
	if !ok {
		return bundleTranslation{}, fmt.Errorf("bundle_root %q must be an absolute path inside the agent workspace", agentPath)
	}
	var best WorkspaceMapping
	rel := ""
	for _, mapping := range workspaces {
		if r, inside := agentPathRel(cleaned, mapping.Agent); inside && len(mapping.Agent) > len(best.Agent) {
			best, rel = mapping, r
		}
	}
	if best.Agent == "" {
		return bundleTranslation{}, fmt.Errorf("bundle_root %q is not inside a configured agent workspace; register the workspace with workspace_register", agentPath)
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return bundleTranslation{}, fmt.Errorf("bundle_root %q escapes the agent workspace", agentPath)
	}
	hostRoot := filepath.Join(best.Host, filepath.FromSlash(rel))
	// The agent controls symlinks below the workspace, and os.Root only confines paths
	// below its root, so resolve the root itself and require it to stay in the workspace.
	base, err := filepath.EvalSymlinks(best.Host)
	if err != nil {
		return bundleTranslation{}, fmt.Errorf("resolve agent workspace %q: %w", best.Agent, err)
	}
	if best.Registered && !samePathString(base, best.Host) {
		return bundleTranslation{}, pinnedWorkspaceError(best, base)
	}
	resolved, err := filepath.EvalSymlinks(hostRoot)
	if err != nil {
		return bundleTranslation{}, fmt.Errorf("resolve bundle_root %q: %w", agentPath, err)
	}
	if !isWithin(base, resolved) {
		return bundleTranslation{}, fmt.Errorf("bundle_root %q resolves outside the agent workspace", agentPath)
	}
	if rel == "" {
		rel = "."
	}
	return bundleTranslation{AgentRoot: cleaned, Mapping: best, Rel: rel, HostRoot: resolved}, nil
}

// CreateSnapshot copies hostRoot into a new directory below stagingRoot. Files are
// read through os.Root, so symlinks cannot escape the bundle even if the agent swaps
// files while the copy runs. Symlinks to directories are rejected.
//
// hostRoot is opened by path; use CreateConfinedSnapshot for agent-supplied paths.
func CreateSnapshot(agentRoot string, hostRoot string, stagingRoot string, limits SnapshotLimits) (Snapshot, error) {
	root, err := os.OpenRoot(hostRoot)
	if err != nil {
		return Snapshot{}, fmt.Errorf("inspect bundle_root: %w", err)
	}
	defer root.Close()
	return createSnapshotFrom(root, agentRoot, hostRoot, stagingRoot, limits)
}

// CreateConfinedSnapshot snapshots the directory rel below the workspace. The bundle
// root is opened through the workspace os.Root in one step, so a symlink the agent
// swaps in after TranslateAgentPath cannot redirect it outside the workspace.
// displayRoot is only recorded for the approval prompt.
func CreateConfinedSnapshot(agentRoot string, workspace WorkspaceMapping, rel string, displayRoot string, stagingRoot string, limits SnapshotLimits) (Snapshot, error) {
	base, err := openWorkspaceRoot(workspace)
	if err != nil {
		return Snapshot{}, err
	}
	defer base.Close()
	root, err := base.OpenRoot(filepath.FromSlash(rel))
	if err != nil {
		return Snapshot{}, fmt.Errorf("inspect bundle_root: %w", err)
	}
	defer root.Close()
	return createSnapshotFrom(root, agentRoot, displayRoot, stagingRoot, limits)
}

// openWorkspaceRoot opens the workspace host directory. os.Root confines paths below
// its root but follows symlinks in the root path itself. A registered workspace may be
// a directory inside the agent's mount, which the agent can replace with a symlink to
// any host directory, so for those the opened directory must be the one that is at
// the stored path right now, with no symlink on the way. Checking after opening
// closes the race: a swap back after the open leaves a different directory there.
func openWorkspaceRoot(workspace WorkspaceMapping) (*os.Root, error) {
	root, err := os.OpenRoot(workspace.Host)
	if err != nil {
		return nil, fmt.Errorf("open agent workspace: %w", err)
	}
	if !workspace.Registered {
		return root, nil
	}
	if err := checkPinnedWorkspace(root, workspace); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func checkPinnedWorkspace(root *os.Root, workspace WorkspaceMapping) error {
	resolved, err := filepath.EvalSymlinks(workspace.Host)
	if err != nil {
		return fmt.Errorf("resolve agent workspace %q: %w", workspace.Agent, err)
	}
	if !samePathString(resolved, workspace.Host) {
		return pinnedWorkspaceError(workspace, resolved)
	}
	opened, err := root.Stat(".")
	if err != nil {
		return fmt.Errorf("inspect agent workspace %q: %w", workspace.Agent, err)
	}
	current, err := os.Lstat(workspace.Host)
	if err != nil {
		return fmt.Errorf("inspect agent workspace %q: %w", workspace.Agent, err)
	}
	if !current.IsDir() || !os.SameFile(opened, current) {
		return pinnedWorkspaceError(workspace, "")
	}
	return nil
}

func pinnedWorkspaceError(workspace WorkspaceMapping, resolved string) error {
	detail := "was replaced while it was opened"
	if resolved != "" {
		detail = "now resolves to " + resolved
	}
	return fmt.Errorf("registered agent workspace %s: host path %s %s; a registered host path must stay a real directory. Remove the workspace and register it again", workspace.Agent, workspace.Host, detail)
}

// samePathString compares two cleaned paths without touching the filesystem, ignoring
// case where the default filesystem does.
func samePathString(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func createSnapshotFrom(root *os.Root, agentRoot string, hostRoot string, stagingRoot string, limits SnapshotLimits) (Snapshot, error) {
	info, err := root.Stat(".")
	if err != nil {
		return Snapshot{}, fmt.Errorf("inspect bundle_root: %w", err)
	}
	if !info.IsDir() {
		return Snapshot{}, fmt.Errorf("bundle_root %q is not a directory", agentRoot)
	}

	if err := ensurePrivateDir(stagingRoot); err != nil {
		return Snapshot{}, err
	}
	dir, err := os.MkdirTemp(stagingRoot, "bundle-")
	if err != nil {
		return Snapshot{}, err
	}

	snapshot, err := copyBundle(root, dir, limits)
	if err != nil {
		_ = RemoveSnapshot(dir)
		return Snapshot{}, err
	}
	snapshot.AgentRoot = agentRoot
	snapshot.HostRoot = hostRoot
	snapshot.Dir = dir
	if err := makeTreeReadOnly(dir); err != nil {
		_ = RemoveSnapshot(dir)
		return Snapshot{}, err
	}
	return snapshot, nil
}

type snapshotEntry struct {
	rel  string
	mode string
	hash string
}

func copyBundle(root *os.Root, dir string, limits SnapshotLimits) (Snapshot, error) {
	var entries []snapshotEntry
	var total int64
	files := 0

	walkErr := fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if entry.IsDir() && skippedSnapshotDirs[entry.Name()] {
			return fs.SkipDir
		}

		target := filepath.Join(dir, filepath.FromSlash(rel))
		info, err := root.Lstat(rel)
		if err != nil {
			return err
		}

		mode := info.Mode()
		if mode&fs.ModeSymlink != 0 {
			resolved, err := root.Stat(rel)
			if err != nil {
				return fmt.Errorf("symlink %s points outside the bundle or nowhere: %w", rel, err)
			}
			if resolved.IsDir() {
				return fmt.Errorf("symlink %s points to a directory; directory symlinks are not supported in bundles", rel)
			}
			mode = resolved.Mode()
		}

		switch {
		case mode.IsDir():
			entries = append(entries, snapshotEntry{rel: rel, mode: "dir"})
			return os.Mkdir(target, 0o700)
		case mode.IsRegular():
			files++
			if files > limits.MaxFiles {
				return fmt.Errorf("bundle has more than %d files", limits.MaxFiles)
			}
			hash, size, err := copyRootFile(root, rel, target, limits.MaxBytes-total)
			if err != nil {
				return err
			}
			total += size
			fileMode := "file"
			if mode.Perm()&0o111 != 0 {
				fileMode = "exec"
			}
			entries = append(entries, snapshotEntry{rel: rel, mode: fileMode, hash: hash})
			if fileMode == "exec" && runtime.GOOS != "windows" {
				return os.Chmod(target, 0o700) // #nosec G302 -- owner-only executable inside private staging.
			}
			return nil
		default:
			return fmt.Errorf("%s is not a regular file or directory", rel)
		}
	})
	if walkErr != nil {
		return Snapshot{}, walkErr
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	treeHash := sha256.New()
	for _, entry := range entries {
		fmt.Fprintf(treeHash, "%s\x00%s\x00%s\n", entry.rel, entry.mode, entry.hash)
	}
	return Snapshot{TreeHash: hex.EncodeToString(treeHash.Sum(nil)), Files: files, Bytes: total}, nil
}

func copyRootFile(root *os.Root, rel string, target string, budget int64) (string, int64, error) {
	// O_NONBLOCK keeps a file swapped for a FIFO after the Lstat from blocking the open;
	// the regular-file check on the opened handle then rejects it.
	src, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, err
	}
	defer src.Close()
	if info, err := src.Stat(); err != nil {
		return "", 0, err
	} else if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a regular file", rel)
	}
	// #nosec G304 -- target is inside the gateway-owned staging directory.
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	limited := io.LimitReader(src, budget+1)
	size, copyErr := io.Copy(io.MultiWriter(dst, hash), limited)
	closeErr := dst.Close()
	if copyErr != nil {
		return "", 0, copyErr
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	if size > budget {
		return "", 0, errors.New("bundle exceeds the snapshot size limit")
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func makeTreeReadOnly(dir string) error {
	// The root-scoped walk keeps a symlink swapped in during the walk from redirecting a chmod.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// Walk bottom-up order is not needed: directories stay traversable (0500).
	return fs.WalkDir(root.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return root.Chmod(p, 0o500)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o100 != 0 {
			return root.Chmod(p, 0o500)
		}
		return root.Chmod(p, 0o400)
	})
}

// RemoveSnapshot restores write permission and removes a snapshot directory.
func RemoveSnapshot(dir string) error {
	if dir == "" {
		return nil
	}
	if root, err := os.OpenRoot(dir); err == nil {
		_ = fs.WalkDir(root.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				_ = root.Chmod(p, 0o700)
			} else {
				_ = root.Chmod(p, 0o600)
			}
			return nil
		})
		_ = root.Close()
	}
	return os.RemoveAll(dir)
}

// RewriteBundlePaths replaces absolute agent paths inside the bundle with the matching
// snapshot paths, including the value part of --flag=value and @file arguments.
// Relative paths need no rewrite because approved commands run inside the snapshot.
func RewriteBundlePaths(args []string, snapshot Snapshot) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = rewriteBundleArg(arg, snapshot)
	}
	return out
}

func rewriteBundleArg(arg string, snapshot Snapshot) string {
	prefix := ""
	value := arg
	if strings.HasPrefix(arg, "-") {
		eq := strings.Index(arg, "=")
		if eq < 0 {
			return arg
		}
		prefix, value = arg[:eq+1], arg[eq+1:]
	}
	if strings.HasPrefix(value, "@") {
		prefix += "@"
		value = value[1:]
	}
	cleaned, ok := parseAgentPath(value)
	if !ok {
		return arg
	}
	rel, inside := agentPathRel(cleaned, snapshot.AgentRoot)
	if !inside {
		return arg
	}
	return prefix + filepath.Join(snapshot.Dir, filepath.FromSlash(rel))
}
