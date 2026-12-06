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
root_source=$(findmnt -no SOURCE /)
root_disk=/dev/$(lsblk -no PKNAME "$root_source" | head -n 1)
disk_bytes=$(lsblk -bdno SIZE "$root_disk")
partition_bytes=$(lsblk -bdno SIZE "$root_source")
filesystem_bytes=$(df -B1 --output=size / | tail -n 1 | tr -d ' ')
echo "Disk $root_disk: disk=$disk_bytes partition=$partition_bytes filesystem=$filesystem_bytes expected_disk=$SW_DISK_SIZE_BYTES"
if [ "$disk_bytes" -ne "$SW_DISK_SIZE_BYTES" ]; then
	echo "The disk is not the configured size." >&2
	exit 1
fi
if [ "$partition_bytes" -lt $((SW_DISK_SIZE_BYTES * 95 / 100)) ]; then
	echo "growpart did not grow the root partition." >&2
	exit 1
fi
if [ "$filesystem_bytes" -lt $((SW_DISK_SIZE_BYTES * 90 / 100)) ]; then
	echo "resize_rootfs did not grow the root file system." >&2
	exit 1
fi

# Persist a portable network configuration; cloud-init will not run again.
dhcp6=true
if [ "${SW_DISABLE_DHCP6:-}" = true ]; then dhcp6=false; fi
printf 'network:\n  version: 2\n  ethernets:\n    default:\n      match:\n        name: "e*"\n      dhcp4: true\n      dhcp6: %s\n' "$dhcp6" > /tmp/90-sailwright-network.yaml
sudo -A install -m 600 /tmp/90-sailwright-network.yaml /etc/netplan/90-sailwright-network.yaml
rm -f /tmp/90-sailwright-network.yaml
sudo -A rm -f /etc/netplan/50-cloud-init.yaml
sudo -A netplan generate
printf '%s\n' 'network: {config: disabled}' | sudo -A tee /etc/cloud/cloud.cfg.d/99-sailwright-disable-network-config.cfg >/dev/null

# Persist password authentication independently of the cloud-init drop-in.
printf '%s\n' 'PasswordAuthentication yes' | sudo -A tee /etc/ssh/sshd_config.d/10-sailwright-password-auth.conf >/dev/null

# Every deployed copy generates its own host keys before ssh accepts connections.
sudo -A tee /etc/systemd/system/sailwright-ssh-host-keys.service >/dev/null <<'UNIT'
[Unit]
Description=Generate missing SSH host keys
Before=ssh.service ssh.socket

[Service]
Type=oneshot
ExecStart=/usr/bin/ssh-keygen -A

[Install]
WantedBy=ssh.service ssh.socket multi-user.target
UNIT
sudo -A systemctl daemon-reload
sudo -A systemctl enable sailwright-ssh-host-keys.service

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
