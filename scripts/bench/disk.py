"""Allocated sizes for benchmark files and directories."""

from __future__ import annotations

import os
import stat
from pathlib import Path

INPUT_CACHE_ISO_METRIC = "input_cache_iso_bytes"
INPUT_CACHE_CLOUDIMG_METRIC = "input_cache_cloudimg_bytes"
INPUT_CACHE_APT_METRIC = "input_cache_apt_bytes"


def allocated_bytes(info: os.stat_result) -> int:
    blocks = getattr(info, "st_blocks", None)
    return blocks * 512 if blocks is not None else info.st_size


def allocated_tree_bytes(root: Path) -> int | None:
    """Sum a live directory's allocated bytes, counting each hard link once.

    Symlinks contribute only their own allocation. Missing or unreadable
    entries are skipped; a root that cannot be statted returns None.
    """
    try:
        info = root.lstat()
    except OSError:
        return None
    if not stat.S_ISDIR(info.st_mode):
        return None

    total = allocated_bytes(info)
    pending = [os.fspath(root)]
    seen: set[tuple[int, int]] = set()
    while pending:
        directory = pending.pop()
        try:
            if os.path.islink(directory):  # It may have been replaced since enumeration.
                continue
            with os.scandir(directory) as entries:
                for entry in entries:
                    try:
                        info = entry.stat(follow_symlinks=False)
                    except OSError:
                        continue
                    if stat.S_ISDIR(info.st_mode):
                        pending.append(entry.path)
                    elif info.st_nlink > 1:
                        inode = (info.st_dev, info.st_ino)
                        if inode in seen:
                            continue
                        seen.add(inode)
                    total += allocated_bytes(info)
        except OSError:
            continue
    return total
