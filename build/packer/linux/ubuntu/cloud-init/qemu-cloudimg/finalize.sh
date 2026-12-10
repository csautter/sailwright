#!/bin/sh

# Finalizes a cloud image build and seals it for a seedless first boot. The Packer
# shell provisioner uploads this script and supplies the build options as SW_*
# variables. Any failed step fails the build.
set -eu

networkd_released() {
	status=$(networkctl list --no-legend --no-pager "$1") || return 1
	printf '%s\n' "$status" | awk -v link="$1" '
		NR == 1 && NF == 5 && $1 ~ /^[1-9][0-9]*$/ && $2 == link && $5 == "unmanaged" { released = 1 }
		END { exit !(NR == 1 && released) }'
}

link_dns() {
	status=$(resolvectl dns "$1") || return 1
	dns=$(printf '%s\n' "$status" | python3 /tmp/sailwright-parse-link-dns.py "$1") || return 1
	if [ "$2" = empty ]; then
		[ -z "$dns" ]
	else
		[ -n "$dns" ] && printf '%s\n' "$dns"
	fi
}

# Run the poll in its own process group so a slow query, including one
# blocked in D-Bus, cannot outlive the poll deadline.
if [ "${1:-}" = --poll ]; then
	shift
	until "$@"; do sleep 1; done
	exit 0
fi

wait_for() {
	limit=$1
	shift
	timeout --signal=KILL "$limit" sh "$0" --poll "$@" 2>/dev/null
}

echo 'SW_BENCH_PHASE finalize start'

# Undo the build-only settings, as the installer template does.
if [ "${SW_APT_PROXY:-}" = true ]; then
	sudo -A rm -f /etc/apt/apt.conf.d/90cloud-init-aptproxy
	if [ -f /etc/environment ]; then
		sudo -A sed -i -E '/^[[:space:]]*(export[[:space:]]+)?(http|https|ftp)_proxy[[:space:]]*=/Id' /etc/environment
	fi
fi
if [ "${SW_MASK_APT_TIMERS:-}" = true ]; then
	# SW_APT_UNITS is a space-separated unit list.
	# shellcheck disable=SC2086
	sudo -A systemctl unmask --runtime $SW_APT_UNITS
	# Masking still-running timers made them fail ("Unit to trigger vanished")
	# in earlier builds, and guest validation then saw a degraded system. The
	# mask step now stops the timers first, so this is only a safeguard: log
	# the state of any failed unit so the build log shows the cause, then
	# clear the failed state of only these units. Leave the
	# timers stopped, as in a build without an apt upgrade: starting a
	# persistent timer now could run apt-daily before sealing. They start again
	# on the next boot, so they must be enabled in the sealed image.
	for unit in $SW_APT_UNITS; do
		if systemctl is-failed --quiet "$unit"; then
			echo "SW_APT_UNIT_FAILED $unit $(systemctl show -p LoadState,ActiveState,SubState,Result "$unit" 2>&1 | tr '\n' ' ' || true)"
			sudo -A journalctl -b -u "$unit" --no-pager -n 10 -o short-monotonic || true
			sudo -A systemctl reset-failed "$unit"
		fi
	done
	for unit in $SW_APT_UNITS; do
		case "$unit" in
		*.timer)
			timer_state=$(systemctl is-enabled "$unit" 2>&1 || true)
			if [ "$timer_state" != enabled ]; then
				echo "SW_APT_TIMER_NOT_ENABLED $unit $timer_state" >&2
				exit 1
			fi
			;;
		esac
	done
fi
if [ "${SW_UNSAFE_DPKG_IO:-}" = true ]; then
	sudo -A rm -f "$SW_DPKG_IO_CONFIG"
	printf '%s\n' 'SET man-db/auto-update true' 'FSET man-db/auto-update seen false' | sudo -A debconf-communicate man-db
	if [ -d /var/lib/man-db ]; then sudo -A touch /var/lib/man-db/auto-update; fi
fi
if [ "${SW_INITRAMFS_LZ4:-}" = true ]; then
	sudo -A rm -f "$SW_INITRAMFS_CONFIG"
fi

# growpart and resize_rootfs must have grown the upstream layout to the staged disk.
sh /tmp/sailwright-check-root-size.sh "$SW_DISK_SIZE_BYTES"

# Persist a portable network configuration; cloud-init will not run again.
# A desktop hands the interface to NetworkManager, as the installer desktop
# does; a server keeps systemd-networkd.
dhcp6=true
if [ "${SW_DISABLE_DHCP6:-}" = true ]; then dhcp6=false; fi
if [ "${SW_UBUNTU_TYPE:-server}" = desktop ]; then
	printf 'network:\n  version: 2\n  renderer: NetworkManager\n  ethernets:\n    default:\n      match:\n        name: "e*"\n      dhcp4: true\n      dhcp6: %s\n' "$dhcp6" > /tmp/90-sailwright-network.yaml
else
	printf 'network:\n  version: 2\n  ethernets:\n    default:\n      match:\n        name: "e*"\n      dhcp4: true\n      dhcp6: %s\n' "$dhcp6" > /tmp/90-sailwright-network.yaml
fi
sudo -A install -m 600 /tmp/90-sailwright-network.yaml /etc/netplan/90-sailwright-network.yaml
rm -f /tmp/90-sailwright-network.yaml
sudo -A rm -f /etc/netplan/50-cloud-init.yaml
if [ "${SW_UBUNTU_TYPE:-server}" = desktop ]; then
	root_network_diagnostic() {
		# sudo may run the command in its own process group. Bound both groups.
		timeout --signal=KILL 12 sudo -A timeout --signal=KILL 10 "$@"
	}

	wait_online_diagnostics() {
		echo '$ systemctl --failed'
		timeout --signal=KILL 10 systemctl --failed --no-pager --plain --no-legend 2>&1 | head -n 10
		echo '$ journalctl -u systemd-networkd-wait-online.service'
		root_network_diagnostic journalctl -b -u systemd-networkd-wait-online.service --no-pager -n 10 -o short-monotonic || true
	}

	# Bounded, on failure only.
	network_diagnostics() {
		{
			wait_online_diagnostics
			echo '$ ip -4 -o addr; ip -4 route'
			timeout --signal=KILL 10 ip -4 -o addr 2>&1
			timeout --signal=KILL 10 ip -4 route 2>&1
			echo '$ ls -l /etc/resolv.conf'
			timeout --signal=KILL 10 ls -l /etc/resolv.conf 2>&1
			echo '$ resolvectl status'
			timeout --signal=KILL 10 resolvectl status --no-pager 2>&1 | head -n 20
			echo '$ networkctl list'
			timeout --signal=KILL 10 networkctl list --no-pager 2>&1
			echo '$ nmcli device'
			timeout --signal=KILL 10 nmcli -t -f DEVICE,STATE,CONNECTION device 2>&1
			echo "\$ nmcli -t -f IP4.DNS device show ${network_link:-}"
			timeout --signal=KILL 10 nmcli -t -f IP4.DNS device show ${network_link:+"$network_link"} 2>&1
			echo '$ NetworkManager --print-config (dns, rc-manager, plugins)'
			root_network_diagnostic NetworkManager --print-config 2>&1 | grep -E '^[[:space:]]*(#[[:space:]]*)?(dns|rc-manager|plugins)=' || true
			echo '$ journalctl -u NetworkManager (dns, dhcp, state)'
			root_network_diagnostic journalctl -b -u NetworkManager.service --no-pager -o cat 2>&1 |
				grep -Ei 'dns|dhcp|state|send-updates' | tail -n 20
		} 2>&1 | head -n 80 | sed 's/^/SW_NETWORK_DIAG /' >&2 || true
	}
	handover_failed() {
		echo "SW_NETWORK_HANDOVER_FAILED $1" >&2
		network_diagnostics
		exit 1
	}

	# Prove the persisted configuration first, as netplan's generator renders
	# it on every boot: rendered into an empty root, the netplan files must
	# give NetworkManager the netplan-default profile for the e* match and
	# networkd nothing.
	nm_profile=netplan-default
	render_root=$(mktemp -d /tmp/sailwright-netplan.XXXXXX)
	# shellcheck disable=SC2016
	if ! sudo -A sh -c 'set -e; cd "$1"; mkdir -p etc lib; cp -a "$2" etc/netplan; if [ -d "$3" ]; then cp -a "$3" lib/netplan; fi; netplan generate --root-dir "$1"' \
		sh "$render_root" /etc/netplan /usr/lib/netplan; then
		sudo -A rm -rf "$render_root"
		handover_failed 'netplan could not render the persisted configuration'
	fi
	networkd_files=$(sudo -A find "$render_root/run/systemd/network" -type f 2>/dev/null | wc -l | tr -d ' ')
	if ! sudo -A awk '
		/^\[/ { section = $0 }
		section == "[connection]" && $0 == "id=netplan-default" { profile = 1 }
		section == "[match]" && /^interface-name=e\*;?$/ { match_name = 1 }
		END { exit !(profile && match_name) }' "$render_root/run/NetworkManager/system-connections/$nm_profile.nmconnection" ||
		[ "$networkd_files" -ne 0 ]; then
		root_network_diagnostic find "$render_root/run" -type f 2>&1 | head -n 20 >&2 || true
		sudo -A rm -rf "$render_root"
		handover_failed "expected rendered $nm_profile profile for e* and no networkd files; networkd files: $networkd_files"
	fi
	sudo -A rm -rf "$render_root"

	# Daemon reloads rerun netplan's generator, so hand over explicitly.
	sudo -A netplan generate || handover_failed 'netplan could not generate the live configuration'

	# systemd-resolved accepts NetworkManager's per-link DNS only while
	# systemd-networkd does not manage the link ("Link ... is managed"), and
	# flushes the link's DNS once networkd lets the link go. NetworkManager
	# does not resend rejected updates, so a takeover in the wrong order
	# leaves the link without DNS. Hand over in order: networkd releases the
	# link (it has no .network file for it any more), then NetworkManager
	# activates the netplan profile and pushes its DHCP DNS to resolved. The
	# sealed image boots the same way, with networkd disabled. The address
	# returns from the same DHCP server, so the SSH session only pauses.
	network_link=$(ip -4 route show default | awk '{ for (i = 1; i < NF; i++) if ($i == "dev") { print $(i + 1); exit } }')

	[ -n "$network_link" ] || handover_failed 'no IPv4 default route'
	sudo -A systemctl start NetworkManager.service || handover_failed 'could not start NetworkManager'
	sudo -A networkctl reload || handover_failed 'could not reload systemd-networkd'
	wait_for 30 networkd_released "$network_link" || handover_failed "could not confirm systemd-networkd released $network_link"
	# A successful, empty reply is the baseline for attributing the DNS
	# after activation to NetworkManager, even if DHCP returns the same servers.
	wait_for 10 link_dns "$network_link" empty || handover_failed "could not confirm systemd-resolved cleared DNS for $network_link"
	sudo -A nmcli general reload conf || handover_failed 'could not reload NetworkManager configuration'
	sudo -A nmcli connection reload || handover_failed 'could not reload NetworkManager profiles'
	sudo -A nmcli device set "$network_link" managed yes || handover_failed "NetworkManager could not manage $network_link"
	sudo -A nmcli --wait 60 connection up "$nm_profile" ifname "$network_link" >/dev/null ||
		handover_failed "NetworkManager could not activate $nm_profile on $network_link"
	nm-online -q -t 60 || handover_failed 'NetworkManager is not online'
	active_profile=$(timeout --signal=KILL 10 nmcli -g GENERAL.CONNECTION device show "$network_link") ||
		handover_failed "could not query the NetworkManager profile for $network_link"
	[ "$active_profile" = "$nm_profile" ] || handover_failed "$network_link is on ${active_profile:-no NetworkManager profile}"
	dns=$(wait_for 30 link_dns "$network_link" present) ||
		handover_failed "could not confirm systemd-resolved has DNS for $network_link"
	wait_for 10 networkd_released "$network_link" || handover_failed "could not confirm $network_link remains unmanaged by systemd-networkd"
	echo "SW_NETWORK_HANDOVER $network_link NetworkManager=$nm_profile dns=$(printf '%s' "$dns" | tr ' ' ',')"
else
	# The live SSH session keeps its systemd-networkd link until shutdown.
	sudo -A netplan generate
fi
printf '%s\n' 'network: {config: disabled}' | sudo -A tee /etc/cloud/cloud.cfg.d/99-sailwright-disable-network-config.cfg >/dev/null

if [ "${SW_UBUNTU_TYPE:-server}" = desktop ]; then
	# Leave the daemon and socket running until shutdown. The NetworkManager
	# unit also enables its wait-online service for network-online.target.
	sudo -A systemctl enable NetworkManager.service
	sudo -A systemctl disable systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service
	# A networkd restart can re-run its bound wait-online unit during the
	# package install. The link now belongs to NetworkManager and there is
	# nothing left for networkd to wait for. Stop the retired unit and clear
	# only its failure after logging it.
	sudo -A systemctl stop systemd-networkd-wait-online.service
	if systemctl is-failed --quiet systemd-networkd-wait-online.service; then
		wait_online_diagnostics 2>&1 | sed 's/^/SW_NETWORK_DIAG /' >&2
		sudo -A systemctl reset-failed systemd-networkd-wait-online.service
	fi
	sudo -A systemctl set-default graphical.target
fi

# Persist password authentication independently of the cloud-init drop-in.
printf '%s\n' 'PasswordAuthentication yes' | sudo -A tee /etc/ssh/sshd_config.d/10-sailwright-password-auth.conf >/dev/null

# ssh.socket can listen during early boot. ssh.service waits for successful key
# generation before starting, whether socket-activated or started directly.
sudo -A tee /etc/systemd/system/sailwright-ssh-host-keys.service >/dev/null <<'UNIT'
[Unit]
Description=Generate missing SSH host keys

[Service]
Type=oneshot
ExecStart=/usr/bin/ssh-keygen -A
RemainAfterExit=yes
UNIT

sudo -A install -d /etc/systemd/system/ssh.service.d
sudo -A tee /etc/systemd/system/ssh.service.d/10-sailwright-host-keys.conf >/dev/null <<'UNIT'
[Unit]
Requires=sailwright-ssh-host-keys.service
After=sailwright-ssh-host-keys.service
UNIT
sudo -A systemctl daemon-reload

if [ "${SW_RESTORE_BUILD:-}" = true ]; then
	sudo -A fstrim -av
fi

# Seal: no cloud-init state, seed, logs, machine identity, host keys or build-only auth.
sudo -A cloud-init clean --logs --seed --machine-id
sudo -A touch /etc/cloud/cloud-init.disabled
sudo -A rm -f /var/lib/dbus/machine-id
sudo -A truncate -s 0 /etc/machine-id
sudo -A sh -c 'rm -f /etc/ssh/ssh_host_*'
sudo -A rm -f /etc/sudoers.d/90-cloud-init-users /root/.ssh/authorized_keys /home/packer/.ssh/authorized_keys

if [ "${SW_UBUNTU_TYPE:-server}" = desktop ]; then
	# Keep the live daemon's state, including its lease, available in /run.
	# Stay in the original directory across the bind mount to clean and
	# check the disk copy. The mount stops after NetworkManager at shutdown,
	# so renewals and shutdown writes also go to /run.
	if ! sudo -A sh -e <<'SEAL_NETWORK_MANAGER'
persistent_state=/var/lib/NetworkManager
cd "$persistent_state"
runtime_state=$(mktemp -d /run/sailwright-networkmanager.XXXXXX)
cp -a . "$runtime_state"
systemd-mount --type=none --options=bind --property=Before=NetworkManager.service "$runtime_state" "$persistent_state"
pid=$(systemctl show -p MainPID --value NetworkManager.service)
[ "$pid" -gt 0 ]
[ "$runtime_state" -ef "/proc/$pid/root$persistent_state" ]
[ ! . -ef "$persistent_state" ]
find . -mindepth 1 -delete
remaining=$(find . -mindepth 1 -print -quit)
[ -z "$remaining" ]
SEAL_NETWORK_MANAGER
	then
		echo 'SW_BENCH_CHECK nm_build_state fail could not clear and verify persistent NetworkManager state' >&2
		exit 1
	fi
	echo 'SW_BENCH_CHECK nm_build_state pass persistent NetworkManager state is empty'
fi

echo 'SW_BENCH_PHASE finalize end'
