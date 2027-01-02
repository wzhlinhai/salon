"""Gate summaries preserve file order and report incomplete records."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

GATE = Path(__file__).with_name('gate.py').resolve()


class SummaryTests(unittest.TestCase):
    def test_summary_order_prefix_and_interrupted(self):
        with tempfile.TemporaryDirectory() as folder:
            records = [dict(label='backend-last', exit=1, seconds=2.5),
                       dict(label='admin', exit=0, seconds=3),
                       dict(label='backend-first', seconds=0.25),
                       dict(label='backend-null', exit=None, seconds=0)]
            (Path(folder) / 'gates.jsonl').write_text(''.join(json.dumps(r) + '\n' for r in records))
            command = [sys.executable, str(GATE), '--summary', folder]
            result = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0)
            self.assertEqual(result.stderr, '')
            lines = ['backend-last exit=1 seconds=2.5', 'admin exit=0 seconds=3',
                     'backend-first exit=interrupted seconds=0.25', 'backend-null exit=interrupted seconds=0']
            self.assertEqual(result.stdout.splitlines(), lines)
            filtered = subprocess.run(command + ['--prefix', 'backend-'], capture_output=True, text=True)
            self.assertEqual(filtered.returncode, 0)
            self.assertEqual(filtered.stdout.splitlines(), [lines[0], *lines[2:]])
            self.assertEqual(filtered.stderr, '')

    def test_summary_argument_in_gate_command_is_passed_through(self):
        with tempfile.TemporaryDirectory() as folder:
            result = subprocess.run([sys.executable, str(GATE), folder, 'passthrough', '--',
                                     sys.executable, '-c', 'import sys; print(sys.argv[1])', '--summary'],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            record = json.loads(result.stdout)
            self.assertEqual(record['exit'], 0)
            self.assertEqual((Path(folder) / 'passthrough.log').read_text(), '--summary\n')

    def test_missing_and_empty(self):
        with tempfile.TemporaryDirectory() as folder:
            command = [sys.executable, str(GATE), '--summary', folder]
            missing = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual((missing.returncode, missing.stdout, missing.stderr), (2, '', ''))
            (Path(folder) / 'gates.jsonl').touch()
            empty = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual((empty.returncode, empty.stdout, empty.stderr), (0, '', ''))


class HeavyLockTests(unittest.TestCase):
    def run_gate(self, folder, label, script, env):
        return subprocess.Popen([sys.executable, str(GATE), folder, label, '--', 'sh', '-c', script],
                                stdout=subprocess.PIPE, text=True, env=env)

    def test_heavy_gates_wait_for_each_other_and_light_gates_do_not(self):
        with tempfile.TemporaryDirectory() as folder:
            env = dict(os.environ, GATE_HEAVY_LOCK=str(Path(folder) / 'heavy.lock'), GATE_HEAVY_SLOTS='1')
            first = self.run_gate(folder, 'first', 'sleep 1; : go test', env)
            time.sleep(0.3)
            second = self.run_gate(folder, 'second', ': mutchecks.py', env)
            light = self.run_gate(folder, 'light', ': npm run lint', env)
            records = {}
            for process in (first, second, light):
                out, _ = process.communicate()
                record = json.loads(out)
                records[record['label']] = record
            self.assertLess(records['first']['lock_wait'], 0.4)
            self.assertGreater(records['second']['lock_wait'], 0.4)
            self.assertNotIn('lock_wait', records['light'])

    def run_all(self, *processes):
        records = {}
        for process in processes:
            out, _ = process.communicate()
            record = json.loads(out)
            records[record['label']] = record
        return records

    def test_second_slot_runs_alongside_when_memory_allows(self):
        with tempfile.TemporaryDirectory() as folder:
            env = dict(os.environ, GATE_HEAVY_LOCK=str(Path(folder) / 'heavy.lock'),
                       GATE_HEAVY_SLOTS='2', GATE_HEAVY_MEM_FLOOR_MB='0')
            first = self.run_gate(folder, 'first', 'sleep 1; : go test', env)
            time.sleep(0.3)
            second = self.run_gate(folder, 'second', ': mutchecks.py', env)
            records = self.run_all(first, second)
            self.assertEqual(records['first']['slot'], 0)
            self.assertLess(records['first']['lock_wait'], 0.4)
            self.assertEqual(records['second']['slot'], 1)
            self.assertLess(records['second']['lock_wait'], 0.4)

    def test_second_slot_waits_when_memory_is_low(self):
        with tempfile.TemporaryDirectory() as folder:
            env = dict(os.environ, GATE_HEAVY_LOCK=str(Path(folder) / 'heavy.lock'),
                       GATE_HEAVY_SLOTS='2', GATE_HEAVY_MEM_FLOOR_MB=str(10 ** 9))
            first = self.run_gate(folder, 'first', 'sleep 1; : go test', env)
            time.sleep(0.3)
            second = self.run_gate(folder, 'second', ': go test', env)
            records = self.run_all(first, second)
            self.assertEqual(records['second']['slot'], 0)
            self.assertGreater(records['second']['lock_wait'], 0.4)

    def test_e2e_takes_every_slot(self):
        with tempfile.TemporaryDirectory() as folder:
            env = dict(os.environ, GATE_HEAVY_LOCK=str(Path(folder) / 'heavy.lock'),
                       GATE_HEAVY_SLOTS='2', GATE_HEAVY_MEM_FLOOR_MB='0')
            first = self.run_gate(folder, 'first', 'sleep 1; : go test', env)
            time.sleep(0.3)
            e2e = self.run_gate(folder, 'e2e', ': npm run e2e', env)
            records = self.run_all(first, e2e)
            self.assertEqual(records['e2e']['slot'], -1)
            self.assertGreater(records['e2e']['lock_wait'], 0.4)

    def test_heavy_lock_reentry_marker_passes_through(self):
        heavy_lock = GATE.with_name('heavy_lock.py')
        with tempfile.TemporaryDirectory() as folder:
            lock_path = Path(folder) / 'heavy.lock'
            env = dict(os.environ, GATE_HEAVY_LOCK=str(lock_path))
            # Hold slot 0 via gate.py and invoke heavy_lock.py --exec inside it (same SALON_HEAVY_LOCK_HELD).
            res = subprocess.run(
                [sys.executable, str(GATE), folder, 'reentry', '--',
                 sys.executable, str(heavy_lock), '--exec', '--',
                 sys.executable, '-c', 'print("reentered")'],
                capture_output=True, text=True, env=env, timeout=5,
            )
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual((Path(folder) / 'reentry.log').read_text(), 'reentered\n')

    def test_heavy_lock_exec_waits_for_gate(self):
        heavy_lock = GATE.with_name('heavy_lock.py')
        with tempfile.TemporaryDirectory() as folder:
            lock_path = Path(folder) / 'heavy.lock'
            env = dict(os.environ, GATE_HEAVY_LOCK=str(lock_path), GATE_HEAVY_SLOTS='1')
            first = self.run_gate(folder, 'first', 'sleep 0.8; : go test', env)
            time.sleep(0.25)
            start = time.monotonic()
            res = subprocess.run(
                [sys.executable, str(heavy_lock), '--exec', '--', 'sh', '-c', 'echo done'],
                capture_output=True, text=True, env=env, timeout=5,
            )
            elapsed = time.monotonic() - start
            first.communicate()
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(res.stdout, 'done\n')
            self.assertIn('waiting for heavy lock', res.stderr)
            self.assertGreater(elapsed, 0.35)


if __name__ == '__main__':
    unittest.main()
