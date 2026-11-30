package provision

import (
	"path/filepath"
	"testing"
)

func TestRolesMayUseBecome(t *testing.T) {
	project := t.TempDir()
	withIsolatedAlchemyDirectories(t, project)
	roles := filepath.Join(project, "roles")
	catalogFixture(t, filepath.Join(roles, "plain/tasks/main.yml"), "- name: Download\n  ansible.builtin.get_url:\n    url: https://example.invalid\n")
	catalogFixture(t, filepath.Join(roles, "plain/meta/main.yml"), "galaxy_info:\n  description: Plain\ndependencies: []\n")
	catalogFixture(t, filepath.Join(roles, "plain/.git/hooks/x.yml"), "become: true\n")
	catalogFixture(t, filepath.Join(roles, "sudo/tasks/main.yml"), "- name: Install\n  ansible.builtin.package:\n    name: x\n  Become: true\n")
	catalogFixture(t, filepath.Join(roles, "vars/tasks/main.yml"), "---\n")
	catalogFixture(t, filepath.Join(roles, "vars/defaults/main.yaml"), "ansible_become: true\n")
	catalogFixture(t, filepath.Join(roles, "include/tasks/main.yml"), "- ansible.builtin.include_role:\n    name: other\n")
	catalogFixture(t, filepath.Join(roles, "deps/tasks/main.yml"), "---\n")
	catalogFixture(t, filepath.Join(roles, "deps/meta/main.yml"), "dependencies:\n  - role: other\n")

	for _, tc := range []struct {
		roles    []string
		want     bool
		wantRole string
	}{
		{[]string{"plain"}, false, ""},
		{[]string{"plain", "sudo"}, true, "sudo"},
		{[]string{"vars"}, true, "vars"},
		{[]string{"include"}, true, "include"},
		{[]string{"deps"}, true, "deps"},
	} {
		got, role, err := RolesMayUseBecome(tc.roles)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want || role != tc.wantRole {
			t.Fatalf("RolesMayUseBecome(%v) = %t, %q; want %t, %q", tc.roles, got, role, tc.want, tc.wantRole)
		}
	}
	if _, _, err := RolesMayUseBecome([]string{"missing"}); err == nil {
		t.Fatal("expected an error for an unknown role")
	}
}
