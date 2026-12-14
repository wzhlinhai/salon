#!/usr/bin/env python3
"""Expand-Contract migration policy guard for Salon PostgreSQL migrations.

Scans goose SQL migrations (`backend/internal/db/migrations/*.sql`) in their
`-- +goose Up` sections (strictly ignoring `-- +goose Down`) and flags
destructive DDL (`DROP TABLE`, `DROP COLUMN`, `ALTER COLUMN ... TYPE`) in new
migrations above the grandfathered baseline unless explicitly annotated with
`-- allow-destructive`.
"""

from __future__ import annotations

import argparse
import dataclasses
import pathlib
import re
import sys
from typing import Iterable

DEFAULT_BASELINE_VERSION = 112
DEFAULT_MIGRATIONS_DIR = (
    pathlib.Path(__file__).resolve().parent.parent
    / "backend"
    / "internal"
    / "db"
    / "migrations"
)

_FILENAME_VERSION_RE = re.compile(r"^(\d+)_.*\.sql$")
_GOOSE_UP_RE = re.compile(r"^\s*--\s*\+goose\s+Up\b", re.IGNORECASE)
_GOOSE_DOWN_RE = re.compile(r"^\s*--\s*\+goose\s+Down\b", re.IGNORECASE)
_ALLOW_DESTRUCTIVE_RE = re.compile(r"--[^\n]*\ballow-destructive\b", re.IGNORECASE)

_DESTRUCTIVE_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("DROP TABLE", re.compile(r"\bDROP\s+TABLE\b", re.IGNORECASE)),
    ("DROP COLUMN", re.compile(r"\bDROP\s+COLUMN\b", re.IGNORECASE)),
    (
        "ALTER COLUMN ... TYPE",
        re.compile(
            r"\bALTER\s+(?:COLUMN\s+)?(?:\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_]*)\s+(?:SET\s+DATA\s+)?TYPE\b",
            re.IGNORECASE,
        ),
    ),
)


@dataclasses.dataclass(frozen=True)
class Violation:
    path: pathlib.Path
    line: int
    rule: str
    snippet: str

    def format(self) -> str:
        return (
            f"{self.path}:{self.line}: destructive DDL ({self.rule}) in migration "
            f"without '-- allow-destructive': {self.snippet}"
        )


def parse_migration_version(filename: str) -> int | None:
    match = _FILENAME_VERSION_RE.match(filename)
    if not match:
        return None
    return int(match.group(1))


def extract_up_section(sql: str) -> str:
    """Return SQL with `-- +goose Down` lines replaced by blank lines to preserve line numbers."""
    in_down = False
    out_lines: list[str] = []
    for line in sql.splitlines():
        if _GOOSE_DOWN_RE.match(line):
            in_down = True
            out_lines.append("")
            continue
        if _GOOSE_UP_RE.match(line):
            in_down = False
            out_lines.append("")
            continue
        out_lines.append("" if in_down else line)
    return "\n".join(out_lines)


def strip_comments_and_strings(sql: str) -> str:
    """Replace SQL comments and string literals with spaces while preserving newlines."""
    out: list[str] = []
    i = 0
    n = len(sql)
    while i < n:
        ch = sql[i]
        nxt = sql[i + 1] if i + 1 < n else ""

        # Line comment: -- ... \n
        if ch == "-" and nxt == "-":
            while i < n and sql[i] != "\n":
                out.append(" ")
                i += 1
            continue

        # Block comment: /* ... */
        if ch == "/" and nxt == "*":
            out.append(" ")
            out.append(" ")
            i += 2
            depth = 1
            while i < n and depth > 0:
                if sql[i] == "/" and i + 1 < n and sql[i + 1] == "*":
                    depth += 1
                    out.append(" ")
                    out.append(" ")
                    i += 2
                elif sql[i] == "*" and i + 1 < n and sql[i + 1] == "/":
                    depth -= 1
                    out.append(" ")
                    out.append(" ")
                    i += 2
                else:
                    out.append("\n" if sql[i] == "\n" else " ")
                    i += 1
            continue

        # Single-quoted string literal (handles '' escapes)
        if ch == "'":
            out.append(" ")
            i += 1
            while i < n:
                if sql[i] == "'":
                    out.append(" ")
                    i += 1
                    if i < n and sql[i] == "'":
                        out.append(" ")
                        i += 1
                        continue
                    break
                out.append("\n" if sql[i] == "\n" else " ")
                i += 1
            continue

        # Dollar-quoted string literal: $tag$ ... $tag$
        if ch == "$":
            tag_match = re.match(r"\$[A-Za-z_0-9]*\$", sql[i:])
            if tag_match:
                tag = tag_match.group(0)
                end = sql.find(tag, i + len(tag))
                if end == -1:
                    end = n
                else:
                    end += len(tag)
                for k in range(i, end):
                    out.append("\n" if sql[k] == "\n" else " ")
                i = end
                continue

        out.append(ch)
        i += 1

    return "".join(out)


def check_migration_text(
    path: pathlib.Path,
    sql: str,
    *,
    baseline: int = DEFAULT_BASELINE_VERSION,
) -> list[Violation]:
    version = parse_migration_version(path.name)
    if version is None or version <= baseline:
        return []

    up_sql = extract_up_section(sql)
    if _ALLOW_DESTRUCTIVE_RE.search(up_sql):
        return []

    sanitized = strip_comments_and_strings(up_sql)
    raw_lines = up_sql.splitlines()
    violations: list[Violation] = []

    for rule_name, pattern in _DESTRUCTIVE_PATTERNS:
        for match in pattern.finditer(sanitized):
            line_no = sanitized.count("\n", 0, match.start()) + 1
            snippet = raw_lines[line_no - 1].strip() if 0 <= line_no - 1 < len(raw_lines) else ""
            violations.append(
                Violation(path=path, line=line_no, rule=rule_name, snippet=snippet)
            )

    violations.sort(key=lambda v: (v.line, v.rule))
    return violations


def check_migrations_dir(
    migrations_dir: pathlib.Path,
    *,
    baseline: int = DEFAULT_BASELINE_VERSION,
) -> list[Violation]:
    if not migrations_dir.is_dir():
        raise FileNotFoundError(f"migrations directory not found: {migrations_dir}")

    violations: list[Violation] = []
    for path in sorted(migrations_dir.glob("*.sql")):
        sql = path.read_text(encoding="utf-8")
        violations.extend(check_migration_text(path, sql, baseline=baseline))
    return violations


def main(argv: Iterable[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Enforce Expand-Contract policy on new PostgreSQL migrations."
    )
    parser.add_argument(
        "--migrations-dir",
        type=pathlib.Path,
        default=DEFAULT_MIGRATIONS_DIR,
        help=f"Directory containing goose .sql migrations (default: {DEFAULT_MIGRATIONS_DIR})",
    )
    parser.add_argument(
        "--baseline",
        type=int,
        default=DEFAULT_BASELINE_VERSION,
        help=f"Grandfathered migration version threshold (default: {DEFAULT_BASELINE_VERSION})",
    )
    args = parser.parse_args(list(argv) if argv is not None else None)

    violations = check_migrations_dir(args.migrations_dir, baseline=args.baseline)
    if violations:
        for violation in violations:
            print(violation.format(), file=sys.stderr)
        print(
            f"Migration policy check failed: {len(violations)} destructive DDL violation(s). "
            "Use expand-contract or annotate intentional destructive changes with '-- allow-destructive'.",
            file=sys.stderr,
        )
        return 1

    sql_count = len(list(args.migrations_dir.glob("*.sql")))
    print(
        f"Migration policy check passed ({sql_count} migration file(s) scanned, baseline <= {args.baseline:05d})."
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
