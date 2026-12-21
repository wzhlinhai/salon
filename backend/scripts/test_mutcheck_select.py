"""Pure unit tests for mutcheck_select.py using string fixtures (no git, no subprocess, no ROOT patching)."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import mutcheck_select as sel  # noqa: E402


def make_inputs(whole=(), modified=(), lines=None, working=None, ref=None, pkg_dirs=None, views=frozenset()):
    lines = lines or {}
    working = working or {}
    ref = ref or {}
    pkg_dirs = pkg_dirs or {}
    return sel.SelectInputs(
        whole=frozenset(whole),
        modified=frozenset(modified),
        changed_lines=lambda paths: {p: lines[p] for p in paths if p in lines},
        read_working=lambda p: working.get(p),
        read_ref=lambda p: ('present', ref[p]) if p in ref else ('absent', ''),
        package_dirs=lambda pkg: pkg_dirs.get(pkg, []),
        views=views,
    )


class SelectPureTests(unittest.TestCase):
    def test_select_entries_by_bare_and_step_name(self):
        entries = [
            {'step': 's1', 'name': 'alpha'},
            {'step': 's2', 'name': 'beta'},
        ]
        self.assertEqual(sel.select_entries(entries, ['alpha']), [entries[0]])
        self.assertEqual(sel.select_entries(entries, ['s2/beta']), [entries[1]])
        with self.assertRaises(ValueError):
            sel.select_entries(entries, ['missing'])

    def test_go_entry_narrows_by_declaration(self):
        src = (
            "package demo\n\n"
            "func ProtectA() bool {\n"
            "    return true\n"
            "}\n\n"
            "func UnrelatedB() bool {\n"
            "    return false\n"
            "}\n"
        )
        entry = {
            'kind': 'go',
            'step': 's1',
            'name': 'guard-a',
            'file': 'backend/internal/demo/demo.go',
            'original': 'return true',
            'replacement': 'return false',
            'guards': ['TestGuardA'],
            'packages': ['./internal/demo'],
        }
        # Edit only inside UnrelatedB (line 8) -> skipped
        inputs = make_inputs(
            modified=['backend/internal/demo/demo.go'],
            lines={'backend/internal/demo/demo.go': [(8, 8)]},
            working={'backend/internal/demo/demo.go': src},
            pkg_dirs={'./internal/demo': ['backend/internal/demo']},
        )
        selected, stats = sel.affected_entries([entry], inputs)
        self.assertEqual(selected, [])
        self.assertEqual(stats['go_skipped'], 1)

        # Edit inside ProtectA (line 4) -> selected
        inputs_hit = make_inputs(
            modified=['backend/internal/demo/demo.go'],
            lines={'backend/internal/demo/demo.go': [(4, 4)]},
            working={'backend/internal/demo/demo.go': src},
            pkg_dirs={'./internal/demo': ['backend/internal/demo']},
        )
        selected_hit, stats_hit = sel.affected_entries([entry], inputs_hit)
        self.assertEqual(selected_hit, [entry])
        self.assertEqual(stats_hit['go_skipped'], 0)

    def test_changed_guard_test_selects_only_matching_entry(self):
        test_old = (
            "package demo\n\n"
            "func TestA(t *testing.T) {\n    _ = 1\n}\n\n"
            "func TestB(t *testing.T) {\n    _ = 2\n}\n"
        )
        test_new = test_old.replace('_ = 1', '_ = 10')
        entry_a = {
            'kind': 'go', 'step': 's1', 'name': 'a',
            'file': 'backend/internal/demo/demo.go', 'original': 'x', 'replacement': 'y',
            'guards': ['TestA'], 'packages': ['./internal/demo'],
        }
        entry_b = {
            'kind': 'go', 'step': 's1', 'name': 'b',
            'file': 'backend/internal/demo/demo.go', 'original': 'x', 'replacement': 'y',
            'guards': ['TestB'], 'packages': ['./internal/demo'],
        }
        inputs = make_inputs(
            modified=['backend/internal/demo/demo_test.go'],
            lines={'backend/internal/demo/demo_test.go': [(4, 4)]},
            working={'backend/internal/demo/demo_test.go': test_new},
            ref={'backend/internal/demo/demo_test.go': test_old},
            pkg_dirs={'./internal/demo': ['backend/internal/demo']},
        )
        selected, _ = sel.affected_entries([entry_a, entry_b], inputs)
        self.assertEqual(selected, [entry_a])

    def test_query_entry_selected_by_changed_migration_table(self):
        mig = "ALTER TABLE orders ADD COLUMN note text NOT NULL DEFAULT '';"
        q_orders = "-- name: GetOrder :one\nSELECT id FROM orders WHERE id = $1;\n"
        q_staff = "-- name: GetStaff :one\nSELECT id FROM staff WHERE id = $1;\n"
        entry_orders = {
            'kind': 'go', 'step': 's1', 'name': 'q-orders',
            'file': 'backend/internal/db/queries/orders.sql',
            'original': 'WHERE id = $1', 'replacement': 'WHERE true',
            'guards': ['TestOrders'], 'packages': ['./internal/orders'],
        }
        entry_staff = {
            'kind': 'go', 'step': 's1', 'name': 'q-staff',
            'file': 'backend/internal/db/queries/staff.sql',
            'original': 'WHERE id = $1', 'replacement': 'WHERE true',
            'guards': ['TestStaff'], 'packages': ['./internal/staff'],
        }
        inputs = make_inputs(
            whole=['backend/internal/db/migrations/00999_orders_note.sql'],
            working={
                'backend/internal/db/migrations/00999_orders_note.sql': mig,
                'backend/internal/db/queries/orders.sql': q_orders,
                'backend/internal/db/queries/staff.sql': q_staff,
            },
            pkg_dirs={'./internal/orders': ['backend/internal/orders'], './internal/staff': ['backend/internal/staff']},
        )
        selected, stats = sel.affected_entries([entry_orders, entry_staff], inputs)
        self.assertEqual(selected, [entry_orders])
        self.assertEqual(stats['skipped'], 1)
        self.assertEqual(stats['tables'], {'orders'})

    def test_referenced_only_table_skips_insert_selects_delete(self):
        mig = "CREATE TABLE child (id uuid PRIMARY KEY, parent_id uuid REFERENCES parents(id));"
        q_insert = "-- name: AddParent :exec\nINSERT INTO parents (id) VALUES ($1);\n"
        q_delete = "-- name: DelParent :exec\nDELETE FROM parents WHERE id = $1;\n"
        e_insert = {
            'kind': 'go', 'step': 's1', 'name': 'ins',
            'file': 'backend/internal/db/queries/p_ins.sql',
            'original': 'VALUES ($1)', 'replacement': 'VALUES (gen_random_uuid())',
            'guards': ['TestIns'], 'packages': ['./internal/p'],
        }
        e_delete = {
            'kind': 'go', 'step': 's1', 'name': 'del',
            'file': 'backend/internal/db/queries/p_del.sql',
            'original': 'WHERE id = $1', 'replacement': 'WHERE true',
            'guards': ['TestDel'], 'packages': ['./internal/p'],
        }
        inputs = make_inputs(
            whole=['backend/internal/db/migrations/00999_child.sql'],
            working={
                'backend/internal/db/migrations/00999_child.sql': mig,
                'backend/internal/db/queries/p_ins.sql': q_insert,
                'backend/internal/db/queries/p_del.sql': q_delete,
            },
            pkg_dirs={'./internal/p': ['backend/internal/p']},
        )
        selected, stats = sel.affected_entries([e_insert, e_delete], inputs)
        self.assertEqual(selected, [e_delete])
        self.assertEqual(stats['referenced'], {'parents'})
        self.assertEqual(stats['skipped'], 1)


if __name__ == '__main__':
    unittest.main()
