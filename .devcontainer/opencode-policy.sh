#!/usr/bin/env bash
# Locks OpenCode in this container to the providers you configured yourself.
#
#   opencode-policy.sh          write the global OpenCode policy (postCreate and
#                               postStart, so every container start re-applies it)
#   opencode-policy.sh check    fail when OpenCode lists a model of a provider
#                               that is not allowed
#
# OpenCode ships providers that work without any login (for example its free
# hosted models) and loads others from API-key environment variables. When a
# requested model is unknown, OpenCode can fall back to such a default model
# without an error. The global config written here denies every provider and
# then allows only the ids listed in OPENCODE_ALLOWED_PROVIDERS (comma or space
# separated, e.g. "github-copilot"). Unset or empty means nothing is allowed.
#
# Rules in the global config are evaluated after project, OPENCODE_CONFIG and
# OPENCODE_CONFIG_CONTENT rules, and the last matching rule wins, so no other
# config can re-enable a provider. Other keys of an existing global config are
# kept; an unreadable one is replaced. The image ships a deny-all default, so
# the lock holds even if this script never runs.
set -euo pipefail

config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/opencode"
config="${config_dir}/opencode.json"
ID_RE='^[A-Za-z0-9][A-Za-z0-9._-]*$'

log() { echo ">>> opencode policy: $*" >&2; }

allowed=()
invalid=()
raw="${OPENCODE_ALLOWED_PROVIDERS:-}"
# read -a splits without pathname expansion, so "*" stays a literal (and invalid) id.
IFS=$', \t\n' read -r -a ids <<<"$raw" || true
for id in "${ids[@]}"; do
    if [[ "$id" =~ $ID_RE ]]; then allowed+=("$id"); else invalid+=("$id"); fi
done

policies_json() {
    jq -cn --args '[{action: "provider.use", resource: "*", effect: "deny"}]
        + [$ARGS.positional[] | {action: "provider.use", resource: ., effect: "allow"}]' "$@"
}

write() {
    local ids=("$@") policies base tmp
    command -v jq >/dev/null 2>&1 || { log "jq is required"; return 1; }
    policies="$(policies_json "${ids[@]}")"
    base='{}'
    if [ -s "$config" ]; then
        if jq -e 'type == "object"' "$config" >/dev/null 2>&1; then
            base="$(cat "$config")"
        else
            log "replacing unreadable ${config}"
        fi
    fi
    mkdir -p "$config_dir"
    tmp="$(mktemp "${config_dir}/.opencode.json.XXXXXX")"
    chmod 600 "$tmp"
    jq --argjson p "$policies" '."$schema" = "https://opencode.ai/config.json" | .policies = $p' \
        <<<"$base" >"$tmp"
    mv -f "$tmp" "$config"
}

check() {
    local out providers bad=()
    command -v opencode >/dev/null 2>&1 || { log "opencode is not installed"; return 1; }
    # --standalone reads this process's environment, as an agent's OpenCode does.
    out="$(opencode --standalone models 2>&1)" || { log "opencode models failed: ${out:0:200}"; return 1; }
    providers="$(printf '%s\n' "$out" | awk -F/ 'NF > 1 && $1 ~ /^[A-Za-z0-9][A-Za-z0-9._-]*$/ {print $1}' | sort -u)"
    for p in $providers; do
        [[ " ${allowed[*]} " == *" $p "* ]] || bad+=("$p")
    done
    if [ "${#bad[@]}" -gt 0 ]; then
        log "not allowed but usable: ${bad[*]} (allowed: ${allowed[*]:-none})"
        return 1
    fi
    log "only allowed providers are usable (${providers//$'\n'/ }${providers:+; }allowed: ${allowed[*]:-none})"
}

case "${1:-write}" in
    write)
        if [ "${#invalid[@]}" -gt 0 ]; then
            write
            log "invalid provider id(s) in OPENCODE_ALLOWED_PROVIDERS: ${invalid[*]}; denied every provider"
            exit 1
        fi
        write "${allowed[@]}"
        log "denied all providers except: ${allowed[*]:-none}"
        ;;
    check) check ;;
    *) echo "usage: $0 [write|check]" >&2; exit 2 ;;
esac
