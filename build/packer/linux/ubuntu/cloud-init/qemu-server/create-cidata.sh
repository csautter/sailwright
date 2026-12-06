#!/usr/bin/env bash

set -euo pipefail

packer_file=$1
ubuntu_type=$2
shift 2

seed_dir="${packer_file%/*}/cloud-init/qemu-$ubuntu_type"
scratch=$(mktemp -d "$seed_dir/.cidata.XXXXXX")
trap 'rm -rf "$scratch"' EXIT

output=$seed_dir/cidata.iso
if [[ "$ubuntu_type" == cloudimg ]]; then
	output=${CIDATA_OUTPUT:-$output}
fi

# Encode the console result so decoding preserves every byte, including the
# final newline. The caller passes the same variables used for packer build.
render_args=("$@")
render_local() {
	printf 'base64encode(local.%s)\n' "$1" |
		packer console ${render_args[@]+"${render_args[@]}"} "$packer_file" |
		base64 --decode > "$scratch/$2"
	test -s "$scratch/$2"
}

render_local user_data user-data
files=(user-data meta-data)
if [[ "$ubuntu_type" == cloudimg ]]; then
	files+=(network-config)
fi
# A static seed file is copied; a .pkrtpl seed file is rendered from the local
# of the same name, so meta-data can carry a per-build instance-id.
for name in "${files[@]:1}"; do
	if [ -f "$seed_dir/$name" ]; then
		cp "$seed_dir/$name" "$scratch/$name"
	elif [ -f "$seed_dir/$name.pkrtpl" ]; then
		render_local "${name//-/_}" "$name"
	else
		echo "Missing required NoCloud seed file: $seed_dir/$name" >&2
		exit 1
	fi
done
(
	cd "$scratch"
	xorriso -as mkisofs -V cidata -o cidata.iso "${files[@]}"
)
mv -f "$scratch/cidata.iso" "$output"
