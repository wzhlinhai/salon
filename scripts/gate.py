#!/usr/bin/env python3
"""Run a gate and keep its complete output and exit status for review.

Usage: scripts/gate.py <log-dir> <label> [--cwd <dir>] -- <command...>
Summary: scripts/gate.py --summary <log-dir> [--prefix <label-prefix>]
Print label, exit (or interrupted), seconds in record order; missing gates.jsonl exits 2.
Example: scripts/gate.py .dev/codex/my-task lint --cwd admin -- npm run lint

Paths are relative to the directory where you invoke this script. The command
runs directly, without a shell, pipes or output filtering. Both stdout and stderr
go to <log-dir>/<label>.log (overwritten when that label is reused). A JSON record
with label, absolute cwd, command, exit and elapsed seconds is printed and appended
to <log-dir>/gates.jsonl. Artifact collection runs only when command[0], or
command[1] immediately after a Python interpreter, has basename mutchecks.py.
Only reported logs=<dir> directories named mutchecks-* directly inside this
repository's .dev/codex/<task>/ are moved to <log-dir>/<label>-<dirname> and
listed in the record's artifacts array. Move failures are recorded in
artifact_errors; the record is still written and the command's exit preserved.
Use a fresh label for each run to keep its output. This script exits with the
command's exit code; a command terminated by a signal exits with 128 + signal.

Heavy gates share a few slots: a command whose text mentions go test, mutchecks,
mutcheck.sh, dev.sh or e2e first takes a slot lock and waits while all slots are
held, because they compete for Docker, memory and the CPU and time out under load.
Slot 0 is .dev/heavy.lock itself (GATE_HEAVY_LOCK overrides the path), so a
mutchecks.py or mutcheck.sh started outside gate.py still waits for it; slot i
is the same path with ".i" appended. GATE_HEAVY_SLOTS sets the number of slots
(default 3). Slot 0 is always usable; a gate only takes slot 1 or higher while
MemAvailable is at least GATE_HEAVY_MEM_FLOOR_MB (default 6144), so extra gates
start only when memory allows. dev.sh and e2e share ports and the database, so
they take every slot. The record's lock_wait gives the seconds spent waiting and
slot the slot taken (-1 for every slot). While holding it, gate.py exports
SALON_HEAVY_LOCK_HELD so mutchecks.py and mutcheck.sh do not lock again and
deadlock.
"""
import argparse
import fcntl
import os
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

HEAVY = re.compile(r'\bgo test\b|mutchecks\.py|mutcheck\.sh|dev\.sh|\be2e\b')
HEAVY_LOCK_MARKER = 'SALON_HEAVY_LOCK_HELD'
EXCLUSIVE = re.compile(r'dev\.sh|\be2e\b')
DEFAULT_SLOTS = 3
DEFAULT_MEM_FLOOR_MB = 6144
SLOT_POLL_SECONDS = 2


def env_int(name, default):
    try:
        return int(os.environ.get(name) or default)
    except ValueError:
        return default


def mem_available_mb():
    try:
        with open('/proc/meminfo') as meminfo:
            for line in meminfo:
                if line.startswith('MemAvailable:'):
                    return int(line.split()[1]) // 1024
    except OSError:
        pass
    return 0


def take_slot(path, exclusive):
    """Return the open slot files and the slot taken (-1 when every slot is held)."""
    paths = [path] + [Path(f'{path}.{i}') for i in range(1, max(1, env_int('GATE_HEAVY_SLOTS', DEFAULT_SLOTS)))]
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    if sys.argv[1:2] == ['--summary']:
        parser.add_argument('--summary', type=Path, required=True)
        parser.add_argument('--prefix', default='')
        args = parser.parse_args()
        records = args.summary / 'gates.jsonl'
        if not records.is_file():
            return 2
        for line in records.read_text().splitlines():
            record = json.loads(line)
            if record['label'].startswith(args.prefix):
                code = record.get('exit')
                print(f"{record['label']} exit={code if code is not None else 'interrupted'} seconds={record['seconds']}")
        return 0
    parser.add_argument('log_dir', type=Path)
    parser.add_argument('label')
    parser.add_argument('--cwd', type=Path, default=Path.cwd())
    if '--' not in sys.argv[1:]:
        parser.error('separate the command with --')
    separator = sys.argv.index('--')
    args = parser.parse_args(sys.argv[1:separator])
    command = sys.argv[separator + 1:]
    if not command:
        parser.error('a command is required after --')
    if args.label in ('.', '..') or Path(args.label).name != args.label:
        parser.error('label must be a filename without directories')
    folder = args.log_dir.resolve()
    folder.mkdir(parents=True, exist_ok=True)
    cwd = args.cwd.resolve()
    log = folder / (args.label + '.log')
    lock = None
    lock_path = None
    slot = None
    waited = 0.0
    text = ' '.join(command)
    if HEAVY.search(text):
        path = Path(os.environ.get('GATE_HEAVY_LOCK') or Path(__file__).resolve().parents[1] / '.dev/heavy.lock').resolve()
        path.parent.mkdir(parents=True, exist_ok=True)
        begin = time.monotonic()
        lock, slot = take_slot(path, bool(EXCLUSIVE.search(text)))
        waited = round(time.monotonic() - begin, 2)
        lock_path = str(path)
    child_env = None
    if lock_path is not None:
        child_env = dict(os.environ)
        child_env[HEAVY_LOCK_MARKER] = lock_path
    start = time.monotonic()
    with log.open('w') as output:
        try:
            code = subprocess.run(command, cwd=cwd, env=child_env, stdout=output,
                                  stderr=subprocess.STDOUT).returncode
        except OSError as exc:
            output.write(str(exc) + '\n')
            code = 127
    for handle in lock or []:
        handle.close()
    if code < 0:
        code = 128 - code
    record = dict(label=args.label, cwd=str(cwd), command=command, exit=code,
                  seconds=round(time.monotonic() - start, 2))
    if lock:
        record['lock_wait'] = waited
        record['slot'] = slot
    runs_mutchecks = Path(command[0]).name == 'mutchecks.py' or (
        len(command) > 1 and re.fullmatch(r'python(?:\d+(?:\.\d+)*)?(?:\.exe)?', Path(command[0]).name)
        and Path(command[1]).name == 'mutchecks.py')
    if runs_mutchecks:
        artifacts = []
        artifact_errors = []
        codex = Path(__file__).resolve().parents[1] / '.dev/codex'
        for original in dict.fromkeys(re.findall(r'^logs=(.+)$', log.read_text(errors='replace'), re.M)):
            source = Path(original)
            if not source.is_absolute():
                source = cwd / source
            target = folder / (args.label + '-' + source.name)
            try:
                source = source.resolve()
                if not (source.name.startswith('mutchecks-') and source.parent.parent == codex
                        and source.is_dir()):
                    continue
                shutil.move(str(source), str(target))
                artifacts.append(str(target))
            except (OSError, shutil.Error) as exc:
                artifact_errors.append(dict(source=str(source), target=str(target), error=str(exc)))
        record['artifacts'] = artifacts
        if artifact_errors:
            record['artifact_errors'] = artifact_errors
    with (folder / 'gates.jsonl').open('a') as output:
        output.write(json.dumps(record, ensure_ascii=False) + '\n')
    print(json.dumps(record, ensure_ascii=False), flush=True)
    return code


if __name__ == '__main__':
    sys.exit(main())
