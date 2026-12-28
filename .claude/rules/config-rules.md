# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never store operator-editable configuration in the database or add a settings mutation API; configuration is file-backed.
- Never put passwords, tokens, encryption keys, or other credentials in `server.yml`, logs, URLs, errors, or public responses.
- Never silently discard an unknown or invalid setting, reveal its value in diagnostics, or replace the last-known-good configuration after a rejected reload.
- Never flatten, append, or merge a higher-layer list into a lower-layer list; a list is replaced as a whole.
- Never enable debug endpoints or bypass authentication because mode is development or debug.
- Never add a CLI or environment override for a setting the spec restricts to configuration files.

## CRITICAL - ALWAYS DO
- Load one merged configuration: built-in defaults, `server.yml`, `server.d/` files in byte-wise filename order, `secrets.yml`, every-start environment variables, then CLI flags. Maps merge recursively; higher scalar/list values replace lower values.
- Treat `secrets.yml` as the credentials layer, highest among files. Missing, null, or empty values fall through to lower layers unless that key defines empty as meaningful. Invalid keys fall back independently and produce one safe warning with effective source file, line, and dotted key.
- Keep `server.yml` and drop-ins operator-editable; secrets stay in `secrets.yml`. Do not move ordinary settings between files. Automatic legacy migration follows the specified source precedence and preserves backups/recoverability.
- Validate types, bounds, identifiers, paths, URLs, booleans, and cross-field rules during load and hot reload. Normalize path input with the filesystem-specific safe-path contract; reject traversal and unsafe symlink escapes.
- Keep YAML comments above settings, never inline, except the explicitly required SHA-version annotations on workflow action pins.
- On a file parse/type failure during reload, retain the last-known-good merged configuration and report a safe rejection event; do not disclose values or parser contents containing secrets.
- Use the mode priority exactly: `--mode`, `MODE`, `server.mode`, then `production`. Use debug priority `--debug`, non-empty `DEBUG`, then debug-mode default, then false. A set-but-empty `DEBUG` is unset.
- Keep debug opt-in separate from mode. Development/debug may change verbosity and caching defaults, but all authentication, authorization, rate limits, sanitization, and security checks remain enforced.
- Keep `server.mode` reporting as the configured mode; maintenance is a state, not a mode. Apply maintenance/recovery behavior from the database and startup contracts.

## KEY DECISIONS
| Question | Answer | Spec reference |
|---|---|---|
| What is configuration's source of truth? | `server.yml`, byte-sorted `server.d/*.yml`/`*.yaml`, and credentials in `secrets.yml`. | PART 5, 12 |
| What wins among sources? | CLI > every-start environment > `secrets.yml` > drop-ins > `server.yml` > defaults. | PART 5 |
| Does development disable abuse/security controls? | No. Thresholds and checks remain enforced in every mode. | PART 6, 12 |
| Can a config file enable debug endpoints? | No. Only the explicit debug flag/environment or debug mode's default can enable them. | PART 6 |
| Where are settings edited? | Files on disk; no admin UI or runtime config mutation API. | PART 5, 12 |

For complete details, see AI.md PART 5, 6, 12.
