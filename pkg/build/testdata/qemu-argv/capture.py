#!/usr/bin/env python3
"""Capture the QEMU argv inputs of the Ubuntu QEMU Packer template.

Two layers, both driven by cases.json:

inputs  Evaluates the template offline with `packer console` (no plugin, no
        network) and writes one JSON document per case: the qemuargs list, every
        `source "qemu"` attribute the plugin turns into argv (plugin defaults
        where the template sets none) and the rendered QCOW2 export commands.
plugin  Runs `packer build` with a fake qemu-system-* first on PATH, records the
        complete argv the QEMU plugin passes to QEMU, stops Packer and writes the
        normalized argv per case. QEMU never starts; real qemu-img may create a
        sparse scratch disk inside a temporary directory that is removed.

Both modes run from --root (default: the repository) with the template path
relative to it, so `path.root` renders the same in every checkout.
"""
import argparse
import difflib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
CASES = json.loads((HERE / 'cases.json').read_text())
PLUGIN_SOURCE = 'github.com/hashicorp/qemu'
PLUGIN_VERSION = 'v1.1.8'

# Inputs expression for templates that predate local.qemu_source: copies of the
# `source "qemu"` attribute expressions and the export post-processor inline, as
# they are at commit c3c72fc. disk_cache, disk_discard and disk_detect_zeroes are
# the QEMU plugin defaults (the template set none).
LEGACY_SOURCE = ', '.join([
    'qemu_binary = var.arch == "amd64" ? "qemu-system-x86_64" : "qemu-system-aarch64"',
    'vm_name = "linux-ubuntu-${var.ubuntu_type}-packer-${var.arch}"',
    'headless = var.headless',
    'output_directory = local.output_directory',
    'qmp_socket_path = var.qmp_socket_path',
    'iso_url = local.iso_url',
    'iso_checksum = local.ubuntu_iso_checksum',
    'memory = var.memory',
    'cpu_model = var.arch == "amd64" ? local.amd64_cpu_model : local.arm64_cpu_model',
    'disk_size = "64G"',
    'disk_interface = "ide"',
    'disk_cache = "writeback"',
    'disk_discard = "ignore"',
    'disk_detect_zeroes = "off"',
    'format = "qcow2"',
    'display = local.qemu_display',
    'net_device = var.arch == "amd64" ? "e1000" : "virtio-net-pci"',
    'efi_boot = var.arch == "arm64"',
    'efi_firmware_code = var.arch == "arm64" ? local.arm64_efi_code : ""',
    'efi_firmware_vars = var.arch == "arm64" ? local.arm64_efi_vars : ""',
    'efi_drop_efivars = var.arch == "arm64"',
    'cd_label = "cidata"',
    'cd_files = ["${path.root}/cloud-init/qemu-${var.ubuntu_type}/meta-data", "${path.root}/cloud-init/qemu-${var.ubuntu_type}/user-data"]',
    'vnc_bind_address = "127.0.0.1"',
    'vnc_port_min = var.vnc_port',
    'vnc_port_max = var.vnc_port',
    'vnc_use_password = true',
])
LEGACY_EXPORT = ('var.arch == "amd64" ? ['
                 '"echo \'Exporting QCOW2 image...\'", '
                 '"mkdir -p \\"$(dirname \\"${local.ubuntu_qcow2}\\")\\"", '
                 '"cp \\"${local.output_directory}\\"/linux-ubuntu-${var.ubuntu_type}-packer-* \\"${local.ubuntu_qcow2}\\"", '
                 '"echo \'Export completed.\'"'
                 '] : ["echo \'No export needed for arm64 architecture.\'"]')
EXPRESSIONS = {
    'legacy': ('jsonencode({qemuargs = local.qemu_args[var.arch], source = {' + LEGACY_SOURCE + '}, '
               'export_commands = ' + LEGACY_EXPORT + '})'),
    # The template routes its source attributes and export commands through locals.
    'current': ('jsonencode({qemuargs = local.qemu_args[var.arch], source = local.qemu_source, '
                'export_commands = local.qcow2_export_commands})'),
}


def case_vars(case, scratch=None, extra=()):
    variables = dict(CASES['common'], **case['vars'])
    variables.update(extra)
    if scratch is not None:
        for name in CASES['scratch_path_vars']:
            variables[name] = str(scratch) + variables[name]
    return variables


def var_flags(variables):
    return [item for key in sorted(variables) for item in ('-var', f'{key}={variables[key]}')]


def clean_env(**extra):
    # Ambient PKR_VAR_* or CI settings must not change the recorded inputs.
    keep = ('PATH', 'HOME', 'TMPDIR', 'LANG', 'LC_ALL')
    env = {key: os.environ[key] for key in keep if key in os.environ}
    env.update(CHECKPOINT_DISABLE='1', **extra)
    return env


def evaluate_inputs(root, case, expression, work, extra):
    env = clean_env(PACKER_PLUGIN_PATH=str(work / 'plugins'), PACKER_CONFIG_DIR=str(work / 'config'))
    result = subprocess.run(['packer', 'console', *var_flags(case_vars(case, extra=extra)), CASES['template']],
                            input=expression + '\n', cwd=root, env=env, capture_output=True, text=True)
    if result.returncode != 0 or not result.stdout.strip():
        raise RuntimeError(f'packer console failed for {case["name"]}:\n{result.stdout}{result.stderr}')
    return result.stdout.strip() + '\n'


def normalize_argv(args, scratch):
    """Make the plugin argv stable: scratch paths, ports and Go map order."""
    prefixes = sorted({str(scratch), os.path.realpath(scratch)}, key=len, reverse=True)
    normalized = []
    for arg in args:
        for prefix in prefixes:
            arg = arg.replace(prefix, '')
        arg = re.sub(r'(hostfwd=tcp:[^:]*:)\d+-', r'\1<SSH_PORT>-', arg)
        arg = re.sub(r'/tmp/packer[0-9]+', '/tmp/<PACKER_TEMP>', arg)
        arg = re.sub(r'/packer_cache/[0-9a-f]{40}', '/packer_cache/<ISO_HASH>', arg)
        normalized.append(arg)
    if len(normalized) % 2:
        raise AssertionError(f'expected option/value pairs, got {normalized!r}')
    # The plugin flattens a Go map of option names: keep every value and the order
    # of repeated options, canonicalize only the option order.
    grouped = {}
    for option, value in zip(normalized[::2], normalized[1::2]):
        if not option.startswith('-'):
            raise AssertionError(f'unexpected option {option!r} in {normalized!r}')
        grouped.setdefault(option, []).append(value)
    return json.dumps(grouped, indent=2, sort_keys=True) + '\n'


def install_plugin(plugin_dir, work):
    env = clean_env(PACKER_PLUGIN_PATH=str(plugin_dir), PACKER_CONFIG_DIR=str(work / 'config'))
    subprocess.run(['packer', 'plugins', 'install', PLUGIN_SOURCE, PLUGIN_VERSION], env=env, check=True,
                   stdout=subprocess.DEVNULL)


def capture_plugin(root, case, plugin_dir, timeout, extra):
    with tempfile.TemporaryDirectory(prefix='sw-qemu-argv-') as directory:
        scratch = Path(directory)
        bin_dir = scratch / 'bin'
        bin_dir.mkdir()
        for binary in ('qemu-system-x86_64', 'qemu-system-aarch64'):
            (bin_dir / binary).symlink_to(HERE / 'qemu-shim.py')
        firmware = scratch / 'cache/qemu-uefi/usr/share/AAVMF'
        firmware.mkdir(parents=True)
        for name in ('AAVMF_CODE.no-secboot.fd', 'AAVMF_VARS.fd'):
            (firmware / name).write_bytes(b'firmware fixture')
        (scratch / 'iso').mkdir()
        (scratch / 'iso/ubuntu.iso').write_bytes(b'ISO fixture; never booted')
        (scratch / 'tmp').mkdir()
        argv_file = scratch / 'argv.json'
        log_path = scratch / 'packer.log'
        env = clean_env(PATH=str(bin_dir) + os.pathsep + os.environ.get('PATH', ''),
                        TMPDIR=str(scratch / 'tmp'), PACKER_PLUGIN_PATH=str(plugin_dir),
                        PACKER_CONFIG_DIR=str(scratch / 'config'),
                        PACKER_CACHE_DIR=str(scratch / 'packer_cache'), QEMU_ARGV_CAPTURE=str(argv_file))
        command = ['packer', 'build', '-color=false', *var_flags(case_vars(case, scratch, extra)), CASES['template']]
        with log_path.open('w') as log:
            process = subprocess.Popen(command, cwd=root, env=env, stdout=log, stderr=subprocess.STDOUT,
                                       start_new_session=True)
            try:
                deadline = time.monotonic() + timeout
                while not argv_file.exists():
                    if process.poll() is not None or time.monotonic() > deadline:
                        raise RuntimeError(f'no QEMU argv captured for {case["name"]}:\n' + log_path.read_text())
                    time.sleep(0.1)
            finally:
                stop(process)
        return normalize_argv(json.loads(argv_file.read_text()), scratch)


def stop(process):
    if process.poll() is not None:
        return
    os.killpg(process.pid, signal.SIGTERM)
    try:
        process.wait(timeout=15)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()


def emit(out_dir, name, actual, check):
    golden = out_dir / f'{name}.json'
    if not check:
        out_dir.mkdir(parents=True, exist_ok=True)
        golden.write_text(actual)
        print(f'wrote {name}')
        return True
    expected = golden.read_text() if golden.exists() else ''
    if expected == actual:
        print(f'OK: {name}')
        return True
    sys.stdout.writelines(difflib.unified_diff(expected.splitlines(True), actual.splitlines(True),
                                               fromfile=str(golden), tofile='actual'))
    return False


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('layer', choices=['inputs', 'plugin'])
    parser.add_argument('--root', type=Path, default=REPO, help='checkout to evaluate (default: this repository)')
    parser.add_argument('--out', type=Path, help='output directory (default: the committed fixtures)')
    parser.add_argument('--check', action='store_true', help='compare with --out instead of writing')
    parser.add_argument('--case', action='append', help='limit to these case names')
    parser.add_argument('--expression', choices=sorted(EXPRESSIONS), default='current',
                        help='inputs: how the template exposes its source attributes')
    plugin = parser.add_mutually_exclusive_group()
    plugin.add_argument('--plugin-dir', type=Path, help='plugin: existing PACKER_PLUGIN_PATH to use (no download)')
    plugin.add_argument('--install', action='store_true',
                        help=f'plugin: install {PLUGIN_SOURCE} {PLUGIN_VERSION} into a temporary directory')
    parser.add_argument('--var', action='append', default=[], metavar='NAME=VALUE',
                        help='extra template variable for every case, e.g. perf_tcg_thread=single (needs --out)')
    parser.add_argument('--timeout', type=float, default=120, help='plugin: seconds to wait for each argv')
    args = parser.parse_args()

    cases = [case for case in CASES['cases'] if not args.case or case['name'] in args.case]
    if args.case and len(cases) != len(set(args.case)):
        parser.error(f'unknown case in {args.case}')
    if args.var and not args.out:
        parser.error('--var changes the argv: write to --out, never over the golden fixtures')
    extra = dict(item.split('=', 1) for item in args.var)
    out_dir = args.out or HERE / args.layer
    root = args.root.resolve()
    ok = True
    with tempfile.TemporaryDirectory(prefix='sw-qemu-argv-tools-') as directory:
        work = Path(directory)
        if args.layer == 'inputs':
            for case in cases:
                ok &= emit(out_dir, case['name'], evaluate_inputs(root, case, EXPRESSIONS[args.expression], work, extra), args.check)
        else:
            if args.plugin_dir:
                plugin_dir = args.plugin_dir.resolve()
            elif args.install:
                plugin_dir = work / 'plugins'
                install_plugin(plugin_dir, work)
            else:
                parser.error('plugin needs --plugin-dir or --install')
            if not shutil.which('qemu-img'):
                parser.error('plugin needs qemu-img on PATH for the scratch disk')
            for case in cases:
                ok &= emit(out_dir, case['name'], capture_plugin(root, case, plugin_dir, args.timeout, extra), args.check)
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
