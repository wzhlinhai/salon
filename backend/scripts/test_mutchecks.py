"""Tooling tests: no Go toolchain, Docker, or network required."""
from contextlib import contextmanager
import importlib.util
import io
import json
import os
import shutil
import signal
import socket
import sys
import time
from pathlib import Path
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch

SPEC = importlib.util.spec_from_file_location('mutchecks', Path(__file__).with_name('mutchecks.py'))
mutchecks = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mutchecks)

TEST_TEMP_ROOT = None


class FakeSharedServers:
    """Record worker servers without starting Docker in tooling tests."""

    def __init__(self, count):
        self.dsns = [f'postgres://test/{index}' for index in range(count)]

    def start(self, timeout=60):
        return self

    def dsn(self, index):
        return self.dsns[index % len(self.dsns)]

    def close(self):
        pass


def setUpModule():
    global TEST_TEMP_ROOT
    base = mutchecks.ROOT / '.dev'
    base.mkdir(parents=True, exist_ok=True)
    TEST_TEMP_ROOT = tempfile.mkdtemp(prefix='test-mutchecks-', dir=base)
    # Worker subprocesses check the real filesystem; /tmp is a small tmpfs here.
    tempfile.tempdir = TEST_TEMP_ROOT


def tearDownModule():
    tempfile.tempdir = None
    if TEST_TEMP_ROOT is not None:
        shutil.rmtree(TEST_TEMP_ROOT, ignore_errors=True)


@contextmanager
def temp_root(dir=None):
    with tempfile.TemporaryDirectory(dir=dir) as folder:
        yield Path(folder)


def relaxed_disk_headroom():
    """Let subprocess tests run on CI filesystems with less than 20 GB free."""
    return patch.dict(os.environ, {mutchecks.DISK_HEADROOM_ENV: '1'})


def git(root, *args):
    return subprocess.check_output(['git', *args], cwd=root, stderr=subprocess.STDOUT)


def init_repo(root):
    git(root, 'init', '-q')
    (root / '.gitignore').write_text('.dev/\nlogs/\n')


def stage_fixture(root):
    git(root, 'add', '.')


def commit_fixture(root):
    stage_fixture(root)
    subprocess.check_output(
        ['git', '-c', 'user.email=test@example.com', '-c', 'user.name=Test', 'commit', '-q', '-m', 'initial'],
        cwd=root)


def write(path, content):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content)
    return path


def write_exec(path, content):
    write(path, content)
    path.chmod(0o755)
    return path


def bin_dir_env(binary, base=None):
    source = os.environ if base is None else base
    return {'PATH': str(binary) + os.pathsep + source['PATH']}


def env_without(*keys, **extra):
    env = {key: value for key, value in os.environ.items() if key not in keys}
    env.update(extra)
    return env


def go_entry(name='guard', file='guard', original='original', replacement='mutated',
             guards=('TestGuard',), packages=('a',), step='1'):
    return dict(kind='go', step=step, name=name, file=file, original=original,
                replacement=replacement, guards=list(guards), packages=list(packages))


def migration_entry(name, file, original):
    return go_entry(name=name, file=file, original=original, replacement=original + ' -- mutated')


query_entry = migration_entry


def write_manifest(root, entries, rel='.dev/codex/a/manifest.py'):
    return write(root / rel, entries if isinstance(entries, str) else 'ENTRIES = ' + repr(entries))


def invoke_main(root, *args, free=1 << 40, disk_usage=None):
    usage = (patch.object(mutchecks.shutil, 'disk_usage', side_effect=disk_usage)
             if disk_usage is not None else
             patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=free)))
    with patch.object(mutchecks, 'ROOT', root), \
            patch.object(mutchecks, 'SharedServers', FakeSharedServers), \
            patch.object(sys, 'argv', ['mutchecks.py', *args]), \
            patch('sys.stdout', new=io.StringIO()) as output, \
            patch('sys.stderr', new=io.StringIO()) as error, usage:
        code = mutchecks.main()
    return code, output.getvalue(), error.getvalue()


def copy_mutcheck_sh(root):
    target = root / 'backend/scripts/mutcheck.sh'
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(Path(__file__).with_name('mutcheck.sh'), target)
    heavy_dst = root / 'scripts/heavy_lock.py'
    heavy_dst.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(Path(__file__).resolve().parents[2] / 'scripts/heavy_lock.py', heavy_dst)
    return target


def setup_shell_fixture(root, go_body=None, target='guard.go', content='original'):
    script = copy_mutcheck_sh(root)
    target_path = write(root / target, content)
    if go_body is not None:
        write_exec(root / 'bin/go', go_body)
    return script, target_path


def setup_worker_repo(root, worker_script, guard_text='original', with_manifest=True, with_logs=True):
    init_repo(root)
    write(root / 'guard', guard_text)
    write(root / 'backend/scripts/mutchecks.py', worker_script)
    for mod in ('sql_tables.py', 'mutcheck_select.py'):
        dst = root / 'backend/scripts' / mod
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(Path(__file__).with_name(mod), dst)
    heavy_dst = root / 'scripts/heavy_lock.py'
    heavy_dst.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(Path(__file__).resolve().parents[2] / 'scripts/heavy_lock.py', heavy_dst)
    stage_fixture(root)
    manifest = write_manifest(root, [], 'manifest.py') if with_manifest else None
    logs = root / 'logs'
    if with_logs:
        logs.mkdir(exist_ok=True)
    return manifest, logs


def build_signal_fixture(root, manifests=('a',), patch_script=None, commit=False):
    init_repo(root)
    text = Path(mutchecks.__file__).read_text()
    text = text.replace('selected = affected_entries(selected, args.since, summary=summary, whole_file=args.whole_file)', 'selected = selected')
    text = text.replace('selected = affected_entries(selected, args.since, whole_file=args.whole_file)', 'selected = selected')
    if patch_script is not None:
        text = patch_script(text)
    script = write(root / 'backend/scripts/mutchecks.py', text)
    for mod in ('sql_tables.py', 'mutcheck_select.py'):
        dst = root / 'backend/scripts' / mod
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(Path(__file__).with_name(mod), dst)
    heavy_dst = root / 'scripts/heavy_lock.py'
    heavy_dst.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(Path(__file__).resolve().parents[2] / 'scripts/heavy_lock.py', heavy_dst)
    write_exec(root / 'backend/scripts/mutcheck.sh',
               '#!/bin/bash\nprintf mutated > "$3"\nmkdir -p .dev\ntouch .dev/ready\nsleep 30\n')
    write(root / 'guard', 'original')
    (commit_fixture if commit else stage_fixture)(root)
    write_exec(root / 'bin/go', '#!/bin/sh\nexit 0\n')
    entry = go_entry()
    for name in manifests:
        write_manifest(root, [entry], f'.dev/codex/{name}/manifest.py')
    return script


def wait_for_path(path, process, timeout=10):
    deadline = time.monotonic() + timeout
    while not path.exists() and process.poll() is None and time.monotonic() < deadline:
        time.sleep(0.02)
    return path.exists()


def second_check_low_disk():
    checks = []

    def disk_usage(path):
        checks.append(path)
        return Mock(free=(1 << 40) if len(checks) == 1 else mutchecks.DISK_HEADROOM - 1)

    return disk_usage


def removed_containers(log_path):
    return [call for call in log_path.read_text().splitlines() if call.startswith('rm -f')]


class ManifestTests(unittest.TestCase):
    def load(self, source):
        with temp_root() as root:
            return mutchecks.load_manifest(write(root / 'manifest.py', source))

    def test_allowed_forms(self):
        values = self.load('''"""Data only."""
ENTRIES = [{'name': 'first'}]
ENTRIES += [{'name': 'second'}]
ENTRIES.append({'name': 'third'})
ENTRIES.extend([{'name': 'fourth'}])
SKIPPED = [('1', 'a', 'reason')]
SKIPPED += [('1', 'b', 'reason')]
SKIPPED.append(('1', 'c', 'reason'))
SKIPPED.extend([('1', 'd', 'reason')])
''')
        self.assertEqual([e['name'] for e in values['ENTRIES']], ['first', 'second', 'third', 'fourth'])
        self.assertEqual([e[1] for e in values['SKIPPED']], ['a', 'b', 'c', 'd'])

    def test_rejects_code_and_non_literals(self):
        for statement in ('for entry in ENTRIES:\n    pass',
                          'print("executed")', 'ENTRIES = list()',
                          'ENTRIES = [unknown]', 'ENTRIES.append(dict())',
                          'ENTRIES += [unknown]', 'OTHER = []',
                          'ENTRIES[0] = {}', 'ENTRIES.extend([], bad=True)'):
            with self.subTest(statement=statement):
                with self.assertRaisesRegex(ValueError, r'manifest.py:2: only literal ENTRIES/SKIPPED statements are allowed; edit the entry in place'):
                    self.load('ENTRIES = []\n' + statement)


class ManifestEditTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name)
        self.path = self.root / 'manifest.py'
        self.value = self.root / 'value'
        (self.root / 'guard').write_text('原文\n')
        self.entry = go_entry(original='原文', replacement='changed')

    def invoke(self, *args):
        return invoke_main(self.root, *args)

    def test_set_preserves_other_bytes_in_each_literal_form(self):
        for form in ('ENTRIES = [{entry}]', 'ENTRIES = []\nENTRIES += [{entry}]',
                     'ENTRIES = []\nENTRIES.append({entry})',
                     'ENTRIES = []\nENTRIES.extend([{entry}])'):
            with self.subTest(form=form):
                source = ('# 中文 comment\r\n' + form.format(entry=repr(self.entry)) + ' # keep\r\n').encode()
                self.path.write_bytes(source)
                self.value.write_text('new replacement\n')
                code, _, error = self.invoke('--set', str(self.path), 'guard', 'replacement', str(self.value))
                self.assertEqual(code, 0, error)
                self.assertEqual(self.path.read_bytes(), source.replace(b"'changed'", b"'new replacement'"))

    def test_multiline_literal_span_and_effective_assignment(self):
        source = ("ENTRIES = [{'name': 'discarded'}]\nSKIPPED = []\n"
                  "ENTRIES = [" + repr(self.entry).replace("'changed'", "\"\"\"old\nreplacement\"\"\"") + "] # keep\n")
        self.path.write_text(source)
        self.value.write_text('new\nreplacement')
        code, _, error = self.invoke('--set', str(self.path), 'guard', 'replacement', str(self.value))
        self.assertEqual(code, 0, error)
        self.assertEqual(self.path.read_text(), source.replace('\"\"\"old\nreplacement\"\"\"', repr('new\nreplacement')))

    def test_step_name_disambiguates_and_guards_are_json(self):
        second = dict(self.entry, step='2')
        self.path.write_text('ENTRIES = ' + repr([self.entry, second]))
        self.value.write_text('["TestOther", "TestGuard"]\n')
        code, _, error = self.invoke('--set', str(self.path), '2/guard', 'guards', str(self.value))
        self.assertEqual(code, 0, error)
        entries = mutchecks.load_manifest(self.path)['ENTRIES']
        self.assertEqual(entries[0]['guards'], ['TestGuard'])
        self.assertEqual(entries[1]['guards'], ['TestOther', 'TestGuard'])

    def test_ambiguous_name_leaves_bytes_unchanged(self):
        self.path.write_text('ENTRIES = ' + repr([self.entry, dict(self.entry, step='2')]))
        before = self.path.read_bytes()
        self.value.write_text('new')
        code, _, error = self.invoke('--set', str(self.path), 'guard', 'replacement', str(self.value))
        self.assertEqual(code, 1)
        self.assertIn('found 2', error)
        self.assertEqual(self.path.read_bytes(), before)

    def test_rejected_edits_leave_bytes_unchanged(self):
        self.path.write_text('ENTRIES = ' + repr([self.entry]))
        before = self.path.read_bytes()
        for field, value in [('original', 'missing'), ('guards', '{}')]:
            with self.subTest(field=field):
                self.value.write_text(value)
                code, _, _ = self.invoke('--set', str(self.path), 'guard', field, str(self.value))
                self.assertEqual(code, 1)
                self.assertEqual(self.path.read_bytes(), before)
        self.value.write_text(json.dumps([self.entry, dict(self.entry, original='missing')]))
        code, _, error = self.invoke('--append', str(self.path), str(self.value))
        self.assertEqual(code, 1)
        self.assertIn('original occurs 0 times', error)
        self.assertEqual(self.path.read_bytes(), before)
        self.value.write_text('[{}]')
        code, _, _ = self.invoke('--append', str(self.path), str(self.value))
        self.assertEqual(code, 1)
        self.assertEqual(self.path.read_bytes(), before)
        self.path.write_text('ENTRIES = []\nprint("no code")')
        before = self.path.read_bytes()
        code, _, _ = self.invoke('--append', str(self.path), str(self.value))
        self.assertEqual(code, 1)
        self.assertEqual(self.path.read_bytes(), before)

    def test_text_newline_rule_and_packages_json(self):
        for old, value, expected in [('changed', 'new\n', 'new'),
                                     ('changed\n', 'new\n', 'new\n'),
                                     ('changed', 'new\n\n', 'new\n\n'),
                                     ('changed', 'new', 'new')]:
            with self.subTest(old=old, value=value):
                self.path.write_text('ENTRIES = ' + repr([dict(self.entry, replacement=old)]))
                self.value.write_text(value)
                code, _, error = self.invoke('--set', str(self.path), 'guard', 'replacement', str(self.value))
                self.assertEqual(code, 0, error)
                self.assertEqual(mutchecks.load_manifest(self.path)['ENTRIES'][0]['replacement'], expected)
        self.value.write_text('["./internal/dbtest"]')
        code, _, error = self.invoke('--set', str(self.path), 'guard', 'packages', str(self.value))
        self.assertEqual(code, 0, error)
        self.assertEqual(mutchecks.load_manifest(self.path)['ENTRIES'][0]['packages'], ['./internal/dbtest'])

    def test_append_python_literals_preserves_prefix(self):
        before = b'ENTRIES = [] # keep'
        self.path.write_bytes(before)
        self.value.write_text(json.dumps([self.entry]))
        code, _, error = self.invoke('--append', str(self.path), str(self.value))
        self.assertEqual(code, 0, error)
        self.assertEqual(self.path.read_bytes(), before + ('\nENTRIES.extend(' + repr([self.entry]) + ')\n').encode())
        self.assertEqual(mutchecks.load_manifest(self.path)['ENTRIES'], [self.entry])


class AllManifestTests(unittest.TestCase):
    def test_requires_since_for_real_runs_and_rejects_names(self):
        for args in ([], ['--jobs', '2'], ['--whole-file'], ['--locate', '--whole-file'],
                     ['--since', 'main', 'unknown'],
                     ['--since', 'main', 'unknown', 'other']):
            with self.subTest(args=args), temp_root() as root:
                with self.assertRaises(SystemExit) as raised:
                    invoke_main(root, *args)
                self.assertEqual(raised.exception.code, 2)

    def test_runs_selected_entries_in_path_order_with_separate_logs(self):
        with temp_root() as root:
            manifests = [
                write_manifest(root, [go_entry(name=name), dict(kind='go', step='1', name='unselected')],
                               f'.dev/codex/{name}/manifest.py')
                for name in ('b', 'a', 'empty')
            ]
            seen = []

            def select(entries, ref, **kwargs):
                self.assertEqual(ref, 'main')
                return [] if entries[0]['name'] == 'empty' else entries[:1]

            def run(groups, jobs, **kwargs):
                self.assertEqual(jobs, 4)
                for entries, manifest, logs, results in groups:
                    self.assertEqual(logs.parent, manifest.parent)
                    seen.append(manifest)
                    status = 'PASS' if manifest.parent.name == 'b' else 'FAIL'
                    mutchecks.result_line(f"1 {entries[0]['name']} exit=0 {status}", results)
                return 1

            with patch.object(mutchecks, 'affected_entries', side_effect=select), \
                    patch.object(mutchecks, 'run_queue', side_effect=run):
                code, output, error = invoke_main(root, '--since', 'main', '--jobs', '8')
            self.assertEqual(code, 1)
            self.assertEqual(seen, sorted(manifests[:2]))
            self.assertEqual(output.splitlines()[-1], 'total selected=2 passed=1 failed=1 environment=0')
            self.assertIn('.dev/codex/empty/manifest.py selected=0 passed=0 failed=0', output)
            self.assertEqual(error.count('logs='), 2)
            self.assertNotIn('1/unselected', error)
            self.assertIn('--jobs 8 超过上限 4，按 4 运行', error)

    def test_jobs_are_clamped_to_four(self):
        cases = [(None, '8', 4, '--jobs 8 超过上限 4，按 4 运行'),
                 ('2', '8', 2, '--jobs 8 超过上限 2，按 2 运行'),
                 ('8', '8', 8, None),
                 (None, '4', 4, None),
                 (None, '2', 2, None)]
        for cap, requested, expected, notice in cases:
            with self.subTest(cap=cap, requested=requested), temp_root() as root:
                entry = go_entry()
                write_manifest(root, [entry])
                seen = []

                def queue(groups, jobs, **kwargs):
                    seen.append(jobs)
                    for entries, _, _, results in groups:
                        for item in entries:
                            mutchecks.result_line(f"{item['step']} {item['name']} exit=0 PASS", results)
                    return 0

                env = {} if cap is None else {mutchecks.MAX_JOBS_ENV: cap}
                with patch.dict(os.environ, env, clear=True), \
                        patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                        patch.object(mutchecks, 'run_queue', side_effect=queue):
                    code, _, error = invoke_main(root, '--since', 'main', '--jobs', requested)
                self.assertEqual(seen, [expected])
                self.assertEqual(code, 0, error)
                if notice:
                    self.assertIn(notice, error)
                else:
                    self.assertNotIn('超过上限', error)

    def single_manifest_fixture(self, worker_exit):
        with temp_root() as root:
            worker = (
                "import pathlib, sys\n"
                "logs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "(logs / 'results.log').write_text('1 guard exit=0 caught=TestGuard restored=True PASS\\n')\n"
                f"pathlib.Path({str(root / 'go-finished')!r}).touch()\n"
                f"sys.exit({worker_exit})\n")
            setup_worker_repo(root, worker, with_manifest=False, with_logs=False)
            manifest = write_manifest(root, [dict(kind='e2e', step='1', name='browser', file='guard'), go_entry()])

            def e2e(entry, logs, results):
                self.assertTrue((root / 'go-finished').exists(), 'e2e ran before Go')
                mutchecks.result_line('1 browser exit=1/0 caught=Guard restored=True PASS', results)
                return True, True

            with patch.object(mutchecks, 'affected_entries', side_effect=lambda entries, ref, **kwargs: entries), \
                    patch.object(mutchecks, 'baseline', return_value=True) as baseline, \
                    patch.object(mutchecks, 'run_e2e', side_effect=e2e):
                code, output, error = invoke_main(root, '--since', 'main', '--jobs', '1')
            baseline.assert_called_once()
            logs = next(manifest.parent.glob('mutchecks-*'))
            self.assertFalse((root / '.dev/mutcheck-gocache').exists())
            return code, output, error, (logs / 'results.log').read_text()

    def test_single_manifest_jobs_one_runs_go_before_earlier_e2e(self):
        code, output, _, _ = self.single_manifest_fixture(0)
        self.assertEqual(code, 0, output)
        self.assertIn('total selected=2 passed=2 failed=0 environment=0', output)

    def test_worker_pass_then_nonzero_exit_is_counted_as_failed(self):
        code, output, error, results = self.single_manifest_fixture(1)
        self.assertEqual(code, 1, output)
        self.assertIn('.dev/codex/a/manifest.py selected=2 passed=1 failed=1 environment=0', output)
        self.assertIn('total selected=2 passed=1 failed=1 environment=0', output)
        self.assertIn('worker exited 1 after reporting PASS', error)
        self.assertIn('1 guard exit=worker-1', results)
        self.assertIn('worker.log FAIL', results)
        self.assertNotIn('1 guard exit=0', results)

    def test_union_baseline_failure_blocks_all_manifests(self):
        with temp_root() as root:
            entries = [go_entry()]
            for name in ('a', 'b'):
                write_manifest(root, entries, f'.dev/codex/{name}/manifest.py')
            with patch.object(mutchecks, 'affected_entries', return_value=entries), \
                    patch.object(mutchecks, 'baseline', return_value=False) as baseline, \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, output, _ = invoke_main(root, '--since', 'main')
            self.assertEqual(baseline.call_count, 1)
            mutate.assert_not_called()
            self.assertEqual(code, 1)
            self.assertIn('total selected=2 passed=0 failed=2', output)

    def test_stale_cache_dirs_are_removed_before_the_run(self):
        with temp_root() as root:
            stale = root / '.dev/mutcheck-gocache/killed-run'
            write(stale / 'entry', 'stale')
            entry = go_entry()
            write_manifest(root, [entry])
            observed = []

            def run_baseline(entries, logs, results, **kwargs):
                observed.append((stale.exists(),
                                 Path(os.environ['GOCACHE']).parent == root / '.dev/mutcheck-gocache'))
                return False

            with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                    patch.object(mutchecks, 'baseline', side_effect=run_baseline), \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, _, _ = invoke_main(root, '--since', 'main')
            self.assertEqual(code, 1)
            self.assertEqual(observed, [(False, True)])
            mutate.assert_not_called()
            self.assertFalse((root / '.dev/mutcheck-gocache').exists())

    def test_locate_and_broken_manifest_continue_and_report_totals(self):
        with temp_root() as root:
            for name, source in [('a', 'ENTRIES = missing'), ('b', "ENTRIES = [{'step':'1', 'name':'guard'}]")]:
                write_manifest(root, source, f'.dev/codex/{name}/manifest.py')
            with patch.object(mutchecks, 'locate') as locate:
                code, output, error = invoke_main(root, '--locate')
            locate.assert_called_once_with(dict(step='1', name='guard'))
            self.assertEqual(code, 1)
            self.assertIn('total selected=1 passed=1 failed=1', output)
            self.assertIn('only literal', error)

    def test_locate_does_not_create_or_remove_run_caches(self):
        with temp_root() as root:
            stale = root / '.dev/mutcheck-gocache/run-existing'
            write(stale / 'keep', 'keep')
            write_manifest(root, [go_entry()])
            write(root / 'guard', 'original')
            code, output, error = invoke_main(root, '--locate')
            self.assertEqual(code, 0, error)
            self.assertTrue((stale / 'keep').exists())
            self.assertEqual([path.name for path in (root / '.dev/mutcheck-gocache').iterdir()], ['run-existing'])
            self.assertIn('total selected=1 passed=1 failed=0', output)

    def test_locate_and_worker_logs_do_not_take_the_heavy_lock(self):
        with temp_root() as root:
            manifest = write_manifest(root, [], 'manifest.py')
            logs = root / 'logs'
            logs.mkdir()
            for args in (('--locate',), (str(manifest), '--worker-logs', str(logs))):
                with self.subTest(args=args), patch.object(mutchecks, 'acquire_heavy_lock') as acquire:
                    code, _, error = invoke_main(root, *args)
                acquire.assert_not_called()
                self.assertEqual(code, 0, error)


class SelectionTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name)
        init_repo(self.root)
        self.migrations = self.root / 'backend/internal/db/migrations'
        self.queries = self.root / 'backend/internal/db/queries'
        write(self.migrations / '00001_alpha.sql',
              '-- +goose Up\nCREATE TABLE alpha (id int);\nCREATE TABLE beta (id int);\n'
              '-- +goose Down\nDROP TABLE beta;\nDROP TABLE alpha;\n')
        write(self.queries / 'alpha.sql',
              '-- name: GetAlpha :one\nSELECT * FROM alpha;\n'
              '-- name: AddAlpha :one\nINSERT INTO alpha (id) VALUES ($1) RETURNING *;\n')
        write(self.queries / 'beta.sql', '-- name: GetBeta :one\nSELECT * FROM beta;\n')
        self.entries = [
            migration_entry('m-alpha', 'backend/internal/db/migrations/00001_alpha.sql',
                            'CREATE TABLE alpha (id int);'),
            migration_entry('m-beta', 'backend/internal/db/migrations/00001_alpha.sql',
                            'CREATE TABLE beta (id int);'),
            query_entry('q-alpha', 'backend/internal/db/queries/alpha.sql', 'SELECT * FROM alpha;'),
            query_entry('q-alpha-insert', 'backend/internal/db/queries/alpha.sql',
                        'INSERT INTO alpha (id) VALUES ($1) RETURNING *;'),
            query_entry('q-beta', 'backend/internal/db/queries/beta.sql', 'SELECT * FROM beta;'),
        ]
        commit_fixture(self.root)

    def affected(self, entries=None):
        with patch.object(mutchecks, 'ROOT', self.root), patch('sys.stderr', new=io.StringIO()) as error:
            selected = mutchecks.affected_entries(self.entries if entries is None else entries, 'HEAD')
        return {entry['name'] for entry in selected}, error.getvalue()

    def test_changed_migration_table_selects_only_related_entries(self):
        write(self.migrations / '00002_change.sql', 'ALTER TABLE alpha ADD COLUMN name text;\n')
        selected, error = self.affected()
        self.assertEqual(selected, {'m-alpha', 'q-alpha', 'q-alpha-insert'})
        self.assertIn('changed tables: alpha;', error)
        self.assertIn('skipped 2 migration/query entries', error)

    def test_referenced_only_tables_need_deletes_or_updates(self):
        write(self.queries / 'staff.sql',
              '-- name: GetStaff :many\nSELECT * FROM staff;\n'
              '-- name: DeleteStaff :exec\nDELETE FROM staff WHERE id=$1;\n'
              '-- name: UpdateStaff :exec\nUPDATE staff SET name=$1 WHERE id=$2;\n')
        commit_fixture(self.root)
        write(self.migrations / '00002_fk.sql',
              'ALTER TABLE beta ADD COLUMN staff_id int REFERENCES staff (id);\n')
        entries = self.entries + [
            query_entry('q-staff-read', 'backend/internal/db/queries/staff.sql', 'SELECT * FROM staff;'),
            query_entry('q-staff-delete', 'backend/internal/db/queries/staff.sql', 'DELETE FROM staff WHERE id=$1;'),
            query_entry('q-staff-update', 'backend/internal/db/queries/staff.sql',
                        'UPDATE staff SET name=$1 WHERE id=$2;'),
        ]
        selected, error = self.affected(entries)
        self.assertEqual(selected, {'m-beta', 'q-beta', 'q-staff-delete', 'q-staff-update'})
        self.assertIn('changed tables: beta; referenced only: staff;', error)

    def test_referenced_only_table_selects_delete_migrations(self):
        write(self.migrations / '00003_cleanup.sql', 'DELETE FROM staff WHERE id = 1;\n')
        commit_fixture(self.root)
        write(self.migrations / '00002_fk.sql',
              'ALTER TABLE beta ADD COLUMN staff_id int REFERENCES staff (id);\n')
        cleanup = migration_entry('m-staff-delete', 'backend/internal/db/migrations/00003_cleanup.sql',
                                  'DELETE FROM staff WHERE id = 1;')
        selected, _ = self.affected(self.entries + [cleanup])
        self.assertIn('m-staff-delete', selected)

    def test_own_migration_file_change_selects_all_its_entries(self):
        write(self.migrations / '00001_alpha.sql',
              (self.migrations / '00001_alpha.sql').read_text() + '-- changed\n')
        selected, _ = self.affected()
        self.assertIn('m-alpha', selected)
        self.assertIn('m-beta', selected)

    def test_query_file_edits(self):
        cases = [
            ('add_block', 'alpha.sql', lambda text: text + '-- name: ListAlpha :many\nSELECT id FROM alpha;\n', set()),
            ('edit_block', 'alpha.sql', lambda text: text.replace('RETURNING *;', 'RETURNING id;'), {'q-alpha-insert'}),
            ('edit_header', 'alpha.sql', lambda text: '-- header comment\n' + text, {'q-alpha', 'q-alpha-insert'}),
            ('other_file', 'beta.sql', lambda text: text + '-- changed\n', {'q-beta'}),
        ]
        for label, filename, transform, expected in cases:
            with self.subTest(case=label):
                path = self.queries / filename
                before = path.read_text()
                try:
                    write(path, transform(before))
                    selected, _ = self.affected()
                    self.assertEqual(selected, expected)
                finally:
                    write(path, before)

    def test_untracked_query_file_is_selected_as_a_whole(self):
        write(self.queries / 'gamma.sql', '-- name: GetGamma :one\nSELECT * FROM gamma;\n')
        gamma = query_entry('q-gamma', 'backend/internal/db/queries/gamma.sql', 'SELECT * FROM gamma;')
        selected, _ = self.affected([gamma])
        self.assertEqual(selected, {'q-gamma'})

    def test_unattributable_statement_selects_every_migration_and_query(self):
        write(self.migrations / '00002_function.sql',
              'CREATE FUNCTION one() RETURNS int LANGUAGE sql AS $$ SELECT 1; $$;\n')
        selected, error = self.affected()
        self.assertEqual(selected, {entry['name'] for entry in self.entries})
        self.assertIn('changed tables: all', error)

    def test_entry_without_a_determinable_table_is_selected(self):
        odd = migration_entry('m-odd', 'backend/internal/db/migrations/00003_odd.sql',
                              "COMMENT ON COLUMN missing.column IS 'x';")
        write(self.migrations / '00003_odd.sql', "COMMENT ON COLUMN missing.column IS 'x';\n")
        commit_fixture(self.root)
        write(self.migrations / '00002_change.sql', 'ALTER TABLE alpha ADD COLUMN name text;\n')
        selected, _ = self.affected(self.entries + [odd])
        self.assertIn('m-odd', selected)

    def test_down_section_tables_count(self):
        delta = migration_entry('m-delta', 'backend/internal/db/migrations/00001_alpha.sql',
                                'DROP TABLE beta;')
        write(self.migrations / '00002_change.sql',
              '-- +goose Up\nCREATE TABLE gamma (id int);\n-- +goose Down\nDROP TABLE beta;\n')
        selected, _ = self.affected([delta])
        self.assertEqual(selected, {'m-delta'})

    def test_drop_table_named_in_the_original_is_used(self):
        drop = migration_entry('m-drop', 'backend/internal/db/migrations/00004_drop.sql', 'DROP TABLE beta;')
        write(self.migrations / '00004_drop.sql', 'DROP TABLE beta;\n')
        commit_fixture(self.root)
        write(self.migrations / '00005_change.sql', 'ALTER TABLE alpha ADD COLUMN name text;\n')
        selected, _ = self.affected([drop])
        self.assertEqual(selected, set())

    def test_reference_target_selects_a_foreign_key_protection(self):
        fk = migration_entry(
            'm-fk', 'backend/internal/db/migrations/00006_fk.sql',
            'ADD CONSTRAINT fk FOREIGN KEY (order_id) REFERENCES orders (id);')
        write(self.migrations / '00006_fk.sql',
              'ALTER TABLE order_items ADD CONSTRAINT fk FOREIGN KEY (order_id) REFERENCES orders (id);\n')
        commit_fixture(self.root)
        write(self.migrations / '00007_change.sql', 'ALTER TABLE orders ADD COLUMN name text;\n')
        selected, _ = self.affected([fk])
        self.assertEqual(selected, {'m-fk'})

    def test_unresolvable_query_tables_need_a_changed_migration(self):
        unknown = query_entry('q-unknown', 'backend/internal/db/queries/unknown.sql',
                              'SELECT * FROM generate_series(1, 10);')
        write(self.queries / 'unknown.sql',
              '-- name: GetUnknown :many\nSELECT * FROM generate_series(1, 10);\n')
        commit_fixture(self.root)
        write(self.root / 'backend/internal/demo.go', 'package demo\n')
        selected, _ = self.affected([unknown])
        self.assertEqual(selected, set())
        write(self.migrations / '00002_change.sql', 'ALTER TABLE alpha ADD COLUMN name text;\n')
        selected, _ = self.affected([unknown])
        self.assertEqual(selected, {'q-unknown'})


class GoDeclarationSelectionTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name)
        init_repo(self.root)
        self.demo = self.root / 'backend/internal/demo'
        self.other = self.root / 'backend/internal/other'
        write(self.demo / 'demo.go', '''package demo

import (
\t"fmt"
)

// Guarded doc.
func Guarded() string {
\treturn fmt.Sprint("guarded")
}
var afterGuarded = true

func Other() string {
\treturn "other"
}
''')
        write(self.demo / 'demo_test.go', '''package demo

import "testing"

func TestGuarded(t *testing.T) {
\tif Guarded() == "" {
\t\tt.Fatal("empty")
\t}
}

func TestOther(t *testing.T) {
\tif Other() == "" {
\t\tt.Fatal("empty")
\t}
}

func TestUnlisted(t *testing.T) {
\thelper()
}

func helper() string {
\treturn "test helper"
}
''')
        write(self.demo / 'dup.go', '''package demo

var duplicate = "duplicate"
var duplicateAgain = "duplicate"

func DupOther() string {
\treturn "dup other"
}
''')
        write(self.demo / 'cross.go', '''package demo

func Cross() string {
\treturn "cross"
}
''')
        write(self.demo / 'other_guard_test.go', '''package demo

import "testing"

func TestB(t *testing.T) {
\tif Cross() == "" {
\t\tt.Fatal("empty")
\t}
}
''')
        write(self.other / 'other.go', '''package other

func Other() string {
\treturn "other package"
}
''')
        write(self.other / 'other_test.go', '''package other

import "testing"

func TestOtherPackage(t *testing.T) {
\tif Other() == "" {
\t\tt.Fatal("empty")
\t}
}
''')
        self.entries = [
            self.entry('guarded', 'backend/internal/demo/demo.go',
                       'return fmt.Sprint("guarded")', ['TestGuarded'], './internal/demo'),
            self.entry('other', 'backend/internal/demo/demo.go',
                       'return "other"', ['TestOther'], './internal/demo'),
            self.entry('other-package', 'backend/internal/other/other.go',
                       'return "other package"', ['TestOtherPackage'], './internal/other'),
            self.entry('cross', 'backend/internal/demo/cross.go',
                       'return "cross"', ['TestB'], './internal/demo'),
        ]
        commit_fixture(self.root)

    @staticmethod
    def entry(name, file, original, guards, package):
        return go_entry(name=name, file=file, original=original,
                        replacement=original + ' // mutated', guards=guards, packages=[package])

    def affected(self, entries=None, whole_file=False, summary=None):
        original_run = subprocess.run
        directories = {'./internal/demo': self.demo, './internal/other': self.other}

        def run(command, *args, **kwargs):
            if command[0] == 'go':
                return SimpleNamespace(stdout=str(directories[command[-1]]) + '\n', returncode=0, stderr='')
            return original_run(command, *args, **kwargs)

        with patch.object(mutchecks, 'ROOT', self.root), \
                patch.object(mutchecks.subprocess, 'run', side_effect=run), \
                patch('sys.stderr', new=io.StringIO()) as error:
            selected = mutchecks.affected_entries(
                self.entries if entries is None else entries, 'HEAD',
                summary=summary, whole_file=whole_file)
        return {entry['name'] for entry in selected}, error.getvalue()

    def edit(self, name, old, new):
        path = self.demo / name
        path.write_text(path.read_text().replace(old, new))

    @contextmanager
    def edited(self, name, transform):
        path = self.demo / name
        before = path.read_text()
        try:
            path.write_text(transform(before))
            yield
        finally:
            path.write_text(before)

    def test_demo_go_declaration_edits(self):
        cases = [
            ('protected_func', 'func Guarded() string {\n', 'func Guarded() string {\n\t_ = "changed"\n', {'guarded'}),
            ('other_func', 'func Other() string {\n', 'func Other() string {\n\t_ = "changed"\n', {'other'}),
            ('doc_comment', '// Guarded doc.', '// Guarded docs.', {'guarded'}),
            ('deletion_after_brace', 'var afterGuarded = true\n', '', {'guarded'}),
        ]
        for label, old, new, expected in cases:
            with self.subTest(case=label), self.edited('demo.go', lambda text, o=old, n=new: text.replace(o, n)):
                selected, _ = self.affected()
                self.assertEqual(selected, expected)

    def test_import_edit_selects_nothing_and_reports_the_skipped_count(self):
        self.edit('demo.go', '\t"fmt"\n', '\t"fmt"\n\t"strings"\n')
        selected, error = self.affected()
        self.assertEqual(selected, set())
        self.assertIn('--since: skipped 2 go entries by declaration rule', error)
        summary = {'skipped': 0, 'go_skipped': 0, 'tables': set(), 'all': False, 'reason': None}
        self.affected(summary=summary)
        self.assertEqual(summary['go_skipped'], 2)

    def test_original_occurring_twice_is_selected(self):
        duplicate = self.entry('duplicate', 'backend/internal/demo/dup.go',
                               '"duplicate"', ['TestGuarded'], './internal/demo')
        self.edit('dup.go', 'return "dup other"', 'return "changed"')
        selected, _ = self.affected([duplicate])
        self.assertEqual(selected, {'duplicate'})

    def test_untracked_protected_file_is_selected(self):
        write(self.demo / 'new.go', 'package demo\n\nfunc New() string {\n\treturn "new"\n}\n')
        new = self.entry('new', 'backend/internal/demo/new.go',
                         'return "new"', ['TestGuarded'], './internal/demo')
        selected, _ = self.affected([new])
        self.assertEqual(selected, {'new'})

    def test_renamed_protected_file_is_selected_on_both_sides(self):
        git(self.root, 'mv', 'backend/internal/other/other.go', 'backend/internal/other/renamed.go')
        old = self.entry('old-path', 'backend/internal/other/other.go',
                         'return "other package"', ['TestOtherPackage'], './internal/other')
        new = self.entry('new-path', 'backend/internal/other/renamed.go',
                         'return "other package"', ['TestOtherPackage'], './internal/other')
        selected, _ = self.affected([old, new])
        self.assertEqual(selected, {'old-path', 'new-path'})

    def test_demo_test_file_edits_and_additions(self):
        all_demo = {'guarded', 'other', 'cross'}
        cases = [
            ('guard_test', lambda s: s.replace('if Guarded() == ""', 'if Guarded() == "changed"'), {'guarded'}),
            ('non_guard_test', lambda s: s.replace('\thelper()\n', '\t_ = helper()\n'), set()),
            ('test_helper', lambda s: s.replace('\treturn "test helper"', '\treturn "changed helper"'), all_demo),
            ('added_helper', lambda s: s + '\nfunc addedHelper() string {\n\treturn "added"\n}\n', set()),
            ('added_type_const_var', lambda s: s + '\ntype addedType struct{}\n\nconst addedConst = 1\n\nvar addedVar = "x"\n', set()),
            ('added_and_edited_helper', lambda s: s.replace('\treturn "test helper"', '\treturn "changed helper"') + '\nfunc addedHelper() string {\n\treturn "added"\n}\n', all_demo),
            ('added_init', lambda s: s + '\nfunc init() {\n}\n', all_demo),
            ('added_var_with_call', lambda s: s + '\nvar addedValue = helper()\n', all_demo),
            ('removed_helper', lambda s: s.replace('\nfunc helper() string {\n\treturn "test helper"\n}\n', ''), all_demo),
        ]
        for label, transform, expected in cases:
            with self.subTest(case=label), self.edited('demo_test.go', transform):
                selected, _ = self.affected()
                self.assertEqual(selected, expected)

    def test_added_test_function_is_a_guard_only_for_entries_naming_it(self):
        with self.edited('demo_test.go', lambda s: s + '\nfunc TestAdded(t *testing.T) {\n}\n'):
            added = self.entry('added', 'backend/internal/demo/demo.go',
                               'return "other"', ['TestAdded'], './internal/demo')
            selected, _ = self.affected(self.entries + [added])
            self.assertEqual(selected, {'added'})

    def test_removed_load_time_declarations_select_every_package_entry(self):
        base_head = git(self.root, 'rev-parse', 'HEAD').decode().strip()
        cases = [
            ('second_init',
             'package demo\n\nfunc init() {\n\tprintln("a")\n}\n\nfunc init() {\n\tprintln("b")\n}\n',
             '\nfunc init() {\n\tprintln("b")\n}\n'),
            ('second_var_block_with_call',
             'package demo\n\nvar (\n\tfirst = 1\n)\n\nvar (\n\tsecond = len("b")\n)\n',
             '\nvar (\n\tsecond = len("b")\n)\n'),
        ]
        for label, content, removed in cases:
            with self.subTest(case=label):
                try:
                    write(self.demo / 'twin_test.go', content)
                    commit_fixture(self.root)
                    self.edit('twin_test.go', removed, '')
                    selected, _ = self.affected()
                    self.assertEqual(selected, {'guarded', 'other', 'cross'})
                finally:
                    git(self.root, 'reset', '--hard', '-q', base_head)
                    git(self.root, 'clean', '-fd', '-q')

    def test_deleted_test_file_selects_its_package_entries(self):
        (self.demo / 'demo_test.go').unlink()
        selected, _ = self.affected()
        self.assertEqual(selected, {'guarded', 'other'})

    def test_whole_file_restores_file_level_selection(self):
        self.edit('demo.go', '\t"fmt"\n', '\t"fmt"\n\t"strings"\n')
        strict, _ = self.affected()
        whole, _ = self.affected(whole_file=True)
        self.assertEqual(strict, set())
        self.assertEqual(whole, {'guarded', 'other'})


class TableExtractionTests(unittest.TestCase):
    def test_query_tables(self):
        cases = [
            ('join', 'SELECT * FROM orders o JOIN customers c ON c.id=o.id', {'orders', 'customers'}),
            ('update', 'UPDATE orders SET status=$1 WHERE id=$2', {'orders'}),
            ('delete_from', 'DELETE FROM orders WHERE id=$1', {'orders'}),
            ('delete_using', 'DELETE FROM orders USING customers WHERE customers.id=orders.cid', {'orders', 'customers'}),
            ('comma_from', 'SELECT * FROM orders o, customers c WHERE c.id=o.cid', {'orders', 'customers'}),
            ('update_from', 'UPDATE orders SET x=1 FROM customers WHERE customers.id=orders.cid', {'orders', 'customers'}),
            ('function_in_from', 'SELECT * FROM generate_series(1, 10)', None),
            ('quoted_identifiers', 'SELECT * FROM "public"."orders" o JOIN "customers" c ON true', {'orders', 'customers'}),
        ]
        for label, sql, expected in cases:
            with self.subTest(case=label):
                self.assertEqual(mutchecks.query_tables(sql), expected)

    def test_statement_tables(self):
        cases = [
            ('references', 'ALTER TABLE order_items ADD CONSTRAINT fk FOREIGN KEY (order_id) REFERENCES orders (id)',
             ('alter_table', {'order_items', 'orders'})),
            ('create_index', 'CREATE UNIQUE INDEX IF NOT EXISTS orders_key ON ONLY orders (id)',
             ('create_index', {'orders'})),
            ('policy_using', 'CREATE POLICY tenant_isolation ON orders USING '
                             '(EXISTS (SELECT 1 FROM customers c WHERE c.id=orders.customer_id))',
             ('create_policy', {'orders', 'customers'})),
            ('policy_with_check', 'CREATE POLICY tenant_isolation ON orders WITH CHECK '
                                  '(EXISTS (SELECT 1 FROM stores s WHERE s.id=orders.store_id))',
             ('create_policy', {'orders', 'stores'})),
            ('trigger_on', 'CREATE TRIGGER audit AFTER UPDATE ON orders FOR EACH ROW EXECUTE FUNCTION log()',
             ('create_trigger', {'orders'})),
            ('drop_trigger_on', 'DROP TRIGGER IF EXISTS audit ON orders',
             ('drop_trigger', {'orders'})),
            ('grant_tables', 'GRANT SELECT ON "orders", public.customers TO salon_app',
             ('grant', {'orders', 'customers'})),
            ('grant_sequences', 'GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO salon_app',
             ('grant', set())),
            ('rename_to', 'ALTER TABLE orders RENAME TO sales',
             ('alter_table', {'orders', 'sales'})),
        ]
        for label, statement, expected in cases:
            with self.subTest(case=label):
                self.assertEqual(mutchecks.statement_tables(statement), expected)

    def test_all_tables_fallbacks(self):
        for statement in ('CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$',
                          'DROP FUNCTION f(int)',
                          'CREATE VIEW order_summary AS SELECT * FROM orders',
                          'ALTER VIEW order_summary RENAME TO other',
                          'DROP VIEW order_summary',
                          'CREATE RULE r AS ON INSERT TO orders DO NOTHING',
                          'ALTER PUBLICATION p ADD TABLE orders'):
            with self.subTest(statement=statement):
                self.assertIsNone(mutchecks.statement_tables(statement)[1])

    def test_do_blocks(self):
        attributable = [
            ('body_select',
             "DO $$\nBEGIN\n IF EXISTS (SELECT 1 FROM order_staff_changes) THEN\n"
             "  RAISE EXCEPTION '无法回滚 00058：存在改人记录，会破坏业绩和客数的追溯';\n"
             " END IF;\nEND $$;", {'order_staff_changes'}),
            ('writes_and_reads',
             'DO $$ BEGIN UPDATE orders SET status = 0; INSERT INTO customers (id) VALUES (1); '
             'DELETE FROM guest_visits WHERE id = 1; PERFORM 1; END $$;',
             {'orders', 'customers', 'guest_visits'}),
            ('dollar_tag', 'DO $$ BEGIN PERFORM 1; END $$', set()),
            ('named_tag', 'DO $body$ BEGIN PERFORM 1; END $body$', set()),
            ('language_before', 'DO LANGUAGE plpgsql $$ BEGIN PERFORM 1; END $$', set()),
            ('language_after', 'DO $$ BEGIN PERFORM 1; END $$ LANGUAGE plpgsql', set()),
            ('string_literal_execute', "DO $$ BEGIN RAISE EXCEPTION 'EXECUTE 00058'; END $$", set()),
        ]
        for label, statement, expected in attributable:
            with self.subTest(case=label):
                self.assertEqual(mutchecks.statement_tables(statement), ('do', expected))

        unattributable = [
            *(f'DO $$ BEGIN {body}; END $$' for body in (
                "EXECUTE 'ALTER TABLE orders ADD COLUMN x int'",
                'ALTER TABLE orders ADD COLUMN x int',
                'CREATE INDEX orders_idx ON orders (id)',
                'GRANT SELECT ON orders TO salon_app',
                'PERFORM refresh_totals()')),
            'DO LANGUAGE sql $$ SELECT 1 $$',
            'DO $$ SELECT 1 $$ LANGUAGE sql',
            'DO BEGIN PERFORM 1; END',
            "DO 'BEGIN PERFORM 1; END'",
        ]
        for statement in unattributable:
            with self.subTest(statement=statement):
                self.assertIsNone(mutchecks.statement_tables(statement)[1])

    def test_order_staff_changes_migration_is_attributable(self):
        path = 'backend/internal/db/migrations/00058_order_staff_changes.sql'
        all_tables, tables, referenced, reason = mutchecks.changed_migration_tables({path}, 'HEAD')
        self.assertFalse(all_tables)
        self.assertIsNone(reason)
        self.assertIn('order_staff_changes', tables)
        self.assertNotIn('order_staff_changes', referenced)

    def test_migration_entry_includes_enclosing_statement_tables(self):
        source = ('ALTER TABLE order_items ADD CONSTRAINT fk FOREIGN KEY (order_id) '
                  'REFERENCES orders (id);\n')
        entry = dict(file='m.sql', original='ADD CONSTRAINT fk FOREIGN KEY (order_id) REFERENCES orders (id)')
        statements = mutchecks.expanded_statements(source)
        self.assertEqual(mutchecks.migration_entry_tables(entry, source, statements), {'order_items', 'orders'})

    def test_query_entry_using_a_view_is_selected(self):
        source = '-- name: GetSummary :many\nSELECT * FROM order_summary;\n'
        entry = dict(file='q.sql', original='SELECT * FROM order_summary;')
        positions = mutchecks.name_positions(source)
        self.assertIsNone(mutchecks.query_entry_tables(entry, source, positions, {'order_summary'}))


class ChangedMigrationTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name)
        init_repo(self.root)
        self.path = 'backend/internal/db/migrations/00001_tables.sql'
        write(self.root / self.path, 'CREATE TABLE orders (id int);\n')
        commit_fixture(self.root)

    def changed(self, paths):
        with patch.object(mutchecks, 'ROOT', self.root):
            return mutchecks.changed_migration_tables(set(paths), 'HEAD')

    def test_old_and_worktree_revisions_are_unioned(self):
        write(self.root / self.path, 'CREATE TABLE customers (id int);\n')
        self.assertEqual(self.changed({self.path}), (False, {'orders', 'customers'}, set(), None))

    def test_deleted_migration_uses_the_ref_revision(self):
        (self.root / self.path).unlink()
        self.assertEqual(self.changed({self.path}), (False, {'orders'}, set(), None))

    def test_path_missing_in_both_is_all_tables(self):
        all_tables, tables, referenced, reason = self.changed({'backend/internal/db/migrations/ghost.sql'})
        self.assertTrue(all_tables)
        self.assertEqual(tables, set())
        self.assertEqual(referenced, set())
        self.assertIn('missing', reason)

    def test_rename_counts_both_sides(self):
        new_path = 'backend/internal/db/migrations/00002_tables.sql'
        git(self.root, 'mv', self.path, new_path)
        write(self.root / new_path, 'CREATE TABLE sales (id int);\n')
        with patch.object(mutchecks, 'ROOT', self.root):
            whole, _ = mutchecks.changed_path_statuses('HEAD')
        self.assertIn(self.path, whole)
        self.assertIn(new_path, whole)
        self.assertEqual(self.changed({self.path, new_path}), (False, {'orders', 'sales'}, set(), None))

    def test_references_targets_are_referenced_only(self):
        write(self.root / 'backend/internal/db/migrations/00002_fk.sql',
              'ALTER TABLE order_items ADD CONSTRAINT fk FOREIGN KEY (staff_id) REFERENCES staff (id);\n')
        self.assertEqual(self.changed({'backend/internal/db/migrations/00002_fk.sql'}),
                         (False, {'order_items'}, {'staff'}, None))

    def test_a_table_both_altered_and_referenced_is_direct(self):
        write(self.root / 'backend/internal/db/migrations/00002_fk.sql',
              'ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (parent_id) REFERENCES orders (id);\n')
        self.assertEqual(self.changed({'backend/internal/db/migrations/00002_fk.sql'}),
                         (False, {'orders'}, set(), None))


class PartitionTests(unittest.TestCase):
    def test_covers_each_entry_and_keeps_e2e_serial(self):
        entries = [dict(kind='go', packages=[p], name=str(i))
                   for i, p in enumerate(('a', 'b', 'a', 'c', 'd'))]
        entries.insert(1, dict(kind='e2e', name='first'))
        entries.append(dict(kind='e2e', name='last'))
        entries.append(dict(kind='go', packages=['c', 'b'], name='bridge'))
        go, serial = mutchecks.partition_entries(entries)
        self.assertEqual([e['name'] for e in serial], ['first', 'last'])
        self.assertCountEqual([id(e) for e in go + serial], [id(e) for e in entries])
        self.assertEqual(go, sorted([e for e in entries if e['kind'] == 'go'], key=lambda e: tuple(e['packages'])))

    def test_merge_uses_manifest_order_including_e2e(self):
        entries = [dict(step='127 preview batch', name=n) for n in ('e2e', 'a', 'b')]
        lines = ['127 preview batch b exit=0 PASS', '127 preview batch e2e exit=1 FAIL', '127 preview batch a exit=0 PASS']
        self.assertEqual(mutchecks.merge_results(entries, lines), [lines[1], lines[2], lines[0]])


class BaselineTests(unittest.TestCase):
    def test_commands_use_exact_selected_guard_union_per_package(self):
        entries = [go_entry('first', packages=['a', 'b'], guards=['TestA', 'TestShared']),
                   go_entry('second', packages=['a'], guards=['TestB', 'TestShared']),
                   go_entry('unselected', packages=['a'], guards=['TestUnselected']),
                   dict(kind='e2e', name='browser', step='1', guards=['Ignored'])]
        selected = mutchecks.select_entries(entries, ['first', 'second', 'browser'])
        with temp_root() as logs, \
                patch.object(mutchecks.subprocess, 'Popen') as start, \
                patch.object(mutchecks, 'stop_processes'):
            start.return_value.poll.return_value = 0
            self.assertTrue(mutchecks.baseline(selected, logs, io.StringIO()))
        self.assertEqual([call.args[0] for call in start.call_args_list], [
            ['go', 'test', '-count=1', '-trimpath', '-run', '^(TestA|TestShared|TestB)$', 'a'],
            ['go', 'test', '-count=1', '-trimpath', '-run', '^(TestA|TestShared)$', 'b']])
        self.assertTrue(all(call.kwargs['cwd'] == mutchecks.ROOT / 'backend' for call in start.call_args_list))

    def test_children_and_run_go_receive_expected_gocache(self):
        with temp_root() as root:
            (root / 'backend').mkdir()
            cache = root / '.dev/mutcheck-gocache/run-test'
            mutation_cache = cache / 'entry'
            mutation_cache.mkdir(parents=True)
            write(root / 'guard', 'original')
            logs = root / 'logs'
            logs.mkdir()
            entry = go_entry()
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, {'GOCACHE': str(cache)}), \
                    patch.object(mutchecks.subprocess, 'Popen') as start, \
                    patch.object(mutchecks, 'stop_processes'):
                start.return_value.poll.return_value = 0
                self.assertTrue(mutchecks.baseline([entry], logs, io.StringIO()))
            self.assertEqual(start.call_args.kwargs['env']['GOCACHE'], str(cache))
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.object(mutchecks.subprocess, 'run', return_value=Mock(returncode=0)) as execute:
                mutchecks.run_go(entry, logs, io.StringIO(), mutation_cache)
            self.assertEqual(execute.call_args.kwargs['env']['GOCACHE'], str(mutation_cache))

    def test_disk_headroom_env_override(self):
        with patch.dict(os.environ, {mutchecks.DISK_HEADROOM_ENV: '12345'}):
            self.assertEqual(mutchecks.disk_headroom(), 12345)
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(mutchecks.disk_headroom(), mutchecks.DISK_HEADROOM)

    def test_low_disk_stops_before_baseline_for_serial_and_parallel_runs(self):
        for jobs in ('1', '8'):
            with self.subTest(jobs=jobs), temp_root() as root:
                entry = go_entry()
                manifest = write_manifest(root, [entry])
                with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                        patch.object(mutchecks, 'baseline') as baseline, \
                        patch.object(mutchecks, 'run_go') as mutate:
                    code, output, error = invoke_main(
                        root, '--since', 'main', '--jobs', jobs, free=mutchecks.DISK_HEADROOM - 1)
                baseline.assert_not_called()
                mutate.assert_not_called()
                self.assertEqual(code, 1)
                self.assertIn('保护验证停止', error)
                self.assertIn('selected=1 passed=0 failed=0 environment=1', output)
                content = (next(manifest.parent.glob('mutchecks-*')) / 'results.log').read_text()
                self.assertIn('not run (environment)', content)
                self.assertNotIn('PASS', content)
                self.assertFalse((root / '.dev/mutcheck-gocache').exists())

    def test_keyboard_interrupt_removes_the_run_cache(self):
        with temp_root() as root:
            entry = go_entry()
            write_manifest(root, [entry])
            with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                    patch.object(mutchecks, 'baseline', side_effect=KeyboardInterrupt):
                code, _, _ = invoke_main(root, '--since', 'main')
            self.assertEqual(code, 130)
            self.assertFalse((root / '.dev/mutcheck-gocache').exists())

    def test_low_disk_before_an_entry_stops_single_and_parallel_runs(self):
        with temp_root() as root:
            manifest = write_manifest(root, [go_entry()], 'manifest.py')
            with patch.object(mutchecks, 'baseline', return_value=True) as baseline, \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, output, error = invoke_main(root, str(manifest), disk_usage=second_check_low_disk())
            baseline.assert_called_once()
            mutate.assert_not_called()
            self.assertEqual(code, mutchecks.DISK_EXIT)
            self.assertIn('保护验证停止', error)
            self.assertIn('environment=1', output)
            self.assertFalse((root / '.dev/mutcheck-gocache').exists())

        with temp_root() as root:
            init_repo(root)
            write(root / 'guard', 'original')
            stage_fixture(root)
            entry = go_entry()
            write_manifest(root, [entry])
            with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                    patch.object(mutchecks, 'baseline', return_value=True) as baseline:
                code, output, error = invoke_main(
                    root, '--since', 'main', '--jobs', '8', disk_usage=second_check_low_disk())
            baseline.assert_called_once()
            self.assertEqual(code, 1)
            self.assertIn('保护验证停止', error)
            self.assertIn('environment=1', output)
            self.assertFalse((root / '.dev/mutcheck-gocache').exists())
            self.assertFalse((root / '.dev/mutcheck-worktrees').exists())

    def test_failure_cancels_running_baselines_without_starting_queued_packages(self):
        with temp_root() as root:
            (root / 'backend').mkdir()
            logs = root / 'logs'
            logs.mkdir()
            write_exec(root / 'bin/go', '#!' + sys.executable + '\n' +
                       "import pathlib, sys, time\nlogs = pathlib.Path(__file__).resolve().parent.parent / 'logs'\n"
                       "name = sys.argv[-1]\n(logs / f'started-{name}').touch()\n"
                       "if name == 'a':\n    deadline = time.monotonic() + 5\n"
                       "    while not (logs / 'started-b').exists():\n        assert time.monotonic() < deadline\n"
                       "        time.sleep(0.01)\n    print('baseline fixture failed', flush=True)\n    sys.exit(1)\n"
                       "time.sleep(30)\n")
            entries = [go_entry(packages=[name]) for name in ('a', 'b', 'c')]
            started = []
            popen = subprocess.Popen

            def start(command, *args, **kwargs):
                process = popen(command, *args, **kwargs)
                started.append(process)
                return process

            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, bin_dir_env(root / 'bin')), \
                    patch.object(mutchecks.subprocess, 'Popen', side_effect=start), \
                    patch('sys.stderr', new=io.StringIO()) as error:
                results = io.StringIO()
                self.assertFalse(mutchecks.baseline(entries, logs, results, jobs=2))
            self.assertTrue((logs / 'started-b').exists())
            self.assertFalse((logs / 'started-c').exists())
            self.assertEqual(len(started), 2)
            self.assertTrue(all(process.poll() is not None for process in started))
            self.assertEqual(results.getvalue(), 'baseline a exit=1 FAIL\n')
            self.assertEqual(error.getvalue(), 'baseline fixture failed\n')


class ParallelismTests(unittest.TestCase):
    def test_baseline_uses_per_worker_p_flag_from_env(self):
        with temp_root() as folder, \
                patch.dict(os.environ, {mutchecks.GO_PARALLEL_ENV: '4', 'GOMAXPROCS': '4'}), \
                patch.object(mutchecks.subprocess, 'Popen') as start, \
                patch.object(mutchecks, 'stop_processes'):
            start.return_value.poll.return_value = 0
            self.assertTrue(mutchecks.baseline([go_entry()], folder, io.StringIO()))
        self.assertEqual(start.call_args.args[0],
                         ['go', 'test', '-count=1', '-trimpath', '-p', '4', '-run', '^(TestGuard)$', 'a'])
        self.assertEqual(start.call_args.kwargs['env']['GOMAXPROCS'], '4')

    def test_shell_passes_p_flag_to_every_go_test(self):
        with temp_root() as root:
            calls = root / 'calls'
            script, target = setup_shell_fixture(
                root,
                '#!/bin/bash\necho "$*" >> "$CALLS"\n'
                'if [[ $* == *"-run ^$"* ]]; then exit 0; fi\n'
                "echo '--- FAIL: TestGuard (0.00s)'\nexit 1\n")
            env = env_without('GOCACHE', 'GATE_HEAVY_LOCK', 'SALON_HEAVY_LOCK_HELD', mutchecks.GO_PARALLEL_ENV,
                              CALLS=str(calls), **{mutchecks.GO_PARALLEL_ENV: '4'})
            env.update(bin_dir_env(root / 'bin', env))
            result = subprocess.run(
                ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                env=env, text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            commands = calls.read_text().splitlines()
            self.assertGreaterEqual(len(commands), 2, commands)
            self.assertTrue(all('-p 4' in command for command in commands), commands)


class HeavyLockTests(unittest.TestCase):
    def test_path_uses_gate_env_or_repo_dev(self):
        with patch.object(mutchecks, 'ROOT', Path('/repo')):
            with patch.dict(os.environ, {mutchecks.HEAVY_LOCK_ENV: '/tmp/shared.lock'}, clear=True):
                self.assertEqual(mutchecks.heavy_lock_path(), Path('/tmp/shared.lock'))
            with patch.dict(os.environ, {}, clear=True):
                self.assertEqual(mutchecks.heavy_lock_path(), Path('/repo/.dev/heavy.lock'))

    def test_acquires_lock_and_prints_waiting_when_busy(self):
        with temp_root() as root:
            path = (root / 'heavy.lock').resolve()
            with patch.dict(os.environ, {mutchecks.HEAVY_LOCK_ENV: str(path)}, clear=True), \
                    patch.object(mutchecks.heavy_lock.fcntl, 'flock', side_effect=[BlockingIOError(), None]) as flock, \
                    patch('sys.stderr', new=io.StringIO()) as error:
                lock = mutchecks.acquire_heavy_lock()
                self.assertIsNotNone(lock)
                lock.close()
                self.assertEqual(os.environ[mutchecks.HEAVY_LOCK_MARKER], str(path))
                self.assertIn(f'waiting for heavy lock {path}', error.getvalue())
            self.assertEqual(flock.call_args_list[0].args[1], mutchecks.heavy_lock.fcntl.LOCK_EX | mutchecks.heavy_lock.fcntl.LOCK_NB)
            self.assertEqual(flock.call_args_list[1].args[1], mutchecks.heavy_lock.fcntl.LOCK_EX)

    def test_marker_skip_behavior(self):
        with temp_root() as root:
            path = (root / 'heavy.lock').resolve()
            for marker, should_skip in ((str(path), True), (str(path) + '.other', False)):
                with self.subTest(should_skip=should_skip), \
                        patch.dict(os.environ, {mutchecks.HEAVY_LOCK_ENV: str(path), mutchecks.HEAVY_LOCK_MARKER: marker}, clear=True), \
                        patch.object(mutchecks.heavy_lock.fcntl, 'flock') as flock:
                    lock = mutchecks.acquire_heavy_lock()
                    if lock is not None:
                        lock.close()
                if should_skip:
                    self.assertIsNone(lock)
                    flock.assert_not_called()
                else:
                    self.assertTrue(flock.called)


class SharedServerTests(unittest.TestCase):
    def test_container_image_matches_dbtest(self):
        source = (mutchecks.ROOT / 'backend/internal/dbtest/dbtest.go').read_text()
        self.assertIn(f'Image = "{mutchecks.POSTGRES_IMAGE}"', source)

    def fake_docker(self, root):
        log = root / 'docker.log'
        write_exec(
            root / 'bin/docker',
            '#!' + sys.executable + '\n'
            "import os, pathlib, sys\n"
            f"log = pathlib.Path({str(log)!r})\n"
            "with log.open('a') as output: output.write(' '.join(sys.argv[1:]) + '\\n')\n"
            "args = sys.argv[1:]\n"
            "if args[:2] == ['run', '-d']:\n"
            "    name = args[args.index('--name') + 1]\n"
            "    count = sum(line.startswith('run -d') for line in log.read_text().splitlines())\n"
            "    if os.environ.get('DOCKER_FAIL_INDEX') == str(count):\n"
            "        print('boom', file=sys.stderr); sys.exit(1)\n"
            "    print('container-' + name); sys.exit(0)\n"
            "if args[0] == 'port':\n"
            "    print('127.0.0.1:' + str(55000 + int(args[1].rsplit('-', 1)[-1]))); sys.exit(0)\n"
            "if args[0] == 'exec':\n"
            "    if '-h' not in args:\n"
            "        sys.exit(0)\n"
            "    probes = sum(line.startswith('exec ') and 'pg_isready' in line\n"
            "                 for line in log.read_text().splitlines())\n"
            "    failures = int(os.environ.get('DOCKER_TCP_FAILURES', '0'))\n"
            "    sys.exit(1 if probes <= failures else 0)\n"
            "sys.exit(0)\n")
        return bin_dir_env(root / 'bin'), log

    def test_start_waits_for_readiness_and_removes_only_its_own_containers(self):
        with temp_root() as root:
            env, log = self.fake_docker(root)
            with patch.dict(os.environ, env, clear=False), \
                    patch.object(socket, 'create_connection', return_value=MagicMock()):
                servers = mutchecks.SharedServers(2).start()
                self.assertEqual(len(servers.dsns), 2)
                self.assertIn('127.0.0.1:55000', servers.dsn(0))
                self.assertIn('127.0.0.1:55001', servers.dsn(1))
                servers.close()
            calls = log.read_text().splitlines()
            self.assertTrue(any(call.startswith('run -d') and '--tmpfs /var/lib/postgresql/data' in call for call in calls))
            self.assertTrue(all('-c max_connections=300' in call for call in calls if call.startswith('run -d')))
            probes = [call for call in calls if 'pg_isready' in call]
            self.assertTrue(probes)
            self.assertTrue(all(call.startswith('exec ') for call in probes))
            self.assertTrue(all(' pg_isready -h 127.0.0.1 -p 5432 -U salon -d salon' in call for call in probes))
            removed = removed_containers(log)
            self.assertEqual(len(removed), 2)
            self.assertTrue(all(call.startswith('rm -f salon-mutcheck-pg-') for call in removed))
            self.assertFalse(any('salon-dev-db' in call for call in removed))

    def test_start_waits_for_tcp_not_only_the_init_socket(self):
        with temp_root() as root:
            env, log = self.fake_docker(root)
            env['DOCKER_TCP_FAILURES'] = '3'
            with patch.dict(os.environ, env, clear=False), \
                    patch.object(socket, 'create_connection', return_value=MagicMock()) as host_tcp:
                mutchecks.SharedServers(1).start().close()
            probes = [call for call in log.read_text().splitlines() if 'pg_isready' in call]
            self.assertEqual(len(probes), 5, probes)
            self.assertTrue(all(' pg_isready -h 127.0.0.1 -p 5432 -U salon -d salon' in call for call in probes))
            self.assertEqual([call.args[0] for call in host_tcp.call_args_list],
                             [('127.0.0.1', 55000), ('127.0.0.1', 55000)])
            self.assertEqual(len(removed_containers(log)), 1)

    def test_failed_start_removes_the_containers_it_created(self):
        with temp_root() as root:
            env, log = self.fake_docker(root)
            env['DOCKER_FAIL_INDEX'] = '2'
            with patch.dict(os.environ, env, clear=False), \
                    patch.object(socket, 'create_connection', return_value=MagicMock()):
                with self.assertRaises(mutchecks.SharedPGError):
                    mutchecks.SharedServers(2).start()
            removed = removed_containers(log)
            self.assertEqual(len(removed), 1)
            self.assertTrue(all(call.startswith('rm -f salon-mutcheck-pg-') for call in removed))

    def test_each_worker_receives_its_own_dsn_and_servers_are_removed(self):
        with temp_root() as root:
            manifest, logs = setup_worker_repo(
                root,
                "import os, pathlib, sys\n"
                "logs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "name = sys.argv[-1].split('/')[1]\n"
                "(logs.parent / ('used-' + name)).write_text(os.environ.get('SALON_TEST_PG_DSN', ''))\n"
                "(logs / 'results.log').write_text(f'1 {name} exit=0 caught=TestGuard restored=True PASS\\n')\n")
            env, docker_log = self.fake_docker(root)
            entries = [go_entry(name=name) for name in ('a', 'b')]
            with patch.object(mutchecks, 'ROOT', root), patch.dict(os.environ, env, clear=False), \
                    patch.object(socket, 'create_connection', return_value=MagicMock()), \
                    patch.object(mutchecks, 'baseline', return_value=True), \
                    patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=1 << 40)), \
                    patch('sys.stdout', new=io.StringIO()):
                self.assertEqual(mutchecks.run_parallel(entries, manifest, 2, logs, io.StringIO(), shared_pg=True), 0)
            used = {name: (logs / f'used-{name}').read_text() for name in ('a', 'b')}
            self.assertEqual(len(set(used.values())), 2)
            self.assertTrue(all(value.startswith('postgres://salon:salon@127.0.0.1:5500') for value in used.values()))
            self.assertEqual(len(removed_containers(docker_log)), 2)

    def test_baseline_and_worker_receive_the_worker_dsn(self):
        with temp_root() as root:
            seen = root / 'dsn.log'
            (root / 'backend').mkdir()
            write_exec(root / 'bin/go', '#!/bin/bash\nprintf "%s\\n" "$SALON_TEST_PG_DSN" >> "' + str(seen) + '"\nexit 0\n')
            manifest, logs = setup_worker_repo(
                root,
                "import os, pathlib, sys\n"
                f"pathlib.Path({str(seen)!r}).open('a').write(os.environ.get('SALON_TEST_PG_DSN', '') + '\\n')\n"
                "logs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "(logs / 'results.log').write_text('1 guard exit=0 caught=TestGuard restored=True PASS\\n')\n")
            env, _ = self.fake_docker(root)
            with patch.object(mutchecks, 'ROOT', root), patch.dict(os.environ, env, clear=False), \
                    patch.object(socket, 'create_connection', return_value=MagicMock()), \
                    patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=1 << 40)), \
                    patch('sys.stdout', new=io.StringIO()):
                self.assertEqual(mutchecks.run_parallel([go_entry()], manifest, 1, logs, io.StringIO(), shared_pg=True), 0)
            self.assertEqual(set(seen.read_text().splitlines()),
                             {'postgres://salon:salon@127.0.0.1:55000/salon?sslmode=disable'})

    def test_worker_server_failure_is_environment_not_caught(self):
        with temp_root() as root:
            write(root / 'guard', 'original')
            manifest = write_manifest(root, [], 'manifest.py')
            logs = root / 'logs'
            logs.mkdir()
            results = io.StringIO()
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.object(mutchecks.SharedServers, 'start', side_effect=mutchecks.SharedPGError('boom')), \
                    patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=1 << 40)), \
                    patch('sys.stderr', new=io.StringIO()) as error:
                self.assertEqual(mutchecks.run_parallel([go_entry()], manifest, 1, logs, results, shared_pg=True), 1)
            self.assertIn('not run (environment)', results.getvalue())
            self.assertIn('启动 PostgreSQL 测试服务器失败', error.getvalue())

    def test_sigterm_removes_shared_servers(self):
        with temp_root(dir=mutchecks.ROOT / '.dev') as root:
            script = build_signal_fixture(
                root,
                commit=True,
                patch_script=lambda text: text.replace(
                    'def main():',
                    'SharedServers._host_accepts_tcp = staticmethod(lambda port, timeout=1.0: True)\n\n\ndef main():',
                    1))
            env, docker_log = self.fake_docker(root)
            with relaxed_disk_headroom():
                process = subprocess.Popen([sys.executable, str(script), '--since', 'HEAD', '--jobs', '2'],
                                           cwd=root, env={**os.environ, **env}, stdout=subprocess.PIPE,
                                           stderr=subprocess.PIPE, start_new_session=True)
            try:
                if not wait_for_path(root / '.dev/mutcheck-worktrees/0/.dev/ready', process):
                    output, error = process.communicate(timeout=5)
                    self.fail(f'fixture never reached mutation: {output!r} {error!r}')
                process.send_signal(signal.SIGTERM)
                process.communicate(timeout=15)
                self.assertEqual(process.returncode, 130)
                removed = removed_containers(docker_log)
                self.assertEqual(len(removed), 1)
                self.assertTrue(all(call.startswith('rm -f salon-mutcheck-pg-') for call in removed))
            finally:
                if process.poll() is None:
                    process.kill()
                process.communicate()


class WorkerTests(unittest.TestCase):
    def test_copy_reproduces_files_with_only_read_only_git_commands(self):
        with temp_root() as base:
            root = base / 'source'
            root.mkdir()
            init_repo(root)
            for name in ('modified', 'deleted', 'staged-deleted'):
                (root / name).write_bytes(b'original\r\n')
            (root / '.gitignore').write_text('ignored\n')
            stage_fixture(root)
            (root / 'modified').write_bytes(b'changed\x00\r\n')
            (root / 'modified').chmod(0o755)
            (root / 'deleted').unlink()
            git(root, 'rm', '-f', 'staged-deleted')
            (root / 'untracked').write_bytes(b'new\xff')
            (root / 'ignored').write_bytes(b'not copied')
            (root / 'link').symlink_to('modified')
            worker = base / 'worker'
            with patch.object(mutchecks.subprocess, 'check_output', wraps=subprocess.check_output) as commands:
                mutchecks.copy_working_tree(root, worker)
            self.assertEqual([call.args[0] for call in commands.call_args_list], [
                ['git', 'ls-files', '-z', '--cached', '--others', '--exclude-standard']])
            self.assertFalse((worker / '.git').exists())
            for name in ('modified', 'untracked'):
                self.assertEqual((worker / name).read_bytes(), (root / name).read_bytes())
            self.assertEqual((worker / 'modified').stat().st_mode, (root / 'modified').stat().st_mode)
            self.assertEqual(os.readlink(worker / 'link'), 'modified')
            for name in ('deleted', 'staged-deleted', 'ignored'):
                self.assertFalse((worker / name).exists(), name)

    def test_cleanup_removes_worker_copies_and_is_idempotent(self):
        with temp_root() as root:
            workers = root / '.dev/mutcheck-worktrees'
            write(workers / '0/file', 'mutation')
            mutchecks.cleanup_workers(workers)
            mutchecks.cleanup_workers(workers)
            self.assertFalse(workers.exists())

    def test_seed_links_baseline_entries_and_prune_drops_mutation_entries(self):
        with temp_root() as root:
            source, target = root / 'source', root / 'target'
            write(source / 'aa/base', 'baseline')
            seeded = mutchecks.seed_cache(source, target)
            write(target / 'aa/new', 'mutation')
            write(target / 'bb/fresh', 'mutation')
            mutchecks.prune_cache(target, seeded)
            self.assertEqual((target / 'aa/base').read_text(), 'baseline')
            self.assertFalse((target / 'aa/new').exists())
            self.assertFalse((target / 'bb').exists())

    def test_serial_run_seeds_and_prunes_files_and_executable_directories(self):
        with temp_root() as root:
            cache = root / '.dev/mutcheck-gocache/run-test'
            write(cache / 'aa/base', 'baseline')
            write(cache / 'bb/keep-d/exec', 'seeded executable')
            write(root / 'guard', 'original')
            write_exec(
                root / 'backend/scripts/mutcheck.sh',
                '#!/bin/bash\n'
                'cache=${GOCACHE:?}\n'
                'printf mutant > "$cache/aa/new"\n'
                'mkdir -p "$cache/bb/keep-d/newdir" "$cache/cc"\n'
                'printf x > "$cache/bb/keep-d/newdir/file"\n'
                'printf y > "$cache/cc/new"\n'
                "echo 'caught by:'\n"
                "echo '--- FAIL: TestGuard (0.00s)'\n"
                'exit 0\n')
            logs = root / 'logs'
            logs.mkdir()
            args = SimpleNamespace(jobs=1, worker_logs=None, locate=False)
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, {'GOCACHE': str(cache)}), \
                    patch.object(mutchecks, 'baseline', return_value=True), \
                    patch('sys.stdout', new=io.StringIO()):
                self.assertEqual(mutchecks.run_selected([go_entry()], root / 'manifest.py', args, logs), 0)
            mutation = cache / 'entry'
            self.assertEqual((mutation / 'aa/base').read_text(), 'baseline')
            self.assertEqual((mutation / 'bb/keep-d/exec').read_text(), 'seeded executable')
            self.assertFalse((mutation / 'aa/new').exists())
            self.assertFalse((mutation / 'bb/keep-d/newdir').exists())
            self.assertFalse((mutation / 'cc').exists())

    def test_workers_use_a_seeded_cache_and_have_mutations_pruned(self):
        with temp_root() as root:
            cache = root / '.dev/mutcheck-gocache/run-test'
            write(cache / 'aa/base', 'baseline')
            manifest, logs = setup_worker_repo(
                root,
                "import os, pathlib, sys\n"
                "cache = pathlib.Path(os.environ['GOCACHE'])\n"
                "(cache / 'bb').mkdir(exist_ok=True)\n"
                "(cache / 'bb' / 'new').write_text('mutation')\n"
                "logs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "(logs.parent / 'used-cache').write_text(str(cache))\n"
                "(logs / 'results.log').write_text('1 guard exit=0 caught=TestGuard restored=True PASS\\n')\n")
            with patch.object(mutchecks, 'ROOT', root), patch.dict(os.environ, {'GOCACHE': str(cache)}), \
                    patch.object(mutchecks, 'baseline', return_value=True), \
                    patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=1 << 40)), \
                    patch('sys.stdout', new=io.StringIO()):
                self.assertEqual(mutchecks.run_parallel([go_entry()], manifest, 1, logs, io.StringIO()), 0)
            worker = cache / 'workers/0'
            self.assertEqual((logs / 'used-cache').read_text(), str(worker))
            self.assertEqual((worker / 'aa/base').read_text(), 'baseline')
            self.assertFalse((worker / 'bb').exists())

    def test_finished_pass_is_reaped_before_a_disk_stop(self):
        with temp_root() as root:
            cache = root / '.dev/mutcheck-gocache/run-test'
            cache.mkdir(parents=True)
            write(root / 'guard', 'original')
            manifest = write_manifest(root, [], 'manifest.py')
            logs = root / 'logs'
            logs.mkdir()
            entries = [go_entry(name=name) for name in ('first', 'second')]
            finished = {'value': False}

            def copy(source, target):
                target.mkdir(parents=True)
                shutil.copy2(source / 'guard', target / 'guard')

            def start(command, **kwargs):
                worker_logs = Path(command[command.index('--worker-logs') + 1])
                name = command[-1].split('/')[1]
                write(worker_logs / 'results.log', f'1 {name} exit=0 caught=TestGuard restored=True PASS\n')
                process = Mock(pid=12345, returncode=0)
                process.poll.side_effect = lambda: 0 if finished['value'] else None
                return process

            def disk_usage(path):
                return Mock(free=(mutchecks.DISK_HEADROOM - 1) if finished['value'] else (1 << 40))

            results = io.StringIO()
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, {'GOCACHE': str(cache)}), \
                    patch.object(mutchecks, 'baseline', return_value=True), \
                    patch.object(mutchecks, 'copy_working_tree', side_effect=copy), \
                    patch.object(mutchecks.subprocess, 'Popen', side_effect=start), \
                    patch.object(mutchecks, 'stop_processes'), \
                    patch.object(mutchecks.shutil, 'disk_usage', side_effect=disk_usage), \
                    patch.object(mutchecks.time, 'sleep', side_effect=lambda _: finished.__setitem__('value', True)), \
                    patch('sys.stdout', new=io.StringIO()), patch('sys.stderr', new=io.StringIO()):
                code = mutchecks.run_parallel(entries, manifest, 1, logs, results)
            self.assertEqual(code, mutchecks.DISK_EXIT)
            content = results.getvalue()
            self.assertIn('1 first exit=0 caught=TestGuard restored=True PASS', content)
            self.assertIn('1 second exit=not-run caught=- restored=True not run (environment)', content)
            self.assertNotIn('1 first exit=not-run', content)

    def test_worker_disk_exit_stops_the_queue_and_shows_real_free_space(self):
        with temp_root() as root:
            cache = root / '.dev/mutcheck-gocache/run-test'
            cache.mkdir(parents=True)
            manifest, logs = setup_worker_repo(
                root,
                "import os, pathlib, sys\n"
                "name = sys.argv[-1].split('/')[1]\n"
                "logs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "if name == 'done':\n"
                "    (logs / 'results.log').write_text('1 done exit=0 caught=TestGuard restored=True PASS\\n')\n"
                "    sys.exit(0)\n"
                "if name == 'disk':\n"
                "    sys.exit(5)\n"
                "pathlib.Path(os.environ['MUTCHECK_TEST_MARKER']).touch()\n"
                "sys.exit(0)\n")
            entries = [go_entry(name=name) for name in ('done', 'disk', 'later')]
            free = 1 << 40
            results = io.StringIO()
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, {'GOCACHE': str(cache),
                                            'MUTCHECK_TEST_MARKER': str(root / 'should-not-run')}), \
                    patch.object(mutchecks, 'baseline', return_value=True), \
                    patch.object(mutchecks.shutil, 'disk_usage', return_value=Mock(free=free)), \
                    patch('sys.stdout', new=io.StringIO()), \
                    patch('sys.stderr', new=io.StringIO()) as error:
                code = mutchecks.run_parallel(entries, manifest, 1, logs, results)
            self.assertEqual(code, mutchecks.DISK_EXIT)
            self.assertIn(mutchecks.disk_message(free), error.getvalue())
            self.assertNotIn('0.0 GB', error.getvalue())
            self.assertFalse((root / 'should-not-run').exists())
            content = results.getvalue()
            self.assertIn('1 done exit=0 caught=TestGuard restored=True PASS', content)
            self.assertIn('1 disk exit=not-run caught=- restored=False FAIL', content)
            self.assertIn('1 later exit=not-run caught=- restored=True not run (environment)', content)

    def test_baseline_failure_never_copies_or_starts_workers(self):
        with temp_root() as root:
            logs = root / 'logs'
            logs.mkdir()
            stale = root / '.dev/mutcheck-worktrees/0'
            write(stale / 'file', 'stale')
            with patch.object(mutchecks, 'ROOT', root), \
                    patch.object(mutchecks, 'baseline', return_value=False) as baseline, \
                    patch.object(mutchecks, 'copy_working_tree') as copy:
                self.assertEqual(mutchecks.run_parallel([], root / 'manifest.py', 4, logs, io.StringIO()), 1)
            baseline.assert_called_once()
            copy.assert_not_called()
            self.assertFalse(stale.parent.exists())

    def test_baselines_overlap_within_limit_and_all_finish_before_mutations(self):
        with temp_root() as root:
            manifest, logs = setup_worker_repo(
                root,
                "import pathlib, sys\nlogs = pathlib.Path(sys.argv[sys.argv.index('--worker-logs') + 1])\n"
                "names = sys.argv[sys.argv.index('--worker-logs') + 2:]\n"
                "assert pathlib.Path('guard').read_text() == 'modified'\n"
                "assert not pathlib.Path('.git').exists()\n"
                "assert pathlib.Path(sys.argv[1]) == logs.parent.parent / 'manifest.py'\n"
                "assert all((logs.parent / f'finished-{p}').exists() for p in ('a', 'b', 'c'))\n"
                "lines = []\nfor selected in names:\n    name = selected.split('/')[1]\n"
                "    lines.append(f'1 {name} exit=0 caught=TestGuard restored=True PASS')\n"
                "    (logs / f'1-{name}.log').write_text('mutation log')\n"
                "(logs / 'results.log').write_text('\\n'.join(lines) + '\\n')\n")
            write(root / 'guard', 'modified')
            write_exec(
                root / 'bin/go',
                '#!' + sys.executable + '\n'
                "import pathlib, sys, time\nlogs = pathlib.Path(__file__).resolve().parent.parent / 'logs'\n"
                "name = sys.argv[-1]\n(logs / f'started-{name}').touch()\ndeadline = time.monotonic() + 5\n"
                "def wait_for(marker):\n    while not (logs / marker).exists():\n"
                "        assert time.monotonic() < deadline, f'timed out waiting for {marker}'\n"
                "        time.sleep(0.01)\n"
                "if name == 'a':\n    wait_for('started-b')\n"
                "elif name == 'b':\n    wait_for('started-a')\n    wait_for('release-b')\n"
                "elif name == 'c':\n    assert (logs / 'finished-a').exists(), 'more than two baselines active'\n"
                "    assert not (logs / 'finished-b').exists()\n    (logs / 'release-b').touch()\n"
                "(logs / f'finished-{name}').touch()\n")
            entries = [dict(kind='e2e', step='1', name='browser', file='guard'),
                       *[go_entry(name=n, packages=[n]) for n in ('a', 'b', 'c')]]

            def e2e(entry, output_dir, output):
                self.assertEqual(mutchecks.ROOT, root)
                for name in ('a', 'b', 'c'):
                    self.assertTrue((output_dir / f'1-{name}.log').exists())
                mutchecks.result_line('1 browser exit=1/0 caught=Guard restored=True PASS', output)
                return True, True

            with patch.object(mutchecks, 'ROOT', root), \
                    patch.dict(os.environ, bin_dir_env(root / 'bin')), \
                    patch.object(mutchecks, 'run_e2e', side_effect=e2e), \
                    patch('sys.stdout', new=io.StringIO()):
                results = io.StringIO()
                self.assertEqual(mutchecks.run_parallel(entries, manifest, 2, logs, results), 0)
            self.assertEqual(results.getvalue().splitlines(), [
                'baseline a exit=0 PASS', 'baseline b exit=0 PASS', 'baseline c exit=0 PASS',
                '1 browser exit=1/0 caught=Guard restored=True PASS',
                '1 a exit=0 caught=TestGuard restored=True PASS',
                '1 b exit=0 caught=TestGuard restored=True PASS',
                '1 c exit=0 caught=TestGuard restored=True PASS'])
            self.assertFalse((root / '.dev/mutcheck-worktrees').exists())
            self.assertEqual((root / 'guard').read_text(), 'modified')

    def test_cross_manifest_queue_reuses_free_worker_and_counts_results(self):
        with temp_root() as root:
            setup_worker_repo(root, Path(mutchecks.__file__).read_text(), with_manifest=False, with_logs=False)
            write_exec(
                root / 'backend/scripts/mutcheck.sh',
                '#!' + sys.executable + '\n'
                "import pathlib, sys, time\n"
                "root = pathlib.Path(sys.argv[-1])\n"
                "name = sys.argv[5]\n"
                "if name == 'long':\n"
                "    deadline = time.monotonic() + 5\n"
                "    while not (root / 'next-finished').exists():\n"
                "        assert time.monotonic() < deadline, 'queue stalled'\n"
                "        time.sleep(0.01)\n"
                "with (root / 'finished').open('a') as out: out.write(name + '\\n')\n"
                "if name == 'next': (root / 'next-finished').touch()\n"
                "if name == 'short': sys.exit(4)\n"
                "if name == 'next': sys.exit(1)\n"
                "print('caught by:\\n--- FAIL: TestGuard (0.00s)')\n")
            # Both manifests deliberately use identical step/name pairs.
            for manifest_name, replacements in [('a', ['long']), ('b', ['short', 'next'])]:
                entries = [go_entry(name=str(i), replacement=value, packages=[str(root)])
                           for i, value in enumerate(replacements)]
                write_manifest(root, entries, f'.dev/codex/{manifest_name}/manifest.py')
            with patch.object(mutchecks, 'affected_entries', side_effect=lambda entries, ref, **kwargs: entries), \
                    patch.object(mutchecks, 'baseline', return_value=True) as baseline, relaxed_disk_headroom():
                code, output, _ = invoke_main(root, '--since', 'main', '--jobs', '2')
            self.assertEqual(code, 1, output)
            baseline.assert_called_once()
            self.assertEqual(len(baseline.call_args.args[0]), 3)
            self.assertEqual((root / 'finished').read_text().splitlines(), ['short', 'next', 'long'])
            self.assertIn('.dev/codex/a/manifest.py selected=1 passed=1 failed=0 environment=0', output)
            self.assertIn('.dev/codex/b/manifest.py selected=2 passed=0 failed=1 environment=1', output)
            self.assertIn('total selected=3 passed=1 failed=1 environment=1', output)
            for manifest_name in ('a', 'b'):
                logs = next((root / '.dev/codex' / manifest_name).glob('mutchecks-*'))
                self.assertTrue((logs / '1-0.log').exists())
            self.assertFalse((root / '.dev/mutcheck-worktrees').exists())

    def test_signals_remove_worker_copies_and_leave_main_file_untouched(self):
        for sig in (signal.SIGINT, signal.SIGTERM):
            with self.subTest(signal=sig), temp_root(dir=mutchecks.ROOT / '.dev') as root:
                script = build_signal_fixture(root, manifests=('a', 'b'))
                with relaxed_disk_headroom():
                    process = subprocess.Popen(
                        [sys.executable, str(script), '--since', 'HEAD', '--jobs', '4', '--no-shared-pg'],
                        cwd=root, env={**os.environ, **bin_dir_env(root / 'bin')},
                        stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
                try:
                    self.assertTrue(wait_for_path(root / '.dev/mutcheck-worktrees/0/.dev/ready', process),
                                    'fixture never reached mutation')
                    self.assertEqual((root / '.dev/mutcheck-worktrees/0/guard').read_text(), 'mutated')
                    process.send_signal(sig)
                    output, error = process.communicate(timeout=15)
                    self.assertEqual(process.returncode, 130, (output, error))
                    self.assertFalse((root / '.dev/mutcheck-worktrees').exists())
                    self.assertFalse((root / '.dev/mutcheck-gocache').exists())
                    self.assertEqual((root / 'guard').read_text(), 'original')
                finally:
                    if process.poll() is None:
                        process.kill()
                    process.communicate()


class SymlinkQueryTests(unittest.TestCase):
    def test_shell_recognises_query_through_symlink(self):
        with temp_root() as base:
            root = base / 'repo'
            copy_mutcheck_sh(root)
            query = write(root / 'backend/internal/db/queries/example.sql', 'SELECT 1;')
            link = base / 'linked'
            link.symlink_to(root, target_is_directory=True)
            calls = base / 'calls'
            write_exec(base / 'bin/go',
                       "#!/bin/bash\necho \"$*\" >> \"$CALLS\"\n"
                       "if [[ $* == *\"-run ^$\"* || $1 == tool ]]; then exit 0; fi\n"
                       "echo '--- FAIL: TestQuery (0.00s)'\nexit 1\n")
            result = subprocess.run(
                ['bash', str(link / 'backend/scripts/mutcheck.sh'),
                 str(link / 'backend/internal/db/queries/example.sql'),
                 'SELECT 1;', 'SELECT 2;', './internal/db'],
                env={**os.environ, **bin_dir_env(base / 'bin'), 'CALLS': str(calls)},
                text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            lines = calls.read_text().splitlines()
            self.assertEqual(lines.count('tool sqlc generate'), 2)
            test_calls = [line for line in lines if line.startswith('test ')]
            self.assertTrue(test_calls)
            self.assertTrue(all('-trimpath' in line for line in test_calls), test_calls)
            self.assertEqual(query.read_text(), 'SELECT 1;')


class StandaloneCacheTests(unittest.TestCase):
    def run_shell(self, root, env, go_body=None):
        seen = root / 'seen'
        script, target = setup_shell_fixture(
            root,
            go_body or (
                f'#!/bin/bash\nprintf "%s\\n" "$GOCACHE" >> "{seen}"\n'
                'if [[ $* == *"-run ^$"* || $1 == tool ]]; then exit 0; fi\n'
                "echo '--- FAIL: TestGuard (0.00s)'\nexit 1\n"))
        result = subprocess.run(
            ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
            env={**env, **bin_dir_env(root / 'bin', env)}, text=True, capture_output=True)
        return result, target, seen

    def assert_standalone_caches_cleaned(self, root, seen, check_prefix=True):
        paths = [Path(line).resolve() for line in seen.read_text().splitlines()]
        self.assertTrue(paths)
        if check_prefix:
            self.assertTrue(all(path.parent == (root / '.dev').resolve() and
                                path.name.startswith('mutcheck-gocache-standalone.')
                                for path in paths), paths)
        self.assertFalse(any(path.exists() for path in paths))
        return paths

    def test_uses_and_removes_a_temporary_cache_when_gocache_is_unset(self):
        with temp_root() as root:
            result, target, seen = self.run_shell(root, env_without('GOCACHE'))
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assert_standalone_caches_cleaned(root, seen)
            self.assertEqual(target.read_text(), 'original')

    def test_keeps_a_caller_provided_cache_and_does_not_create_a_temporary_one(self):
        with temp_root() as root:
            provided = root / 'provided-cache'
            provided.mkdir()
            result, target, seen = self.run_shell(root, {**os.environ, 'GOCACHE': str(provided)})
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(set(seen.read_text().splitlines()), {str(provided)})
            self.assertTrue(provided.exists())
            self.assertFalse(list((root / '.dev').glob('mutcheck-gocache-standalone.*')))
            self.assertEqual(target.read_text(), 'original')

    def test_removes_temporary_cache_on_failure(self):
        with temp_root() as root:
            body = (f'#!/bin/bash\nprintf "%s\\n" "$GOCACHE" >> "{root / "seen"}"\n'
                    'if [[ $* == *"-run ^$"* ]]; then exit 1; fi\nexit 0\n')
            result, target, seen = self.run_shell(root, env_without('GOCACHE'), body)
            self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
            self.assertIn('mutated code does not build', result.stderr)
            self.assert_standalone_caches_cleaned(root, seen, check_prefix=False)
            self.assertFalse((root / '.dev/mutcheck-backup').exists())
            self.assertEqual(target.read_text(), 'original')

    def test_removes_temporary_cache_on_sigterm(self):
        with temp_root() as root:
            seen, marker = root / 'seen', root / 'test-running'
            script, target = setup_shell_fixture(
                root,
                f'#!/bin/bash\nprintf "%s\\n" "$GOCACHE" >> "{seen}"\n'
                'if [[ $* == *"-run ^$"* ]]; then exit 0; fi\n'
                f'touch "{marker}"\nsleep 30\n')
            env = env_without('GOCACHE')
            env.update(bin_dir_env(root / 'bin', env))
            process = subprocess.Popen(
                ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, start_new_session=True)
            try:
                self.assertTrue(wait_for_path(marker, process), 'fixture never reached tests')
                paths = [Path(line).resolve() for line in seen.read_text().splitlines()]
                self.assertTrue(paths)
                os.killpg(process.pid, signal.SIGTERM)
                output = process.communicate(timeout=15)[0]
                self.assertIn(process.returncode, (143, -signal.SIGTERM), output)
                self.assertEqual(target.read_text(), 'original')
                self.assertFalse((root / '.dev/mutcheck-backup').exists())
                self.assertFalse(any(path.exists() for path in paths))
                self.assertFalse(list((root / '.dev').glob('mutcheck-gocache-standalone.*')))
            finally:
                if process.poll() is None:
                    os.killpg(process.pid, signal.SIGKILL)
                process.communicate()

    def test_signal_during_cleanup_does_not_abort_restore(self):
        # The fake cp signals mutcheck.sh while it is restoring, like the copy
        # heavy_lock.py forwards after a Ctrl-C or killpg already reached the shell.
        endings = {'finished run': ("echo '--- FAIL: TestGuard (0.00s)'\nexit 1\n", lambda sig: 0),
                   'interrupted run': ('kill -{sig} "$MUTCHECK_PID"\nexit 1\n', lambda sig: 128 + sig)}
        for sig in (signal.SIGINT, signal.SIGTERM):
            for ending, (last_step, expected) in endings.items():
                with self.subTest(signal=sig, ending=ending), temp_root() as root:
                    signalled = root / 'signalled'
                    script, target = setup_shell_fixture(
                        root,
                        '#!/bin/bash\n'
                        'if [[ $* == *"-run ^$"* ]]; then exit 0; fi\n'
                        # go runs inside $(...), so the script is the grandparent.
                        'MUTCHECK_PID=$(ps -o ppid= -p "$PPID" | tr -d " ")\n'
                        + last_step.replace('{sig}', str(int(sig))))
                    write_exec(root / 'bin/cp',
                               '#!/bin/bash\n'
                               f'if [[ $1 == */original ]]; then kill -{int(sig)} "$PPID"; touch "{signalled}"; fi\n'
                               f'exec {shutil.which("cp")} "$@"\n')
                    env = env_without('GOCACHE')
                    env.update(bin_dir_env(root / 'bin', env))
                    result = subprocess.run(
                        ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                        env=env, text=True, capture_output=True)
                    output = result.stdout + result.stderr
                    self.assertTrue(signalled.exists(), output)
                    self.assertEqual(result.returncode, expected(sig), output)
                    self.assertEqual(target.read_text(), 'original')
                    self.assertFalse((root / '.dev/mutcheck-backup').exists())
                    self.assertFalse(list((root / '.dev').glob('mutcheck-gocache-standalone.*')))

    def test_restore_uses_and_removes_a_temporary_cache(self):
        with temp_root() as root:
            seen = root / 'seen'
            script, query = setup_shell_fixture(
                root,
                f'#!/bin/bash\nprintf "%s\\n" "$GOCACHE" >> "{seen}"\nexit 0\n',
                target='backend/internal/db/queries/example.sql',
                content='mutated sql\n')
            slot = root / '.dev/mutcheck-backup'
            write(slot / 'path', str(query) + '\n')
            write(slot / 'original', 'original sql\n')
            env = env_without('GOCACHE')
            env.update(bin_dir_env(root / 'bin', env))
            result = subprocess.run(['bash', str(script), '--restore'], env=env, text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout.strip(), f'restored: {query}')
            self.assertEqual(query.read_text(), 'original sql\n')
            self.assertFalse(slot.exists())
            paths = self.assert_standalone_caches_cleaned(root, seen)
            self.assertNotIn((Path.home() / '.cache/go-build').resolve(), paths)


class EnvironmentTests(unittest.TestCase):
    def e2e_reset_fixture(self, fail_on, npm_exit, caught=False, guards=None, restore_fail=False):
        guards = ['TestGuard'] if guards is None else guards
        caught_titles = list(guards) if caught is True else (list(caught) if caught else [])
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        root = Path(folder.name)
        write(root / 'guard', 'original')
        script = copy_mutcheck_sh(root)
        if restore_fail:
            write(script, '#!/bin/bash\n[ "$1" = --restore ] && exit 7\nexit 0\n')
        write_exec(
            root / 'scripts/dev.sh',
            '#!/bin/bash\n'
            'case "$1" in\n'
            '  reset)\n'
            '    n=0; [ -f "$FAKE_RESET_COUNTER" ] && n=$(cat "$FAKE_RESET_COUNTER")\n'
            '    n=$((n+1)); echo $n > "$FAKE_RESET_COUNTER"\n'
            '    if [ "$n" -eq "$FAKE_RESET_FAIL_ON" ]; then exit 9; fi ;;\n'
            '  down) exit 0 ;;\n'
            'esac\n')
        (root / 'admin').mkdir()
        write_exec(
            root / 'bin/npm',
            '#!' + sys.executable + '\n'
            'import json, os, pathlib, sys\n'
            'counter = pathlib.Path(os.environ["FAKE_NPM_COUNTER"])\n'
            'n = int(counter.read_text()) if counter.exists() else 0\n'
            'counter.write_text(str(n + 1))\n'
            'caught = json.loads(os.environ["FAKE_NPM_CAUGHT_GUARDS"])\n'
            'if caught and n == 0:\n'
            '    specs = []\n'
            '    for title in json.loads(os.environ["FAKE_NPM_GUARDS"]):\n'
            '        failed = title in caught\n'
            '        result = ({"status": "failed", "errors": [{"message": "expect(x)"}]}\n'
            '                  if failed else {"status": "passed"})\n'
            '        specs.append({"title": title, "tests": [{"projectName": "default", '
            '"status": "unexpected" if failed else "expected", "results": [result]}]})\n'
            '    print(json.dumps({"specs": specs}))\n'
            '    sys.exit(1)\n'
            'sys.exit(int(os.environ["FAKE_NPM_EXIT"]))\n')
        entry = dict(kind='e2e', step='1', name='browser', file='guard',
                     original='original', replacement='mutated',
                     guards=guards, spec='e2e/browser.spec.ts')
        manifest = write_manifest(root, [entry])
        env = {**os.environ, **bin_dir_env(root / 'bin'),
               'FAKE_RESET_FAIL_ON': str(fail_on), 'FAKE_RESET_COUNTER': str(root / 'reset-count'),
               'FAKE_NPM_EXIT': str(npm_exit), 'FAKE_NPM_COUNTER': str(root / 'npm-count'),
               'FAKE_NPM_GUARDS': json.dumps(guards), 'FAKE_NPM_CAUGHT_GUARDS': json.dumps(caught_titles)}
        with patch.object(mutchecks, 'SLOT', root / '.dev/mutcheck-backup'), \
                patch.object(mutchecks, 'affected_entries', side_effect=lambda entries, ref, **kwargs: entries), \
                patch.object(mutchecks, 'baseline', return_value=True), \
                patch.dict(os.environ, env, clear=True):
            code, output, _ = invoke_main(root, '--since', 'main')
        return code, output, next(manifest.parent.glob('mutchecks-*'))

    def assert_e2e_reset(self, kwargs, expected_line, expected_summary, is_env, reset_log=None):
        code, output, logs = self.e2e_reset_fixture(**kwargs)
        self.assertEqual(code, 1, output)
        content = (logs / 'results.log').read_text()
        self.assertIn(expected_line, content)
        if not is_env:
            self.assertNotIn('not run (environment)', content)
        if reset_log == 'mutated':
            self.assertIn('reset failed exit=9', (logs / '1-browser/mutated-command.log').read_text())
            self.assertFalse((logs / '1-browser/restored-command.log').exists())
        elif reset_log == 'restored':
            self.assertIn('reset failed exit=9', (logs / '1-browser/restored-command.log').read_text())
        self.assertIn(expected_summary, output)

    def test_e2e_mutated_reset_failure_is_environment(self):
        self.assert_e2e_reset(
            dict(fail_on=1, npm_exit=0),
            '1 browser exit=4/not-run caught=- restored=True not run (environment)',
            'selected=1 passed=0 failed=0 environment=1', True, 'mutated')

    def test_e2e_restored_reset_failure_is_environment(self):
        self.assert_e2e_reset(
            dict(fail_on=2, npm_exit=1, caught=True),
            '1 browser exit=1/4 caught=TestGuard restored=True not run (environment)',
            'selected=1 passed=0 failed=0 environment=1', True, 'restored')

    def test_e2e_restored_reset_without_catch_fails(self):
        self.assert_e2e_reset(
            dict(fail_on=2, npm_exit=0),
            '1 browser exit=0/4 caught=- restored=True FAIL',
            'selected=1 passed=0 failed=1 environment=0', False)

    def test_e2e_restored_reset_partial_catch_fails(self):
        self.assert_e2e_reset(
            dict(fail_on=2, npm_exit=1, caught=['TestGuard'], guards=['TestGuard', 'TestGuardTwo']),
            '1 browser exit=1/4 caught=TestGuard restored=True FAIL',
            'selected=1 passed=0 failed=1 environment=0', False)

    def test_e2e_restore_failure_after_environment_fails(self):
        self.assert_e2e_reset(
            dict(fail_on=2, npm_exit=1, caught=True, restore_fail=True),
            '1 browser exit=1/4 caught=TestGuard restored=True FAIL',
            'selected=1 passed=0 failed=1 environment=0', False)

    def test_e2e_environment_never_counts_as_passed(self):
        self.assert_e2e_reset(
            dict(fail_on=1, npm_exit=0, guards=[]),
            '1 browser exit=4/not-run caught=- restored=True not run (environment)',
            'selected=1 passed=0 failed=0 environment=1', True)

    def test_e2e_exit_four_without_reset_marker_fails(self):
        for caught, expected_line in (
            (False, '1 browser exit=4/4 caught=- restored=True FAIL'),
            (True, '1 browser exit=1/4 caught=TestGuard restored=True FAIL'),
        ):
            with self.subTest(caught=caught):
                self.assert_e2e_reset(
                    dict(fail_on=0, npm_exit=4, caught=caught), expected_line,
                    'selected=1 passed=0 failed=1 environment=0', False)

    def test_baseline_retries_only_environment_package_once(self):
        for persistent in (False, True):
            with self.subTest(persistent=persistent), temp_root() as root:
                (root / 'backend').mkdir()
                logs = root / 'logs'
                logs.mkdir()
                write_exec(
                    root / 'bin/go',
                    '#!' + sys.executable + '\n'
                    "import pathlib, sys\n"
                    "root = pathlib.Path(__file__).resolve().parent.parent\n"
                    "marker = root / ('attempts-' + sys.argv[-1])\n"
                    "n = int(marker.read_text()) if marker.exists() else 0\n"
                    "marker.write_text(str(n + 1))\n"
                    f"if sys.argv[-1] == 'a' and (n == 0 or {persistent!r}):\n"
                    f"    print({mutchecks.ENVIRONMENT_SIGNATURE!r})\n"
                    "    print('--- FAIL: TestGuard (0.00s)')\n"
                    "    sys.exit(1)\n")
                entries = [go_entry(packages=[name]) for name in ('a', 'b')]
                with patch.object(mutchecks, 'ROOT', root), \
                        patch.dict(os.environ, bin_dir_env(root / 'bin')), \
                        patch('sys.stderr', new=io.StringIO()):
                    results = io.StringIO()
                    self.assertEqual(mutchecks.baseline(entries, logs, results), not persistent)
                self.assertEqual((root / 'attempts-a').read_text(), '2')
                self.assertIn('baseline a environment failure; retrying once', results.getvalue())
                self.assertIn('baseline a exit=4 not run (environment)' if persistent else 'baseline a exit=0 PASS',
                              results.getvalue())
                self.assertIn(mutchecks.ENVIRONMENT_SIGNATURE, (logs / 'baseline-0.log').read_text())
                if not persistent:
                    self.assertEqual((root / 'attempts-b').read_text(), '1')

    def test_baseline_retry_launch_error_is_terminal_and_summarized(self):
        with temp_root() as root:
            entry = go_entry()
            manifest = write_manifest(root, [entry])
            process = Mock()
            process.poll.return_value = 1
            handles = []

            def start(command, **kwargs):
                handles.append(kwargs['stdout'])
                if len(handles) == 2:
                    raise OSError('retry launch failed')
                kwargs['stdout'].write(mutchecks.ENVIRONMENT_SIGNATURE + '\n')
                kwargs['stdout'].flush()
                return process

            with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                    patch.object(mutchecks.subprocess, 'Popen', side_effect=start), \
                    patch.object(mutchecks, 'stop_processes') as stop, \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, output, error = invoke_main(root, '--since', 'main')
            mutate.assert_not_called()
            self.assertEqual([call.args[0] for call in stop.call_args_list], [[process], []])
            self.assertTrue(all(handle.closed for handle in handles))
            self.assertEqual(code, 1)
            self.assertIn('baseline a exit=2 FAIL', output)
            self.assertIn('retry launch failed', error)
            self.assertIn('total selected=1 passed=0 failed=1 environment=0', output)
            logs = next(manifest.parent.glob('mutchecks-*'))
            self.assertIn(mutchecks.ENVIRONMENT_SIGNATURE, (logs / 'baseline-0.log').read_text())
            self.assertEqual((logs / 'baseline-0-retry.log').read_text(), 'retry launch failed\n')
            self.assertEqual(json.loads((logs / 'baseline-outcomes.json').read_text()),
                             {'a': {'code': 2, 'environment': False}})

    def test_mixed_baseline_outcomes_count_ordinary_failure_per_entry(self):
        with temp_root() as root:
            entries = [go_entry(name=name, packages=packages)
                       for name, packages in [('environment', ['a']), ('ordinary', ['b']), ('both', ['a', 'b'])]]
            write_manifest(root, entries)
            processes = []

            def start(command, **kwargs):
                process = Mock()
                if command[-1] == 'a':
                    kwargs['stdout'].write(mutchecks.ENVIRONMENT_SIGNATURE + '\n')
                    process.poll.return_value = 1
                else:
                    kwargs['stdout'].write('ordinary failure\n')
                    process.poll.side_effect = [None, 1]
                kwargs['stdout'].flush()
                processes.append(process)
                return process

            with patch.object(mutchecks, 'affected_entries', return_value=entries), \
                    patch.object(mutchecks.subprocess, 'Popen', side_effect=start), \
                    patch.object(mutchecks, 'stop_processes'), \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, output, _ = invoke_main(root, '--since', 'main', '--jobs', '2')
            mutate.assert_not_called()
            self.assertEqual(len(processes), 3)
            self.assertEqual(code, 1)
            self.assertIn('baseline a exit=4 not run (environment)', output)
            self.assertIn('baseline b exit=1 FAIL', output)
            self.assertIn('.dev/codex/a/manifest.py selected=3 passed=0 failed=2 environment=1', output)
            self.assertIn('total selected=3 passed=0 failed=2 environment=1', output)

    def run_entry_script_manifest(self, root, mutcheck_body):
        setup_worker_repo(root, Path(mutchecks.__file__).read_text(), with_manifest=False, with_logs=False)
        write_exec(root / 'backend/scripts/mutcheck.sh', mutcheck_body)
        entry = go_entry()
        write_manifest(root, [entry])
        with patch.object(mutchecks, 'affected_entries', return_value=[entry]), \
                patch.object(mutchecks, 'baseline', return_value=True), relaxed_disk_headroom():
            return invoke_main(root, '--since', 'main')

    def test_entry_environment_never_parses_caught_and_has_separate_counts(self):
        for code, signature in ((0, True), (4, True), (4, False)):
            with self.subTest(code=code, signature=signature), temp_root() as root:
                status, output, _ = self.run_entry_script_manifest(
                    root,
                    '#!' + sys.executable + '\nimport sys\n' +
                    f'print({mutchecks.ENVIRONMENT_SIGNATURE!r})\n' * signature +
                    "print('caught by:\\n--- FAIL: TestGuard (0.00s)')\n"
                    f'sys.exit({code})\n')
                self.assertEqual(status, 1)
                self.assertIn('exit=4 caught=- restored=True not run (environment)', output)
                self.assertIn('.dev/codex/a/manifest.py selected=1 passed=0 failed=0 environment=1', output)
                self.assertIn('total selected=1 passed=0 failed=0 environment=1', output)

    def test_entry_exit_two_stays_failed_even_with_environment_signature(self):
        with temp_root() as root:
            status, output, _ = self.run_entry_script_manifest(
                root,
                '#!' + sys.executable + '\nimport sys\n'
                f'print({mutchecks.ENVIRONMENT_SIGNATURE!r})\n'
                "print('mutcheck: mutated migration does not apply:')\n"
                "print('    test.go:1: migrate up: boom')\n"
                'sys.exit(2)\n')
            self.assertEqual(status, 1)
            self.assertIn('exit=2 caught=- restored=True FAIL', output)
            self.assertIn('.dev/codex/a/manifest.py selected=1 passed=0 failed=1 environment=0', output)
            self.assertNotIn('not run (environment)', output)
            self.assertEqual((root / 'guard').read_text(), 'original')

    def test_baseline_environment_counts_whole_unrun_manifest(self):
        with temp_root() as root:
            entries = [go_entry(name=name) for name in ('one', 'two')]
            write_manifest(root, entries)

            def baseline(entries, logs, results, **kwargs):
                mutchecks.result_line('baseline a exit=4 not run (environment)', results)
                (logs / 'baseline-outcomes.json').write_text(json.dumps({'a': {'code': 4, 'environment': True}}))
                return False

            with patch.object(mutchecks, 'affected_entries', return_value=entries), \
                    patch.object(mutchecks, 'baseline', side_effect=baseline), \
                    patch.object(mutchecks, 'run_go') as mutate:
                code, output, _ = invoke_main(root, '--since', 'main')
            mutate.assert_not_called()
            self.assertEqual(code, 1)
            self.assertIn('total selected=2 passed=0 failed=0 environment=2', output)

    def test_shell_retries_and_restores_without_counting_environment_as_caught(self):
        for outcome, expected in (('environment', 4), ('caught', 0), ('passed', 1)):
            with self.subTest(outcome=outcome), temp_root() as root:
                script, target = setup_shell_fixture(
                    root,
                    '#!' + sys.executable + '\n'
                    "import pathlib, sys\n"
                    "if '^$' in sys.argv: sys.exit(0)\n"
                    "marker = pathlib.Path(__file__).resolve().parent.parent / 'attempts'\n"
                    "n = int(marker.read_text()) if marker.exists() else 0\n"
                    "marker.write_text(str(n + 1))\n"
                    f"if n == 0 or {outcome == 'environment'!r}:\n"
                    f"    print({mutchecks.ENVIRONMENT_SIGNATURE!r})\n"
                    "    print('--- FAIL: TestGuard (0.00s)')\n"
                    "    sys.exit(1)\n"
                    f"if {outcome == 'caught'!r}:\n"
                    "    print('--- FAIL: TestGuard (0.00s)')\n"
                    "    sys.exit(1)\n")
                result = subprocess.run(
                    ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                    env={**os.environ, **bin_dir_env(root / 'bin')}, text=True, capture_output=True)
                content = result.stdout + result.stderr
                self.assertEqual(result.returncode, expected, content)
                self.assertEqual((root / 'attempts').read_text(), '2')
                self.assertEqual(target.read_text(), 'original')
                self.assertFalse((root / '.dev/mutcheck-backup').exists())
                self.assertEqual('caught by:' in content, outcome == 'caught')
                self.assertIn('retrying test run once', content)
                if outcome == 'environment':
                    self.assertIn('not run (environment)', content)
                else:
                    self.assertNotIn(mutchecks.ENVIRONMENT_SIGNATURE, content)

    def test_shell_classifies_mutated_migration_apply_as_build_error(self):
        cases = [
            ('backend/internal/db/migrations/00099_example.sql', 'migrate up', 2, 1, True),
            ('backend/internal/db/migrations/00099_example.sql', 'connection refused', 4, 2, False),
            ('guard.go', 'migrate up', 4, 2, False),
        ]
        for target_name, detail, expected, attempts, classified in cases:
            with self.subTest(target=target_name, detail=detail), temp_root() as root:
                marker = root / 'attempts'
                script, target = setup_shell_fixture(
                    root,
                    '#!/bin/bash\n'
                    'if [[ $* == *"-run ^$"* ]]; then exit 0; fi\n'
                    f'echo attempt >> {str(marker)!r}\n'
                    f'echo {mutchecks.ENVIRONMENT_SIGNATURE!r} >&2\n'
                    f'echo "    test.go:1: {detail}" >&2\n'
                    'exit 1\n',
                    target=target_name)
                result = subprocess.run(
                    ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                    env={**os.environ, **bin_dir_env(root / 'bin')}, text=True, capture_output=True)
                content = result.stdout + result.stderr
                self.assertEqual(result.returncode, expected, content)
                self.assertEqual(marker.read_text(), 'attempt\n' * attempts)
                self.assertEqual('mutcheck: mutated migration does not apply:' in content, classified)
                self.assertEqual('not run (environment)' in content, not classified)
                self.assertEqual(target.read_text(), 'original')
                self.assertFalse((root / '.dev/mutcheck-backup').exists())

    def test_shell_exits_environment_when_shared_server_is_unreachable(self):
        with temp_root() as root:
            script, target = setup_shell_fixture(root)
            result = subprocess.run(
                ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                env={**os.environ, 'SALON_TEST_PG_DSN': 'postgres://salon:salon@127.0.0.1:1/salon'},
                text=True, capture_output=True)
            self.assertEqual(result.returncode, 4, result.stdout + result.stderr)
            self.assertIn('not run (environment)', result.stderr)
            self.assertEqual(target.read_text(), 'original')

    def test_shell_reprobes_after_a_failed_mutated_run(self):
        with temp_root() as root:
            marker = root / 'running'
            script, target = setup_shell_fixture(
                root,
                '#!/bin/bash\n'
                'if [[ $* == *"-run ^$"* ]]; then exit 0; fi\n'
                f'touch {str(marker)!r}\n'
                'sleep 1\n'
                "echo '--- FAIL: TestGuard (0.00s)'\n"
                'exit 1\n')
            listener = socket.socket()
            listener.bind(('127.0.0.1', 0))
            listener.listen()
            port = listener.getsockname()[1]
            process = subprocess.Popen(
                ['bash', str(script), str(target), 'original', 'mutated', './internal/example'],
                env={**os.environ, **bin_dir_env(root / 'bin'),
                     'SALON_TEST_PG_DSN': f'postgres://salon:salon@127.0.0.1:{port}/salon'},
                text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                self.assertTrue(wait_for_path(marker, process), 'mutated test never ran')
                listener.close()
                output, error = process.communicate(timeout=15)
            finally:
                if process.poll() is None:
                    process.kill()
                process.communicate()
                listener.close()
            self.assertEqual(process.returncode, 4, output + error)
            self.assertIn('became unreachable', error)
            self.assertEqual(target.read_text(), 'original')

if __name__ == '__main__':
    unittest.main()
