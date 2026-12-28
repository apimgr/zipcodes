# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never add a seventh Makefile target, including `all`, a helper, or a lint target.
- Never make CI depend on a Makefile target; CI runs explicit commands in its toolchain environment.
- Never run Go tools or project binaries on the host.
- Never put temporary test, coverage, cache, or build output in the checkout.
- Never let `clean` remove paths outside the project's generated binary and release directories.
- Never have `make release` tag, publish, or push an artifact.

## CRITICAL - ALWAYS DO
- Keep exactly `build`, `test`, `release`, `docker`, `clean`, and `help`; `help` is the default and there is no `all` target.
- Use the approved `casjaysdev/go:latest` Docker toolchain, `CGO_ENABLED=0`, and `GOFLAGS=-buildvcs=false`; build all eight OS/architecture targets.
- Put Go caches and outputs under the stable project-scoped temp root. `clean` removes only `$PROJECT_TMP_DIR/go/bin/` and `$PROJECT_TMP_DIR/go/release/`.
- Keep `build` as an unoptimized debug build and `release` as optimized/stripped artifacts plus source archive/checksums, all under project temp.
- Make the routine `test` gate run the required snapshot, vet, staticcheck, vulnerability, licensing, Go coverage/tests, shell checks, and isolated binary/HTTP checks; enforce at least 60% coverage (or the higher project setting).
- Preserve the special selector: `INCUS_TESTS=1` makes `make test` run only the Incus lifecycle suite. Browser E2E is on-demand through `tests/e2e.sh`, not a Make target or routine gate.
- Keep the local Docker image build in `docker`; CI owns publication.

## TARGET SUMMARY
| Target | Required behavior |
|---|---|
| `build` | Debug binaries for all eight platforms in project temp. |
| `test` | Routine validation gate, or only Incus when `INCUS_TESTS=1`. |
| `release` | Production binaries, source archive, and checksums; no publication. |
| `docker` | Build the local-platform image; do not push. |
| `clean` | Remove only generated project-temp `go/bin` and `go/release`. |
| `help` | List targets and serve as the default goal. |

For complete details, see AI.md PART 25.
