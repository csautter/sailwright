#!/usr/bin/env bash
# Runs on the host before the devcontainer starts (initializeCommand).
#
# Writes .devcontainer/.generated/compose.local.yaml with the mounts for
# this machine. Optional mounts (agent configs, sibling repos) are only added
# when their source exists, so a missing path never stops the container from
# starting. Extra personal mounts go in .devcontainer/mounts.local.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# VS Code / GUI apps on macOS may run initializeCommand with a minimal PATH
# that lacks Homebrew/Colima or Docker binaries.
if [ "${DEVCONTAINER_HOST_EXTRA_PATH:-1}" != "0" ]; then
  for _dir in /opt/homebrew/bin /usr/local/bin; do
    case ":${PATH}:" in
      *":${_dir}:"*) ;;
      *)
        if [ -d "$_dir" ]; then
          PATH="${PATH}:${_dir}"
        fi
        ;;
    esac
  done
  export PATH
fi

# On Windows, `bash` may resolve to WSL's bash.exe instead of Git Bash. If the
# checkout lives on a Windows drive, VS Code and Docker Desktop run on Windows:
# use the Windows profile as home and hand Docker C:/... paths. A checkout
# inside the WSL filesystem (VS Code WSL remote) keeps the Linux paths.
WSL_WINDOWS=false
if [ -n "${WSL_DISTRO_NAME:-}" ] && command -v wslpath >/dev/null 2>&1; then
  case "$(wslpath -m "$REPO_ROOT" 2>/dev/null)" in
    [A-Za-z]:/*) WSL_WINDOWS=true ;;
  esac
fi

if $WSL_WINDOWS; then
  WIN_PROFILE="$(cd "$REPO_ROOT" && cmd.exe /d /c 'echo %USERPROFILE%' 2>/dev/null | tr -d '\r')" || WIN_PROFILE=""
  case "$WIN_PROFILE" in
    [A-Za-z]:\\*) USER_HOME="$(wslpath -u "$WIN_PROFILE")" ;;
    *)
      echo "Error: running under WSL but could not read the Windows USERPROFILE via cmd.exe." >&2
      exit 1
      ;;
  esac
else
  USER_HOME="${HOME:-${USERPROFILE:-}}"
fi

if [ -z "$USER_HOME" ]; then
  echo "Error: Neither HOME nor USERPROFILE is set." >&2
  exit 1
fi

REPO_NAME="$(basename "$REPO_ROOT")"
PARENT_DIR="$(dirname "$REPO_ROOT")"
GENERATED_DIR="$SCRIPT_DIR/.generated"
OUT_FILE="$GENERATED_DIR/compose.local.yaml"
LOCAL_FILE="$SCRIPT_DIR/mounts.local"
LOCAL_HOOK_DIR="$SCRIPT_DIR/local"
LOCAL_ENV_FILE="$LOCAL_HOOK_DIR/container.env"
# The host hook lives outside the workspace: the container mounts the workspace
# read-write, so a hook stored there could be planted from inside the container
# and would run on the host at the next start.
CONFIG_HOME="$USER_HOME/.config"
if ! $WSL_WINDOWS && [ -n "${XDG_CONFIG_HOME:-}" ]; then
  CONFIG_HOME="$XDG_CONFIG_HOME"
fi
HOST_HOOK="$CONFIG_HOME/sailwright/devcontainer/initialize-host.sh"

if [ -f "$LOCAL_HOOK_DIR/initialize-host.sh" ]; then
  echo "Warning: ignoring ${LOCAL_HOOK_DIR#"$REPO_ROOT"/}/initialize-host.sh; host hooks must live outside the workspace. Move it with:" >&2
  echo "  mkdir -p '$(dirname "$HOST_HOOK")' && mv '$LOCAL_HOOK_DIR/initialize-host.sh' '$HOST_HOOK'" >&2
fi

# Optional personal host hook, e.g. to export a proxy CA. It runs before the
# compose override is written, so it can still create container.env.
# A failing hook only warns: it must never stop the container from starting.
if [ -f "$HOST_HOOK" ]; then
  echo "running host hook $HOST_HOOK"
  REPO_ROOT="$REPO_ROOT" REPO_NAME="$REPO_NAME" USER_HOME="$USER_HOME" \
    bash "$HOST_HOOK" ||
    echo "Warning: host hook $HOST_HOOK failed; continuing" >&2
fi

# GitHub token for gh and git in the container (see github-auth.sh). Lives
# outside the workspace next to the host hook; only its github/ subdirectory
# is mounted. A failure only warns.
GITHUB_SHARE_DIR="$CONFIG_HOME/sailwright/devcontainer/github"
CONFIG_HOME="$CONFIG_HOME" bash "$SCRIPT_DIR/github-auth.sh" host ||
  echo "Warning: sharing the GitHub token failed; continuing" >&2

mkdir -p "$GENERATED_DIR"
TMP_FILE="$(mktemp "$GENERATED_DIR/compose.local.XXXXXX")"
trap 'rm -f "$TMP_FILE"' EXIT

MOUNTED=()
SKIPPED=()

# Compose needs host paths the Docker daemon understands (C:/... on Windows).
host_path() {
  if command -v cygpath >/dev/null 2>&1; then
    cygpath -m "$1"
  elif $WSL_WINDOWS; then
    wslpath -m "$1"
  else
    printf '%s' "$1"
  fi
}

yaml_quote() {
  local s="${1//\\/\\\\}"
  printf '"%s"' "${s//\"/\\\"}"
}

add_mount() { # source target [ro]
  {
    printf '      - type: bind\n'
    printf '        source: %s\n' "$(yaml_quote "$(host_path "$1")")"
    printf '        target: %s\n' "$(yaml_quote "$2")"
    if [ "${3:-}" = ro ]; then
      printf '        read_only: true\n'
    fi
  } >>"$TMP_FILE"
  MOUNTED+=("$1 -> $2")
}

add_if_exists() { # source target [ro]
  if [ -e "$1" ]; then
    add_mount "$@"
  else
    SKIPPED+=("$1 (not found)")
  fi
}

# Mountpoints nested inside another bind mount are created on the host side.
# A symlink there is the user's own setup: leave it alone and skip the mount.
add_nested() { # source target
  if [ -L "$1" ]; then
    SKIPPED+=("$1 (is a symlink, left untouched)")
    return
  fi
  mkdir -p "$1"
  add_mount "$1" "$2"
}

KVM_DEVICE="${DEVCONTAINER_KVM_DEVICE:-/dev/kvm}"

docker_endpoint() {
  if [ -n "${DOCKER_HOST:-}" ] && [ -z "${DOCKER_CONTEXT:-}" ]; then
    printf '%s' "$DOCKER_HOST"
  else
    docker context inspect --format '{{.Endpoints.docker.Host}}' </dev/null 2>/dev/null
  fi
}

# The socket has to belong to a profile managed by this Colima installation.
colima_profile() {
  local endpoint="$1" colima_home="${COLIMA_HOME:-$HOME/.colima}" profile
  case "$endpoint" in
    "unix://${colima_home%/}/"*/docker.sock)
      profile="${endpoint#"unix://${colima_home%/}/"}"
      profile="${profile%/docker.sock}"
      ;;
    *) return 1 ;;
  esac
  [[ "$profile" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || return 1
  printf '%s' "$profile"
}

dockerfile_base_image() {
  local dockerfile="$1" img
  [ -f "$dockerfile" ] || return 1
  img="$(awk '
    /^[[:space:]]*([Ff][Rr][Oo][Mm])[[:space:]]+/ {
      for (i = 2; i <= NF; i++) {
        if ($i ~ /^--/) continue
        sub(/\r$/, "", $i)
        print $i
        exit
      }
    }
  ' "$dockerfile")"
  case "$img" in
    ''|scratch|SCRATCH|*'$'*) return 1 ;;
    *) printf '%s' "$img"; return 0 ;;
  esac
}

# Select only an explicitly trusted, already-local image for Docker device probes.
trusted_probe_image() {
  local candidate base_img=""
  base_img="$(dockerfile_base_image "$SCRIPT_DIR/Dockerfile" || true)"
  for candidate in "${DEVCONTAINER_KVM_PROBE_IMAGE:-}" "$base_img"; do
    [ -n "$candidate" ] || continue
    if docker image inspect "$candidate" </dev/null >/dev/null 2>&1; then
      printf '%s' "$candidate"
      return 0
    fi
  done
  return 1
}

# Checks local Linux devices directly and probes the active engine otherwise.
# A missing device or a probe error must leave container startup available.
KVM_SKIP_REASON="not found"
host_device_exists() {
  local src="$1" host_os endpoint profile probe_out probe_img
  KVM_SKIP_REASON="not found"
  case "$src" in
    /dev/*) ;;
    *) [ -e "$src" ]; return ;;
  esac
  host_os="$(uname -s 2>/dev/null || echo unknown)"
  endpoint="$(docker_endpoint)" || endpoint=""
  endpoint="${endpoint%$'\r'}"
  if [ "$host_os" = "Linux" ] && ! $WSL_WINDOWS; then
    case "$endpoint" in
      unix:///var/run/docker.sock|unix:///run/docker.sock|unix:///run/user/*/docker.sock)
        [ -e "$src" ]; return ;;
    esac
  fi
  if command -v colima >/dev/null 2>&1 && profile="$(colima_profile "$endpoint")"; then
    # shellcheck disable=SC2016
    probe_out="$(colima --profile "$profile" ssh -- sh -c 'if [ -e "$1" ]; then echo present; else echo absent; fi' _ "$src" </dev/null 2>/dev/null | tr -d '\r')" || probe_out=""
    case "$probe_out" in
      present) return 0 ;;
      absent) return 1 ;;
    esac
  fi
  if command -v docker >/dev/null 2>&1; then
    if probe_img="$(trusted_probe_image)"; then
      if docker run --rm --pull=never --device "$src" --entrypoint sh "$probe_img" -c 'exit 0' </dev/null >/dev/null 2>&1; then
        return 0
      fi
      return 1
    fi
    KVM_SKIP_REASON="no trusted local probe image available"
    return 1
  fi
  KVM_SKIP_REASON="no trusted local probe image available"
  return 1
}

KVM_AVAILABLE=false
if host_device_exists "$KVM_DEVICE"; then
  KVM_AVAILABLE=true
fi

{
  printf '# Generated by .devcontainer/initialize-host.sh - do not edit.\n'
  printf 'services:\n  dev:\n'
  # Personal container environment (gitignored), applied on container creation.
  if [ -f "$LOCAL_ENV_FILE" ]; then
    printf '    env_file:\n      - %s\n' "$(yaml_quote "$(host_path "$LOCAL_ENV_FILE")")"
  fi
  if $KVM_AVAILABLE; then
    printf '    devices:\n      - %s\n' "$(yaml_quote "${KVM_DEVICE}:/dev/kvm")"
  fi
  printf '    volumes:\n'
} >"$TMP_FILE"
if [ -f "$LOCAL_ENV_FILE" ]; then
  MOUNTED+=("env_file ${LOCAL_ENV_FILE#"$REPO_ROOT"/}")
fi
if $KVM_AVAILABLE; then
  MOUNTED+=("device ${KVM_DEVICE} -> /dev/kvm")
else
  SKIPPED+=("device ${KVM_DEVICE} (${KVM_SKIP_REASON})")
fi

# Always mounted; the sources are created because they are devcontainer-owned.
# The agent state dirs keep Claude Code and Codex sessions across rebuilds.
mkdir -p "$USER_HOME/.sailwright-gateway" "$USER_HOME/.claude-devcontainer" "$USER_HOME/.codex-devcontainer"
add_mount "$REPO_ROOT" "/workspaces/$REPO_NAME"
add_mount "$USER_HOME/.sailwright-gateway" /run/sailwright-gateway ro
add_mount "$USER_HOME/.claude-devcontainer" /root/.claude
add_mount "$USER_HOME/.codex-devcontainer" /root/.codex
mkdir -p "$GITHUB_SHARE_DIR"
add_mount "$GITHUB_SHARE_DIR" /run/sailwright-github ro
if [ -d "$LOCAL_HOOK_DIR" ]; then
  add_mount "$LOCAL_HOOK_DIR" "/workspaces/$REPO_NAME/.devcontainer/local" ro
fi

# VS Code's remote Machine settings (clone-color.sh writes the window color
# there) get a volume per clone; the rest of .vscode-server/data stays shared.
CONTAINER_HOME=/root
MACHINE_VOLUME="$(printf '%s' "$REPO_NAME" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9_.-' '-')-vscode-machine"
VOLUMES=("vscode-machine:$CONTAINER_HOME/.vscode-server/data/Machine")

# Keep the OpenCode database in Docker storage for this checkout.
OPENCODE_VOLUME="${MACHINE_VOLUME%-vscode-machine}-opencode-data"
VOLUMES+=("$OPENCODE_VOLUME:$CONTAINER_HOME/.local/share/opencode")
for volume in "${VOLUMES[@]}"; do
  printf '      - %s\n' "$(yaml_quote "$volume")" >>"$TMP_FILE"
done
MOUNTED+=("volume $MACHINE_VOLUME -> $CONTAINER_HOME/.vscode-server/data/Machine"
         "volume $OPENCODE_VOLUME -> $CONTAINER_HOME/.local/share/opencode")

# Agent configuration, mounted when present on the host.
# Only the skills and agents directories of ~/.agents, never the whole tree:
# it may be a git repository whose hooks or config would then run on the host.
add_if_exists "$USER_HOME/.agents/skills" /root/.agents/skills
add_if_exists "$USER_HOME/.agents/agents" /root/.agents/agents
add_if_exists "$USER_HOME/.agents/skills" /root/.claude/skills
if [ -d "$USER_HOME/.gemini" ]; then
  add_mount "$USER_HOME/.gemini" /root/.gemini
  if [ -d "$USER_HOME/.agents/skills" ]; then
    mkdir -p "$USER_HOME/.gemini/config"
    add_nested "$USER_HOME/.gemini/config/skills" /root/.gemini/config/skills
  fi
else
  SKIPPED+=("$USER_HOME/.gemini (not found)")
fi

# Sibling repositories next to this checkout.
for name in sailwright-plans sailwright-roles-private sailwright-starter; do
  add_if_exists "$PARENT_DIR/$name" "/workspaces/$name"
done

# Personal mounts: one "source:target[:ro]" per line.
if [ -f "$LOCAL_FILE" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    case "$line" in '' | '#'*) continue ;; esac
    ro=""
    if [[ "$line" == *:ro ]]; then
      ro=ro
      line="${line%:ro}"
    fi
    source_path="${line%:*}"
    target="${line##*:}"
    if [ "$source_path" = "$line" ] || [ -z "$source_path" ] || [[ "$target" != /* ]]; then
      echo "mounts.local: ignoring malformed line (want source:target[:ro]): $line" >&2
      continue
    fi
    case "$source_path" in
      \~ | \~/*) source_path="$USER_HOME${source_path#\~}" ;;
      [A-Za-z]:*)
        if $WSL_WINDOWS; then
          source_path="$(wslpath -u "$source_path")"
        fi
        ;;
      /*) ;;
      *) source_path="$REPO_ROOT/$source_path" ;;
    esac
    add_if_exists "$source_path" "$target" "$ro"
  done <"$LOCAL_FILE"
fi

printf 'volumes:\n  vscode-machine:\n    name: %s\n  %s:\n    name: %s\n' \
  "$(yaml_quote "$MACHINE_VOLUME")" "$(yaml_quote "$OPENCODE_VOLUME")" "$(yaml_quote "$OPENCODE_VOLUME")" >>"$TMP_FILE"

mv "$TMP_FILE" "$OUT_FILE"
trap - EXIT

echo "devcontainer mounts written to ${OUT_FILE#"$REPO_ROOT"/}"
for m in "${MOUNTED[@]}"; do echo "  mounted: $m"; done
for s in "${SKIPPED[@]+"${SKIPPED[@]}"}"; do echo "  skipped: $s"; done
