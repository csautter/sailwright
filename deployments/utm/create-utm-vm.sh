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
if [ "$network_mode_plist" = "Bridged" ] && [ "$allow_insecure_credentials" != 1 ] &&
	[ ! -f "$utm_vm_dir/$vm_name.utm/config.plist" ]; then
	echo "Refusing to create a Bridged UTM VM with the image's default guest credentials: use Shared networking, run \`sailwright create\` so its guest-security guard applies, or pass --allow-insecure-credentials to accept the risk." >&2
	exit 1
fi
mkdir -p "$utm_vm_dir/$vm_name.utm/Data"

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

# utm_network_mode_awk rewrites (check=0) or verifies (check=1) the Mode of
# every adapter in the top-level Network array. It scans the whole document by
# tags, so whitespace and line breaks between elements do not matter. It exits
# non-zero unless every adapter has exactly one string Mode (equal to the mode
# when verifying), so a template it cannot interpret is refused.
utm_network_mode_awk() {
	awk -v mode="$1" -v check="$2" '
		{ doc = doc $0 "\n" }
		END {
			rest = doc; out = ""; depth = 0; net_depth = -1; bad = 0
			in_key = 0; key_text = ""; pending_key = ""; pending_depth = -1
			adapters = 0; adapter_modes = 0; in_mode = 0; mode_text = ""
			while (match(rest, /<[^>]*>/)) {
				text = substr(rest, 1, RSTART - 1)
				tag = substr(rest, RSTART, RLENGTH)
				rest = substr(rest, RSTART + RLENGTH)
				if (in_key) { key_text = key_text text }
				if (in_mode) {
					if (tag != "</string>") { bad = 1; mode_text = mode_text text tag; continue }
					mode_text = mode_text text
					if (check && mode_text != mode) { bad = 1 }
					out = out mode tag
					in_mode = 0; depth--
					continue
				}
				out = out text
				if (tag ~ /^<[?!]/) { out = out tag; continue }
				if (tag ~ /^<\//) {
					if (tag == "</key>" && in_key) {
						in_key = 0; pending_key = key_text; pending_depth = depth
					}
					if (net_depth > 0 && depth == net_depth + 1 && tag == "</dict>") {
						if (adapter_modes != 1) { bad = 1 }
					}
					if (depth == net_depth) { net_depth = -2 }
					depth--
					out = out tag
					continue
				}
				self_closing = (tag ~ /\/>$/)
				name = tag; sub(/^</, "", name); sub(/[[:space:]\/>].*$/, "", name)
				element_depth = depth + 1
				is_value = (pending_key != "" && element_depth == pending_depth && name != "key")
				if (is_value && pending_key == "Network" && pending_depth == 3 && net_depth == -1) {
					if (name == "array" && !self_closing) { net_depth = element_depth } else { bad = 1 }
				}
				if (net_depth > 0 && element_depth == net_depth + 1) {
					if (name == "dict" && !self_closing) { adapters++; adapter_modes = 0 } else { bad = 1 }
				}
				if (is_value && pending_key == "Mode" && net_depth > 0 && pending_depth == net_depth + 2) {
					adapter_modes++
					if (name == "string" && !self_closing) {
						out = out tag; depth++; in_mode = 1; mode_text = ""
						pending_key = ""
						continue
					}
					if (name == "string" && !check) { tag = "<string>" mode "</string>" } else { bad = 1 }
				}
				if (is_value) { pending_key = "" }
				if (name == "key" && !self_closing) { in_key = 1; key_text = "" }
				if (!self_closing) { depth++ }
				out = out tag
			}
			out = out rest
			if (bad || in_mode || net_depth != -2 || adapters == 0) { exit 1 }
			if (!check) { printf "%s", out }
		}
	'
}

apply_utm_network_mode() {
	utm_network_mode_awk "$1" 0
}

verify_utm_network_mode() {
	utm_network_mode_awk "$1" 1
}

if [ ! -f "$utm_vm_dir/$vm_name.utm/config.plist" ]; then
	echo "Creating UTM VM config..."

	config_tmp="$utm_vm_dir/$vm_name.utm/config.plist.tmp"
	QCOW_IMAGE="$os-$arch.qcow2" \
		VM_NAME="$vm_name" \
		MAC_ADDRESS="$mac_address" \
		UUID="$(generate_uuid)" \
		UUID_CD="$(generate_uuid)" \
		UUID_DISK="$(generate_uuid)" \
		envsubst <"$project_root/deployments/utm/$os_lower_first_part-$arch/config.plist" >"$config_tmp"

	if [ -n "$network_mode_plist" ]; then
		rendered_tmp="$config_tmp.rendered"
		if ! apply_utm_network_mode "$network_mode_plist" <"$config_tmp" >"$rendered_tmp" ||
			! verify_utm_network_mode "$network_mode_plist" <"$rendered_tmp"; then
			rm -f "$config_tmp" "$rendered_tmp"
			echo "Cannot set UTM network mode $network_mode_plist: the config.plist template has no recognizable Network adapter Mode." >&2
			exit 1
		fi
		rm -f "$config_tmp"
		mv "$rendered_tmp" "$utm_vm_dir/$vm_name.utm/config.plist"
	else
		mv "$config_tmp" "$utm_vm_dir/$vm_name.utm/config.plist"
	fi
fi

utm_qcow2="$utm_vm_dir/$vm_name.utm/Data/$os_lower-$arch.qcow2"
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
echo "$os $arch UTM VM setup is complete. You can now open UTM and start the VM."
