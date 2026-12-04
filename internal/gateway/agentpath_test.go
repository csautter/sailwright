package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withWindowsAgentPaths(t *testing.T, enabled bool) {
	t.Helper()
	previous := windowsAgentPaths
	windowsAgentPaths = enabled
	t.Cleanup(func() { windowsAgentPaths = previous })
}

func TestParseAgentPath(t *testing.T) {
	withWindowsAgentPaths(t, true)
	for raw, want := range map[string]string{
		"/workspaces/x/":          "/workspaces/x",
		"/workspaces//x/../y":     "/workspaces/y",
		`c:\work\roles\`:          `C:\work\roles`,
		`C:/work/roles`:           `C:\work\roles`,
		`D:\work\.\a\..\b`:        `D:\work\b`,
		`C:\..\..\x`:              `C:\x`,
		`C:\`:                     `C:\`,
		`C:\Users\me\Ünïcode dir`: `C:\Users\me\Ünïcode dir`,
	} {
		got, ok := parseAgentPath(raw)
		if !ok || got != want {
			t.Errorf("parseAgentPath(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "relative", `C:relative`, `\\server\share`, `1:\x`,
		// Names Windows does not treat as ordinary files: devices, streams, stripped
		// trailing dots and spaces, wildcards.
		`C:\work\NUL`, `C:\work\nul.txt`, `C:\work\Com1\x`, `C:\work\LPT9.log`, `C:\work\CONIN$`, `C:\work\a:b`,
		`C:\work\site.yml::$DATA`, `C:\work\x.`, `C:\work\x \y`, `C:\work\*.yml`, `C:\work\a?b`,
		"C:\\work\\a\tb", "C:\\work\\a\x01b", "C:\\work\\a\x7fb", "C:\\work\\a\xffb"} {
		if got, ok := parseAgentPath(raw); ok {
			t.Errorf("parseAgentPath(%q) = %q, want refusal", raw, got)
		}
	}

	withWindowsAgentPaths(t, false)
	if got, ok := parseAgentPath(`C:\work`); ok {
		t.Errorf("drive path accepted on a non-Windows gateway: %q", got)
	}
}

func TestAgentPathRel(t *testing.T) {
	for _, tc := range []struct {
		path, root, rel string
		inside          bool
	}{
		{"/workspaces/repo", "/workspaces/repo", "", true},
		{"/workspaces/repo/a/b", "/workspaces/repo", "a/b", true},
		{"/workspaces/repository", "/workspaces/repo", "", false},
		{"/Workspaces/repo/a", "/workspaces/repo", "", false},
		{`C:\Work\Roles\site.yml`, `c:\work\roles`, "site.yml", true},
		{`C:\work\roles`, `C:\WORK\ROLES`, "", true},
		{`C:\work\roles2`, `C:\work\roles`, "", false},
		{`D:\work\roles\x`, `C:\work\roles`, "", false},
		{"/work/roles/x", `C:\work\roles`, "", false},
	} {
		rel, inside := agentPathRel(tc.path, tc.root)
		if rel != tc.rel || inside != tc.inside {
			t.Errorf("agentPathRel(%q, %q) = %q, %v; want %q, %v", tc.path, tc.root, rel, inside, tc.rel, tc.inside)
		}
	}
	if agentPathKey(`C:\Work\Roles`) != agentPathKey(`c:\work\roles`) || agentPathKey("/A") == agentPathKey("/a") {
		t.Fatal("agentPathKey must fold drive paths only")
	}
}

func TestNormalizeWorkspaceMappingWindowsAgentPaths(t *testing.T) {
	host := t.TempDir()
	withWindowsAgentPaths(t, true)
	for raw, want := range map[string]string{`C:\work\roles`: `C:\work\roles`, `c:/work/roles`: `C:\work\roles`, "/workspaces/roles": "/workspaces/roles"} {
		got, err := normalizeWorkspaceMapping(WorkspaceMapping{Agent: raw, Host: host})
		if err != nil || got.Agent != want {
			t.Errorf("normalizeWorkspaceMapping(%q) = %q, %v; want %q", raw, got.Agent, err, want)
		}
	}
	for _, raw := range []string{`C:\`, `C:\work\..\roles`, `C:\work\roles\`, `C:work`, "/", "/workspaces/roles/"} {
		if got, err := normalizeWorkspaceMapping(WorkspaceMapping{Agent: raw, Host: host}); err == nil {
			t.Errorf("normalizeWorkspaceMapping(%q) accepted as %q", raw, got.Agent)
		} else if !strings.Contains(err.Error(), `C:\work\roles`) {
			t.Errorf("error for %q should show a drive path example: %v", raw, err)
		}
	}

	withWindowsAgentPaths(t, false)
	if _, err := normalizeWorkspaceMapping(WorkspaceMapping{Agent: `C:\work\roles`, Host: host}); err == nil {
		t.Fatal("drive agent path accepted on a non-Windows gateway")
	}
}

func TestWindowsAgentPathsThroughSnapshotAndRisk(t *testing.T) {
	withWindowsAgentPaths(t, true)
	host, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(host, "ansible"), 0o700); err != nil {
		t.Fatal(err)
	}
	workspaces := []WorkspaceMapping{{Agent: `C:\work\roles`, Host: host}}

	got, mapping, err := translateAgentPath(`c:/WORK/roles/ansible/`, workspaces)
	if err != nil || got != filepath.Join(host, "ansible") || mapping.Agent != `C:\work\roles` {
		t.Fatalf("got %q (%q), %v", got, mapping.Agent, err)
	}
	for _, bad := range []string{`C:\work\roles\..\..\Windows`, `C:\work\roles2`, `D:\work\roles`, `work\roles`} {
		if got, _, err := translateAgentPath(bad, workspaces); err == nil {
			t.Errorf("expected %q to be rejected, got %q", bad, got)
		}
	}

	snapshot := Snapshot{AgentRoot: `C:\work\roles\ansible`, Dir: filepath.Join(host, "snap")}
	args := RewriteBundlePaths([]string{"provision", `--playbook=c:\work\roles\ansible\site.yml`, `@C:/work/roles/ansible/vars.yml`, `C:\work\other\x.yml`}, snapshot)
	if args[1] != "--playbook="+filepath.Join(snapshot.Dir, "site.yml") || args[2] != "@"+filepath.Join(snapshot.Dir, "vars.yml") || args[3] != `C:\work\other\x.yml` {
		t.Fatalf("rewritten args: %q", args)
	}

	if risks := AssessRisk([]string{"provision", "ubuntu", `--playbook=C:\work\roles\ansible\site.yml`}, `C:\work\roles\ansible`); containsString(risks, RiskExternalPaths) {
		t.Fatalf("path inside the bundle counted as external: %v", risks)
	}
	if risks := AssessRisk([]string{"provision", "ubuntu", `--playbook=C:\Windows\site.yml`}, `C:\work\roles\ansible`); !containsString(risks, RiskExternalPaths) {
		t.Fatalf("path outside the bundle not counted as external: %v", risks)
	}
	// A device or stream name below the bundle is not a copied file: it stays
	// external and is not rewritten into the snapshot.
	for _, special := range []string{`C:\work\roles\ansible\NUL`, `C:\work\roles\ansible\site.yml:evil`} {
		if risks := AssessRisk([]string{"provision", "ubuntu", "--playbook=" + special}, `C:\work\roles\ansible`); !containsString(risks, RiskExternalPaths) {
			t.Errorf("%s not counted as external: %v", special, risks)
		}
		if got := RewriteBundlePaths([]string{special}, snapshot); got[0] != special {
			t.Errorf("%s rewritten to %s", special, got[0])
		}
	}
}

// Lookups, containment and pending-request keys must agree on which spellings name
// one directory, including for non-ASCII case pairs whose folds differ.
func TestAgentPathEquivalenceIsConsistent(t *testing.T) {
	names := []string{"roles", "ROLES", "Rôles", "RÔLES", "straße", "STRASSE", "STRAẞE", "k", "K", "\u212a", "ǆ", "ǅ", "Ǆ", "ı", "I", "i", "İ", "σ", "ς", "Σ"}
	for _, a := range names {
		for _, b := range names {
			pa, pb := `C:\w\`+a, `C:\w\`+b
			same := sameAgentPath(pa, pb)
			if same != (agentPathKey(pa) == agentPathKey(pb)) {
				t.Errorf("%q vs %q: sameAgentPath=%v but keys %q, %q", pa, pb, same, agentPathKey(pa), agentPathKey(pb))
			}
			_, inside := agentPathRel(pa+`\x`, pb)
			if inside != same {
				t.Errorf("%q inside %q = %v, but same = %v", pa+`\x`, pb, inside, same)
			}
		}
	}
	if rel, ok := agentPathRel(`C:\W\Rôles\Site.yml`, `c:\w\RÔLES`); !ok || rel != "Site.yml" {
		t.Fatalf("relative suffix must keep its spelling: %q %v", rel, ok)
	}
}

// The deepest workspace wins even when an equivalent spelling of its path is
// shorter in bytes than the parent's path ("ı" is two bytes, its upper case "I" one).
func TestTranslateBundleRootPrefersDeeperWorkspace(t *testing.T) {
	withWindowsAgentPaths(t, true)
	parent, child := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(child, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	workspaces := []WorkspaceMapping{{Agent: `C:\ııı`, Host: parent}, {Agent: `C:\III\a`, Host: child}}
	if err := os.MkdirAll(filepath.Join(parent, "a", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := translateBundleRoot(`C:\iii\A\x`, workspaces)
	if err != nil || got.Mapping.Host != child || got.Rel != "x" {
		t.Fatalf("got %+v, %v; want the child workspace", got, err)
	}
}

func TestFindWorkspaceMatchesDrivePathsCaseInsensitively(t *testing.T) {
	withWindowsAgentPaths(t, true)
	static := []WorkspaceMapping{{Agent: `C:\work\roles`, Host: `C:\host\roles`}}
	if _, source, ok := findWorkspace(`c:\WORK\roles`, static, nil); !ok || source != workspaceSourceYAML {
		t.Fatalf("drive path lookup failed: %q %v", source, ok)
	}
	registry := &workspaceRegistry{pending: map[string]string{}}
	if _, ok := registry.beginRequest(`C:\work\roles`, "a"); !ok {
		t.Fatal("first request refused")
	}
	if pending, ok := registry.beginRequest(`c:\Work\Roles`, "b"); ok || pending != "a" {
		t.Fatalf("second request for the same directory got %q, %v", pending, ok)
	}
	registry.endRequest(`c:\work\roles`)
	if _, ok := registry.beginRequest(`C:\work\roles`, "c"); !ok {
		t.Fatal("request still pending after endRequest")
	}
}
