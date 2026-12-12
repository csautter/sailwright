# Ubuntu Server 24.04 built from the pinned Ubuntu cloud image (install_source=cloudimg).
# The installer build stays in linux-ubuntu-qemu.pkr.hcl; see docs/adr/0010-ubuntu-cloud-image-install-source.md.

packer {
  required_plugins {
    qemu = {
      version = ">= 1.1.8"
      source  = "github.com/hashicorp/qemu"
    }
  }
}

variable "host_arch" {
  type        = string
  description = "Normalized host architecture: amd64 or arm64."
  validation {
    condition     = var.host_arch == "amd64" || var.host_arch == "arm64"
    error_message = "The variable host_arch must be either 'amd64' or 'arm64'."
  }
}

variable "host_os" {
  type        = string
  description = "Normalized host OS: linux or darwin."
  validation {
    condition     = var.host_os == "linux" || var.host_os == "darwin"
    error_message = "The variable host_os must be either 'linux' or 'darwin'."
  }
}

variable "arch" {
  type        = string
  default     = "amd64"
  description = "Target architecture: amd64 or arm64."
  validation {
    condition     = var.arch == "amd64" || var.arch == "arm64"
    error_message = "The variable arch must be either 'amd64' or 'arm64'."
  }
}

variable "headless" {
  type    = bool
  default = false
}

variable "vnc_port" {
  type    = number
  default = 5901
}

variable "iso_url" {
  type        = string
  description = "Path of the verified cloud image in the cache. The build never writes it: the wrappers convert it to artifact_output_path."
}

variable "iso_checksum" {
  type        = string
  description = "sha256:<pin> of iso_url. The wrappers pass the pinned checksum; there is no default."
}

variable "use_hardware_acceleration" {
  type        = bool
  default     = true
  description = "Whether to use hardware acceleration when the host can support it."
}

variable "is_ci" {
  type    = bool
  default = env("CI") == "true"
}

variable "ubuntu_type" {
  type        = string
  default     = "server"
  description = "The Ubuntu type to build from the cloud image: server or desktop."
  validation {
    condition     = contains(["server", "desktop"], var.ubuntu_type)
    error_message = "The ubuntu_type must be server or desktop."
  }
}

variable "cpus" {
  type    = number
  default = 4
}

variable "memory" {
  type        = number
  default     = 4096
  description = "Memory in MB to allocate to the VM"
}

variable "cache_dir" {
  type        = string
  default     = env("DEV_ALCHEMY_CACHE_DIR")
  description = "Managed cache directory outside the repository."
  validation {
    condition     = var.cache_dir != ""
    error_message = "The cache_dir variable must be set, typically via DEV_ALCHEMY_CACHE_DIR."
  }
}

variable "build_output_dir" {
  type        = string
  default     = ""
  description = "Optional short-lived Packer output directory."
}

variable "qmp_socket_path" {
  type        = string
  default     = ""
  description = "Optional QMP socket path. UNIX socket paths are limited to 104 bytes on macOS and 108 on Linux, so the build scripts keep it short instead of using the output directory."
}

variable "artifact_output_path" {
  type        = string
  description = "Private working QCOW2 path. The wrappers create it from the cloud image before the build, and the VM boots from it."
}

variable "arm64_machine" {
  type        = string
  default     = ""
  description = "QEMU -machine value for ARM64 guests. sailwright build sets it through PKR_VAR_arm64_machine from the machines the installed QEMU supports. Empty uses virt-10.0 on macOS and virt elsewhere."
}

# VM performance switches. Every default reproduces the argv of the template
# before these switches existed (golden fixtures in pkg/build/testdata/qemu-argv).
# Set them through PKR_VAR_perf_*; README.md lists the values.

variable "perf_amd64_disk_interface" {
  type        = string
  default     = "ide"
  description = "Installer only. The cloud image disk is always attached as virtio-blk."
  validation {
    condition     = var.perf_amd64_disk_interface == "ide"
    error_message = "The variable perf_amd64_disk_interface does not apply to the cloud image install source."
  }
}

variable "perf_disk_cache" {
  type        = string
  default     = ""
  description = "Disk cache mode. Empty adds no cache= option."
  validation {
    condition     = contains(["", "writeback", "writethrough", "none", "unsafe", "directsync"], var.perf_disk_cache)
    error_message = "The variable perf_disk_cache must be empty, 'writeback', 'writethrough', 'none', 'unsafe' or 'directsync'."
  }
}

variable "perf_disk_discard" {
  type        = string
  default     = ""
  description = "Disk discard mode. Empty means unmap on both architectures."
  validation {
    condition     = contains(["", "unmap", "ignore"], var.perf_disk_discard)
    error_message = "The variable perf_disk_discard must be empty, 'unmap' or 'ignore'."
  }
}

variable "perf_disk_detect_zeroes" {
  type        = string
  default     = ""
  description = "Disk detect-zeroes mode. Empty means unmap when the effective discard is unmap and on otherwise. unmap needs discard unmap."
  validation {
    condition     = contains(["", "off", "on", "unmap"], var.perf_disk_detect_zeroes)
    error_message = "The variable perf_disk_detect_zeroes must be empty, 'off', 'on' or 'unmap'."
  }
}

variable "perf_fstrim" {
  type        = bool
  default     = false
  description = "Run fstrim in the guest after provisioning with a 10-minute timeout. Requires discard=unmap on the artifact disk."
}

variable "perf_disk_aio" {
  type        = string
  default     = ""
  description = "Disk aio mode. Empty adds no aio= option. native and io_uring are Linux-only; native needs perf_disk_cache none or directsync."
  validation {
    condition     = contains(["", "threads", "native", "io_uring"], var.perf_disk_aio)
    error_message = "The variable perf_disk_aio must be empty, 'threads', 'native' or 'io_uring'."
  }
}

variable "perf_amd64_net_device" {
  type        = string
  default     = "e1000"
  description = "amd64 network device model."
  validation {
    condition     = contains(["e1000", "virtio-net", "virtio-net-pci"], var.perf_amd64_net_device)
    error_message = "The variable perf_amd64_net_device must be 'e1000', 'virtio-net' or 'virtio-net-pci'."
  }
}

variable "perf_amd64_tcg_cpu_model" {
  type        = string
  default     = "Skylake-Client"
  description = "amd64 CPU model under TCG. KVM keeps host."
  validation {
    condition     = var.perf_amd64_tcg_cpu_model != ""
    error_message = "The variable perf_amd64_tcg_cpu_model must not be empty."
  }
}

variable "perf_arm64_tcg_cpu_model" {
  type        = string
  default     = "max,sve=off,sme=off,pauth-impdef=on"
  description = "arm64 CPU model under TCG. KVM and HVF keep host."
  validation {
    condition     = var.perf_arm64_tcg_cpu_model != ""
    error_message = "The variable perf_arm64_tcg_cpu_model must not be empty."
  }
}

variable "perf_tcg_thread" {
  type        = string
  default     = "multi"
  description = "TCG thread mode under software emulation."
  validation {
    condition     = contains(["multi", "single"], var.perf_tcg_thread)
    error_message = "The variable perf_tcg_thread must be 'multi' or 'single'."
  }
}

variable "perf_tcg_tb_size" {
  type        = number
  default     = 0
  description = "TCG translation block cache size in MiB. 0 keeps 1024 (512 for arm64 on macOS CI)."
  validation {
    condition     = var.perf_tcg_tb_size >= 0 && floor(var.perf_tcg_tb_size) == var.perf_tcg_tb_size
    error_message = "The variable perf_tcg_tb_size must be a non-negative whole number."
  }
}

variable "perf_tcg_cpus" {
  type        = number
  default     = 0
  description = "vCPU count under TCG. 0 uses cpus. KVM and HVF always use cpus."
  validation {
    condition     = var.perf_tcg_cpus >= 0 && floor(var.perf_tcg_cpus) == var.perf_tcg_cpus
    error_message = "The variable perf_tcg_cpus must be a non-negative whole number."
  }
}

variable "perf_arm64_machine_options" {
  type        = string
  default     = ""
  description = "Options appended to the effective arm64 -machine value, each starting with a comma, e.g. ,gic-version=3."
  validation {
    condition     = can(regex("^(,[^,]+)*$", var.perf_arm64_machine_options))
    error_message = "The variable perf_arm64_machine_options must be empty or a list of options that each start with a comma."
  }
}

variable "perf_arm64_efi_code" {
  type        = string
  default     = ""
  description = "arm64 UEFI code firmware. Empty uses the AAVMF no-secboot code in cache_dir."
}

variable "perf_arm64_efi_vars" {
  type        = string
  default     = ""
  description = "arm64 UEFI vars template. Empty uses the AAVMF vars in cache_dir."
}

variable "perf_export_method" {
  type        = string
  default     = "cp"
  description = "Installer only. The cloud image disk is written in place, so there is no export step."
  validation {
    condition     = var.perf_export_method == "cp"
    error_message = "The variable perf_export_method does not apply to the cloud image install source."
  }
}

variable "perf_minimal_source" {
  type        = bool
  default     = false
  description = "Installer only. The cloud image has no Subiquity install source."
  validation {
    condition     = var.perf_minimal_source == false
    error_message = "The variable perf_minimal_source does not apply to the cloud image install source."
  }
}

variable "perf_autoinstall_virtual_kernel" {
  type        = bool
  default     = false
  description = "Installer only. The cloud image keeps its kernel set; provisioning installs linux-virtual."
  validation {
    condition     = var.perf_autoinstall_virtual_kernel == false
    error_message = "The variable perf_autoinstall_virtual_kernel does not apply to the cloud image install source."
  }
}

variable "perf_keep_installer_kernel" {
  type        = bool
  default     = false
  description = "Installer only. Cloud image provisioning always installs linux-virtual."
  validation {
    condition     = var.perf_keep_installer_kernel == false
    error_message = "The variable perf_keep_installer_kernel does not apply to the cloud image install source."
  }
}

variable "perf_skip_optional_software" {
  type        = bool
  default     = false
  description = "Installer only. The cloud image has no Subiquity software selection."
  validation {
    condition     = var.perf_skip_optional_software == false
    error_message = "The variable perf_skip_optional_software does not apply to the cloud image install source."
  }
}

variable "perf_disable_dhcp6" {
  type        = bool
  default     = false
  description = "Disable DHCPv6 in the installed netplan configuration."
}

variable "perf_mask_apt_timers" {
  type        = bool
  default     = false
  description = "Temporarily mask automatic apt updates during provisioning."
}

variable "perf_unsafe_dpkg_io" {
  type        = bool
  default     = false
  description = "Temporarily skip dpkg fsyncs and man-db trigger updates during provisioning."
}

variable "perf_batch_apt" {
  type        = bool
  default     = false
  description = "Install base and any desktop packages in one apt transaction without recommends or translation downloads."
}

variable "perf_cloudimg_upgrade" {
  type        = string
  default     = "batch"
  description = "Post-install upgrade mode. batch (default) applies all pending security and other updates in one apt-get full-upgrade, unattended applies only security updates, and off leaves pending security fixes unapplied."
  validation {
    condition     = contains(["unattended", "batch", "off"], var.perf_cloudimg_upgrade)
    error_message = "The variable perf_cloudimg_upgrade must be 'unattended', 'batch' or 'off'."
  }
}

variable "perf_apt_proxy" {
  type        = string
  default     = ""
  description = "Temporary HTTP proxy URL for apt during Ubuntu installation and provisioning. Empty leaves apt unproxied."
  validation {
    condition     = can(regex("^$|^http://[^[:space:][:cntrl:]'\"\\\\]+$", var.perf_apt_proxy))
    error_message = "The variable perf_apt_proxy must be empty or an http:// URL without whitespace, quotes or backslashes."
  }
}

variable "perf_initramfs_lz4" {
  type        = bool
  default     = false
  description = "Use lz4 for initramfs archives generated during provisioning."
}

variable "perf_validate" {
  type        = bool
  default     = false
  description = "Run guest validity checks at the end of provisioning."
}

variable "perf_validate_strict" {
  type        = bool
  default     = false
  description = "Fail the build if an enabled guest validity check fails."
}

variable "oci_guest_report" {
  type        = string
  default     = "/dev/null"
  description = "CI-only local path for the identity report downloaded after strict guest validation."
}

variable "cidata_iso_path" {
  type        = string
  default     = ""
  description = "NoCloud CIDATA ISO with user-data, meta-data and network-config, built by create-cidata.sh. The wrappers keep it outside the artifact."
  validation {
    condition     = var.cidata_iso_path != ""
    error_message = "The variable cidata_iso_path must name the CIDATA ISO built by cloud-init/qemu-server/create-cidata.sh."
  }
}

variable "cloud_disk_size_gib" {
  type        = number
  default     = 64
  description = "Size in GiB of the staged disk. The wrappers resize the converted cloud image to it, and finalize verifies the disk, root partition and file system."
  validation {
    condition     = var.cloud_disk_size_gib >= 4 && floor(var.cloud_disk_size_gib) == var.cloud_disk_size_gib
    error_message = "The variable cloud_disk_size_gib must be a whole number of at least 4."
  }
}

locals {
  cache_directory = var.cache_dir
  host_is_linux   = var.host_os == "linux"
  host_is_darwin  = var.host_os == "darwin"
  host_same_arch  = var.host_arch == var.arch

  # Guest provisioning commands run with a fixed locale so build logs are
  # reproducible. Packer exports these after the login environment, which
  # overrides the PAM-provided locale (the seed configures de_DE.UTF-8), and
  # sudo keeps LANG, LANGUAGE and LC_* by default. The image's own locale is
  # not touched.
  provisioner_locale_env = ["LANG=C.UTF-8", "LC_ALL=C.UTF-8", "LANGUAGE="]

  tcg_cpus = var.perf_tcg_cpus > 0 ? var.perf_tcg_cpus : var.cpus

  amd64_can_use_native_acceleration = local.host_is_linux && local.host_same_arch && var.use_hardware_acceleration
  amd64_tcg_tb_size                 = var.perf_tcg_tb_size > 0 ? var.perf_tcg_tb_size : 1024
  amd64_accel                       = local.amd64_can_use_native_acceleration ? "kvm" : "tcg,thread=${var.perf_tcg_thread},tb-size=${local.amd64_tcg_tb_size}"
  amd64_cpu_model                   = local.amd64_can_use_native_acceleration ? "host" : var.perf_amd64_tcg_cpu_model
  amd64_cpus                        = local.amd64_can_use_native_acceleration ? var.cpus : local.tcg_cpus

  arm64_can_use_linux_acceleration  = local.host_is_linux && local.host_same_arch && var.use_hardware_acceleration
  arm64_can_use_darwin_acceleration = local.host_is_darwin && local.host_same_arch && var.use_hardware_acceleration && !var.is_ci
  arm64_can_use_native_acceleration = local.arm64_can_use_linux_acceleration || local.arm64_can_use_darwin_acceleration
  arm64_native_accel                = local.host_is_darwin ? "hvf" : "kvm"
  arm64_default_tcg_tb_size         = local.host_is_darwin && var.is_ci ? 512 : 1024
  arm64_tcg_tb_size                 = var.perf_tcg_tb_size > 0 ? var.perf_tcg_tb_size : local.arm64_default_tcg_tb_size
  arm64_software_accel              = "tcg,thread=${var.perf_tcg_thread},tb-size=${local.arm64_tcg_tb_size}"
  arm64_efi_code                    = var.perf_arm64_efi_code != "" ? var.perf_arm64_efi_code : "${local.cache_directory}/qemu-uefi/usr/share/AAVMF/AAVMF_CODE.no-secboot.fd"
  arm64_efi_vars                    = var.perf_arm64_efi_vars != "" ? var.perf_arm64_efi_vars : "${local.cache_directory}/qemu-uefi/usr/share/AAVMF/AAVMF_VARS.fd"

  arm64_accel     = local.arm64_can_use_native_acceleration ? local.arm64_native_accel : local.arm64_software_accel
  arm64_cpu_model = local.arm64_can_use_native_acceleration ? "host" : var.perf_arm64_tcg_cpu_model
  arm64_cpus      = local.arm64_can_use_native_acceleration ? var.cpus : local.tcg_cpus
  # Same machine selection as linux-ubuntu-qemu.pkr.hcl.
  arm64_machine_default = local.host_is_darwin ? "virt-10.0,highmem=on" : "virt,highmem=on"
  arm64_machine         = var.arm64_machine != "" ? var.arm64_machine : local.arm64_machine_default
  arm64_qemu_machine    = "${local.arm64_machine}${var.perf_arm64_machine_options}"
  qemu_display          = local.host_is_darwin && !var.headless ? "cocoa" : "none"

  # Both architectures attach the staged disk through qemuargs as virtio-blk, so
  # the disk switches use the arm64 defaults of the installer template on both.
  disk_discard       = var.perf_disk_discard != "" ? var.perf_disk_discard : "unmap"
  disk_detect_zeroes = var.perf_disk_detect_zeroes != "" ? var.perf_disk_detect_zeroes : (local.disk_discard == "unmap" ? "unmap" : "on")
  disk_option_errors = compact([
    local.disk_detect_zeroes == "unmap" && local.disk_discard != "unmap" ? "perf_disk_detect_zeroes=unmap needs perf_disk_discard=unmap (effective discard is ${local.disk_discard})" : "",
    var.perf_fstrim && local.disk_discard != "unmap" ? "perf_fstrim=true needs perf_disk_discard=unmap (effective discard on ${var.arch} is ${local.disk_discard})" : "",
    var.perf_disk_aio == "native" && !contains(["none", "directsync"], var.perf_disk_cache) ? "perf_disk_aio=native needs perf_disk_cache=none or perf_disk_cache=directsync" : "",
    contains(["native", "io_uring"], var.perf_disk_aio) && !local.host_is_linux ? "perf_disk_aio=${var.perf_disk_aio} is Linux-only; use threads or leave it empty on ${var.host_os}" : "",
  ])
  disk_option_check = length(local.disk_option_errors) == 0 ? "" : file("Incompatible disk switches: ${join("; ", local.disk_option_errors)}")
  disk_options = join("", [
    ",discard=${local.disk_discard}",
    ",detect-zeroes=${local.disk_detect_zeroes}",
    var.perf_disk_cache != "" ? ",cache=${var.perf_disk_cache}" : "",
    var.perf_disk_aio != "" ? ",aio=${var.perf_disk_aio}" : "",
    local.disk_option_check,
  ])

  ubuntu_qcow2    = var.artifact_output_path
  disk_size_bytes = var.cloud_disk_size_gib * 1024 * 1024 * 1024

  # QEMU splits -drive options at commas; ",," keeps a comma in a file name.
  disk_drives = [
    ["-device", "virtio-blk-pci,drive=disk,serial=deadbeef,bootindex=0"],
    ["-drive", "if=none,media=disk,id=disk,format=qcow2,file.filename=${replace(local.ubuntu_qcow2, ",", ",,")}${local.disk_options}"],
    ["-drive", "if=none,id=cidata,format=raw,file=${replace(var.cidata_iso_path, ",", ",,")},readonly=true"],
    ["-device", "virtio-blk-pci,drive=cidata"],
  ]

  # Explicit -drive arguments replace every drive of the QEMU plugin, including
  # its copy of iso_url: the VM sees only the staged disk and the CIDATA seed.
  qemu_args = {
    "amd64" = concat([
      ["-netdev", "user,id=user.0,hostfwd=tcp:127.0.0.1:{{ .SSHHostPort }}-:22"],
      ["-machine", "q35,vmport=off,i8042=off,hpet=off"],
      ["-accel", local.amd64_accel],
      ["-smp", "cpus=${local.amd64_cpus},cores=${local.amd64_cpus},sockets=1,threads=1"],
      ["-global", "PIIX4_PM.disable_s3=1"],
      ["-global", "ICH-LPC.disable_s3=1"],
      ["-device", "qemu-xhci"],
      ["-device", "usb-kbd"],
      ["-device", "usb-tablet"],
      ["-device", "usb-mouse"],
    ], local.disk_drives)
    "arm64" = concat([
      ["-accel", local.arm64_accel],
      ["-netdev", "user,id=user.0,hostfwd=tcp:127.0.0.1:{{ .SSHHostPort }}-:22"],
      ["-machine", local.arm64_qemu_machine],
      ["-cpu", local.arm64_cpu_model],
      ["-drive", "file=${replace(local.arm64_efi_code, ",", ",,")},if=pflash,unit=0,format=raw,readonly=on"],
      ["-drive", "file={{ .OutputDir }}/efivars.fd,if=pflash,unit=1,format=raw"],
      ["-device", "ramfb"],
      ["-smp", "cpus=${local.arm64_cpus},cores=${local.arm64_cpus},sockets=1,threads=1"],
      ["-device", "qemu-xhci"],
      ["-device", "usb-kbd"],
      ["-device", "usb-tablet"],
      ["-device", "usb-mouse"],
    ], local.disk_drives)
  }

  # The seed files. create-cidata.sh renders each local into the CIDATA ISO; the
  # instance-id is new for every rendering, so each build is a first boot.
  user_data = templatefile("cloud-init/qemu-cloudimg/user-data.pkrtpl", {
    apt_proxy = var.perf_apt_proxy
  })
  meta_data = templatefile("cloud-init/qemu-cloudimg/meta-data.pkrtpl", {
    instance_id = "sailwright-cloudimg-${uuidv4()}"
    hostname    = "ubuntu-${var.ubuntu_type}"
  })
  network_config = templatefile("cloud-init/qemu-cloudimg/network-config.pkrtpl", {
    disable_dhcp6 = var.perf_disable_dhcp6
  })

  # Same explicit package list as the installer template, without Hyper-V
  # guest tools.
  base_packages = compact(concat(
    ["openssh-server", "linux-virtual", "linux-tools-virtual"],
    ["net-tools", "qemu-guest-agent", "spice-vdagent"],
    ["linux-tools-generic"],
    var.perf_initramfs_lz4 ? ["lz4"] : []
  ))

  # Keep in step with desktop_packages in linux-ubuntu-qemu.pkr.hcl, the
  # installer template; a Go test compares both lists.
  desktop = var.ubuntu_type == "desktop"
  desktop_packages = compact(concat(
    ["ubuntu-desktop-minimal", "gdm3", "network-manager"],
    var.arch == "amd64" ? ["xserver-xorg-video-qxl"] : []
  ))
  # With perf_batch_apt a desktop installs the base and desktop packages in one
  # transaction in the apt_desktop provisioner, after the upgrade.
  combined_desktop = var.perf_batch_apt && local.desktop

  qemu_source = {
    qemu_binary       = var.arch == "amd64" ? "qemu-system-x86_64" : "qemu-system-aarch64"
    vm_name           = "linux-ubuntu-${var.ubuntu_type}-cloudimg-packer-${var.arch}"
    headless          = var.headless
    output_directory  = var.build_output_dir != "" ? var.build_output_dir : "${local.cache_directory}/ubuntu/qemu-out-ubuntu-${var.ubuntu_type}-cloudimg-${var.arch}"
    qmp_socket_path   = var.qmp_socket_path
    iso_url           = var.iso_url
    iso_checksum      = var.iso_checksum
    disk_image        = true
    use_backing_file  = true
    skip_resize_disk  = true
    memory            = var.memory
    cpu_model         = var.arch == "amd64" ? local.amd64_cpu_model : local.arm64_cpu_model
    format            = "qcow2"
    display           = local.qemu_display
    net_device        = var.arch == "amd64" ? var.perf_amd64_net_device : "virtio-net-pci"
    efi_boot          = var.arch == "arm64"
    efi_firmware_code = var.arch == "arm64" ? local.arm64_efi_code : ""
    efi_firmware_vars = var.arch == "arm64" ? local.arm64_efi_vars : ""
    efi_drop_efivars  = var.arch == "arm64"
    vnc_bind_address  = "127.0.0.1"
    vnc_port_min      = var.vnc_port
    vnc_port_max      = var.vnc_port
    vnc_use_password  = true
  }

  apt_units        = "apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service"
  dpkg_io_config   = "/etc/dpkg/dpkg.cfg.d/99-sailwright-build-io"
  initramfs_config = "/etc/initramfs-tools/conf.d/zz-sailwright-build-compress"
  restore_build    = var.perf_mask_apt_timers || var.perf_unsafe_dpkg_io || var.perf_initramfs_lz4
  apt_options = join("", [
    var.perf_batch_apt ? " -o Acquire::Languages=none" : "",
    var.perf_apt_proxy != "" ? " -o 'Acquire::http::Proxy=${var.perf_apt_proxy}'" : "",
  ])

  # cloud-init must finish with exit 0; anything else (errors or a degraded
  # result) fails the build after logging the details.
  cloudinit_commands = concat([
    "echo 'SW_BENCH_PHASE cloudinit start'",
    "printf '#!/bin/sh\necho '\"'\"'P@ssw0rd!'\"'\"'\n' > /tmp/askpass.sh && chmod +x /tmp/askpass.sh",
    "echo 'Waiting for cloud-init to finish...'",
    "cloud_init_rc=0; sudo -A cloud-init status --wait >/dev/null || cloud_init_rc=$?; echo \"$cloud_init_rc\" > /tmp/sailwright-cloud-init-status",
    "if [ \"$cloud_init_rc\" -ne 0 ]; then echo \"cloud-init finished with exit code $cloud_init_rc\" >&2; sudo -A cloud-init status --long || true; sudo -A tail -n 60 /var/log/cloud-init.log /var/log/cloud-init-output.log || true; exit 1; fi",
    ], var.perf_mask_apt_timers ? [
    # Stop the timers before masking: the mask reloads systemd, and a running
    # timer whose service is now masked fails ("Unit to trigger vanished").
    "sudo -A systemctl stop apt-daily.timer apt-daily-upgrade.timer",
    "sudo -A systemctl mask --runtime ${local.apt_units}",
    # Let any automatic apt transaction that already started complete. Log the
    # unit states when waiting starts and then at most every 30 seconds.
    trimspace(<<-WAIT
    apt_logged=0
    while systemctl is-active --quiet apt-daily.service apt-daily-upgrade.service; do
      apt_now=$(date +%s)
      if [ $((apt_now - apt_logged)) -ge 30 ]; then
        echo "Waiting for apt-daily jobs to finish: apt-daily.service=$(systemctl is-active apt-daily.service) apt-daily-upgrade.service=$(systemctl is-active apt-daily-upgrade.service)"
        apt_logged=$apt_now
      fi
      sleep 2
    done
    WAIT
    ),
    ] : [], var.perf_unsafe_dpkg_io ? [
    "printf '%s\n' 'force-unsafe-io' | sudo -A tee ${local.dpkg_io_config} >/dev/null",
    "printf '%s\n' 'man-db man-db/auto-update boolean false' | sudo -A debconf-set-selections",
    "sudo -A rm -f /var/lib/man-db/auto-update",
    ] : [], var.perf_initramfs_lz4 ? [
    "printf '%s\n' 'COMPRESS=lz4' | sudo -A tee ${local.initramfs_config} >/dev/null",
  ] : [], ["echo 'SW_BENCH_PHASE cloudinit end'"])

  # With perf_apt_proxy the cloud-init apt proxy drop-in routes
  # unattended-upgrade through the proxy too.
  apt_upgrade_commands = var.perf_cloudimg_upgrade == "unattended" ? [
    "echo 'SW_BENCH_CLOUDIMG_UPGRADE unattended'",
    "echo 'Installing security updates...'",
    "sudo -A env NEEDRESTART_SUSPEND=1 unattended-upgrade --verbose",
    ] : var.perf_cloudimg_upgrade == "batch" ? [
    "echo 'SW_BENCH_CLOUDIMG_UPGRADE batch'",
    # The apt-daily oneshot units can be busy in the activating state.
    trimspace(<<-WAIT
    apt_logged=0
    while :; do
      apt_states=$(systemctl show --property=ActiveState --value apt-daily.service apt-daily-upgrade.service) || exit 1
      printf '%s\n' "$apt_states" | grep -Eq '^(active|activating|deactivating|reloading)$' || break
      # Log the unit states when waiting starts and then at most every 30 seconds.
      apt_now=$(date +%s)
      if [ $((apt_now - apt_logged)) -ge 30 ]; then
        echo "Waiting for apt-daily jobs to finish: apt-daily.service=$(systemctl is-active apt-daily.service) apt-daily-upgrade.service=$(systemctl is-active apt-daily-upgrade.service)"
        apt_logged=$apt_now
      fi
      sleep 2
    done
    WAIT
    ),
    # full-upgrade (dist-upgrade) can install or remove dependencies, so it
    # can pick up new kernel ABIs that apt-get upgrade would hold back.
    # Include phased updates to keep package selection consistent across
    # builds, since APT phases updates using each build's random machine-id.
    "sudo -A env NEEDRESTART_SUSPEND=1 DEBIAN_FRONTEND=noninteractive apt-get${local.apt_options} full-upgrade -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=600 -o APT::Get::Always-Include-Phased-Updates=true",
    # Remove packages the upgrade made unneeded, as unattended-upgrade does.
    "sudo -A env NEEDRESTART_SUSPEND=1 DEBIAN_FRONTEND=noninteractive apt-get${local.apt_options} autoremove --purge -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=600",
  ] : ["echo 'SW_BENCH_CLOUDIMG_UPGRADE off'"]

  apt_base_commands = concat([
    "echo 'SW_BENCH_PHASE apt_base start'",
    "echo 'Updating package lists...'",
    "sudo -A apt-get${local.apt_options} update -q --error-on=any",
    ], local.combined_desktop ? [] : [
    "echo 'Installing base packages...'",
    "sudo -A env NEEDRESTART_SUSPEND=1 apt-get${local.apt_options} install -y${var.perf_batch_apt ? " --no-install-recommends" : ""} ${join(" ", local.base_packages)}",
  ], local.apt_upgrade_commands, ["echo 'SW_BENCH_PHASE apt_base end'"])

  # Runs for desktops only, after apt_base has upgraded the image, so the
  # desktop packages install at their current versions.
  apt_desktop_commands = [
    "echo 'SW_BENCH_PHASE apt_desktop start'",
    "echo 'Installing desktop environment and graphics integration packages without recommended packages...'",
    "sudo -A env NEEDRESTART_SUSPEND=1 apt-get${local.apt_options} install -y --no-install-recommends ${join(" ", local.combined_desktop ? concat(local.base_packages, local.desktop_packages) : local.desktop_packages)}",
    "echo 'SW_BENCH_PHASE apt_desktop end'",
  ]

  finalize_environment = concat([
    "SUDO_ASKPASS=/tmp/askpass.sh",
    "SW_APT_PROXY=${var.perf_apt_proxy != ""}",
    "SW_MASK_APT_TIMERS=${var.perf_mask_apt_timers}",
    "SW_APT_UNITS=${local.apt_units}",
    "SW_UNSAFE_DPKG_IO=${var.perf_unsafe_dpkg_io}",
    "SW_DPKG_IO_CONFIG=${local.dpkg_io_config}",
    "SW_INITRAMFS_LZ4=${var.perf_initramfs_lz4}",
    "SW_INITRAMFS_CONFIG=${local.initramfs_config}",
    # finalize.sh uses this setting for its legacy trim. Defer that trim when
    # the final provisioner is enabled so it runs after sealing the image.
    "SW_RESTORE_BUILD=${local.restore_build && !var.perf_fstrim}",
    "SW_DISABLE_DHCP6=${var.perf_disable_dhcp6}",
    "SW_DISK_SIZE_BYTES=${local.disk_size_bytes}",
  ], local.desktop ? ["SW_UBUNTU_TYPE=desktop"] : [])
}

source "qemu" "ubuntu" {
  qemu_binary       = local.qemu_source.qemu_binary
  vm_name           = local.qemu_source.vm_name
  headless          = local.qemu_source.headless
  output_directory  = local.qemu_source.output_directory
  qmp_socket_path   = local.qemu_source.qmp_socket_path
  iso_url           = local.qemu_source.iso_url
  iso_checksum      = local.qemu_source.iso_checksum
  disk_image        = local.qemu_source.disk_image
  use_backing_file  = local.qemu_source.use_backing_file
  skip_resize_disk  = local.qemu_source.skip_resize_disk
  memory            = local.qemu_source.memory
  cpu_model         = local.qemu_source.cpu_model
  format            = local.qemu_source.format
  display           = local.qemu_source.display
  net_device        = local.qemu_source.net_device
  efi_boot          = local.qemu_source.efi_boot
  efi_firmware_code = local.qemu_source.efi_firmware_code
  efi_firmware_vars = local.qemu_source.efi_firmware_vars
  efi_drop_efivars  = local.qemu_source.efi_drop_efivars

  vnc_bind_address = local.qemu_source.vnc_bind_address
  vnc_port_min     = local.qemu_source.vnc_port_min
  vnc_port_max     = local.qemu_source.vnc_port_max
  vnc_use_password = local.qemu_source.vnc_use_password
  vnc_password     = "packer"

  communicator = "ssh"
  ssh_username = "packer"
  ssh_password = "P@ssw0rd!"
  ssh_timeout  = "2h"

  boot_wait = "5s"
  # finalize.sh already sealed the identity; this also drops the build-only askpass helper.
  shutdown_command = "echo 'P@ssw0rd!' | sudo -S sh -ec 'rm -f /tmp/askpass.sh /tmp/sailwright-cloud-init-status /tmp/sailwright-check-root-size.sh /tmp/sailwright-parse-link-dns.py /tmp/sailwright-oci-guest.json /var/lib/dbus/machine-id; truncate -s 0 /etc/machine-id; shutdown -P now'"
  qemuargs         = local.qemu_args[var.arch]
}

build {
  sources = ["source.qemu.ubuntu"]

  provisioner "shell" {
    environment_vars = concat(local.provisioner_locale_env, ["SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = local.cloudinit_commands
    pause_before     = "10s"
    timeout          = "30m"
  }

  provisioner "shell" {
    environment_vars = concat(local.provisioner_locale_env, ["DEBIAN_FRONTEND=noninteractive", "SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = local.apt_base_commands
    max_retries      = 3
    pause_before     = "10s"
    timeout          = "90m"
  }

  provisioner "shell" {
    except           = local.desktop ? [] : ["qemu.ubuntu"]
    environment_vars = concat(local.provisioner_locale_env, ["DEBIAN_FRONTEND=noninteractive", "SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = local.apt_desktop_commands
    max_retries      = 2
    pause_before     = "10s"
    timeout          = "120m"
  }

  provisioner "file" {
    source      = "${path.root}/cloud-init/qemu-cloudimg/check-root-size.sh"
    destination = "/tmp/sailwright-check-root-size.sh"
  }

  provisioner "file" {
    except      = local.desktop ? [] : ["qemu.ubuntu"]
    source      = "${path.root}/cloud-init/qemu-cloudimg/parse-link-dns.py"
    destination = "/tmp/sailwright-parse-link-dns.py"
  }

  provisioner "shell" {
    environment_vars = concat(local.provisioner_locale_env, local.finalize_environment)
    script           = "${path.root}/cloud-init/qemu-cloudimg/finalize.sh"
    pause_before     = "5s"
    timeout          = "15m"
  }

  # validate.sh keeps its historical LC_ALL=C; LANG and LANGUAGE match
  # local.provisioner_locale_env.
  provisioner "shell" {
    except = var.perf_validate ? [] : ["qemu.ubuntu"]
    script = "${path.root}/cloud-init/qemu-server/validate.sh"
    environment_vars = [
      "SUDO_ASKPASS=/tmp/askpass.sh",
      "LANG=C.UTF-8",
      "LC_ALL=C",
      "LANGUAGE=",
      "SW_UBUNTU_TYPE=${var.ubuntu_type}",
      "SW_KEEP_INSTALLER_KERNEL=false",
      "SW_AUTOINSTALL_VIRTUAL_KERNEL=false",
      "SW_VALIDATE_STRICT=${var.perf_validate_strict}",
      "SW_APT_UNITS=${local.apt_units}",
      "SW_DPKG_IO_CONFIG=${local.dpkg_io_config}",
      "SW_INITRAMFS_CONFIG=${local.initramfs_config}",
      "SW_INSTALL_SOURCE=cloudimg",
      "SW_DISK_SIZE_BYTES=${local.disk_size_bytes}",
    ]
  }

  provisioner "shell" {
    except = var.oci_guest_report != "/dev/null" ? [] : ["qemu.ubuntu"]
    script = "${path.root}/cloud-init/qemu-cloudimg/oci-guest-report.sh"
    environment_vars = concat(local.provisioner_locale_env, [
      "SW_OCI_STRICT=${var.perf_validate && var.perf_validate_strict}",
      "SW_OCI_TYPE=${var.ubuntu_type}",
      "SW_OCI_ARCH=${var.arch}",
    ])
  }

  provisioner "file" {
    except      = var.oci_guest_report != "/dev/null" ? [] : ["qemu.ubuntu"]
    direction   = "download"
    source      = "/tmp/sailwright-oci-guest.json"
    destination = var.oci_guest_report
  }

  provisioner "shell" {
    except           = var.perf_fstrim ? [] : ["qemu.ubuntu"]
    timeout          = "10m"
    environment_vars = concat(local.provisioner_locale_env, ["SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = ["sudo -A fstrim -av"]
  }
}
