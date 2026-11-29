# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never add unpinned third-party workflow actions or bypass security scans.
- Never use Dependabot or inline tool installation in workflow jobs.
- Never treat local success as proof that pushed provider CI passed.

## CRITICAL - ALWAYS DO
- Keep supported GitHub, GitLab, Gitea, Forgejo, and Jenkins pipelines aligned.
- Run equivalent test, lint, security, and cross-platform build gates per provider.
- Pin actions/images as required and use Renovate for dependency updates.
- Keep stable/beta release workflows on an existing selected tag; manual dispatch must not accept a tag input or publish from a branch.
- Keep rolling devel binary artifacts separate from the Docker pipeline's `:devel` image, and checksum every release asset except the checksum manifests themselves.
- Check the real CI run after push and fix failures before completion.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| Which provider is primary here? | GitHub, inferred from the origin URL. | PART 27 |
| Are pending CI runs complete? | No; completion requires a successful run. | PART 27 |
| What does manual release dispatch do? | Re-run a release for the existing tag selected as the workflow ref; branch refs fail preflight. | PART 27 |

For complete details, see AI.md PART 27.
