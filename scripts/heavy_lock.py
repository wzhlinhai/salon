#!/usr/bin/env python3
"""Single shared implementation of the heavy-task flock protocol.

Used by:
- scripts/gate.py (multi-slot locking with MemAvailable floor & exclusive mode)
- backend/scripts/mutchecks.py (single-file lock via acquire())
- backend/scripts/mutcheck.sh (CLI --exec wrapper)

The lock file path, SALON_HEAVY_LOCK_HELD re-entrancy marker, and semantics
are preserved identically so processes running inside or outside gate.py
coordinate on the exact same lock file.
"""
import fcntl
import os
from pathlib import Path
import signal
import subprocess
import sys
import time

LOCK_ENV = 'GATE_HEAVY_LOCK'
LOCK_MARKER = 'SALON_HEAVY_LOCK_HELD'
DEFAULT_LOCK_RELPATH = '.dev/heavy.lock'
DEFAULT_SLOTS = 3
DEFAULT_MEM_FLOOR_MB = 6144
SLOT_POLL_SECONDS = 2


def env_int(name, default):
    """Parse a positive/integer environment variable, falling back to default."""
    try:
        return int(os.environ.get(name) or default)
    except ValueError:
        return default


def mem_available_mb():
    """Return Linux MemAvailable in MiB, or 0 if unavailable."""
    try:
        with open('/proc/meminfo') as meminfo:
            for line in meminfo:
                if line.startswith('MemAvailable:'):
                    return int(line.split()[1]) // 1024
    except OSError:
        pass
    return 0


def resolve_lock_path(repo_root=None):
    """Return the resolved heavy-lock path honoring GATE_HEAVY_LOCK."""
    override = os.environ.get(LOCK_ENV)
    if override:
        return Path(override).resolve()
    root = Path(repo_root) if repo_root is not None else Path(__file__).resolve().parents[1]
    return (root / DEFAULT_LOCK_RELPATH).resolve()


def is_held(lock_path):
    """Return True when SALON_HEAVY_LOCK_HELD already names lock_path."""
    marker = os.environ.get(LOCK_MARKER)
    if not marker:
        return False
    return Path(marker).resolve() == Path(lock_path).resolve()


def take_slot(path, exclusive=False):
    """Acquire one slot lock (or every slot when exclusive=True).

    Returns (list_of_open_handles, slot_index). slot_index is -1 when every
    slot is held exclusively.
    """
    path = Path(path).resolve()
    path.parent.mkdir(parents=True, exist_ok=True)
    slot_count = max(1, env_int('GATE_HEAVY_SLOTS', DEFAULT_SLOTS))
    paths = [path] + [Path(f'{path}.{i}') for i in range(1, slot_count)]
    if exclusive:
        held = []
        for slot in paths:
            handle = slot.open('w')
            fcntl.flock(handle, fcntl.LOCK_EX)
            held.append(handle)
        return held, -1
    floor = env_int('GATE_HEAVY_MEM_FLOOR_MB', DEFAULT_MEM_FLOOR_MB)
    while True:
        for index, slot in enumerate(paths):
            if index > 0 and mem_available_mb() < floor:
                break
            handle = slot.open('w')
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                handle.close()
                continue
            return [handle], index
        time.sleep(SLOT_POLL_SECONDS)


def acquire(lock_path=None, repo_root=None, quiet=False):
    """Acquire slot 0 lock unless SALON_HEAVY_LOCK_HELD already holds it.

    Returns the open file handle (caller must close it), or None when re-entering.
    """
    path = resolve_lock_path(repo_root) if lock_path is None else Path(lock_path).resolve()
    if is_held(path):
        return None
    path.parent.mkdir(parents=True, exist_ok=True)
    handle = path.open('w')
    try:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        if not quiet:
            print(f'waiting for heavy lock {path}', file=sys.stderr, flush=True)
        fcntl.flock(handle, fcntl.LOCK_EX)
    os.environ[LOCK_MARKER] = str(path)
    return handle


def _exec_under_lock(command):
    if not command:
        print('usage: heavy_lock.py --exec -- <command...>', file=sys.stderr)
        return 2
    path = resolve_lock_path()
    previous_marker = os.environ.get(LOCK_MARKER)
    handle = acquire(lock_path=path)
    env = dict(os.environ)
    env[LOCK_MARKER] = str(path)
    proc = None

    def forward(signum, _frame):
        if proc is not None and proc.poll() is None:
            proc.send_signal(signum)

    old_handlers = {}
    for sig in (signal.SIGINT, signal.SIGTERM):
        old_handlers[sig] = signal.signal(sig, forward)
    try:
        proc = subprocess.Popen(command, env=env)
        code = proc.wait()
        return 128 - code if code < 0 else code
    except OSError as exc:
        print(str(exc), file=sys.stderr)
        return 127
    finally:
        for sig, handler in old_handlers.items():
            signal.signal(sig, handler)
        if handle is not None:
            handle.close()
            if previous_marker is None:
                os.environ.pop(LOCK_MARKER, None)
            else:
                os.environ[LOCK_MARKER] = previous_marker


def main(argv=None):
    args = list(sys.argv[1:] if argv is None else argv)
    if args[:1] == ['--exec']:
        rest = args[1:]
        if rest[:1] == ['--']:
            rest = rest[1:]
        return _exec_under_lock(rest)
    print('usage: heavy_lock.py --exec -- <command...>', file=sys.stderr)
    return 2


if __name__ == '__main__':
    sys.exit(main())
