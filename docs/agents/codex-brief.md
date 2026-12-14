# Codex brief

How Claude dispatches a task to Codex. Codex sees only the brief: it does not read `CLAUDE.md`, so everything below that Codex must do goes into the brief itself.

## Dispatch

```bash
node ~/.claude/skills/codex-delegate/scripts/relay.mjs --brief .dev/codex/<task>/brief.txt \
  --network-access --cd /home/linhai/WorkSpace/salon --out-dir .dev/codex/<task>/runs > .dev/codex/<task>/relay.log 2>&1
```

- `--network-access` on every implementation dispatch and every `--session <threadId>` resume; a resume also needs `--sandbox workspace-write` beside it. Without it the sandbox has no Docker and no browser, so `go test`, `mutcheck.sh` and e2e all fail on the environment.
- Read-only reviews use `--read-only --ignore-user-config` instead. The sandbox cannot write files there, so a review brief asks for the findings in the final message.
- The thread id for a `--session` resume is `threadId` in `<out-dir>/result.json`; save it to `.dev/codex/<task>/thread.txt`.
- While a read-only review is running, do not run mutchecks or other edits in the same worktree: the reviewer reads whatever is on disk, and a temporary mutation shows up as a finding.
- Before dispatching, run `scripts/dev.sh down` and confirm ports 8080 and 3000 are free (`ss -ltnp | grep -E ':8080 |:3000 '`). In a non-main worktree, first set that worktree's own three `DEV_*` variables and check those ports instead. The sandbox cannot see processes started outside it: a sandboxed `dev.sh down` deletes their pid files without stopping them, leaving orphans that block the next `dev.sh up`.
- On merge, discard this side of every conflict in generated artifacts such as `api.d.ts`, `openapi.json`, and `dbgen/*`, then rerun `sqlc generate` / `npm run generate:api`; never hand-merge them. When migration numbers conflict, the later merger renames to the next free number and reruns the migration tests.

## Brief skeleton

```xml
<task>   repo, branch (already checked out), goal; no commit, no push, no branch switch;
         files to read first; the CODING_STANDARDS.md rules this task touches, quoted </task>
<change> current state, required behaviour, what to leave untouched; tests and mutchecks per change </change>
<gates>  the commands below </gates>
<report> write to .dev/codex/<task>/report.md, then summarise it in the final message </report>
```

- `<task>` quotes the ticket step's text and the owner's decisions verbatim. Before dispatching, map every sentence of that text to a `<change>` item or to the out-of-scope list; mark each rule Claude added that the text does not state, and tell the user about it. Reviews check the diff against the same text.
- When the brief deletes a variable, check, or `finally` block, name what it protected and what protects it afterwards. A deleted request counter or cleanup is a silent regression otherwise.
- Before writing "existing tests pass unchanged", grep the tests for assertions and fixtures that pin the behaviour this task changes. List the ones the brief allows Codex to change; otherwise Codex stops mid-task to ask.
- When a change adds writes to a table on a path test fixtures use (e.g. opening a card), grep tests that count or list that table and name them in the brief as allowed to change.
- Before requiring a test scenario, grep the rule messages on that path to check no existing rule rejects it; replace a scenario the code cannot reach instead of demanding it.
- Rejection status in briefs and tests: an `ops.Rule` rejection is 409; a request-format or schema rejection (enum, format, length) is 422.

## Gates

Codex runs every applicable gate through `scripts/gate.py .dev/codex/<task> <label> -- …` and fixes failures before reporting. Each output goes to a log file under `.dev/codex/<task>/`; read the exit code, never pipe a long-running command through a filter. Read progress with `scripts/gate.py --summary .dev/codex/<task> [--prefix <label-prefix>]`, rather than reading gates.jsonl or logs.

- `backend/`: `gofmt -l .` (no output), `go vet ./...`, `golangci-lint run ./...`, `go tool sqlc generate` then `go tool sqlc diff`, `go test ./...` (no `-count=1`: Go reruns only packages whose code or dependencies changed; `mutcheck.sh` forces a real run itself), and the protection checks the branch affects (`scripts/mutchecks.py --since main --jobs 4`, every manifest in one run, see below).
- `admin/`: `npm run generate:api` then check `app/utils/api.d.ts` changed only if the API did, `npm run lint`, `npm run typecheck`.
- e2e: the specs covering the pages or components the task changed (`npm run e2e -- e2e/<name>.spec.ts`); the full suite when shared code changed (`useApi`, composables, `helpers.ts`, layouts). As **one** shell command: the sandbox kills background processes when each command ends, so `dev.sh` and the tests must share one command.

  ```bash
  L=.dev/codex/<task>; if scripts/dev.sh reset > $L/reset.log 2>&1; then (cd admin && npm run e2e -- <specs> > ../$L/e2e.log 2>&1); s=$?; echo "e2e exit=$s"; else s=$?; echo "reset failed exit=$s"; fi; scripts/dev.sh down > $L/down.log 2>&1; (exit $s)
  ```

  The command exits with the reset or e2e status, not `down`'s. Drop `<specs>` to run the full suite.

- `gate.py` runs heavy gates (`go test`, mutchecks, `mutcheck.sh`, `dev.sh`, e2e) through shared memory-admitted slots (`GATE_HEAVY_SLOTS`, default 3; slots 1+ require `MemAvailable >= GATE_HEAVY_MEM_FLOOR_MB`, default 6 GB; `dev.sh` and `e2e` take every slot), and its record shows `lock_wait` and `slot`. They compete for Docker and the CPU: concurrent runs pushed orders past the 10-minute test timeout and made e2e assertions time out. Run them through `gate.py` only; `mutchecks.py` and standalone `mutcheck.sh` take slot 0 (`.dev/heavy.lock`) themselves, so a direct invocation also waits instead of overloading the machine. Run mutchecks with `--jobs 4` maximum for Go entries (higher values are clamped to 4; `MUTCHECK_MAX_JOBS` can lower it), always via `gate.py`; all selected manifests share one guard-test baseline and one queue across worker copies; each manifest keeps its own logs and summary; e2e runs serially after Go, and `--jobs` does not change what counts as caught. A mutcheck counts as caught only when the failing test names are the tests guarding that protection. A failure caused by the environment (Docker, browser, port) is not a catch: report it as "not run" and rerun.
- A mutation removes only the protection itself (a lock clause, one condition, one audit call) and leaves the statement around it: a mutation that also deletes the read or the call makes the guard fail for another reason and proves nothing.
- A mutation that moves code (not just deletes it) is easy to get wrong on the command line: edit entries with `mutchecks.py --set` / `--append` (see below), and check the log says "caught by". "does not build" or "NOT caught" is not a pass. Run every mutcheck on the final code: one recorded before a later edit (for example, before deleting a query it calls) may no longer build.
- A protection in the admin UI (no `mutcheck.sh` there): temporarily remove it, run the guarding e2e in the same one-command form, restore it, report both results.
- Every protection of a P0 ticket lives in one manifest, `.dev/codex/<ticket>/manifest.py`, run by `backend/scripts/mutchecks.py` (its docstring gives the format). Manifests contain literal data only: use `backend/scripts/mutchecks.py --set <manifest> <name> <field> <value-file>` to edit a field, or `--append <manifest> <entries-json-file>` to add entries; both validate loading and locate touched entries before saving. Each step, and each fix round, appends or rewrites its entries, runs only the affected ones across every manifest with `backend/scripts/mutchecks.py --since main --jobs 4` (no manifest argument; Go entries only when a changed line falls in the protected declaration, including its doc comment, or in a touched guard test; a helper/non-Test/TestMain/var/type/const line in a modified test file selects the whole package, while added/untracked/renamed/copied test files select only guards defined in that file and deleted files use the ref guard set; file-level fallback for unparseable diffs; e2e specs and SQL entries by the rules below; go entries run only their guard tests), and runs `backend/scripts/mutchecks.py --locate` (no manifest) every round, so a change that moves code under another ticket's protections is caught: an entry whose original no longer matches is rewritten in the step whose edit moved it. For SQL entries, `--since` narrows by table: a migration entry is selected by its own file or a changed migration that touches a table it guards, and a query entry by its own `.sql` file or a changed migration that touches a table it reads/writes. Changed migrations are compared in both the ref and working-tree versions (renames count as delete plus add); quoted names, `REFERENCES` targets, `DELETE ... USING`, comma `FROM`, `UPDATE ... FROM`, `RENAME TO` and policy `USING`/`WITH CHECK` subqueries are included. A changed migration that cannot be attributed to tables (function/view/rule bodies, `DO` blocks, unknown statements) selects every SQL entry, and a query using a view name from the migrations is selected. The table rule applies only when a migration changed; otherwise SQL entries are selected only by their own files (and guard tests). The summary on stderr lists the changed tables, how many SQL entries the table rule skipped, and how many Go entries the declaration rule skipped. Run with `--whole-file` (only with `--since`) to restore file-level Go selection for diagnosis. A real run starts one PostgreSQL container per Go worker and hands each worker its own `SALON_TEST_PG_DSN`, so `dbtest` reuses it instead of starting a container per `go test`; `--no-shared-pg` restores the per-test containers for diagnosis. The full manifest runs once per ticket, on main after its last step merges (CLAUDE.md workflow step 10), not in every round.
- When a Codex run ends in any way (finished, quota, crash), run `backend/scripts/mutcheck.sh --restore` before reviewing: an interrupted mutation leaves its backup in `.dev/mutcheck-backup/`.

## Report

`.dev/codex/<task>/report.md`, never `/tmp`, at most about 200 lines: files changed; how each change was made and which test guards it; any decision that departs from the brief, with the reason. Gate commands, exit codes and times live in `gates.jsonl` and `gate.py --summary`, so the report does not copy them: it lists the final gate labels and results, and for each failure the few lines that show the cause plus the log path.

The report also carries a **protection inventory**: one row per guard the diff adds (a condition, filter, sort or group key, permission, stale-response check, UI restriction such as a disabled input or a cleared dependent field), each naming its manifest entry or the reason it has none. In admin pages each of these is a guard with its own row: every `current()` / `guard.next()` check on a response, every `finally` reset, and every `v-if` or `:disabled` that hides or disables a write control by state. Every guard in the diff has a row; reviews check the diff against this table.
