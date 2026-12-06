#!/usr/bin/env bash

set -euo pipefail

packer_file=$1
ubuntu_type=$2
shift 2

seed_dir="${packer_file%/*}/cloud-init/qemu-$ubuntu_type"
scratch=$(mktemp -d "$seed_dir/.cidata.XXXXXX")
trap 'rm -rf "$scratch"' EXIT

# Encode the console result so decoding preserves every byte, including the
# final newline. The caller passes the same variables used for packer build.
printf '%s\n' 'base64encode(local.user_data)' |
	packer console "$@" "$packer_file" |
	base64 --decode > "$scratch/user-data"
test -s "$scratch/user-data"
cp "$seed_dir/meta-data" "$scratch/meta-data"
(
	cd "$scratch"
	xorriso -as mkisofs -V cidata -o cidata.iso user-data meta-data
)
mv -f "$scratch/cidata.iso" "$seed_dir/cidata.iso"
