# Project Audit

Started: 2026-12-02

## Pass 5: Spec Compliance

- [x] Consent cookie used query escaping instead of the PART16 path escaping contract; changed to PathEscape/PathUnescape and verified by focused/full tests.
- [x] Preferences action controls were in the wrong keyboard order and Reset was filled instead of outlined and separated at the row end; corrected and verified by focused/full tests.
- [x] An empty absolute preference export URL was passed through the base-path helper and could become a relative link; fixed and verified by the preference sync tests.
- [x] `/server/privacy` lacked the PART16 inline no-JavaScript granular consent form; added with CSRF/current consent state and verified by server tests.
- [x] The PART16 Manage Preferences native dialog enhancement and its E2E coverage are implemented; the full wrapped browser E2E suite passed on 2026-12-29.
- [x] `/server/preferences` omitted the required checked, non-editable Essential cookies control; added and verified by focused/full tests.

## Pass 6: Startup and Notifications

- [x] PART8 root-mode startup ignored failures closing and removing the backup-directory write probe; both cleanup failures now produce warnings, with a regression. Wrapped `go test ./src/app -count=1` and `golangci-lint run ./src/app ./src/config` pass.
- [x] PART17 MIME attachment filenames could produce a header line over 998 octets; attachment output now validates the RFC line limit, with a regression. Default SMTP candidates now use the resolved configured FQDN. Wrapped notification package tests and lint pass; the source package now uses the singular `src/notification` path required by PART 3.

## Pass 7: Read-Only Configuration

- [x] PART5 rejected a readable, non-group/world-writable `secrets.yml` when permissions could not be repaired; startup now keeps it usable with one path warning, while still rejecting unsecurable group/world-writable or unsafe paths. Focused and full config tests and config lint pass.
- [x] PART5 ignored all `yaml.d` entries when it could not chmod an otherwise readable, safe directory; it now merges the drop-ins with one path warning. Regression and full config tests pass; config lint reports 0 issues.

## Pass 8: Environment Expansion and Database Diagnostics

- [x] PART5 environment references were expanded only in database/cache URLs. Recursive `${NAME}` and `${NAME:-default}` expansion now applies to merged runtime config and secrets during startup, read-only loads, and reload, while preserving raw references for persistence. Tests cover both forms, reload rereads, and no-write behavior.
- [x] PART10 schema initialization and additive-column failures lacked table/statement context. Errors now name both and preserve the cause; regressions cover CREATE, ALTER, INSERT, and UPDATE failures.

## Pass 9: Security Audit Failure Reporting

- [x] PART11 allowlist-triggered temporary-block release and blocklist-denial paths ignored audit append errors. Both now emit generic warnings without exposing error details; regression coverage verifies warning and redaction behavior. The broader authoritative audit-file failure policy remains undefined in AI.md.

## Pass 10: Rate-Limit Audit Authority

- [x] PART11 `RecordRateLimitHit` inserted rows directly into `audit_log`, bypassing authoritative `audit.log`. It now uses the file-first audit API; regression verifies the authoritative event, linked mirror ID, and raw identity redaction. Server callers report append failures without exposing details. Database/server tests and lint pass.

## Pass 11: Handle-Based Private Directory Repair

- [x] PART8 required permission repair on the opened path handle when another process could swap a path. Private-directory repair used path-based chmod/ACL operations. It now opens and verifies the directory handle and applies Unix modes or Windows ACLs to that handle; path-replacement and wrong-type regressions were added. The latest wrapped full `make test` passes at 67.1% and repository-wide wrapped golangci-lint reports 0 issues after this change.
- [x] PART8 every-start ownership repair stopped startup whenever `chown` failed on a managed non-backup path, despite the Symlinked App Paths rule requiring one warning and continued use when a target cannot be changed (unless a private path remains exposed). It now warns once per entry and continues mode repair; a root-only regression covers the fallback. The repair opens the target and verifies `os.SameFile` before applying ownership and mode changes through the file handle. The wrapped full Make gate and repository-wide golangci-lint pass.
- [ ] PART8 updater path helpers swallowed symlink resolution failures and fell back to unresolved paths. `directory()` and `pendingHintPath()` now return errors, and callers propagate them; staging marker and pending-hint file paths also resolve final symlinks. Loop and selected-target regressions were added. Primary validation and commit remain pending; audit remaining update consumers for direct path construction.

## Pass 12: Loader Compliance

- [ ] PART0's required loader template includes a `Before ANY Code Change` checklist with the topic-inventory requirement. Root `CLAUDE.md` and its identical `AGENTS.md` omitted this section. Added matching concise checklists to both; primary validation and final loader audit remain pending.

## Pass 13: Source Directory Naming

- [x] PART3 permits singular source directory names, with only `src/paths/` and `src/server/metrics/` exceptions. The route registry was under unexcepted `src/routes/`; moved it to `src/route/` and updated package/import references. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.
- [x] The same PART3 rule also covered unexcepted `src/notifications/` and `src/utils/`; moved them to `src/notification/` and `src/util/`, updated package declarations, and synchronized internal notification imports. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.

## Pass 5: Required Startup Paths

- [x] PART8 Path Checks and Directory Validation require app-owned directory targets to resolve and have the expected type; only `{backup_dir}` is allowed to fall back. Startup previously retained unresolved log/cache paths and degraded when their directory creation failed. It now resolves and type-checks both targets and reports startup errors with the path; helper regressions cover wrong-type, missing and dangling targets. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.

## Pass 5: Updater Staging Path

- [x] PART8 Symlinked App Paths allows every app-owned directory, including `{data_dir}/update/`, to be an operator-selected symlink. The updater previously rejected that directory link. Update installer/pending paths now resolve data and staging targets and preserve the link; the regression verifies target writes and link preservation. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.
- [x] PART2/22 updater staging ignored a staged-binary read error while computing `zipcodes.sha256`, permitting a checksum of empty bytes to be persisted. Stage now uses the existing error-returning `hashFile` helper and aborts before writing checksum metadata; the missing-file regression asserts the read error. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.
- [x] PART2/22 updater staging ignored a staged-binary read error while computing `zipcodes.sha256`, permitting a checksum of empty bytes to be persisted. `hashFile` now returns the error and Stage aborts before writing checksum metadata; the regression checks missing-file failure. The latest wrapped full `make test`, repository-wide wrapped golangci-lint, and eight-platform build pass.

## Pass 14: Mirror and Secret Recovery

- [x] PART8/10 left `cacheDirty` only in process memory after failed mirror invalidation, allowing stale cached rows after restart during an outage. Persisted `mirror_control.dirty` and a private `.dirty` sidecar, loaded both at startup, forced full-table replacement before clearing either marker, and failed closed when dirty state could not be persisted or synchronized. Regression cases cover old-watermark stale rows, restart after SQLite marker failure, and failure of both durable markers. The latest wrapped full `make test` passes at 67.1%, repository-wide golangci-lint reports 0 issues, and the eight-platform build passes.
- [x] PART8/11 first startup attempted installation-secret rotation recovery before creating the required `app_secrets` rows. Runtime now initializes project secrets before recovery and reloads them afterward; a first-start regression checks all generated secret lengths and no previous key. The latest wrapped full `make test` passes at 67.1%, repository-wide golangci-lint reports 0 issues, and the eight-platform build passes.
