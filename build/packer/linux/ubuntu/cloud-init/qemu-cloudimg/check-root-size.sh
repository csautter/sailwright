#!/bin/sh

set -eu

expected_disk_bytes=$1
root_source=$(findmnt -no SOURCE /)
root_disk=$(lsblk -dno PKNAME "$root_source")
disk_bytes=$(lsblk -bdno SIZE "/dev/$root_disk")
partition_bytes=$(lsblk -bdno SIZE "$root_source")
partition_start=$(lsblk -dno START "$root_source")
filesystem_bytes=$(df -B1 --output=size / | awk 'NR == 2 { print $1 }')

for value in "$disk_bytes" "$partition_bytes" "$partition_start" "$filesystem_bytes"; do
	case "$value" in
		''|*[!0-9]*) echo 'Could not read the root disk, partition and file system sizes.'; exit 1 ;;
	esac
done

# lsblk reports START in 512-byte sectors. Noble puts the boot partitions
# before root. Allow 2 MiB at the end for GPT and growpart's alignment/fudge.
available_bytes=$((disk_bytes - partition_start * 512))
detail="disk=$disk_bytes expected_disk=$expected_disk_bytes root_span=$available_bytes partition=$partition_bytes filesystem=$filesystem_bytes"
if [ "$disk_bytes" -ne "$expected_disk_bytes" ]; then
	echo "$detail (disk is not the configured size)"
	exit 1
fi
if [ "$partition_bytes" -lt "$((available_bytes - 2 * 1024 * 1024))" ] || [ "$partition_bytes" -gt "$available_bytes" ]; then
	echo "$detail (root partition does not fill the available span)"
	exit 1
fi
# df excludes ext4 metadata. Compare its capacity with the actual partition.
if [ "$filesystem_bytes" -lt "$((partition_bytes * 90 / 100))" ] || [ "$filesystem_bytes" -gt "$partition_bytes" ]; then
	echo "$detail (root file system does not fill the partition)"
	exit 1
fi
echo "$detail"
