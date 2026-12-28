# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never add an unpinned third-party workflow action, disable required security gates, or install tools inline in jobs.
- Never make CI invoke a Makefile target; every job states its commands explicitly.
- Never give fork pull requests repository secrets or publishing credentials.
- Never publish a release from a branch or accept a tag-name input that can create/move a release tag.
- Never let the rolling `devel` binary workflow publish a container image, or let unrelated release refs cancel each other.
- Never claim a pushed change is complete before checking its actual provider run.

## CRITICAL - ALWAYS DO
- Keep the supported GitHub, Gitea, Forgejo, GitLab, and Jenkins workflow sets aligned with their provider-specific syntax and security rules.
- Use the configured toolchain container for CI Go commands. GitHub container jobs run as numeric root for reliable runner cleanup; only jobs that need the host Docker daemon run on the host. Jenkins' labeled agents use the specified Docker toolchain invocation.
- Run explicit build, test, lint, coverage, secret, vulnerability, workflow-policy, and image-scan gates as assigned by the provider matrix. Keep caches at canonical per-job paths; never mount an arbitrary runner cache into a job container.
- For every artifact or image build, set `VERSION`, `COMMIT_ID`, and `BUILD_EPOCH`; derive `BUILD_DATE` from the epoch for Docker metadata, pass the required build args, and apply OCI labels/manifest annotations. This includes scan-only image builds.
- Pin actions by full commit SHA and use the required pinned container/image references. Keep scheduled security scans and provider concurrency/ref policies intact.
- Build every supported platform in release, beta, and rolling devel artifact workflows. Stable and beta releases run from immutable existing tags; devel is the only rolling tag.
- Keep devel platform binaries separate from Docker image publication. The Docker workflow owns production, beta, and `:devel` images.
- Filter documentation-only branch events where supported without creating skipped required checks; GitLab/Jenkins use their specified skip handling. Keep docs deployment separate and run its build gate when docs change.
- After push, inspect all resulting CI/build workflow runs and fix failures before completion.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| Which providers are supported? | GitHub Actions, Gitea Actions, Forgejo Actions, GitLab CI, and Jenkins. | PART 27 |
| What does a fork PR receive? | CI checks only; no repository secrets, image publication, or release credentials. | PART 27 |
| What can manual stable/beta dispatch do? | Re-run for the existing tag selected as the workflow ref; branch refs fail preflight. | PART 27 |
| What is the devel release? | Rolling platform-binary artifacts; Docker `:devel` is built by the separate Docker workflow. | PART 27 |

For complete details, see AI.md PART 27. Provider-specific examples are normative only where their section says so; report any conflict between general and provider-specific cache rules instead of guessing.
