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

Without --out every run compares with the committed fixtures and writes
nothing. Only --regenerate-golden writes them, and only from the template at
commit c3c72fc: it checks the template's SHA-256 before writing (see README.md).
"""
import argparse
import difflib
import hashlib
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
# SHA-256 of the template at commit c3c72fc, the pre-switch baseline the
# fixtures come from. --regenerate-golden refuses any other template.
BASELINE_TEMPLATE_SHA256 = 'b5a20b4473c111c76ffc1a25dc41ad83e4db68b3761472d0ad98906bfa2e4b90'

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
    # Source attributes outside local.qemu_source that template the argv appear
    # only when they differ from the baseline the fixtures were captured with.
    # Keep the seed's logical file entries in the baseline format. The plugin
    # capture checks the drive argv and can extract the actual CD contents.
    'current': ('jsonencode(merge({qemuargs = local.qemu_args[var.arch], '
                'source = merge({for field, value in local.qemu_source : field => value if field != "cd_content"}, '
                # The user-data entry is a logical placeholder for the rendered cd_content
                # user-data; no such file exists in the cloud-init directory.
                '{cd_files = ["${path.root}/${local.seed_meta_data}", '
                '"${path.root}/${dirname(local.seed_meta_data)}/user-data"]}), '
                'export_commands = local.qcow2_export_commands}, '
                '{for name, value in {argv_templating = local.qemu_argv_templating} : '
                'name => value if value != {communicator = "ssh"}}))'),
}
HOSTFWD_PORT = re.compile(r'(hostfwd=tcp:[^:]*:)(\d+)-')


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
        for match in HOSTFWD_PORT.finditer(arg):
            # The plugin renders {{ .SSHHostPort }} as 0 without an SSH communicator.
            if not 1 <= int(match.group(2)) <= 65535:
                raise AssertionError(f'forwarded SSH port {match.group(2)} out of range in {arg!r}')
        arg = HOSTFWD_PORT.sub(r'\1<SSH_PORT>-', arg)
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


def check_seed_cd(root, scratch, variables, argv):
    seed_drive, = (value for option, value in zip(argv[::2], argv[1::2])
                   if option == '-drive' and value.startswith(f'file={scratch}/tmp/')
                   and value.endswith(',media=cdrom'))
    seed_iso = seed_drive.removeprefix('file=').removesuffix(',media=cdrom')
    destination = scratch / 'seed'
    subprocess.run(['xorriso', '-osirrox', 'on', '-indev', seed_iso, '-extract', '/', str(destination)],
                   capture_output=True, check=True)
    ubuntu_type = variables['ubuntu_type']
    if (destination / 'user-data').read_bytes() != (HERE.parent / 'qemu-user-data' / f'{ubuntu_type}.yaml').read_bytes():
        raise AssertionError(f'Packer CD user-data differs from the {ubuntu_type} golden')
    seed_assets = root / Path(CASES['template']).parent / 'cloud-init' / f'qemu-{ubuntu_type}'
    if (destination / 'meta-data').read_bytes() != (seed_assets / 'meta-data').read_bytes():
        raise AssertionError(f'Packer CD meta-data differs from the {ubuntu_type} source')


def capture_plugin(root, case, plugin_dir, timeout, extra, check_seed=False):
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
        variables = case_vars(case, scratch, extra)
        command = ['packer', 'build', '-color=false', *var_flags(variables), CASES['template']]
        with log_path.open('w') as log:
            process = subprocess.Popen(command, cwd=root, env=env, stdout=log, stderr=subprocess.STDOUT,
                                       start_new_session=True)
            try:
                deadline = time.monotonic() + timeout
                while not argv_file.exists():
                    if process.poll() is not None or time.monotonic() > deadline:
                        raise RuntimeError(f'no QEMU argv captured for {case["name"]}:\n' + log_path.read_text())
                    time.sleep(0.1)
                argv = json.loads(argv_file.read_text())
                if check_seed and variables['arch'] == 'amd64':
                    check_seed_cd(root, scratch, variables, argv)
            finally:
                stop(process)
        return normalize_argv(argv, scratch)


def stop(process):
    if process.poll() is not None:
        return
    os.killpg(process.pid, signal.SIGTERM)
    try:
        process.wait(timeout=15)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()


def template_digest(root):
    try:
        return hashlib.sha256((root / CASES['template']).read_bytes()).hexdigest()
    except OSError as error:
        return f'unreadable ({error.strerror})'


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
    parser.add_argument('--out', type=Path,
                        help='scratch output directory to write (default: compare with the committed fixtures)')
    parser.add_argument('--check', action='store_true', help='compare with --out instead of writing')
    parser.add_argument('--regenerate-golden', action='store_true',
                        help='overwrite the committed fixtures; only from a pre-switch template in --root')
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
    parser.add_argument('--check-seed', action='store_true', help='plugin: compare amd64 seed CD bytes with the baseline')
    args = parser.parse_args()

    cases = [case for case in CASES['cases'] if not args.case or case['name'] in args.case]
    if args.case and len(cases) != len(set(args.case)):
        parser.error(f'unknown case in {args.case}')
    root = args.root.resolve()
    golden_dir = HERE / args.layer
    if args.regenerate_golden:
        if args.out or args.check or args.var:
            parser.error('--regenerate-golden writes the committed fixtures: no --out, --check or --var')
        if args.layer == 'inputs' and args.expression != 'legacy':
            parser.error('--regenerate-golden: inputs come only from --expression legacy')
        if root == REPO.resolve():
            parser.error('--regenerate-golden: --root must be an archive of the pre-switch template, not this checkout')
        digest = template_digest(root)
        if digest != BASELINE_TEMPLATE_SHA256:
            parser.error(f'--regenerate-golden: {CASES["template"]} in --root has SHA-256 {digest}, '
                         f'not the pre-switch baseline {BASELINE_TEMPLATE_SHA256} (commit c3c72fc)')
    elif args.out and not args.check and HERE in (args.out.resolve(), *args.out.resolve().parents):
        parser.error('--out is inside the committed fixtures: use a scratch directory, or --regenerate-golden for a legacy capture')
    elif args.var and not args.out:
        parser.error('--var changes the argv: write to --out, never over the golden fixtures')
    extra = dict(item.split('=', 1) for item in args.var)
    out_dir = args.out or golden_dir
    # Writes go to a scratch --out or, with --regenerate-golden, the fixtures.
    check = args.check or not (args.out or args.regenerate_golden)
    ok = True
    with tempfile.TemporaryDirectory(prefix='sw-qemu-argv-tools-') as directory:
        work = Path(directory)
        if args.layer == 'inputs':
            for case in cases:
                ok &= emit(out_dir, case['name'], evaluate_inputs(root, case, EXPRESSIONS[args.expression], work, extra), check)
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
                ok &= emit(out_dir, case['name'], capture_plugin(root, case, plugin_dir, args.timeout, extra,
                                                               args.check_seed), check)
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
