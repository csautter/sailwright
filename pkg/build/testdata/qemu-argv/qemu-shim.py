#!/usr/bin/env python3
"""Fake qemu-system-* binary: record the argv Packer passes, never start a guest."""
import json
import os
from pathlib import Path
import sys
import time

if any(arg in sys.argv[1:] for arg in ('--version', '-version')):
    print('QEMU emulator version 8.2.2')
    sys.exit(0)

# Atomic publication lets the capture helper stop Packer only after the full argv exists.
destination = Path(os.environ['QEMU_ARGV_CAPTURE'])
temporary = destination.with_suffix('.tmp')
temporary.write_text(json.dumps(sys.argv[1:]))
temporary.replace(destination)
# Block like a running VM until the helper stops Packer; never outlive the capture.
deadline = time.monotonic() + 300
while time.monotonic() < deadline and os.getppid() != 1:
    time.sleep(0.5)
