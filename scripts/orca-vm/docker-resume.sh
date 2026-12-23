#!/usr/bin/env bash
# Orca environment recipe "docker-devcontainer": resume. Restarts the
# container, refreshes authentication and prints a fresh recipe result.
# The SSH port is fixed at create (see ssh_port_candidates in docker-lib.sh);
# only containers created before that publish an ephemeral port, which can
# change on restart. The host key never changes.
set -euo pipefail

# shellcheck source=docker-lib.sh disable=SC1091
. "$(dirname "${BASH_SOURCE[0]}")/docker-lib.sh"

read_payload
assert_owned "$RESOURCE_ID"
ensure_ssh_key
ensure_restart_policy "$RESOURCE_ID"
docker start "$RESOURCE_ID" >/dev/null

bring_up "$RESOURCE_ID"
if [ -n "$PAYLOAD_PORT" ] && [ "$PAYLOAD_PORT" != "$BROUGHT_UP_PORT" ]; then
    forget_known_host "$PAYLOAD_PORT" "$BROUGHT_UP_HOST_KEY"
fi

run_post_start "$RESOURCE_ID"
share_credentials "$RESOURCE_ID"

image="${PAYLOAD_IMAGE:-$(docker inspect -f '{{.Config.Image}}' "$RESOURCE_ID")}"
emit_result "$RESOURCE_ID" "$BROUGHT_UP_PORT" "$image" "$BROUGHT_UP_HOST_KEY"
