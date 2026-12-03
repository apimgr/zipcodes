# Project Audit

Started: 2026-12-02

## Pass 5: Spec Compliance

- [x] Consent cookie used query escaping instead of the PART16 path escaping contract; changed to PathEscape/PathUnescape and verified by focused/full tests.
- [x] Preferences action controls were in the wrong keyboard order and Reset was filled instead of outlined and separated at the row end; corrected and verified by focused/full tests.
- [x] An empty absolute preference export URL was passed through the base-path helper and could become a relative link; fixed and verified by the preference sync tests.
- [x] `/server/privacy` lacked the PART16 inline no-JavaScript granular consent form; added with CSRF/current consent state and verified by server tests.
- [ ] The PART16 Manage Preferences native dialog enhancement was added and its E2E test compiles; browser execution remains pending because the required wrapper rejects the standalone harness command.
- [x] `/server/preferences` omitted the required checked, non-editable Essential cookies control; added and verified by focused/full tests.

## Pass 6: Startup and Notifications

- [x] PART8 root-mode startup ignored failures closing and removing the backup-directory write probe; both cleanup failures now produce warnings, with a regression. Wrapped `go test ./src/app -count=1` and `golangci-lint run ./src/app ./src/config` pass.
- [x] PART17 MIME attachment filenames could produce a header line over 998 octets; attachment output now validates the RFC line limit, with a regression. Default SMTP candidates now use the resolved configured FQDN. Wrapped `go test ./src/notifications -count=1` and `golangci-lint run ./src/notifications` pass.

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
