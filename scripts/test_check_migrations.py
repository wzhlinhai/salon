#!/usr/bin/env python3
"""Unit tests for scripts/check_migrations.py."""

from __future__ import annotations

import contextlib
import io
import pathlib
import sys
import tempfile
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import check_migrations  # noqa: E402


class CheckMigrationsTest(unittest.TestCase):
    def test_current_repository_migrations_pass(self) -> None:
        violations = check_migrations.check_migrations_dir(
            check_migrations.DEFAULT_MIGRATIONS_DIR
        )
        self.assertEqual(violations, [])

    def test_synthetic_unannotated_drop_column_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00113_drop_legacy_col.sql"
            mig.write_text(
                "-- +goose Up\n"
                "ALTER TABLE orders DROP COLUMN legacy_note;\n\n"
                "-- +goose Down\n"
                "ALTER TABLE orders ADD COLUMN legacy_note text;\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(len(violations), 1)
            self.assertEqual(violations[0].rule, "DROP COLUMN")
            self.assertEqual(violations[0].line, 2)

            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr):
                code = check_migrations.main(["--migrations-dir", tmp])
            self.assertEqual(code, 1)
            self.assertIn("DROP COLUMN", stderr.getvalue())

    def test_synthetic_unannotated_drop_table_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00114_drop_old_table.sql"
            mig.write_text(
                "-- +goose Up\n"
                "DROP TABLE IF EXISTS legacy_cache;\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(len(violations), 1)
            self.assertEqual(violations[0].rule, "DROP TABLE")

    def test_synthetic_unannotated_alter_column_type_multiline_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00115_widen_amount.sql"
            mig.write_text(
                "-- +goose Up\n"
                "ALTER TABLE orders\n"
                "  ALTER COLUMN total_cents\n"
                "  SET DATA TYPE bigint;\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(len(violations), 1)
            self.assertEqual(violations[0].rule, "ALTER COLUMN ... TYPE")
            self.assertEqual(violations[0].line, 3)

    def test_allow_destructive_annotation_in_up_section_passes(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00116_contract_phase.sql"
            mig.write_text(
                "-- +goose Up\n"
                "-- allow-destructive: contract phase after v1.2 rollout\n"
                "ALTER TABLE orders DROP COLUMN legacy_note;\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(violations, [])

    def test_destructive_ddl_in_goose_down_is_ignored(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00117_expand_new_feature.sql"
            mig.write_text(
                "-- +goose Up\n"
                "CREATE TABLE feature_flags (id uuid PRIMARY KEY);\n"
                "ALTER TABLE orders ADD COLUMN feature_code text;\n\n"
                "-- +goose Down\n"
                "ALTER TABLE orders DROP COLUMN feature_code;\n"
                "DROP TABLE feature_flags;\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(violations, [])

    def test_allow_destructive_in_down_does_not_exempt_up(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00118_misplaced_annotation.sql"
            mig.write_text(
                "-- +goose Up\n"
                "DROP TABLE legacy_items;\n\n"
                "-- +goose Down\n"
                "-- allow-destructive\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(len(violations), 1)
            self.assertEqual(violations[0].rule, "DROP TABLE")

    def test_grandfathered_baseline_threshold(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00112_grandfathered.sql"
            mig.write_text(
                "-- +goose Up\n"
                "ALTER TABLE orders DROP COLUMN old_col;\n",
                encoding="utf-8",
            )
            self.assertEqual(
                check_migrations.check_migrations_dir(pathlib.Path(tmp), baseline=112),
                [],
            )
            violations = check_migrations.check_migrations_dir(
                pathlib.Path(tmp), baseline=111
            )
            self.assertEqual(len(violations), 1)

    def test_comments_and_string_literals_do_not_false_positive(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            mig = pathlib.Path(tmp) / "00119_safe_notes.sql"
            mig.write_text(
                "-- +goose Up\n"
                "-- Never run DROP TABLE or DROP COLUMN here.\n"
                "/* Also avoid ALTER COLUMN x TYPE text */\n"
                "CREATE TABLE audit_notes (\n"
                "  note text NOT NULL DEFAULT 'DROP TABLE foo; DROP COLUMN bar'\n"
                ");\n",
                encoding="utf-8",
            )
            violations = check_migrations.check_migrations_dir(pathlib.Path(tmp))
            self.assertEqual(violations, [])


if __name__ == "__main__":
    unittest.main()
