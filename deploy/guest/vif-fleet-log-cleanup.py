#!/usr/bin/env python3
"""Apply bounded retention only when the fleet log directory is tmpfs."""

import os
import re
import stat
import subprocess
import sys
import time

LOG_DIR = "/var/log/vif/fleet"
ROUTER = "/usr/local/bin/vif-router"
KEEP_ROTATED = 2
ROTATED_GRACE_SECONDS = 5 * 60
# A file quiet this long past a session's deadline, the router's -lifetime, is an
# ended session's, so the tmpfs holds live sessions and the ones that just ended
STALE_PAST_LIFETIME_SECONDS = 15 * 60
SESSION = r"[a-z0-9](?:[a-z0-9-]*[a-z0-9])?"
ACTIVE = re.compile(rf"^{SESSION}\.jsonl$")
ROTATED = re.compile(
    rf"^({SESSION})_[0-9]{{6}}_[0-9]{{6}}(?:_[0-9]+)?\.jsonl$"
)


def lifetime_seconds() -> float | None:
    """The router's -lifetime as its binary reads the unit's router.env; None unread."""
    try:
        result = subprocess.run(
            [ROUTER, "settings"], check=False, capture_output=True, text=True
        )
    except OSError:  # a binary that will not run gives no answer either
        return None
    for line in result.stdout.splitlines() if result.returncode == 0 else []:
        name, _, value = line.partition("=")
        if name == "VIF_ROUTER_LIFETIME":
            units = {"h": 3600, "m": 60, "s": 1}
            parts = re.findall(r"([0-9.]+)([hms])", value)
            return sum(float(n) * units[u] for n, u in parts)
    return None


def main() -> int:
    result = subprocess.run(
        ["/usr/bin/findmnt", "-rn", "-o", "FSTYPE", "--target", LOG_DIR],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0 or result.stdout.strip() != "tmpfs":
        print(f"refusing cleanup: {LOG_DIR} is not tmpfs", file=sys.stderr)
        return 1
    # Rotations are pruned whatever the router answers; a quiet file only past a
    # deadline, which a lifetime of 0 sets none of.
    lifetime = lifetime_seconds()
    if lifetime is None:
        print(f"{ROUTER} settings gave no lifetime: quiet files are kept", file=sys.stderr)
    stale_after = lifetime + STALE_PAST_LIFETIME_SECONDS if lifetime else None

    directory = os.open(LOG_DIR, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
    now = time.time_ns()
    stale = []
    rotated = {}
    try:
        with os.scandir(directory) as entries:
            for entry in entries:
                match = ROTATED.fullmatch(entry.name)
                if not match and not ACTIVE.fullmatch(entry.name):
                    continue
                info = entry.stat(follow_symlinks=False)
                if not stat.S_ISREG(info.st_mode):
                    continue
                age = (now - info.st_mtime_ns) / 1_000_000_000
                item = (entry.name, info.st_mtime_ns, info.st_size, age)
                if stale_after is not None and age >= stale_after:
                    stale.append(item)
                elif match:
                    rotated.setdefault(match.group(1), []).append(item)

        remove = {item[0]: item for item in stale}
        for files in rotated.values():
            files.sort(key=lambda item: (item[1], item[0]), reverse=True)
            for item in files[KEEP_ROTATED:]:
                if item[3] >= ROTATED_GRACE_SECONDS:
                    remove[item[0]] = item

        removed_files = 0
        removed_bytes = 0
        failed = False
        for name, _, size, _ in remove.values():
            try:
                os.unlink(name, dir_fd=directory)
                removed_files += 1
                removed_bytes += size
            except FileNotFoundError:
                continue
            except OSError as exc:
                failed = True
                print(f"cannot remove {name}: {exc}", file=sys.stderr)
        print(f"removed_files={removed_files} removed_bytes={removed_bytes}")
        return int(failed or lifetime is None)
    finally:
        os.close(directory)


if __name__ == "__main__":
    raise SystemExit(main())
