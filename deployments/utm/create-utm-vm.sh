#!/usr/bin/env bash

set -e
# This script creates a Windows 11 ARM64 UTM VM on macOS using the specified configuration.

# Manual argument parsing for portability
arch="arm64"
os="windows11"
instance_name=""
network_mode="${SAILWRIGHT_UTM_NETWORK_MODE:-}"
allow_insecure_credentials=0

while [[ $# -gt 0 ]]; do
	case "$1" in
	--arch)
		if [[ -n "$2" && ("$2" == "amd64" || "$2" == "arm64") ]]; then
			arch="$2"
			shift 2
		else
			echo "Invalid value for --arch: $2. Allowed values are 'amd64' or 'arm64'." >&2
			exit 1
		fi
		;;
	--os)
		if [[ -n "$2" && ("$2" == "windows11") ]]; then
			os="$2"
			shift 2
		elif [[ -n "$2" && ("$2" == "ubuntu-desktop" || "$2" == "ubuntu-server") ]]; then
			os="$2"
			shift 2
		else
			echo "Invalid value for --os: $2. Allowed values are 'windows11', 'ubuntu-desktop', or 'ubuntu-server'." >&2
			exit 1
		fi
		;;
	--name)
		if [[ -z "${2:-}" || ! "$2" =~ ^[a-z0-9]([a-z0-9-]{0,22}[a-z0-9])?$ || "$2" == "default" || "$2" == "all" ]]; then
            echo "Invalid instance name: use 1–24 lowercase letters, digits or internal hyphens; default and all are reserved." >&2
            exit 1
        fi
        instance_name="$2"
		shift 2
		;;
	--network)
		if [[ -z "${2:-}" ]]; then
			echo "Invalid value for --network: empty. Allowed values are 'shared' or 'bridged'." >&2
			exit 1
		fi
		network_mode="$2"
		shift 2
		;;
	--allow-insecure-credentials)
		# Bridged guests keep the image's default credentials. `sailwright create`
		# passes this only after its guest-security guard accepted the risk.
		allow_insecure_credentials=1
		shift
		;;
	--verbose)
		set -x
		shift
		;;
	*)
		echo "Unknown option: $1" >&2
		exit 1
		;;
	esac
done

network_mode_plist=""
if [[ -n "$network_mode" ]]; then
	network_mode_lower=$(printf '%s' "$network_mode" | awk '{gsub(/^[[:space:]]+|[[:space:]]+$/, ""); print tolower($0)}')
	case "$network_mode_lower" in
	"")
		network_mode_plist=""
		;;
	shared)
		network_mode_plist="Shared"
		;;
	bridged)
		network_mode_plist="Bridged"
		;;
	*)
		echo "Invalid UTM network mode: '$network_mode'. Allowed values are 'shared' or 'bridged'." >&2
		exit 1
		;;
	esac
fi

script_dir=$(
	cd "$(dirname "$0")" || exit 1
	pwd
)
project_root=$(
	cd "${script_dir}/../.." || exit 1
	pwd
)

app_data_dir="${DEV_ALCHEMY_APP_DATA_DIR:-$HOME/Library/Application Support/dev-alchemy}"
cache_dir="${DEV_ALCHEMY_CACHE_DIR:-$app_data_dir/cache}"

utm_vm_dir="${SAILWRIGHT_UTM_VM_DIR:-$HOME/Library/Containers/com.utmapp.UTM/Data/Documents}"

qemu_img="$cache_dir/windows11/qemu-windows11-$arch.qcow2"
if [[ "$os" == ubuntu* ]]; then
	qemu_img="$cache_dir/ubuntu/qemu-$os-packer-$arch.qcow2"
fi

vm_name="$os-$arch${instance_name:+-$instance_name}-dev-alchemy"
final_bundle="$utm_vm_dir/$vm_name.utm"

if [ "$os" = "Windows11" ] && [ ! -f "$qemu_img" ]; then
	echo "The required qcow2 image for Windows 11 $arch is missing. Please run the create-qemu-qcow2-disk.sh script first."
	exit 1
elif [[ "$os" == ubuntu* ]] && [ ! -f "$qemu_img" ]; then
	echo "The required qcow2 image for Ubuntu $arch is missing. Please run the packer build for with linux-ubuntu-on-macos.sh first."
	exit 1
fi

# Generate a random MAC address
generate_mac_address() {
	hexchars="0123456789ABCDEF"
	echo "A6:$(for i in {1..5}; do
		echo -n "${hexchars:$((RANDOM % 16)):1}${hexchars:$((RANDOM % 16)):1}"
		[ "$i" -lt 5 ] && echo -n ":"
	done)"
}

mac_address=$(generate_mac_address)
echo "Generated random MAC address: $mac_address"

# Generate a random UUID with the same schema as BBEF1D33-5B60-40A9-B2DF-57E919EEF921
generate_uuid() {
	# Use uuidgen and convert to uppercase
	uuid=$(uuidgen | tr 'a-f' 'A-F')
	echo "$uuid"
}

os_lower=$(echo "$os" | awk '{print tolower($0)}')
os_lower_first_part=$(echo "$os_lower" | cut -d'-' -f1)

# Validate each dictionary before reading its values so duplicate keys cannot
# hide a different Network section or adapter Mode.
render_utm_network() {
	python3 -I - "$1" "$network_mode_plist" "$allow_insecure_credentials" <<'PYTHON'
import sys
import xml.etree.ElementTree as ET

path, override, allow_insecure_credentials = sys.argv[1:]

def dictionary(node):
    result = {}
    if node.tag != "dict" or len(node) % 2:
        raise ValueError("expected a plist dictionary")
    for key, value in zip(node[::2], node[1::2]):
        if key.tag != "key" or len(key) or key.text in result:
            raise ValueError("invalid or duplicate plist key")
        result[key.text] = value
    return result

def network_modes(root):
    if root.tag != "plist" or len(root) != 1:
        raise ValueError("expected one plist root dictionary")
    network = dictionary(root[0]).get("Network")
    if network is None or network.tag != "array" or not len(network):
        raise ValueError("expected a top-level Network array with adapters")
    modes = []
    for adapter in network:
        mode = dictionary(adapter).get("Mode")
        if mode is None or mode.tag != "string" or len(mode):
            raise ValueError("expected one string Mode per adapter")
        modes.append(mode)
    return modes

try:
    plist = ET.parse(path)
    modes = network_modes(plist.getroot())
    if override:
        for mode in modes:
            mode.text = override
        plist.write(path, encoding="utf-8", xml_declaration=True)
        modes = network_modes(ET.parse(path).getroot())
        if any(mode.text != override for mode in modes):
            raise ValueError("rendered adapter Mode differs from requested Mode")
    if any(mode.text not in {"Shared", "Bridged", "Host", "Emulated"} for mode in modes):
        raise ValueError("unrecognized Network adapter Mode")
except (ET.ParseError, OSError, ValueError) as err:
    sys.exit(f"Cannot set UTM network mode: {err}")

if any(mode.text == "Bridged" for mode in modes) and allow_insecure_credentials != "1":
    sys.exit("Refusing to create a Bridged UTM VM with the image's default guest credentials: "
             "use Shared networking, run sailwright create so its guest-security guard applies, "
             "or pass --allow-insecure-credentials to accept the risk.")
PYTHON
}

bundle_dir="$final_bundle"
stage_dir=""
if [ ! -f "$final_bundle/config.plist" ]; then
	if [ -e "$final_bundle" ] || [ -L "$final_bundle" ]; then
		echo "UTM bundle already exists without config.plist: $final_bundle" >&2
		exit 1
	fi
	mkdir -p "$utm_vm_dir"
	stage_dir=$(mktemp -d "$utm_vm_dir/.sailwright-utm.XXXXXXXX")
	trap 'rm -rf -- "$stage_dir"' EXIT
	bundle_dir="$stage_dir/$vm_name.utm"
	mkdir -p "$bundle_dir/Data"
	echo "Creating UTM VM config..."

	QCOW_IMAGE="$os-$arch.qcow2" \
		VM_NAME="$vm_name" \
		MAC_ADDRESS="$mac_address" \
		UUID="$(generate_uuid)" \
		UUID_CD="$(generate_uuid)" \
		UUID_DISK="$(generate_uuid)" \
		envsubst <"$project_root/deployments/utm/$os_lower_first_part-$arch/config.plist" >"$bundle_dir/config.plist"
	render_utm_network "$bundle_dir/config.plist"
else
	mkdir -p "$bundle_dir/Data"
fi

utm_qcow2="$bundle_dir/Data/$os_lower-$arch.qcow2"
if [ ! -f "$utm_qcow2" ]; then
	echo "Copying the qcow2 image to UTM VM directory..."
	# An APFS clone shares the image's blocks with the cache until either file
	# changes, so the multi-GB image needs no extra disk space. Clone to a
	# temporary name so an interrupted copy is never mistaken for a complete one.
	if cp -c "$qemu_img" "$utm_qcow2.clone"; then
		mv "$utm_qcow2.clone" "$utm_qcow2"
		echo "Cloned the qcow2 image (APFS copy-on-write)."
	else
		rm -f "$utm_qcow2.clone"
		echo "APFS clone not possible; falling back to a full copy."
		rsync -av --progress "$qemu_img" "$utm_qcow2"
	fi
else
	echo "The qcow2 image already exists in the UTM VM directory. Skipping copy."
fi
if [ -n "$stage_dir" ]; then
	# Move into the parent by basename and refuse a competing publication.
	mv -n "$bundle_dir" "$utm_vm_dir/"
	if [ -d "$bundle_dir" ]; then
		echo "UTM bundle already exists: $final_bundle" >&2
		exit 1
	fi
fi
echo "$os $arch UTM VM setup is complete. You can now open UTM and start the VM."
