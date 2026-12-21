"""Pure mutation-check entry selection rules.

Given changed paths, line ranges, file readers, and package-directory lookup,
selects affected manifest entries without invoking git or touching the filesystem.
"""
from dataclasses import dataclass
from pathlib import Path
import re
from typing import Callable

from sql_tables import (
    destructive_tables,
    direct_tables,
    expanded_statements,
    mask_sql,
    migration_entry_destructive,
    migration_entry_tables,
    name_positions,
    query_entry_source,
    query_entry_tables,
    referenced_tables,
    statement_tables,
)


@dataclass(frozen=True)
class SelectInputs:
    """Inputs and read adapters supplied to affected_entries()."""

    whole: frozenset
    modified: frozenset
    changed_lines: Callable
    read_working: Callable
    read_ref: Callable
    package_dirs: Callable
    views: frozenset = frozenset()


def go_declarations(source):
    """Return (first, last, name) top-level declarations in gofmt-formatted source."""
    lines = source.splitlines()
    starts = [index for index, line in enumerate(lines)
              if line.startswith(('func ', 'type ', 'var ', 'const '))]
    docs = []
    for start in starts:
        doc = start
        while doc > 0 and lines[doc - 1].startswith('//'):
            doc -= 1
        docs.append(doc)
    boundaries = set(docs)
    boundaries.update(index for index, line in enumerate(lines)
                      if line.startswith(('import', 'package')))
    declarations = []
    for start, doc in zip(starts, docs):
        end = next((boundary for boundary in sorted(boundaries) if boundary > start), len(lines))
        while end > start + 1 and not lines[end - 1].strip():
            end -= 1
        match = re.match(r'func\s+(?:\([^)]*\)\s*)?(\w+)', lines[start])
        declarations.append((doc + 1, end, match.group(1) if match else None))
    return declarations


def go_declaration_items(source):
    """Return (first, last, name, header, text) for each top-level declaration."""
    lines = source.splitlines()
    items = []
    for first, last, name in go_declarations(source):
        body = lines[first - 1:last]
        header = next((line for line in body if not line.startswith('//')), '')
        items.append((first, last, name, header, '\n'.join(body)))
    return items


def added_declaration_runs(name, text):
    """Return whether a declaration (added or removed) runs at load time and so affects existing tests."""
    if name in ('init', 'TestMain'):
        return True
    code = [line for line in text.splitlines() if not line.startswith('//')]
    return bool(code) and code[0].startswith('var ') and any('(' in line for line in code)


def go_test_names(source):
    """Return top-level test functions in a Go test file, excluding TestMain."""
    return {name for _, _, name in go_declarations(source)
            if name is not None and name.startswith('Test') and name != 'TestMain'}




def changed_migration_tables(changed, read_working, read_ref, ref='ref'):
    """Return (all_tables, direct, referenced_only, reason) for changed migrations."""
    direct = set()
    referenced = set()
    reason = None
    for path in sorted(changed):
        if not path.startswith('backend/internal/db/migrations/') or not path.endswith('.sql'):
            continue
        ref_state, ref_source = read_ref(path)
        if ref_state == 'error':
            return True, set(), set(), f'{path} (cannot read {ref})'
        sources = []
        working = read_working(path)
        if working is not None:
            sources.append(working)
        if ref_state == 'present':
            sources.append(ref_source)
        if not sources:
            return True, set(), set(), f'{path} (missing in {ref} and working tree)'
        for source in sources:
            for start, end, _, names in expanded_statements(source):
                if names is None:
                    line = source.count('\n', 0, start) + 1
                    return True, set(), set(), f'{path}:{line}'
                text = source[start:end]
                own = direct_tables(text)
                references = referenced_tables(mask_sql(text))
                if own is None or references is None:
                    line = source.count('\n', 0, start) + 1
                    return True, set(), set(), f'{path}:{line}'
                direct |= own
                referenced |= references
    return False, direct, referenced - direct, reason




def select_entries(entries, names):
    unknown = set(names) - {e['name'] for e in entries} - {e['step'] + '/' + e['name'] for e in entries}
    if unknown:
        raise ValueError('unknown entries: ' + ', '.join(sorted(unknown)))
    return [e for e in entries if not names or e['name'] in names or e['step'] + '/' + e['name'] in names]


def declaration_narrows(entry):
    """Return whether a go entry's protected file is selected by declaration."""
    path = entry['file']
    return (entry['kind'] == 'go' and path.endswith('.go') and not path.endswith('_test.go')
            and not path.startswith(('backend/internal/db/queries/', 'backend/internal/db/migrations/')))


def declaration_selected(entry, ranges, source):
    """Return whether a changed line intersects the declaration containing the original."""
    if ranges is None or source is None:
        return True
    if source.count(entry['original']) != 1:
        return True
    position = source.find(entry['original'])
    last_position = position + max(0, len(entry['original']) - 1)
    first_line = source.count('\n', 0, position) + 1
    last_line = source.count('\n', 0, last_position) + 1
    declarations = [(first, last) for first, last, _ in go_declarations(source)
                    if first <= last_line and last >= first_line]
    if not declarations:
        return bool(ranges)
    return any(first <= changed_last and last >= changed_first
               for first, last in declarations for changed_first, changed_last in ranges)


def query_block_selected(entry, ranges, source):
    """Return whether a changed line touches the sqlc query block (or file header) holding the original."""
    if ranges is None or source is None or source.count(entry['original']) != 1:
        return True
    starts = name_positions(source)
    if not starts:
        return True
    offsets = [source.count('\n', 0, start) + 1 for start in starts]
    position = source.find(entry['original'])
    index = max((i for i, start in enumerate(starts) if start <= position), default=None)
    if index is None:
        return True
    block_first = offsets[index]
    block_last = (offsets[index + 1] - 1) if index + 1 < len(offsets) else source.count('\n') + 1
    return any(changed_first < offsets[0] or (changed_first <= block_last and changed_last >= block_first)
               for changed_first, changed_last in ranges)


def changed_test_states(changed, ranges_by_path, modified, read_working, read_ref):
    """Return package-directory guard-test selection states for changed _test.go files."""
    states = {}
    for path in sorted(changed):
        if not path.endswith('_test.go'):
            continue
        directory = str(Path(path).parent)
        state = states.setdefault(directory, {'guards': set(), 'select_all': False})
        ranges = ranges_by_path.get(path)
        if ranges is None:
            working = read_working(path)
            if working is None:
                status, source = read_ref(path)
                if status == 'present':
                    state['guards'] |= go_test_names(source)
                else:
                    state['select_all'] = True
            elif path in modified:
                state['select_all'] = True
            else:
                state['guards'] |= go_test_names(working)
            continue
        source = read_working(path)
        if source is None:
            state['select_all'] = True
            continue
        declarations = go_declarations(source)
        old_status, old_source = read_ref(path)
        old_items = go_declaration_items(old_source) if old_status == 'present' else None
        new_items = {(first, last): (key, text) for first, last, _, key, text in go_declaration_items(source)}
        if old_items is not None:
            old_texts = {text for _, _, _, _, text in old_items}
            old_keys = {key for _, _, _, key, _ in old_items}
            new_texts = {text for _, text in new_items.values()}
            new_keys = {key for key, _ in new_items.values()}
            for _, _, name, key, text in old_items:
                # 删除（或改签名）已有的非测试声明：无法知道谁在用它。
                # 加载时运行的声明（init、TestMain、带调用的 var）同样看全文：同首行的另一个声明还在也不算数。
                if text not in new_texts and (added_declaration_runs(name, text) or (
                        key not in new_keys and not (name or '').startswith('Test'))):
                    state['select_all'] = True
        for first, last in ranges:
            for declaration_first, declaration_last, name in declarations:
                if declaration_first > last or declaration_last < first:
                    continue
                if old_items is not None:
                    key, text = new_items[(declaration_first, declaration_last)]
                    if text in old_texts:
                        continue
                    if key not in old_keys and not added_declaration_runs(name, text):
                        # 只新增声明：已有守护测试用不到它，只有新增的 Test 函数算新守护。
                        if name is not None and name.startswith('Test'):
                            state['guards'].add(name)
                        continue
                if name is not None and name.startswith('Test') and name != 'TestMain':
                    state['guards'].add(name)
                else:
                    state['select_all'] = True
    return states




def affected_entries(entries, inputs, whole_file=False):
    """Select entries affected by the changes described in SelectInputs.

    Returns (selected, stats) where stats contains skipped, go_skipped,
    tables, referenced, all, and reason.
    """
    whole = inputs.whole
    modified = inputs.modified
    changed = whole | modified
    changed_sql = any(path.startswith(('backend/internal/db/queries/', 'backend/internal/db/migrations/'))
                      for path in changed)
    migrations_changed = any(path.startswith('backend/internal/db/migrations/') for path in changed)
    all_tables, changed_tables, referenced_only, reason = changed_migration_tables(
        changed, inputs.read_working, inputs.read_ref)
    views = inputs.views
    old_tests = {}
    for path in changed:
        if path.endswith('_test.go'):
            text = inputs.read_working(path)
            if text is not None:
                directory = str(Path(path).parent)
                old_tests[directory] = old_tests.get(directory, set()) | set(
                    re.findall(r'^\s*func\s+(\w+)\s*\(', text, re.M))
    ranges_by_path = {} if whole_file else inputs.changed_lines(
        {path for path in changed if path.endswith('.go')})
    test_states = {} if whole_file else changed_test_states(
        changed, ranges_by_path, modified, inputs.read_working, inputs.read_ref)
    query_ranges = {} if whole_file else inputs.changed_lines(
        {path for path in changed if path.startswith('backend/internal/db/queries/') and path.endswith('.sql')})
    migration_sources, query_sources = {}, {}
    selected = []
    skipped = go_skipped = 0
    sources = {}

    def working_source(path):
        if path not in sources:
            sources[path] = inputs.read_working(path)
        return sources[path]

    def pkg_dir_strs(package):
        return [str(p) for p in inputs.package_dirs(package)]

    def old_guard_selected(entry):
        return any(set(entry['guards']) & old_tests.get(directory, set())
                   for package in entry.get('packages', []) for directory in pkg_dir_strs(package))

    def new_guard_selected(entry):
        for package in entry.get('packages', []):
            for directory in pkg_dir_strs(package):
                state = test_states.get(directory)
                if state is not None and (state['select_all'] or set(entry['guards']) & state['guards']):
                    return True
        return False

    for entry in entries:
        path = entry['file']
        affected = path in changed
        if affected and path in query_ranges:
            affected = query_block_selected(entry, query_ranges[path], working_source(path))
        if path.startswith(('backend/internal/db/queries/', 'backend/internal/db/migrations/')):
            if not affected and migrations_changed:
                if all_tables:
                    affected = True
                elif path.startswith('backend/internal/db/migrations/'):
                    if path not in migration_sources:
                        source = working_source(path)
                        migration_sources[path] = (source, expanded_statements(source) if source else [])
                    source, statements = migration_sources[path]
                    tables = None if source is None else migration_entry_tables(entry, source, statements)
                    affected = tables is None or bool(tables & changed_tables)
                    if not affected and tables and tables & referenced_only:
                        destructive = migration_entry_destructive(entry, source, statements)
                        affected = destructive is None or bool(destructive & referenced_only)
                else:
                    if path not in query_sources:
                        source = working_source(path)
                        query_sources[path] = (source, name_positions(source) if source else [])
                    source, positions = query_sources[path]
                    tables = None if source is None else query_entry_tables(entry, source, positions, views)
                    affected = tables is None or bool(tables & changed_tables)
                    if not affected and tables and tables & referenced_only:
                        destructive = destructive_tables(query_entry_source(entry, source, positions))
                        affected = destructive is None or bool(destructive & referenced_only)
        if entry['kind'] == 'e2e':
            affected |= 'admin/' + entry['spec'] in changed
        else:
            if not whole_file and affected and declaration_narrows(entry):
                affected = declaration_selected(entry, ranges_by_path.get(path), working_source(path))
            if whole_file and not affected and old_tests:
                affected |= old_guard_selected(entry)
            if not whole_file and not affected and test_states and entry['kind'] == 'go':
                affected |= new_guard_selected(entry)
            if not affected and entry['kind'] == 'go':
                old_selected = path in changed
                if not old_selected and old_tests:
                    old_selected = old_guard_selected(entry)
                go_skipped += int(old_selected)
        if changed_sql and not affected and path.startswith(('backend/internal/db/queries/', 'backend/internal/db/migrations/')):
            skipped += 1
        if affected:
            selected.append(entry)

    stats = {
        'skipped': skipped,
        'go_skipped': go_skipped,
        'tables': changed_tables,
        'referenced': referenced_only,
        'all': all_tables,
        'reason': reason,
    }
    return selected, stats
