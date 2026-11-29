#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/prepare-tart-base-tests.XXXXXX")"
trap 'rm -rf "${TEST_ROOT}"' EXIT

fail() {
	printf 'not ok - %s\n' "$*" >&2
	exit 1
}

script="${SCRIPT_DIR}/prepare-tart-base.sh"
bin="${TEST_ROOT}/bin"
version_file="${TEST_ROOT}/azure-cli-version"
log="${TEST_ROOT}/brew.log"
mkdir -p "$bin"

cat >"${bin}/brew" <<'EOF_BREW'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${FAKE_BREW_LOG}"
case "$*" in
	'list --cask --versions azure-cli')
		[[ -s "${FAKE_BREW_VERSION_FILE}" ]] || exit 1
		printf 'azure-cli %s\n' "$(<"${FAKE_BREW_VERSION_FILE}")"
		;;
	'install --cask azure-cli'|'upgrade --cask azure-cli')
		printf '999.0.0\n' >"${FAKE_BREW_VERSION_FILE}"
		;;
	*) exit 1 ;;
esac
EOF_BREW
printf '#!/usr/bin/env bash\nexit 0\n' >"${bin}/az"
chmod +x "${bin}/brew" "${bin}/az"

# Load only the pin, the helper definitions, and the Azure CLI call.
# Replace the SSH step with a local execution of its generated body.
cat >"${TEST_ROOT}/provision.sh" <<'EOF_PROVISION'
set -e
provision_step() {
	bash -ec "$2"
}
EOF_PROVISION
awk '
	/^AZURE_CLI_VERSION=/ { print }
	/^brew_version_compare\(\) \{/ { helpers = 1 }
	helpers { print }
	helpers && /^brew_install\(\) \{/ { install = 1 }
	install && /^}$/ { helpers = 0; install = 0 }
	/^brew_install "Azure CLI"/ { print }
' "$script" >>"${TEST_ROOT}/provision.sh"

check_provisioning() {
	local scenario="$1" initial_version="$2"
	shift 2

	printf '%s' "$initial_version" >"$version_file"
	: >"$log"
	PATH="${bin}:${PATH}" FAKE_BREW_LOG="$log" FAKE_BREW_VERSION_FILE="$version_file" \
		bash "${TEST_ROOT}/provision.sh" >"${TEST_ROOT}/output" 2>&1 ||
		fail "Azure CLI cask provisioning (${scenario}) failed: $(cat "${TEST_ROOT}/output" "$log")"
	diff -u <(printf '%s\n' "$@") "$log" || fail "unexpected Homebrew calls (${scenario})"
	printf 'ok - Azure CLI cask provisioning (%s)\n' "$scenario"
}

list='list --cask --versions azure-cli'
check_provisioning missing "" "$list" 'install --cask azure-cli' "$list"
check_provisioning current '999.0.0' "$list"
check_provisioning older '0.0.1' "$list" 'upgrade --cask azure-cli' "$list"

# Print the named top-level shell functions of the script under test.
extract_functions() {
	awk -v names=" $* " '
		match($0, /^[a-z0-9_]+\(\) \{/) {
			name = substr($0, 1, index($0, "(") - 1)
			if (index(names, " " name " ")) { printing = 1 }
		}
		printing { print }
		printing && /^}$/ { printing = 0 }
	' "$script"
}

# ── Guest scripts on stdin ────────────────────────────────────────────────────
# A guest command that reads stdin (seen with Homebrew installs) must not eat
# the rest of a step: the version check and pin after it have to run. The fake
# vm_ssh hands its arguments to a shell like sshd does and passes stdin on.
cat >"${bin}/stdin-eater" <<'EOF_EATER'
#!/usr/bin/env bash
cat >/dev/null
EOF_EATER
chmod +x "${bin}/stdin-eater"

{
	printf 'set -e\n'
	printf 'vm_ssh() { /bin/bash -c "$*"; }\n'
	extract_functions ssh_quote vm_bash provision_step
	cat <<'EOF_STEPS'
provision_step "stdin reader" '
stdin-eater
echo "after stdin reader"
false
echo "after failed command"
' || echo "step exit status $?"
vm_bash "$(ssh_quote "dir with space")" <<'EOF_ARGS'
stdin-eater
printf 'argument: %s\n' "$1"
EOF_ARGS
EOF_STEPS
} >"${TEST_ROOT}/stdin.sh"

PATH="${bin}:${PATH}" bash "${TEST_ROOT}/stdin.sh" >"${TEST_ROOT}/output" 2>&1 ||
	fail "guest script on stdin: harness failed: $(cat "${TEST_ROOT}/output")"
grep -qx 'after stdin reader' "${TEST_ROOT}/output" ||
	fail "guest script on stdin: a stdin reader consumed the rest of the step: $(cat "${TEST_ROOT}/output")"
grep -qx 'step exit status 1' "${TEST_ROOT}/output" ||
	fail "guest script on stdin: a failing command must fail the step: $(cat "${TEST_ROOT}/output")"
! grep -q 'after failed command' "${TEST_ROOT}/output" ||
	fail "guest script on stdin: commands after a failure must not run"
grep -qx 'argument: dir with space' "${TEST_ROOT}/output" ||
	fail "guest script on stdin: quoted arguments must reach the script: $(cat "${TEST_ROOT}/output")"
printf 'ok - guest scripts survive commands that read stdin\n'

# ── Disk size ─────────────────────────────────────────────────────────────────
cat >"${bin}/tart" <<'EOF_TART'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${FAKE_TART_LOG}"
case "$1" in
	get) printf '{ "Disk" : %s, "Size" : "31.365" }\n' "${FAKE_TART_DISK}" ;;
	set) ;;
	*) exit 1 ;;
esac
EOF_TART
chmod +x "${bin}/tart"
{
	extract_functions resize_build_vm_disk
	printf 'resize_build_vm_disk "$@"\n'
} >"${TEST_ROOT}/disk.sh"

check_disk_size() {
	local scenario="$1" disk="$2" target="$3" expected="$4"
	: >"$log"
	PATH="${bin}:${PATH}" FAKE_TART_LOG="$log" FAKE_TART_DISK="$disk" \
		bash "${TEST_ROOT}/disk.sh" build-vm "$target" >"${TEST_ROOT}/output" 2>&1 ||
		fail "disk size (${scenario}) failed: $(cat "${TEST_ROOT}/output")"
	diff -u <(printf '%s\n' "get build-vm --format json" ${expected:+"$expected"}) "$log" ||
		fail "unexpected tart calls (disk size ${scenario})"
	printf 'ok - disk size (%s)\n' "$scenario"
}

check_disk_size grow 50 80 "set build-vm --disk-size 80"
check_disk_size equal 80 80 ""
check_disk_size larger 100 80 ""
if PATH="${bin}:${PATH}" FAKE_TART_LOG="$log" FAKE_TART_DISK=50 \
	bash "${TEST_ROOT}/disk.sh" build-vm "80GB" >"${TEST_ROOT}/output" 2>&1; then
	fail "disk size: a non-numeric TART_DISK_SIZE_GB must be rejected"
fi
printf 'ok - disk size (invalid target)\n'

# ── Default python3 ───────────────────────────────────────────────────────────
{
	extract_functions check_default_python3
	printf 'check_default_python3 "$@"\n'
} >"${TEST_ROOT}/python.sh"
python_bin="${TEST_ROOT}/python-bin"
mkdir -p "$python_bin"

check_default_python() {
	local scenario="$1" installed="$2" expected="$3" want="$4"
	rm -f "${python_bin}/python3"
	if [[ -n "$installed" ]]; then
		printf '#!/bin/sh\necho %s\n' "$installed" >"${python_bin}/python3"
		chmod +x "${python_bin}/python3"
	fi
	if PATH="${python_bin}" /bin/bash "${TEST_ROOT}/python.sh" "$expected" >"${TEST_ROOT}/output" 2>&1; then
		[[ "$want" == pass ]] || fail "default python3 (${scenario}) must fail: $(cat "${TEST_ROOT}/output")"
	else
		[[ "$want" == fail ]] || fail "default python3 (${scenario}) failed: $(cat "${TEST_ROOT}/output")"
		grep -q "expected Python ${expected}" "${TEST_ROOT}/output" ||
			fail "default python3 (${scenario}) must name the expected version: $(cat "${TEST_ROOT}/output")"
	fi
	printf 'ok - default python3 (%s)\n' "$scenario"
}

check_default_python match 3.15 3.15 pass
check_default_python older 3.13 3.15 fail
check_default_python newer 3.16 3.15 fail
check_default_python missing "" 3.15 fail
