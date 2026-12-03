# Project Audit

Started: 2026-12-02

## Pass 5: Spec Compliance

- [x] Consent cookie used query escaping instead of the PART16 path escaping contract; changed to PathEscape/PathUnescape and verified by focused/full tests.
- [x] Preferences action controls were in the wrong keyboard order and Reset was filled instead of outlined and separated at the row end; corrected and verified by focused/full tests.
- [x] An empty absolute preference export URL was passed through the base-path helper and could become a relative link; fixed and verified by the preference sync tests.
- [x] `/server/privacy` lacked the PART16 inline no-JavaScript granular consent form; added with CSRF/current consent state and verified by server tests.
- [ ] The PART16 Manage Preferences native dialog enhancement was added and its E2E test compiles; browser execution remains pending because the required wrapper rejects the standalone harness command.
- [x] `/server/preferences` omitted the required checked, non-editable Essential cookies control; added and verified by focused/full tests.
