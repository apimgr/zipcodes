# Project Structure Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never change `AI.md`; it is the implementation source of truth.
- Never commit runtime-generated `server.yml`, secrets, logs, database files, test output, or build artifacts.
- Never treat the recommended `~/Projects/{gitprovider}/{project_org}/{internal_name}` layout as mandatory; a project may live anywhere.
- Never change stable `{internal_name}` or `{internal_org}` paths during an ordinary repository rename.
- Never omit third-party license attribution, required license text, source link, or required notices.
- Never use `/config` or `/data` as native-host paths; those simplified paths are container-only.

## CRITICAL - ALWAYS DO
- Keep IDEA.md as product WHAT and AI.md as implementation HOW; update IDEA.md when business behavior changes.
- Resolve project values in this order: IDEA.md variables, Git remote, then directory path. Keep `{project_name}` mutable and `{internal_name}` stable after setup.
- Keep the repository structure, README, docs, build context, and embedded license inventory synchronized with the specification.
- Keep `LICENSE.md` in three parts: MIT source, GPL-3.0-or-later binaries, and third-party attributions. An AGPL binary license is allowed only when IDEA.md names the dependency. Reject denied or unknown dependency licenses.
- Preserve third-party notices. LGPL/GPL dependencies also require their license text and source link; include required Apache NOTICE material and the BSD-3-Clause non-endorsement clause.
- Use OS- and privilege-specific path helpers for config, data, cache, logs, backups, SSL, security data, database, PID, and service paths. Keep files under their resolved application roots and create sensitive files/directories privately.
- Keep Go source directories singular, project documentation in the repository, and runtime/build/test data outside the source tree.
- Keep `.dockerignore` aligned with AI.md: exclude docs and Markdown, re-include root `README.md`, and retain required source, module, and Docker overlay inputs.
- Support Linux, macOS, BSD, and Windows paths for both privileged and user-scoped installs; container-only paths remain separate.

## KEY DECISIONS
| Question | Answer | Spec reference |
|---|---|---|
| Which license applies? | Source is MIT; built binaries/images/packages are GPL-3.0-or-later unless an IDEA-approved AGPL dependency changes the binary license. | PART 2 |
| Which name identifies stored paths? | Stable `{internal_name}` and `{internal_org}` from IDEA.md. | PART 3 |
| Where may runtime files go? | OS-specific config/data/cache/log/backup roots, never source directories. | PART 3, 4 |
| Are Docker paths native defaults? | No. `/config` and `/data` apply only inside containers. | PART 4 |

For complete details, see AI.md PART 2, 3, 4.
