# Testing, Documentation, and I18N Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never run Go tools or project binaries directly on the host; use the prescribed Docker toolchain and isolated service test environments.
- Never write runtime data, configs, logs, coverage, VM images, or build/test artifacts into the checkout. Use the stable project-scoped OS temp root and per-run isolation.
- Never make routine `make test` launch the browser E2E suite or Incus; E2E is the on-demand `tests/e2e.sh` suite and Incus is selected by `INCUS_TESTS=1`.
- Never claim a docs host or deployment is configured merely because its URL is predictable; do not create or require owner credentials/tokens.
- Never ship untranslated human-readable strings, locale-key drift, a missing English key, inaccessible controls, or an LTR-only Arabic layout.

## CRITICAL - ALWAYS DO
- Use the approved wrapped test/lint gate in the primary session and verify the child's actual exit status. Keep required test/build work in containers; keep project caches and outputs under the project temp root and clean task-owned generated outputs.
- Keep routine validation at or above 60% Go coverage (or the higher `coverage_minimum`); include the project's snapshot, vet/staticcheck, vulnerability, license, shell, and binary/HTTP checks through `make test`.
- Run Incus systemd/OpenRC lifecycle suites only through the `INCUS_TESTS=1` selector when that scenario is required. Run browser E2E separately with `tests/e2e.sh` when requested/required; cover SSR and no-JS flows, browser variants, responsive layout, contrast, and project-specific behavior.
- Keep temporary project configs/data external to the source tree. Test production route/auth behavior rather than adding test-only application endpoints.
- Keep MkDocs Material documentation in `docs/`; document every shipped user, API, configuration, and public protocol surface. Build locally with strict MkDocs settings. Without a responding documentation host, use the repository docs link and treat hosting setup as owner follow-up, not a test failure.
- Translate every human-readable string through the shared locale registry. Keep the minimum six locales (`en`, `es`, `fr`, `ar`, `de`, `it`) in key parity with English, use English fallback for unsupported/missing languages, and preserve required plural rules.
- Test accessible server-rendered and no-JS flows, keyboard behavior, focus, screen-reader announcements, responsive sizes, and RTL direction. Respect consent and cookie boundaries in browser tests.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| What is the normal commit test gate? | The full `make test` routine gate; at least 60% coverage. | PART 25, 28 |
| How is Incus selected? | `make test INCUS_TESTS=1` runs only the Incus lifecycle suite. | PART 25, 28 |
| Is browser E2E a routine Make/CI step? | No; run the on-demand `tests/e2e.sh` suite separately. | PART 28 |
| Where do docs live? | `docs/`, with the required MkDocs/ReadTheDocs files and product references. | PART 29 |
| What is the minimum locale set? | English, Spanish, French, Arabic, German, and Italian in all binaries. | PART 30 |

For complete details, see AI.md PART 28, PART 29, and PART 30.
