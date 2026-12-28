# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never put a Dockerfile or Compose file in the repository root; all live under `docker/`.
- Never bake runtime configuration, database state, logs, secrets, or user data into an image.
- Never replace the required multi-stage build with checked-in or host-built binaries.
- Never remove required runtime packages or omit `tini`, the entrypoint, health check, volumes, or image metadata.
- Never set production `MODE` or `DEBUG` implicitly; production defaults to production mode.
- Never treat a missing Tor/I2P package as a normal runtime fallback: required overlay packages are part of every shipped final image.

## CRITICAL - ALWAYS DO
- Keep production, development, and test Dockerfiles/Compose definitions in `docker/`; reserve test Compose for automated testing.
- Build a multi-stage image from source using the project toolchain. Keep the final Alpine image self-contained with the required packages (`git`, `bash`, `curl`, `tor`, `i2pd`, `tini`, `tzdata`, and CA certificates) and the application binary.
- Start through the required entrypoint under `tini`. The application performs startup ownership/permission setup and drops privileges after privileged binding; keep the runtime setup compatible with that flow.
- Preserve the production and development bind mounts: `./volumes/config:/config:z` and `./volumes/data:/data:z` in production; the same local paths without `:z` in development. Compose files are for human use, so document copying them to a deployment directory outside the source checkout.
- Keep `/config` and `/data` persistent and generated runtime files out of the image. Production mode remains the binary default; only development/test definitions or the devel image select development mode.
- Apply required OCI labels and multi-architecture annotations at build time; keep metadata synchronized with version, commit, build epoch/date, source, license, and documentation.
- After image builds, verify required commands and the public health contract, allowing the specified no-outbound-network skip behavior unless `REQUIRE_OVERLAY=1`.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| Where are Docker definitions? | `docker/`, including all Compose files and build-time rootfs overlays. | PART 26 |
| Who owns runtime permissions? | The application startup path, not a prebuilt host artifact. | PART 26 |
| Which image metadata is required? | OCI labels and manifest annotations supplied by the image build workflow. | PART 26, 27 |

For complete details, see AI.md PART 26.
