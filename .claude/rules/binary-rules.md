# Binary Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never build, test, or run Go project code on the host; use the required Docker toolchain and project Make targets (the specified isolated test scripts are the documented exception).
- Never enable CGO, link a native runtime library, or add an undocumented runtime dependency.
- Never hand-roll the primary flag parser or use system-owned server paths for client runtime state.
- Never expose operator-only server operations as unauthenticated public operations; debug mode never bypasses auth.
- Never print diagnostics or errors to stdout, leak secrets in output, or emit color/emoji to a pipe or file.
- Never silently downgrade HTTPS to plaintext or silently exit for an optional startup feature failure.

## CRITICAL - ALWAYS DO
- Build static binaries with `CGO_ENABLED=0` for Linux, macOS, BSD, and Windows on amd64 and arm64. Keep build metadata (`VERSION`, `COMMIT_ID`, `BUILD_EPOCH`) injected through the prescribed linker/build flow.
- Keep server and client as separate binaries from one project build. The server uses stdlib `flag`; the multi-command client uses the spec's command framework and shared API client.
- Display the actual executable name in help/version/errors, but use the hardcoded project name in internal paths and binary User-Agent values.
- Send requested data, help, version, status, and successful command output to stdout. Send errors, warnings, usage guidance, and skip reasons to stderr. Machine-readable stdout contains only the requested document.
- Return exit 0 for explicit help/version, exit 2 for usage errors, and a nonzero exit with an explanatory stderr line for operational failures. Follow the centralized exit-code contract.
- Keep server startup resilient: degrade optional subsystems, retry recoverable initialization in maintenance, and exit only for the specific failures permitted by the startup contract.
- Keep PID identity, daemonization, signal handling, graceful shutdown, and listener behavior aligned with PART 8. Do not serve plaintext on a TLS-designated port after TLS setup fails.
- Keep CLI config/data/cache/log paths user-scoped and private; never put the CLI token in server paths or output.
- Resolve CLI server URL in the specified order, validate autodiscovery, and use public API routes directly. Token credentials authorize ownership/operator actions only as specified.
- Verify downloaded CLI/server updates over HTTPS with SHA-256, stage privately, replace atomically, and retain rollback/recovery state. `--status` must not make a release-service request.
- Implement the specified automatic CLI mode selection and first-run behavior, with responsive accessible TUI/GUI views and a headless-safe exit path.

## KEY DECISIONS
| Question | Answer | Spec reference |
|---|---|---|
| How are Go binaries built? | Docker toolchain, `CGO_ENABLED=0`, static output. | PART 7, 25 |
| Which platform targets are required? | Four OSes × amd64 and arm64. | PART 7 |
| Is GUI required in every build? | No. GUI is optional/separately tagged; CLI and TUI are required. | PART 32 |
| Can development/debug mode bypass security? | No. All auth and security checks remain active. | PART 6, 8, 32 |
| Where does client config live? | In the invoking user's OS-specific config directory, with private permissions. | PART 32 |

For complete details, see AI.md PART 7, 8, 32.
