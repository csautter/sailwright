#!/usr/bin/env python3
"""Create all six UTM bundles using disposable disk fixtures."""
import argparse
import difflib
import importlib.util
import json
import os
from pathlib import Path
import plistlib
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
HERE = Path(__file__).resolve().parent

_spec = importlib.util.spec_from_file_location('boot_utm', HERE / 'boot-utm.py')
boot_utm = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(boot_utm)


class UTMUnavailable(Exception):
    """UTM does not answer Apple Events here, so registration cannot be checked."""


def utm_answers():
    """Raise UTMUnavailable unless UTM answers a read-only Apple Event."""
    try:
        boot_utm.ping_utm()
    except subprocess.TimeoutExpired as error:
        raise UTMUnavailable(f'UTM did not answer Apple Events within {error.timeout:g}s') from error
    except (OSError, subprocess.CalledProcessError) as error:
        detail = (getattr(error, 'stderr', '') or '').strip() or str(error)
        raise UTMUnavailable(f'UTM does not answer Apple Events: {detail}') from error


def verify_registration(bundle, identifier, label):
    """Register the bundle and require UTM to list its UUID at this path, then unregister it."""
    try:
        boot_utm.register_in_place(bundle, identifier)
    except boot_utm.RegistrationTimeout as error:
        raise AssertionError(f'UTM registration FAILED for {label}: {error}; '
                             f'UTM lists: {boot_utm.list_utm_vms()}') from error
    except boot_utm.RegisteredElsewhere as error:
        raise AssertionError(f'UTM registration FAILED for {label}: {error}') from error
    finally:
        # Best effort, also after a failure or a registration that appeared
        # late. Only a UUID listed at the disposable fixture path is deleted;
        # if register_bundle failed, the lookup finds nothing to delete.
        problem = boot_utm.unregister_in_place(bundle, identifier)
        if problem:
            print(f'WARNING: could not unregister {label} from UTM: {problem}', file=sys.stderr)


# The QEMU device UTM attaches a disk with, per bundle Drive Interface (UTM's
# UTMQemuConfiguration+Arguments.swift). UTM has no separate SATA interface: on
# q35 its IDE interface is ide-hd on the ICH9 AHCI ports, like Packer's ide-hd.
UTM_DISK_DEVICES = {'IDE': 'ide-hd', 'NVMe': 'nvme', 'VirtIO': 'virtio-blk-pci', 'SCSI': 'scsi-hd'}
# Legacy -drive if=<interface> attachments in the Packer argument snapshots.
DRIVE_IF_DEVICES = {'ide': 'ide-hd', 'virtio': 'virtio-blk-pci', 'scsi': 'scsi-hd'}


def build_disk_device(arguments):
    """Return the QEMU device the Packer build installed the guest on, from its argument snapshot."""
    options = [dict(part.partition('=')[::2] for part in drive.split(',')) for drive in arguments.get('-drive', [])]
    # The installed image is the only qcow2 drive; ISOs, seeds and firmware are raw.
    disks = [drive for drive in options if drive.get('format') == 'qcow2']
    if len(disks) != 1:
        raise AssertionError(f'expected one build disk, found {disks}')
    disk = disks[0]
    if disk.get('if', 'ide') != 'none':
        return DRIVE_IF_DEVICES[disk.get('if', 'ide')]
    devices = [device for device in arguments.get('-device', []) if f'drive={disk["id"]}' in device.split(',')]
    if len(devices) != 1:
        raise AssertionError(f'expected one device for build disk {disk["id"]}, found {devices}')
    return devices[0].split(',')[0]


def check_disk_controller(config, arguments, label):
    """Require the bundle disk on the build's controller: a different boot controller can stop Windows from
    mounting its boot disk (typically INACCESSIBLE_BOOT_DEVICE)."""
    disks = [drive for drive in config['Drive'] if drive['ImageType'] == 'Disk']
    if len(disks) != 1:
        raise AssertionError(f'{label}: expected one UTM disk, found {disks}')
    bundle_device = UTM_DISK_DEVICES.get(disks[0]['Interface'])
    build_device = build_disk_device(arguments)
    if bundle_device != build_device:
        raise AssertionError(f'{label}: UTM bundle attaches the disk as {disks[0]["Interface"]} ({bundle_device}), '
                             f'but the Packer build installed the guest on {build_device}')


def normalize(value):
    if isinstance(value, dict):
        return {key: normalize(item) for key, item in value.items()}
    if isinstance(value, list):
        return [normalize(item) for item in value]
    if isinstance(value, str):
        value = re.sub(r'[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}', '<UUID>', value)
        value = re.sub(r'(?:[0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}', '<MAC>', value)
    return value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--update', action='store_true')
    parser.add_argument('--register', action='store_true', help='Try UTM registration on a real Mac, never boot a guest')
    args = parser.parse_args()
    register = args.register
    if register:
        try:
            utm_answers()
        except UTMUnavailable as error:
            # Hosted runners cannot drive UTM; say so instead of passing.
            print(f'UTM registration SKIPPED for all bundles: {error}')
            register = False
    with tempfile.TemporaryDirectory(prefix='sw-utm-') as directory:
        work = Path(directory)
        cache = work / 'Application Support/cache'
        bundles = work / 'UTM Bundles'
        for arch in ('amd64', 'arm64'):
            for system in ('windows11', 'ubuntu-server', 'ubuntu-desktop'):
                disk = cache / (f'windows11/qemu-windows11-{arch}.qcow2' if system == 'windows11' else f'ubuntu/qemu-{system}-packer-{arch}.qcow2')
                disk.parent.mkdir(parents=True, exist_ok=True)
                subprocess.run(['qemu-img', 'create', '-f', 'qcow2', str(disk), '1M'], check=True, stdout=subprocess.DEVNULL)
                env = dict(os.environ, DEV_ALCHEMY_CACHE_DIR=str(cache), SAILWRIGHT_UTM_VM_DIR=str(bundles))
                subprocess.run(['bash', str(ROOT / 'deployments/utm/create-utm-vm.sh'), '--arch', arch, '--os', system], env=env, check=True, stdout=subprocess.DEVNULL)
                bundle = bundles / f'{system}-{arch}-dev-alchemy.utm'
                config = plistlib.loads((bundle / 'config.plist').read_bytes())
                # profile.py keeps the Packer argument snapshot in step with the template.
                build_arguments = json.loads((HERE / 'golden' / f'{system}-{arch}.json').read_text())
                check_disk_controller(config, build_arguments, f'{system}/{arch}')
                actual = json.dumps(normalize(config), indent=2, sort_keys=True) + '\n'
                golden = HERE / 'golden' / f'utm-{system}-{arch}.json'
                if args.update:
                    golden.write_text(actual)
                elif not golden.exists() or golden.read_text() != actual:
                    expected = golden.read_text() if golden.exists() else ''
                    raise AssertionError(''.join(difflib.unified_diff(expected.splitlines(True), actual.splitlines(True), fromfile=str(golden), tofile='actual')))
                copied = bundle / 'Data' / f'{system}-{arch}.qcow2'
                assert copied.read_bytes() == disk.read_bytes(), copied
                # Existing configs/images must survive a second invocation.
                original = (bundle / 'config.plist').read_bytes()
                subprocess.run(['bash', str(ROOT / 'deployments/utm/create-utm-vm.sh'), '--arch', arch, '--os', system], env=env, check=True, stdout=subprocess.DEVNULL)
                assert original == (bundle / 'config.plist').read_bytes()
                if register:
                    # Once UTM answers, any registration failure fails the run.
                    verify_registration(bundle, config['Information']['UUID'], f'{system}/{arch}')
                    print(f'UTM registration passed: {system}/{arch} listed at its bundle path')
                print(f'OK: UTM {system}/{arch}')


if __name__ == '__main__':
    main()
