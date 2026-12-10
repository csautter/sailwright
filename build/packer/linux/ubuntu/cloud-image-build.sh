#!/usr/bin/env bash

# Shared by the Linux and macOS Ubuntu QEMU wrappers.
check_cloud_build_options() {
	local output=$1 option
	for option in perf_amd64_disk_interface perf_export_method perf_minimal_source \
		perf_autoinstall_virtual_kernel perf_keep_installer_kernel perf_skip_optional_software; do
		if declare -p "PKR_VAR_$option" >/dev/null 2>&1; then
			echo "PKR_VAR_$option does not apply to --install-source cloudimg." >&2
			return 1
		fi
	done
	if [[ -z "$output" ]]; then
		echo "Direct cloudimg builds require --artifact-output-path outside the managed cache. To publish into the cache, use sailwright build ubuntu --type ${ubuntu_type:-server} --install-source cloudimg." >&2
		return 1
	fi
}

cloud_artifact_workdir=""
cloud_packer_workdir=""

stage_cloud_build() {
	local destination=$1 managed_dir=$2 packer_output=$3
	local artifact_name packer_parent
	if [[ "$destination" == */ || -d "$destination" ]]; then
		echo "Cloud artifact output must be a file path: $destination" >&2
		return 1
	fi
	artifact_name=$(basename -- "$destination") || return 1
	cloud_artifact_parent=$(dirname -- "$destination") || return 1
	mkdir -p -- "$cloud_artifact_parent" "$managed_dir" || return 1
	cloud_artifact_parent=$(cd -- "$cloud_artifact_parent" && pwd -P) || return 1
	if [[ "$cloud_artifact_parent" -ef "$managed_dir" ]]; then
		# The managed filename may be addressed in another case on macOS.
		case "$(printf '%s' "$artifact_name" | LC_ALL=C tr '[:upper:]' '[:lower:]')" in
			qemu-ubuntu-*-packer-amd64.qcow2|qemu-ubuntu-*-packer-arm64.qcow2)
				echo "To publish a managed cloud artifact, use sailwright build ubuntu --type ${ubuntu_type:-server} --install-source cloudimg." >&2
				return 1
				;;
		esac
	fi

	# Keep the disk on the destination filesystem for the final rename. Scope
	# Packer cleanup to a private output directory for this build.
	cloud_artifact_workdir=$(mktemp -d "$cloud_artifact_parent/.cloudimg.XXXXXX") || return 1
	cloud_working_disk="$cloud_artifact_workdir/$artifact_name"
	packer_parent=$(dirname -- "$packer_output") || return 1
	mkdir -p -- "$packer_parent" || return 1
	cloud_packer_workdir=$(mktemp -d "$packer_parent/.cloudimg-packer.XXXXXX") || return 1
}

publish_cloud_build() {
	if [[ ! -s "$cloud_working_disk" ]]; then
		echo 'The completed cloud build did not produce a disk.' >&2
		return 1
	fi
	mv -f -- "$cloud_working_disk" "$cloud_artifact_parent/"
}

cleanup_cloud_build() {
	rm -rf -- ${cloud_artifact_workdir:+"$cloud_artifact_workdir"} ${cloud_packer_workdir:+"$cloud_packer_workdir"}
}
