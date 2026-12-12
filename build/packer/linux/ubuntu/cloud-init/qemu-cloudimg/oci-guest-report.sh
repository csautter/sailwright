#!/bin/sh
set -eu

test "$SW_OCI_STRICT" = true
# shellcheck disable=SC1091
. /etc/os-release
test "$ID" = ubuntu
test "$VERSION_ID" = 24.04
test "$VERSION_CODENAME" = noble
# VERSION_ID stays at 24.04 after point releases. VERSION comes from the
# installed base-files package, after the build's upgrade and validation.
release=$(printf '%s\n' "$VERSION" | sed -nE 's/^(24\.04\.(0|[1-9][0-9]*)) LTS \(Noble Numbat\)$/\1/p')
test -n "$release"

arch=$(dpkg --print-architecture)
test "$arch" = "$SW_OCI_ARCH"
case "$arch:$(uname -m)" in
	amd64:x86_64 | arm64:aarch64) ;;
	*) exit 1 ;;
esac

packages=$(dpkg-query -W -f='${binary:Package} ${db:Status-Status}\n')
variant=$(printf '%s\n' "$packages" | awk '
	$2 == "installed" && $1 ~ /^ubuntu-desktop-minimal(:.+)?$/ { desktop = 1 }
	$2 == "installed" && $1 ~ /^gdm3(:.+)?$/ { display_manager = 1 }
	END {
		if (desktop != display_manager) exit 1
		print desktop ? "desktop" : "server"
	}')
test "$variant" = "$SW_OCI_TYPE"

umask 077
printf '{"release":"%s","type":"%s","arch":"%s"}\n' "$release" "$variant" "$arch" >/tmp/sailwright-oci-guest.json
