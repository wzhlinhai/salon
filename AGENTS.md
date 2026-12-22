## Codebase

- Before adding a business table, business operation, permission, or store setting: read `backend/README.md` (tenant isolation, operation layer, login and permissions).
- Before adding an admin page: read `admin/README.md`. Before writing or reviewing any admin UI: read `admin/DESIGN.md` (the design system) and check the result against screenshots as its 「验收」 section says.
- Writing or reviewing code: apply `CODING_STANDARDS.md` rule by rule.
- Running the app locally: `scripts/dev.sh up|down|reset|status`. End-to-end tests: `BROWSER_FAKE_MERCHANT=on scripts/dev.sh reset` (the merchant-backend login test needs the browser service and the fake merchant site that `up` then starts), then `npm run e2e` in `admin/` (the full suite locks last month, so it needs a fresh database). `scripts/dev.sh reset --real` additionally imports this store's real basics from the Meiguanjia archive (see `scripts/mgj/README.md`); it is for looking at pages and trying the AI, never before e2e.
- Checking that a test guards a protection: `backend/scripts/mutcheck.sh`.
