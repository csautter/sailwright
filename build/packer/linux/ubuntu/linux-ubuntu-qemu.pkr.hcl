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
  type = string
}

variable "iso_checksum" {
  type        = string
  default     = "none"
  description = "Checksum for iso_url, using Packer's checksum format."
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
  description = "The type of Ubuntu image to build (server or desktop)."
  validation {
    condition     = var.ubuntu_type == "server" || var.ubuntu_type == "desktop"
    error_message = "The variable ubuntu_type must be either 'server' or 'desktop'."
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
  default     = ""
  description = "Optional QCOW2 artifact path. Used to stage no-cache rebuilds before promotion."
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
  description = "amd64 disk interface: ide, virtio-scsi or virtio."
  validation {
    condition     = contains(["ide", "virtio-scsi", "virtio"], var.perf_amd64_disk_interface)
    error_message = "The variable perf_amd64_disk_interface must be 'ide', 'virtio-scsi' or 'virtio'."
  }
}

variable "perf_disk_cache" {
  type        = string
  default     = ""
  description = "Disk cache mode. Empty keeps the plugin default writeback on amd64 and no cache= option on arm64."
  validation {
    condition     = contains(["", "writeback", "writethrough", "none", "unsafe", "directsync"], var.perf_disk_cache)
    error_message = "The variable perf_disk_cache must be empty, 'writeback', 'writethrough', 'none', 'unsafe' or 'directsync'."
  }
}

variable "perf_disk_discard" {
  type        = string
  default     = ""
  description = "Disk discard mode. Empty keeps ignore on amd64 and unmap on arm64."
  validation {
    condition     = contains(["", "unmap", "ignore"], var.perf_disk_discard)
    error_message = "The variable perf_disk_discard must be empty, 'unmap' or 'ignore'."
  }
}

variable "perf_disk_detect_zeroes" {
  type        = string
  default     = ""
  description = "Disk detect-zeroes mode. Empty keeps off on amd64; on arm64 it is unmap when the effective discard is unmap and on otherwise. unmap needs discard unmap."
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
  description = "arm64 disk aio mode. Empty adds no aio= option. native and io_uring are Linux-only; native needs perf_disk_cache none or directsync. The QEMU plugin has no aio setting, so amd64 ignores it."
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
  description = "How the amd64 post-processor moves the disk into the cache: cp, mv or reflink (cp --reflink=auto)."
  validation {
    condition     = contains(["cp", "mv", "reflink"], var.perf_export_method)
    error_message = "The variable perf_export_method must be 'cp', 'mv' or 'reflink'."
  }
}

variable "perf_minimal_source" {
  type        = bool
  default     = false
  description = "Install the ubuntu-server-minimal source from the server ISO."
}

variable "perf_autoinstall_virtual_kernel" {
  type        = bool
  default     = false
  description = "Select linux-virtual in Subiquity."
}

variable "perf_keep_installer_kernel" {
  type        = bool
  default     = false
  description = "Keep the installer kernel by omitting linux-virtual and linux-tools-virtual from provisioning."
}

variable "perf_skip_optional_software" {
  type        = bool
  default     = false
  description = "Disable driver, codec and OEM package installation in Subiquity."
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

locals {
  iso_url             = var.iso_url
  ubuntu_iso_checksum = var.iso_checksum
  cache_directory     = var.cache_dir
  host_is_linux       = var.host_os == "linux"
  host_is_darwin      = var.host_os == "darwin"
  host_same_arch      = var.host_arch == var.arch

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
  arm64_fallback_cpu_model          = var.perf_arm64_tcg_cpu_model
  arm64_efi_code                    = var.perf_arm64_efi_code != "" ? var.perf_arm64_efi_code : "${local.cache_directory}/qemu-uefi/usr/share/AAVMF/AAVMF_CODE.no-secboot.fd"
  arm64_efi_vars                    = var.perf_arm64_efi_vars != "" ? var.perf_arm64_efi_vars : "${local.cache_directory}/qemu-uefi/usr/share/AAVMF/AAVMF_VARS.fd"

  arm64_accel     = local.arm64_can_use_native_acceleration ? local.arm64_native_accel : local.arm64_software_accel
  arm64_cpu_model = local.arm64_can_use_native_acceleration ? "host" : local.arm64_fallback_cpu_model
  arm64_cpus      = local.arm64_can_use_native_acceleration ? var.cpus : local.tcg_cpus
  # Homebrew QEMU 11.x with HVF hangs in the Debian AAVMF 2025.02 firmware on
  # the unversioned virt machine (virt-11.x). sailwright build passes virt-10.0
  # whenever QEMU has it and virt otherwise (QEMU 8.2 on Ubuntu 24.04). Without
  # that, macOS keeps the pin and other hosts use virt.
  arm64_machine_default = local.host_is_darwin ? "virt-10.0,highmem=on" : "virt,highmem=on"
  arm64_machine         = var.arm64_machine != "" ? var.arm64_machine : local.arm64_machine_default
  arm64_qemu_machine    = "${local.arm64_machine}${var.perf_arm64_machine_options}"
  qemu_display          = local.host_is_darwin && !var.headless ? "cocoa" : "none"

  # Effective disk options. Empty switches keep the QEMU plugin defaults on amd64
  # and the drive options of the template before the switches on arm64.
  disk_discard = var.perf_disk_discard != "" ? var.perf_disk_discard : (var.arch == "amd64" ? "ignore" : "unmap")
  # QEMU drops the unmap hint of detect-zeroes=unmap unless discard=unmap, so an
  # omitted arm64 value follows the effective discard mode.
  disk_detect_zeroes = var.perf_disk_detect_zeroes != "" ? var.perf_disk_detect_zeroes : (
    var.arch == "amd64" ? "off" : (local.disk_discard == "unmap" ? "unmap" : "on")
  )
  # Combinations QEMU rejects or silently degrades fail during evaluation with
  # these messages instead of reaching QEMU.
  disk_option_errors = compact([
    local.disk_detect_zeroes == "unmap" && local.disk_discard != "unmap" ? "perf_disk_detect_zeroes=unmap needs perf_disk_discard=unmap (effective discard on ${var.arch} is ${local.disk_discard})" : "",
    var.perf_fstrim && local.disk_discard != "unmap" ? "perf_fstrim=true needs perf_disk_discard=unmap (effective discard on ${var.arch} is ${local.disk_discard})" : "",
    var.arch == "arm64" && var.perf_disk_aio == "native" && !contains(["none", "directsync"], var.perf_disk_cache) ? "perf_disk_aio=native needs perf_disk_cache=none or perf_disk_cache=directsync" : "",
    var.arch == "arm64" && contains(["native", "io_uring"], var.perf_disk_aio) && !local.host_is_linux ? "perf_disk_aio=${var.perf_disk_aio} is Linux-only; use threads or leave it empty on ${var.host_os}" : "",
  ])
  # Empty when the disk options are compatible; otherwise file() fails and Packer
  # prints the messages ("no file exists at Incompatible disk switches: ...").
  disk_option_check = length(local.disk_option_errors) == 0 ? "" : file("Incompatible disk switches: ${join("; ", local.disk_option_errors)}")

  # amd64 disks are attached by the QEMU plugin.
  amd64_disk_cache = var.perf_disk_cache != "" ? var.perf_disk_cache : "writeback"
  # The amd64 qemuargs replace the plugin's -device list, so virtio-scsi needs its
  # controller and disk device here. The plugin names its first disk drive0.
  amd64_disk_devices = var.perf_amd64_disk_interface == "virtio-scsi" ? [
    ["-device", "virtio-scsi-pci,id=scsi0"],
    ["-device", "scsi-hd,bus=scsi0.0,drive=drive0"],
  ] : []
  # arm64 attaches its disk through qemuargs.
  arm64_disk_options = join("", [
    ",discard=${local.disk_discard}",
    ",detect-zeroes=${local.disk_detect_zeroes}",
    var.perf_disk_cache != "" ? ",cache=${var.perf_disk_cache}" : "",
    var.perf_disk_aio != "" ? ",aio=${var.perf_disk_aio}" : "",
  ])

  boot_command = {
    "amd64" = [
      "e<wait2>",
      "<leftShiftOn><down><down><down><end><leftShiftOff><wait2>",
      "<leftShiftOn><left><left><left><leftShiftOff><wait> autoinstall ds=nocloud ",
      "<wait2>",
      "<f10><wait>",
    ]
    "arm64" = [
      "e<wait2>",
      "<down><down><down><end><wait2>",
      "${local.left_list}<wait> autoinstall ds=nocloud ",
      "<wait2>",
      "<f10><wait>",
    ]
  }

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
    ], local.amd64_disk_devices)
    "arm64" = [
      ["-accel", local.arm64_accel],
      ["-netdev", "user,id=user.0,hostfwd=tcp:127.0.0.1:{{ .SSHHostPort }}-:22"],
      ["-machine", local.arm64_qemu_machine],
      ["-cpu", local.arm64_cpu_model],
      # QEMU splits -drive options at commas; ",," keeps a comma in the file name.
      ["-drive", "file=${replace(local.arm64_efi_code, ",", ",,")},if=pflash,unit=0,format=raw,readonly=on"],
      ["-drive", "file={{ .OutputDir }}/efivars.fd,if=pflash,unit=1,format=raw"],
      ["-device", "ramfb"],
      ["-smp", "cpus=${local.arm64_cpus},cores=${local.arm64_cpus},sockets=1,threads=1"],
      ["-device", "qemu-xhci"],
      ["-device", "usb-kbd"],
      ["-device", "usb-tablet"],
      ["-device", "usb-mouse"],
      ["-device", "virtio-blk-pci,drive=cdrom,bootindex=1"],
      ["-drive", "if=none,id=cdrom,media=cdrom,file=${local.iso_url},readonly=true"],
      ["-device", "virtio-blk-pci,drive=disk,serial=deadbeef,bootindex=0"],
      ["-drive", "if=none,media=disk,id=disk,format=qcow2,file.filename=${local.ubuntu_qcow2}${local.arm64_disk_options}"],
      ["-drive", "if=none,id=cidata,format=raw,file=${path.root}/cloud-init/qemu-${var.ubuntu_type}/cidata.iso,readonly=true"],
      ["-device", "virtio-blk-pci,drive=cidata"],
    ]
  }

  left_list        = join("", [for i in range(0, 16) : "<left>"])
  output_directory = var.build_output_dir != "" ? var.build_output_dir : "${local.cache_directory}/ubuntu/qemu-out-ubuntu-${var.ubuntu_type}-${var.arch}"
  ubuntu_qcow2     = var.artifact_output_path != "" ? var.artifact_output_path : "${local.cache_directory}/ubuntu/qemu-ubuntu-${var.ubuntu_type}-packer-${var.arch}.qcow2"

  seed_meta_data = "cloud-init/qemu-${var.ubuntu_type}/meta-data"
  # Both wrappers render this same local for the explicit arm64 cidata drive.
  user_data = templatefile("cloud-init/qemu-server/user-data.pkrtpl", {
    ubuntu_type            = var.ubuntu_type
    minimal_source         = var.perf_minimal_source
    virtual_kernel         = var.perf_autoinstall_virtual_kernel
    skip_optional_software = var.perf_skip_optional_software
    disable_dhcp6          = var.perf_disable_dhcp6
    apt_proxy              = var.perf_apt_proxy
  })

  # Packages are installed via Packer provisioners (instead of cloud-init) to
  # improve reliability under cross-architecture TCG emulation where the
  # autoinstall phase is extremely slow and has no retry mechanism.
  # Hyper-V guest tools (linux-cloud-tools-*) stay out: their hv-* daemons wait
  # for a vmbus device that QEMU does not provide and then fail. validate.sh
  # checks that none of them is installed.
  base_packages = compact(concat(
    ["openssh-server"],
    var.perf_keep_installer_kernel ? [] : ["linux-virtual", "linux-tools-virtual"],
    ["net-tools", "qemu-guest-agent", "spice-vdagent"],
    var.ubuntu_type == "server" ? ["linux-tools-generic"] : [],
    var.perf_initramfs_lz4 ? ["lz4"] : []
  ))
  # Every source "qemu" attribute that shapes the QEMU argv. The source block reads
  # them from here so tests can evaluate exactly what the plugin receives.
  qemu_source = {
    qemu_binary        = var.arch == "amd64" ? "qemu-system-x86_64" : "qemu-system-aarch64"
    vm_name            = "linux-ubuntu-${var.ubuntu_type}-packer-${var.arch}"
    headless           = var.headless
    output_directory   = local.output_directory
    qmp_socket_path    = var.qmp_socket_path
    iso_url            = local.iso_url
    iso_checksum       = local.ubuntu_iso_checksum
    memory             = var.memory
    cpu_model          = var.arch == "amd64" ? local.amd64_cpu_model : local.arm64_cpu_model
    disk_size          = "64G"
    disk_interface     = var.arch == "amd64" ? var.perf_amd64_disk_interface : "ide"
    disk_cache         = var.arch == "amd64" ? local.amd64_disk_cache : "writeback"
    disk_discard       = var.arch == "amd64" ? local.disk_discard : "ignore"
    disk_detect_zeroes = "${var.arch == "amd64" ? local.disk_detect_zeroes : "off"}${local.disk_option_check}"
    format             = "qcow2"
    display            = local.qemu_display
    net_device         = var.arch == "amd64" ? var.perf_amd64_net_device : "virtio-net-pci"
    efi_boot           = var.arch == "arm64"
    efi_firmware_code  = var.arch == "arm64" ? local.arm64_efi_code : ""
    efi_firmware_vars  = var.arch == "arm64" ? local.arm64_efi_vars : ""
    efi_drop_efivars   = var.arch == "arm64"
    cd_label           = "cidata"
    cd_content = var.arch == "amd64" ? {
      "meta-data" = file(local.seed_meta_data)
      "user-data" = local.user_data
    } : {}
    vnc_bind_address = "127.0.0.1"
    vnc_port_min     = var.vnc_port
    vnc_port_max     = var.vnc_port
    vnc_use_password = true
  }
  # Source attributes outside qemu_source that the plugin uses to template the
  # argv: the communicator decides {{ .SSHHostPort }} (0 without SSH). The inputs
  # expression adds them to its output whenever they differ from this baseline.
  qemu_argv_templating = {
    communicator = "ssh"
  }

  # reflink clones the disk where the file system supports it (btrfs, XFS) and
  # copies it otherwise; it needs GNU cp. mv is safe because the wrappers delete
  # the Packer output directory after the build.
  qcow2_export_command = {
    cp      = "cp \"${local.output_directory}\"/linux-ubuntu-${var.ubuntu_type}-packer-* \"${local.ubuntu_qcow2}\""
    mv      = "mv \"${local.output_directory}\"/linux-ubuntu-${var.ubuntu_type}-packer-* \"${local.ubuntu_qcow2}\""
    reflink = "cp --reflink=auto \"${local.output_directory}\"/linux-ubuntu-${var.ubuntu_type}-packer-* \"${local.ubuntu_qcow2}\""
  }[var.perf_export_method]
  qcow2_export_commands = var.arch == "amd64" ? [
    "echo 'Exporting QCOW2 image...'",
    "mkdir -p \"$(dirname \"${local.ubuntu_qcow2}\")\"",
    local.qcow2_export_command,
    "echo 'Export completed.'"
    ] : [
    "echo 'No export needed for arm64 architecture.'"
  ]

  desktop_packages = compact(concat(
    ["ubuntu-desktop-minimal", "gdm3", "network-manager"],
    var.arch == "amd64" ? ["xserver-xorg-video-qxl"] : []
  ))

  apt_units        = "apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service"
  dpkg_io_config   = "/etc/dpkg/dpkg.cfg.d/99-sailwright-build-io"
  initramfs_config = "/etc/initramfs-tools/conf.d/zz-sailwright-build-compress"
  restore_build    = var.perf_mask_apt_timers || var.perf_unsafe_dpkg_io || var.perf_initramfs_lz4
  combined_desktop = var.perf_batch_apt && var.ubuntu_type == "desktop"
  apt_options = join("", [
    var.perf_batch_apt ? " -o Acquire::Languages=none" : "",
    var.perf_apt_proxy != "" ? " -o 'Acquire::http::Proxy=${var.perf_apt_proxy}'" : "",
  ])

  cloudinit_commands = concat([
    "echo 'SW_BENCH_PHASE cloudinit start'",
    "printf '#!/bin/sh\necho '\"'\"'P@ssw0rd!'\"'\"'\n' > /tmp/askpass.sh && chmod +x /tmp/askpass.sh",
    "echo 'Waiting for cloud-init to finish...'",
    "sudo -A cloud-init status --wait || true",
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

  apt_base_commands = concat([
    "echo 'SW_BENCH_PHASE apt_base start'",
    # A retry after an interrupted run starts with dpkg half-configured, which
    # makes apt-get fail. Repair only when dpkg left unfinished work in its
    # updates directory. The apt timers may hold the dpkg lock at this point:
    # retry only on dpkg's lock error (status 2 and its lock diagnostic), for
    # up to 600 seconds like DPkg::Lock::Timeout, and fail at once with dpkg's
    # status and output on any other error. Log when waiting starts and then
    # at most every 30 seconds.
    trimspace(<<-DPKG
    dpkg_updates=/var/lib/dpkg/updates
    if [ -n "$(ls -A "$dpkg_updates" 2>/dev/null)" ]; then
      dpkg_start=$(date +%s)
      dpkg_logged=0
      while :; do
        dpkg_rc=0
        dpkg_out=$(sudo -A env DEBIAN_FRONTEND=noninteractive dpkg --configure -a --force-confdef --force-confold 2>&1) || dpkg_rc=$?
        if [ "$dpkg_rc" -eq 0 ]; then
          [ -z "$dpkg_out" ] || printf '%s\n' "$dpkg_out"
          break
        fi
        if [ "$dpkg_rc" -ne 2 ] || ! printf '%s\n' "$dpkg_out" | grep -Eq '^dpkg: error: dpkg (frontend )?lock was locked by another process'; then
          printf '%s\n' "$dpkg_out" >&2
          exit "$dpkg_rc"
        fi
        dpkg_now=$(date +%s)
        if [ $((dpkg_now - dpkg_start)) -ge 600 ]; then
          printf '%s\n' "$dpkg_out" >&2
          echo "The dpkg lock is still held after 600 seconds." >&2
          exit 1
        fi
        if [ $((dpkg_now - dpkg_logged)) -ge 30 ]; then
          echo "Waiting for another process to release the dpkg lock..."
          dpkg_logged=$dpkg_now
        fi
        sleep 2
      done
    fi
    DPKG
    ),
    "echo 'Updating package lists...'",
    "sudo -A apt-get${local.apt_options} update -q",
    ], local.combined_desktop ? [] : [
    "echo 'Installing base packages...'",
    "sudo -A apt-get${local.apt_options} install -y${var.perf_batch_apt ? " --no-install-recommends" : ""} ${join(" ", local.base_packages)}",
  ], ["echo 'SW_BENCH_PHASE apt_base end'"])

  # Keep a combined desktop install in the desktop provisioner so it uses
  # the existing desktop timeout.
  apt_desktop_commands = concat(["echo 'SW_BENCH_PHASE apt_desktop start'"], var.ubuntu_type == "desktop" ? [
    "echo 'Installing desktop environment and graphics integration packages without recommended packages...'",
    "sudo -A apt-get${local.apt_options} install -y --no-install-recommends ${join(" ", local.combined_desktop ? concat(local.base_packages, local.desktop_packages) : local.desktop_packages)}",
  ] : ["echo 'Server build - skipping desktop packages.'"], ["echo 'SW_BENCH_PHASE apt_desktop end'"])

  finalize_commands = concat(["echo 'SW_BENCH_PHASE finalize start'"], var.ubuntu_type == "desktop" ? [
    "echo 'Configuring desktop netplan to use NetworkManager on future boots...'",
    "printf 'network:\\n  version: 2\\n  renderer: NetworkManager\\n' > /tmp/90-dev-alchemy-networkmanager.yaml",
    "sudo -A install -m 600 /tmp/90-dev-alchemy-networkmanager.yaml /etc/netplan/90-dev-alchemy-networkmanager.yaml",
    "sudo -A systemctl enable NetworkManager.service",
    ] : ["echo 'Server build - keeping default netplan renderer.'"], var.perf_apt_proxy != "" ? [
    "sudo -A rm -f /etc/apt/apt.conf.d/90curtin-aptproxy",
    "if [ -f /etc/environment ]; then sudo -A sed -i -E '/^[[:space:]]*(export[[:space:]]+)?(http|https|ftp)_proxy[[:space:]]*=/Id' /etc/environment; fi",
    ] : [], var.perf_mask_apt_timers ? [
    "sudo -A systemctl unmask --runtime ${local.apt_units}",
    ] : [], var.perf_unsafe_dpkg_io ? [
    "sudo -A rm -f ${local.dpkg_io_config}",
    "printf '%s\n' 'SET man-db/auto-update true' 'FSET man-db/auto-update seen false' | sudo -A debconf-communicate man-db",
    "if [ -d /var/lib/man-db ]; then sudo -A touch /var/lib/man-db/auto-update; fi",
    ] : [], var.perf_initramfs_lz4 ? [
    "sudo -A rm -f ${local.initramfs_config}",
  ] : [], local.restore_build && !var.perf_fstrim ? ["sudo -A fstrim -av"] : [], ["echo 'SW_BENCH_PHASE finalize end'"])
}

source "qemu" "ubuntu" {
  qemu_binary        = local.qemu_source.qemu_binary
  vm_name            = local.qemu_source.vm_name
  headless           = local.qemu_source.headless
  output_directory   = local.qemu_source.output_directory
  qmp_socket_path    = local.qemu_source.qmp_socket_path
  iso_url            = local.qemu_source.iso_url
  iso_checksum       = local.qemu_source.iso_checksum
  memory             = local.qemu_source.memory
  cpu_model          = local.qemu_source.cpu_model
  disk_size          = local.qemu_source.disk_size
  disk_interface     = local.qemu_source.disk_interface
  disk_cache         = local.qemu_source.disk_cache
  disk_discard       = local.qemu_source.disk_discard
  disk_detect_zeroes = local.qemu_source.disk_detect_zeroes
  format             = local.qemu_source.format
  display            = local.qemu_source.display
  net_device         = local.qemu_source.net_device
  efi_boot           = local.qemu_source.efi_boot
  efi_firmware_code  = local.qemu_source.efi_firmware_code
  efi_firmware_vars  = local.qemu_source.efi_firmware_vars
  efi_drop_efivars   = local.qemu_source.efi_drop_efivars

  cd_label   = local.qemu_source.cd_label
  cd_content = local.qemu_source.cd_content

  vnc_bind_address = local.qemu_source.vnc_bind_address
  vnc_port_min     = local.qemu_source.vnc_port_min
  vnc_port_max     = local.qemu_source.vnc_port_max
  vnc_use_password = local.qemu_source.vnc_use_password
  vnc_password     = "packer"

  communicator = local.qemu_argv_templating.communicator
  ssh_username = "packer"
  ssh_password = "P@ssw0rd!"
  ssh_timeout  = "4h"

  boot_wait        = var.arch == "amd64" ? "2s" : "10s"
  boot_command     = local.boot_command[var.arch]
  shutdown_command = "echo 'P@ssw0rd!' | sudo -S sh -ec 'rm -f /var/lib/dbus/machine-id; truncate -s 0 /etc/machine-id; shutdown -P now'"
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
    timeout          = "60m"
  }

  provisioner "shell" {
    environment_vars = concat(local.provisioner_locale_env, ["DEBIAN_FRONTEND=noninteractive", "SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = local.apt_desktop_commands
    max_retries      = 2
    pause_before     = "10s"
    timeout          = "120m"
  }

  provisioner "shell" {
    environment_vars = concat(local.provisioner_locale_env, ["SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = local.finalize_commands

    pause_before = "5s"
    timeout      = "10m"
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
      "SW_KEEP_INSTALLER_KERNEL=${var.perf_keep_installer_kernel}",
      "SW_AUTOINSTALL_VIRTUAL_KERNEL=${var.perf_autoinstall_virtual_kernel}",
      "SW_VALIDATE_STRICT=${var.perf_validate_strict}",
      "SW_APT_UNITS=${local.apt_units}",
      "SW_DPKG_IO_CONFIG=${local.dpkg_io_config}",
      "SW_INITRAMFS_CONFIG=${local.initramfs_config}",
    ]
  }

  provisioner "shell" {
    except           = var.perf_fstrim ? [] : ["qemu.ubuntu"]
    timeout          = "10m"
    environment_vars = concat(local.provisioner_locale_env, ["SUDO_ASKPASS=/tmp/askpass.sh"])
    inline           = ["sudo -A fstrim -av"]
  }

  post-processor "shell-local" {
    inline = local.qcow2_export_commands
  }
}
