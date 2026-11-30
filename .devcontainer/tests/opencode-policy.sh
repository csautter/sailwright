#!/usr/bin/env bash
# Tests for .devcontainer/opencode-policy.sh with a stubbed opencode. Needs bash
# and jq; HOME and the config directory are temporary.
#
#   .devcontainer/tests/opencode-policy.sh
set -uo pipefail

unset OPENCODE_ALLOWED_PROVIDERS OPENCODE_CONFIG OPENCODE_CONFIG_CONTENT BASH_ENV
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/opencode-policy.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/opencode-policy-tests.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
export HOME="$TMP/home" XDG_CONFIG_HOME="$TMP/config"
CONFIG="$XDG_CONFIG_HOME/opencode/opencode.json"
mkdir -p "$HOME" "$TMP/bin"
# A working directory full of files: a "*" must never expand to them.
mkdir -p "$TMP/cwd" && touch "$TMP/cwd/AGENTS.md" "$TMP/cwd/Makefile"
cd "$TMP/cwd" || exit 1

failures=0
passes=0
pass() { passes=$((passes + 1)); }
fail() { failures=$((failures + 1)); echo "FAIL: $*" >&2; }
assert_eq() { # name expected actual
    if [ "$2" = "$3" ]; then pass; else fail "$1"$'\n'"  expected: $2"$'\n'"  actual:   $3"; fi
}

policies() { jq -c '[.policies[] | "\(.effect):\(.resource)"]' "$CONFIG"; }
run_write() { env OPENCODE_ALLOWED_PROVIDERS="$1" bash "$SCRIPT" 2>/dev/null; }

# Unset: deny everything, private file with schema.
rm -rf "$XDG_CONFIG_HOME"
bash "$SCRIPT" 2>/dev/null
assert_eq "unset exit" 0 $?
assert_eq "unset denies all" '["deny:*"]' "$(policies)"
assert_eq "schema" "https://opencode.ai/config.json" "$(jq -r '."$schema"' "$CONFIG")"
assert_eq "mode" 600 "$(stat -c %a "$CONFIG" 2>/dev/null || stat -f %Lp "$CONFIG")"

# Allow list: comma and space separated, in order, after the deny.
run_write "github-copilot, local.box my_llm"
assert_eq "allow list exit" 0 $?
assert_eq "allow list" '["deny:*","allow:github-copilot","allow:local.box","allow:my_llm"]' "$(policies)"

# Invalid ids (wildcard, paths, quotes): exit 1 and deny everything.
for bad in '*' 'mine,*' '../x' 'a"b' '-x'; do
    run_write "github-copilot"
    run_write "$bad"
    assert_eq "invalid '$bad' exit" 1 $?
    assert_eq "invalid '$bad' denies all" '["deny:*"]' "$(policies)"
done

# Other keys of an existing config stay; old policies are replaced.
printf '%s\n' '{"share":"disabled","policies":[{"action":"provider.use","resource":"*","effect":"allow"}]}' >"$CONFIG"
run_write "a"
assert_eq "keeps other keys" "disabled" "$(jq -r .share "$CONFIG")"
assert_eq "replaces policies" '["deny:*","allow:a"]' "$(policies)"

# An unreadable config is replaced (fail closed).
printf 'not json\n' >"$CONFIG"
run_write "a"
assert_eq "replaces unreadable" '["deny:*","allow:a"]' "$(policies)"
printf '[1]\n' >"$CONFIG"
run_write ""
assert_eq "replaces non-object" '["deny:*"]' "$(policies)"

# check: stubbed opencode prints a model list.
cat >"$TMP/bin/opencode" <<'EOF'
#!/usr/bin/env bash
[ "$1" = "--standalone" ] && [ "$2" = "models" ] || exit 9
[ -n "${STUB_FAIL:-}" ] && { echo "boom"; exit 1; }
printf '%b' "$STUB_MODELS"
EOF
chmod +x "$TMP/bin/opencode"
check() { env PATH="$TMP/bin:$PATH" OPENCODE_ALLOWED_PROVIDERS="$1" STUB_MODELS="$2" STUB_FAIL="${3:-}" bash "$SCRIPT" check 2>/dev/null; }

check "a" 'a/x\na/y\n'
assert_eq "check only allowed" 0 $?
check "a" 'a/x\nopencode/big-pickle\n'
assert_eq "check foreign provider" 1 $?
check "" 'opencode/big-pickle\n'
assert_eq "check nothing allowed" 1 $?
check "" ''
assert_eq "check empty list" 0 $?
check "a" 'a/x\n' 1
assert_eq "check opencode fails" 1 $?
check "a,b" 'b/x\nWARN some log line\n'
assert_eq "check ignores non-model lines" 0 $?

echo "opencode-policy tests: ${passes} passed, ${failures} failed"
[ "$failures" -eq 0 ]
