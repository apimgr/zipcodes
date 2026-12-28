# Development

## Tooling

Use Docker and Make. Go builds and checks run in `casjaysdev/go:latest`; the repository does not require a host Go installation. Toolchain containers mount the checkout read-only and use Docker-mounted module and build caches. `make build` and `make release` run `go mod tidy` in disposable source copies under the project temp root; test candidates, coverage, and runtime output stay under that root too. `make test` runs `scripts/verify-licenses.sh` in the Go container to scan shipped dependencies and generate temporary license notices; reports and notices are removed when the check ends.

## Build

- `make build` builds debug server and CLI binaries for the local platform and all eight supported OS/architecture combinations.
- Build and release outputs live under `${TMPDIR:-$HOME/.local/tmp}/apimgr/zipcodes/go/{bin,release}`; module and build caches live under `go/{mod,build}`. `PROJECT_TMP_DIR` can select another project-scoped root.
- `make build BUILD_GUI=1` additionally creates separate GUI-tagged CLI binaries for Linux, macOS, and Windows on amd64 and arm64. These optional binaries dynamically load platform graphics libraries; the default server, CLI, and TUI builds remain static and do not include GUI dependencies.
- `make release` builds stripped production binaries and release metadata in `go/release/`; it does not publish a release.
- `make docker` builds the local Docker image, and `make clean` removes the Go `bin` and `release` output directories without touching caches.
- `make build`, `make release`, and `make test` run `go generate ./src/swagger` in the Go container. The basic Docker test runner also regenerates it before its direct server build. This regenerates `src/swagger/openapi.json` from registered API routes and annotations before compilation and checks. Do not edit that generated file directly.

## Tests and static analysis

`make test` runs `go vet`, `staticcheck`, `govulncheck`, ShellCheck, `shfmt`, Go tests with coverage, and the configured coverage threshold in the Go container, then runs the basic Docker binary checks. `make test INCUS_TESTS=1` selects only the Incus lifecycle checks; `INCUS_MODE=systemd` or `INCUS_MODE=openrc` selects one service manager, and the default `INCUS_MODE=all` runs both. `./tests/e2e.sh` runs the browser end-to-end suite on demand, separately from the commit gate; set `E2E_TEST_PATTERN` to a Go test regular expression to run selected cases, and leave it unset to run the full suite. These isolated integration paths do not run the routine toolchain gate or any soak test. Build and test scripts use the stable project temp root at `${TMPDIR:-$HOME/.local/tmp}/apimgr/zipcodes`; Go caches and persistent binaries stay under its `go/` tree, while each harness keeps disposable files in a private `runs/{run-id}` directory. The browser suite also runs the pinned axe-core layout and contrast matrix across registered pages, error pages, themes, directions, and the exact responsive viewport matrix. In debug mode, the operator-token-protected `/debug/components` page renders the shared component catalog in dark, light, and automatic themes and both text directions. Its gallery includes the button/link/input/select/textarea/toggle/picker/badge/status/alert/toast/table/modal/popover/hub-entry states; select and textarea states are shown at every supported input size. Browser checks assert state semantics, focus and hover styling, and contrast across the responsive viewport matrix in six translated locales. Its synthetic 25-row table and fixed long onion address, token, and name strings are stress fixtures for responsive wrapping, not credentials or live records. `./tests/incus.sh [systemd|openrc|all]` remains available directly; the positional argument selects the service manager, defaulting to `all`. `SKIP_BUILD=1` reuses binaries under `$PROJECT_TMP_DIR/go/bin` unless `BINDIR` is set. `./tests/run_tests.sh` runs only the basic Docker checks. The GitHub CI workflow also runs the configured build, vulnerability, and secret-scanning jobs.

## Documentation

Build the MkDocs site with strict link checking before submitting documentation changes. Set `PROJECT_TMP_DIR` to this project's stable OS temp root; the generated site must stay outside the checkout:

```sh
: "${PROJECT_TMP_DIR:?Set PROJECT_TMP_DIR to this project's temp root}"
mkdocs build --strict --site-dir "$PROJECT_TMP_DIR/site"
```

Install the Python packages from `docs/requirements.txt` in an isolated Python environment before running MkDocs locally.

## Dataset

The dataset updater is `scripts/update_zipcodes_data.py`. It reads the pinned Ready APIs curated-us-zips source revision and writes `src/data/zipcodes.json`. The data is licensed CC BY 4.0; source details, attribution, and exclusions are in [the dataset attribution guide](dataset-attribution.md).

Do not add guessed ZIP records or infer area codes from coordinates, states, or counties. Update source attribution whenever the pinned dataset changes.

## Contributing

Keep REST, GraphQL, OpenAPI, server-rendered pages, README, and `docs/` synchronized when an API or user-facing behavior changes. Add regression coverage for changed behavior. Keep build outputs out of commits; commit `src/swagger/openapi.json` with source changes because it is the generated OpenAPI superset embedded in the server. Review the complete diff before submitting a change.
