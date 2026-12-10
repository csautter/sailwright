#!/bin/sh

# The Packer shell provisioner uploads this script and supplies the build options.
failed=0

check_result() {
	name=$1
	result=$2
	detail=$3
	printf 'SW_BENCH_CHECK %s %s %s\n' "$name" "$result" "$detail"
	if [ "$result" = fail ]; then
		failed=1
	fi
}

# The interface carrying the IPv4 default route, empty without one.
default_route_link() {
	routes=$(timeout --signal=KILL 10 ip -4 route show default 2>/dev/null) || return 1
	printf '%s\n' "$routes" | awk '{ for (i = 1; i < NF; i++) if ($i == "dev") { print $(i + 1); exit } }'
}

network_diagnostic() {
	timeout --signal=KILL 10 "$@"
}

root_network_diagnostic() {
	# sudo may run the command in its own process group. Bound both groups.
	timeout --signal=KILL 12 sudo -A timeout --signal=KILL 10 "$@"
}

# Prints the guest's network state once, after the first failed network check,
# so a build log shows why. Bounded output; never changes a check result.
network_diagnostics_done=false
network_diagnostics() {
	[ "$network_diagnostics_done" = false ] || return 0
	network_diagnostics_done=true
	diag_link=$(default_route_link) || diag_link=
	{
		echo '$ ls -l /etc/resolv.conf'
		network_diagnostic ls -l /etc/resolv.conf 2>&1
		echo '$ resolvectl dns'
		network_diagnostic resolvectl dns 2>&1
		echo '$ resolvectl status'
		network_diagnostic resolvectl status --no-pager 2>&1 | head -n 20
		echo '$ networkctl list'
		network_diagnostic networkctl list --no-pager 2>&1
		if command -v nmcli >/dev/null 2>&1; then
			echo '$ nmcli device'
			network_diagnostic nmcli -t -f DEVICE,STATE,CONNECTION device 2>&1
			if [ -n "$diag_link" ]; then
				echo "\$ nmcli -t -f IP4.DNS device show $diag_link"
				network_diagnostic nmcli -t -f IP4.DNS device show "$diag_link" 2>&1
			fi
			echo '$ NetworkManager --print-config (dns, rc-manager, plugins)'
			root_network_diagnostic NetworkManager --print-config 2>&1 | grep -E '^[[:space:]]*(#[[:space:]]*)?(dns|rc-manager|plugins)=' || true
			echo '$ journalctl -u NetworkManager (dns, dhcp, state)'
			root_network_diagnostic journalctl -b -u NetworkManager.service --no-pager -o cat 2>&1 |
				grep -Ei 'dns|dhcp|state|send-updates' | tail -n 20
		fi
		echo '$ ls /run/systemd/network /run/NetworkManager/system-connections'
		root_network_diagnostic ls /run/systemd/network /run/NetworkManager/system-connections 2>&1
	} 2>&1 | head -n 80 | sed 's/^/SW_NETWORK_DIAG /' || true
}

# Ubuntu's linux-virtual uses a -generic kernel. Compare the image selected by
# GRUB with the virtual image metapackage instead of looking for a -virtual suffix.
running_kernel=$(uname -r)
next_kernel=$(sudo -A awk '$1 == "linux" && sub(/^.*\/vmlinuz-/, "", $2) { print $2; exit }' /boot/grub/grub.cfg)
kernel_detail="running=$running_kernel next_boot=$next_kernel"
kernel_ok=true
case "$running_kernel:$next_kernel" in
	*-generic:*-generic) ;;
	*) kernel_ok=false ;;
esac
if [ "$SW_KEEP_INSTALLER_KERNEL" = true ] && [ "$running_kernel" != "$next_kernel" ]; then
	kernel_ok=false
fi
if [ "$SW_KEEP_INSTALLER_KERNEL" != true ] || [ "$SW_AUTOINSTALL_VIRTUAL_KERNEL" = true ]; then
	virtual_image=$(dpkg-query -W -f='${Depends}' linux-image-virtual 2>/dev/null |
		sed -n 's/^linux-image-\([0-9][^ ,(]*\).*/\1/p')
	kernel_detail="$kernel_detail virtual_image=${virtual_image:-missing}"
	if [ "$next_kernel" != "$virtual_image" ]; then
		kernel_ok=false
	fi
fi
if [ "$kernel_ok" = true ] && [ -f "/boot/vmlinuz-$next_kernel" ] && [ -f "/boot/initrd.img-$next_kernel" ] &&
	[ "$(dpkg-query -W -f='${db:Status-Status}' "linux-image-$next_kernel" 2>/dev/null)" = installed ]; then
	check_result kernel pass "$kernel_detail"
else
	check_result kernel fail "$kernel_detail"
fi

system_state=$(systemctl is-system-running)
if [ "$system_state" = running ]; then
	check_result systemd pass running
else
	failed_unit_list=$(systemctl list-units --failed --plain --no-legend --no-pager)
	failed_unit_status=$?
	failed_units=$(printf '%s\n' "$failed_unit_list" | awk 'NF {print $1}' | paste -sd ' ' -)
	# A network failure in the firmware update timer alone does not affect the image.
	if [ "$system_state" = degraded ] && [ "$failed_unit_status" -eq 0 ] &&
		[ "$failed_units" = fwupd-refresh.service ]; then
		check_result systemd pass "state=degraded tolerated_failed_units=$failed_units"
	else
		check_result systemd fail "state=${system_state:-unknown} failed_units=${failed_units:-none}"
	fi
fi

if route=$(ip -4 route show default) && [ -n "$route" ] &&
	addresses=$(ip -4 -o addr show scope global) && [ -n "$addresses" ]; then
	check_result network pass "IPv4 address and default route present"
else
	check_result network fail "IPv4 address or default route missing"
	network_diagnostics
fi
mirror_host=$(apt-get indextargets --no-release-info --format "\$(SITE)" 'Created-By: Packages' |
	sed -nE 's#^https?://([^/:]+).*#\1#p' | head -n 1)
if [ -z "$mirror_host" ]; then
	check_result dns fail "no HTTP(S) apt mirror configured"
	network_diagnostics
else
	dns_attempt=1
	while :; do
		if getent ahostsv4 "$mirror_host" >/dev/null; then
			check_result dns pass "apt mirror lookup succeeded"
			break
		fi
		if [ "$dns_attempt" -eq 3 ]; then
			check_result dns fail "apt mirror lookup failed after $dns_attempt attempts"
			network_diagnostics
			break
		fi
		sleep "$((dns_attempt * 2))"
		dns_attempt=$((dns_attempt + 1))
	done
fi

agent_enabled=$(systemctl is-enabled qemu-guest-agent.service 2>/dev/null)
agent_active=$(systemctl is-active qemu-guest-agent.service 2>/dev/null)
agent_detail="state=${agent_active:-unknown} enablement=${agent_enabled:-unknown}"
# Ubuntu's static unit is started by udev when the deployment supplies a
# virtio port. The QEMU installer VM has no guest-agent port.
agent_auto=false
agent_rule=/usr/lib/udev/rules.d/60-qemu-guest-agent.rules
if [ "$agent_enabled" = enabled ] ||
	{ [ "$agent_enabled" = static ] &&
		grep -Fq 'ATTR{name}=="org.qemu.guest_agent.0"' "$agent_rule" 2>/dev/null &&
		grep -Fq 'ENV{SYSTEMD_WANTS}="qemu-guest-agent.service"' "$agent_rule" 2>/dev/null; }; then
	agent_auto=true
fi
if [ "$agent_auto" = true ] && [ "$agent_active" = active ]; then
	check_result guest_agent pass "$agent_detail"
elif [ "$agent_auto" = true ] && [ "$agent_active" = inactive ] && [ ! -e /dev/virtio-ports/org.qemu.guest_agent.0 ]; then
	check_result guest_agent pass "$agent_detail awaiting virtio port"
else
	check_result guest_agent fail "$agent_detail"
fi

# Hyper-V guest tools do not belong in a QEMU guest: their daemons wait for a
# vmbus device that never appears and then fail.
hv_package=$(dpkg-query -W -f='${db:Status-Status}' linux-cloud-tools-common 2>/dev/null)
case "$hv_package" in
	''|not-installed|config-files) hv_package= ;;
esac
hv_units=
for unit in hv-kvp-daemon.service hv-vss-daemon.service hv-fcopy-daemon.service; do
	load_state=$(systemctl show -p LoadState --value "$unit")
	if [ "$load_state" != not-found ]; then
		hv_units="$hv_units $unit=${load_state:-unknown}"
	fi
done
if [ -z "$hv_package" ] && [ -z "$hv_units" ]; then
	check_result hyperv_tools pass "no Hyper-V guest tools"
else
	check_result hyperv_tools fail "linux-cloud-tools-common=${hv_package:-absent} units:${hv_units:- none}"
fi

if [ "$SW_UBUNTU_TYPE" = desktop ]; then
	display_manager=$(systemctl show -p Id --value display-manager.service)
	display_state=$(systemctl show -p LoadState --value display-manager.service)
	case "$display_manager:$display_state" in
		gdm.service:loaded|gdm3.service:loaded) check_result gdm3 pass "display-manager=$display_manager" ;;
		*) check_result gdm3 fail "display-manager=${display_manager:-missing} load_state=${display_state:-unknown}" ;;
	esac
	renderer=$(sudo -A netplan get renderer)
	if [ "$renderer" = NetworkManager ]; then
		check_result renderer pass NetworkManager
	else
		check_result renderer fail "expected NetworkManager"
	fi
fi

masked_units=
# SW_APT_UNITS is the space-separated list of units masked by the provisioner.
# shellcheck disable=SC2086
for unit in $SW_APT_UNITS; do
	case "$(systemctl is-enabled "$unit" 2>/dev/null)" in
		masked|masked-runtime) masked_units="$masked_units $unit" ;;
	esac
done
disabled_timers=
for unit in apt-daily.timer apt-daily-upgrade.timer; do
	unit_state=$(systemctl is-enabled "$unit" 2>/dev/null || true)
	if [ "$unit_state" != enabled ]; then
		disabled_timers="$disabled_timers $unit=${unit_state:-unknown}"
	fi
done
failed_apt_units=
# shellcheck disable=SC2086
for unit in $SW_APT_UNITS; do
	if systemctl is-failed --quiet "$unit"; then
		failed_apt_units="$failed_apt_units $unit"
	fi
done
if [ -n "$masked_units" ]; then
	check_result apt_timers fail "masked units:$masked_units"
elif [ -n "$disabled_timers" ]; then
	check_result apt_timers fail "timers not enabled:$disabled_timers"
elif [ -n "$failed_apt_units" ]; then
	check_result apt_timers fail "failed units:$failed_apt_units"
else
	check_result apt_timers pass "no build masks"
fi

if ! apt_config=$(sudo -A apt-config dump); then
	check_result apt_proxy fail "could not read apt configuration"
elif printf '%s\n' "$apt_config" | grep -Eiq '^Acquire::[^[:space:]]+::Proxy(-Auto-Detect|AutoDetect|::[^[:space:]]+)?[[:space:]]+"[^"]'; then
	check_result apt_proxy fail "apt proxy configured"
elif [ -r /etc/environment ] &&
	grep -Eiq '^[[:space:]]*(export[[:space:]]+)?(http|https|ftp)_proxy[[:space:]]*=' /etc/environment; then
	check_result apt_proxy fail "proxy assignment in system environment"
else
	proxy_file=false
	for file in /etc/apt/apt.conf.d/*[Pp][Rr][Oo][Xx][Yy]*; do
		if [ -e "$file" ] || [ -L "$file" ]; then
			proxy_file=true
			break
		fi
	done
	if [ "$proxy_file" = true ]; then
		check_result apt_proxy fail "apt proxy drop-in present"
	else
		check_result apt_proxy pass "no apt proxy settings"
	fi
fi

if [ ! -e "$SW_DPKG_IO_CONFIG" ]; then
	check_result dpkg_io pass "build override absent"
else
	check_result dpkg_io fail "build override present"
fi

man_db_auto=$(printf '%s\n' 'GET man-db/auto-update' | sudo -A debconf-communicate man-db)
man_db_installed=$(dpkg-query -W -f='${db:Status-Status}' man-db 2>/dev/null)
if [ "$man_db_installed" = installed ]; then
	if [ "$man_db_auto" = "0 true" ] && [ -e /var/lib/man-db/auto-update ]; then
		check_result man_db pass "automatic updates enabled"
	else
		check_result man_db fail "automatic updates disabled or marker missing"
	fi
else
	case "$man_db_auto" in
		"0 true"|"10 "*) check_result man_db pass "man-db absent and updates not overridden" ;;
		*) check_result man_db fail "man-db updates overridden or unreadable" ;;
	esac
fi

if [ ! -e "$SW_INITRAMFS_CONFIG" ]; then
	check_result initramfs pass "build compression override absent"
else
	check_result initramfs fail "build compression override present"
fi

# Cloud image builds (install_source=cloudimg) seal the guest for a seedless
# first boot. Installer builds skip these checks.
if [ "${SW_INSTALL_SOURCE:-installer}" = cloudimg ]; then
	cloud_init_rc=$(cat /tmp/sailwright-cloud-init-status 2>/dev/null)
	if [ "$cloud_init_rc" = 0 ]; then
		check_result cloud_init pass "status exit 0"
	else
		check_result cloud_init fail "status exit ${cloud_init_rc:-unknown}"
	fi

	if [ -e /etc/cloud/cloud-init.disabled ]; then
		check_result cloud_init_disabled pass "cloud-init.disabled present"
	else
		check_result cloud_init_disabled fail "cloud-init.disabled missing"
	fi

	if rootfs_detail=$(sh /tmp/sailwright-check-root-size.sh "$SW_DISK_SIZE_BYTES" 2>&1); then
		check_result rootfs pass "$rootfs_detail"
	else
		check_result rootfs fail "$(printf '%s' "$rootfs_detail" | tr '\n' ' ')"
	fi

	host_key_unit=sailwright-ssh-host-keys.service
	if [ "$(systemctl show -p LoadState --value "$host_key_unit")" = loaded ] &&
		systemctl show -p Requires --value ssh.service | tr ' ' '\n' | grep -Fxq "$host_key_unit" &&
		systemctl show -p After --value ssh.service | tr ' ' '\n' | grep -Fxq "$host_key_unit"; then
		check_result ssh_host_key_unit pass "SSH requires successful host key generation before starting"
	else
		check_result ssh_host_key_unit fail "SSH is missing its ordered host key prerequisite"
	fi

	host_keys=$(sudo -A sh -c 'ls /etc/ssh/ssh_host_* 2>/dev/null' | wc -l | tr -d ' ')
	if [ "$host_keys" = 0 ]; then
		check_result ssh_host_keys pass "no host keys in the image"
	else
		check_result ssh_host_keys fail "host key files: $host_keys"
	fi

	# sshd -T needs a host key; use a throwaway one so the image keeps none.
	key_dir=$(mktemp -d)
	if ssh-keygen -q -t ed25519 -N '' -f "$key_dir/host_key" >/dev/null &&
		sudo -A sshd -T -o "HostKey=$key_dir/host_key" 2>/dev/null | grep -qx 'passwordauthentication yes'; then
		check_result ssh_password_auth pass "PasswordAuthentication yes"
	else
		check_result ssh_password_auth fail "PasswordAuthentication is not yes"
	fi
	rm -rf "$key_dir"

	# A cloud image desktop hands the network from systemd-networkd to
	# NetworkManager and boots into the display manager.
	if [ "$SW_UBUNTU_TYPE" = desktop ]; then
		display_manager_link=$(readlink -f /etc/systemd/system/display-manager.service 2>/dev/null || true)
		case "${display_manager_link##*/}" in
		gdm.service | gdm3.service) check_result display_manager pass "display-manager.service -> ${display_manager_link##*/}" ;;
		*) check_result display_manager fail "display-manager.service -> ${display_manager_link:-missing}" ;;
		esac

		default_target=$(systemctl get-default 2>/dev/null || true)
		if [ "$default_target" = graphical.target ]; then
			check_result default_target pass graphical.target
		else
			check_result default_target fail "default target ${default_target:-unknown}"
		fi

		network_manager_state=$(systemctl is-enabled NetworkManager.service 2>/dev/null || true)
		if [ "$network_manager_state" = enabled ]; then
			check_result network_manager pass "NetworkManager.service enabled"
		else
			check_result network_manager fail "NetworkManager.service ${network_manager_state:-unknown}"
			network_diagnostics
		fi

		# finalize.sh hands the live link to NetworkManager before this runs.
		# Require both halves: the persisted netplan files, rendered into an
		# empty root as netplan's generator does on every boot, give
		# NetworkManager the netplan-default profile for the e* match and
		# networkd nothing. The live link is on that profile, is
		# unmanaged by networkd, and still has DNS servers in resolved.
		nm_link=$(default_route_link) || nm_link=
		nm_live=
		nm_networkd=unverified
		nm_dns=unverified
		if [ -n "$nm_link" ]; then
			nm_live=$(timeout --signal=KILL 10 nmcli -g GENERAL.CONNECTION device show "$nm_link" 2>/dev/null) || nm_live=
			if nm_status=$(timeout --signal=KILL 10 networkctl list --no-legend --no-pager "$nm_link" 2>/dev/null); then
				nm_networkd=$(printf '%s\n' "$nm_status" | awk -v link="$nm_link" '
					NR == 1 && NF == 5 && $1 ~ /^[1-9][0-9]*$/ && $2 == link { setup = $5 }
					END { if (NR != 1 || setup == "") exit 1; print setup }') || nm_networkd=unverified
			fi
			if nm_status=$(timeout --signal=KILL 10 resolvectl dns "$nm_link" 2>/dev/null) &&
				nm_servers=$(printf '%s\n' "$nm_status" | python3 /tmp/sailwright-parse-link-dns.py "$nm_link") &&
				[ -n "$nm_servers" ]; then
				nm_dns=present
			fi
		fi
		case "$nm_live:$nm_networkd:$nm_dns" in
		netplan-default:unmanaged:present) nm_live_ok=true ;;
		*) nm_live_ok=false ;;
		esac
		nm_live_detail="live ${nm_link:-no default route}: ${nm_live:-no NetworkManager profile}, networkd $nm_networkd, resolved DNS $nm_dns"
		nm_root=$(mktemp -d)
		# shellcheck disable=SC2016
		if sudo -A sh -c 'set -e; cd "$1"; mkdir -p etc lib; cp -a "$2" etc/netplan; if [ -d "$3" ]; then cp -a "$3" lib/netplan; fi; netplan generate --root-dir "$1"' \
			sh "$nm_root" /etc/netplan /usr/lib/netplan >/dev/null 2>&1; then
			nm_match=missing
			if sudo -A awk '
				/^\[/ { section = $0 }
				section == "[connection]" && $0 == "id=netplan-default" { profile = 1 }
				section == "[match]" && /^interface-name=e\*;?$/ { match_name = 1 }
				END { exit !(profile && match_name) }' "$nm_root/run/NetworkManager/system-connections/netplan-default.nmconnection" 2>/dev/null; then
				nm_match=present
			fi
			networkd_files=$(sudo -A find "$nm_root/run/systemd/network" -type f 2>/dev/null | wc -l | tr -d ' ')
			nm_detail="rendered netplan-default profile for e*: $nm_match, networkd files: $networkd_files; $nm_live_detail"
			if [ "$nm_match" = present ] && [ "$networkd_files" = 0 ] && [ "$nm_live_ok" = true ]; then
				check_result nm_connection pass "$nm_detail"
			else
				check_result nm_connection fail "$nm_detail"
				root_network_diagnostic find "$nm_root/run" -type f 2>&1 | head -n 20 | sed 's/^/SW_NETWORK_DIAG rendered /'
				network_diagnostics
			fi
		else
			check_result nm_connection fail "netplan could not render /etc/netplan; $nm_live_detail"
			network_diagnostics
		fi
		sudo -A rm -rf "$nm_root"

		online_issues=
		for unit in systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service; do
			unit_state=$(systemctl is-enabled "$unit" 2>/dev/null || true)
			case "$unit_state" in
			disabled | masked) ;;
			*) online_issues="$online_issues $unit=${unit_state:-unknown}" ;;
			esac
		done
		# Inspect the effective dependencies too, including generator output.
		online_wants=$(systemctl show -p Wants --value network-online.target 2>/dev/null || true)
		nm_wait_state=$(systemctl is-enabled NetworkManager-wait-online.service 2>/dev/null || true)
		case " $online_wants " in
		*" systemd-networkd-wait-online.service "*) online_issues="$online_issues network-online.target wants systemd-networkd-wait-online.service" ;;
		esac
		case "$nm_wait_state: $online_wants " in
		enabled:*" NetworkManager-wait-online.service "*) ;;
		*) online_issues="$online_issues expected enabled NetworkManager-wait-online.service in network-online.target wants (state=${nm_wait_state:-unknown})" ;;
		esac
		if [ -z "$online_issues" ]; then
			check_result networkd_disabled pass "systemd-networkd disabled, network-online.target wants NetworkManager-wait-online.service"
		else
			check_result networkd_disabled fail "${online_issues# }"
			network_diagnostics
		fi

		if [ -e /etc/netplan/50-cloud-init.yaml ]; then
			check_result cloud_init_netplan fail "/etc/netplan/50-cloud-init.yaml present"
		else
			check_result cloud_init_netplan pass "no cloud-init netplan file"
		fi
	fi
fi

if [ "$SW_VALIDATE_STRICT" = true ]; then
	exit "$failed"
fi
