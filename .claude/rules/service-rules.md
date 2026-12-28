# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never prompt for or attempt escalation for a background/non-interactive operation.
- Never treat `su` as proof that escalation is available; use it only as the final interactive fallback after consent and detected methods fail.
- Never capture, pass, or store a Windows elevation password in application input, arguments, or environment variables.
- Never use the service identity or filesystem paths of a system service for a user service.
- Never delete service data or definitions after a failed stop; never silently report lifecycle success after a platform error.
- Never remove data on uninstall without explicit confirmation.

## CRITICAL - ALWAYS DO
- Detect the host init system in the specified order: systemd, running OpenRC, runit, s6, SysVinit, then the native BSD/macOS/Windows manager.
- For a system install, create the stable service user/group and owned directories idempotently before installing the unit; the application starts elevated only as needed and drops to the service identity after privileged binding. A user-service install creates no account.
- When elevation is unavailable, install a supported user service or explain why the requested operation has no user-level path.
- Keep service identity and paths based on stable `internal_name`, independent of a renamed binary.
- Stop before disabling or uninstalling. Disable removes auto-start but keeps the unit, account, and data. Uninstall requires confirmation, then removes only this service's files and data after stop succeeds; the binary remains for manual deletion.
- Generate and verify the native service definition for each supported manager. Set the service `HOME` to the resolved data directory; preserve the systemd sandbox and add only exact required writable paths.
- Use the Windows Virtual Service Account and report SCM state/operation failures accurately.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| When can escalation be prompted? | Only for an explicit interactive operation when a supported method is detectable; Windows UAC requires an interactive desktop. | PART 23 |
| What makes service identity stable? | The project-specific `internal_name` and native unit/plist name. | PART 23, 24 |
| What does disable preserve? | The service definition, account, configuration, data, cache, logs, and backups. | PART 23 |
| What does uninstall remove? | This service's definitions and owned state after confirmation and a successful stop; not the binary. | PART 23 |
| How does a system service bind low ports? | It starts with required privilege, binds, then drops privileges in the application. | PART 24 |

For complete details, see AI.md PART 23 and PART 24.
