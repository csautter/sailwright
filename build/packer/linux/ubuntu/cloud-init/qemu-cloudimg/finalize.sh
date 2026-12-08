#!/bin/sh

# Finalizes a cloud image build and seals it for a seedless first boot. The Packer
# shell provisioner uploads this script and supplies the build options as SW_*
# variables. Any failed step fails the build.
set -eu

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
	# Leave the live network alone: a live netplan generate would replace the
	# link's systemd-networkd configuration under /run with NetworkManager's
	# and reload systemd and udev while networkd and NetworkManager both run,
	# and the build session lost name resolution that way. netplan's systemd
	# generator renders the configuration on the next boot. Prove the handover
	# now by rendering the persisted netplan files into an empty root: they
	# must give NetworkManager a profile for the e* match and networkd nothing.
	render_root=$(mktemp -d /tmp/sailwright-netplan.XXXXXX)
	# shellcheck disable=SC2016
	if ! sudo -A sh -c 'set -e; cd "$1"; mkdir -p etc lib; cp -a "$2" etc/netplan; if [ -d "$3" ]; then cp -a "$3" lib/netplan; fi; netplan generate --root-dir "$1"' \
		sh "$render_root" /etc/netplan /usr/lib/netplan; then
		echo 'SW_NETWORK_HANDOVER_FAILED netplan could not render the persisted configuration' >&2
		sudo -A rm -rf "$render_root"
		exit 1
	fi
	# shellcheck disable=SC2016
	nm_profiles=$(sudo -A sh -c 'grep -lE "^interface-name=e\*;?\$" "$1"/run/NetworkManager/system-connections/netplan-*.nmconnection 2>/dev/null || true' sh "$render_root" | wc -l | tr -d ' ')
	networkd_files=$(sudo -A find "$render_root/run/systemd/network" -type f 2>/dev/null | wc -l | tr -d ' ')
	if [ "$nm_profiles" -eq 0 ] || [ "$networkd_files" -ne 0 ]; then
		echo "SW_NETWORK_HANDOVER_FAILED rendered NetworkManager profiles for e*: $nm_profiles, networkd files: $networkd_files" >&2
		sudo -A find "$render_root/run" -type f >&2 || true
		sudo -A rm -rf "$render_root"
		exit 1
	fi
	sudo -A rm -rf "$render_root"
else
	# Only writes the backend configuration under /run; nothing is applied, so the
	# live SSH session keeps its systemd-networkd link until shutdown.
	sudo -A netplan generate
fi
printf '%s\n' 'network: {config: disabled}' | sudo -A tee /etc/cloud/cloud.cfg.d/99-sailwright-disable-network-config.cfg >/dev/null

if [ "${SW_UBUNTU_TYPE:-server}" = desktop ]; then
	# Without --now: networkd keeps serving the live SSH session until shutdown.
	# Disabling it also drops systemd-networkd-wait-online from
	# network-online.target, so boot does not wait for an idle networkd.
	sudo -A systemctl enable NetworkManager.service
	sudo -A systemctl disable systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service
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

echo 'SW_BENCH_PHASE finalize end'
