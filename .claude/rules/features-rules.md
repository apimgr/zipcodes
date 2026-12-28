# Feature Rules (PART 17, 18, 19, 20, 21, 22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never depend on external cron or schedulers; never run a task without its bounded context, lease, or recovery rules.
- Never expose operator-only notification content in the public WebUI or include secrets/private report bodies in notifications.
- Never use GeoIP as the sole access-control signal or block requests when GeoIP data is unavailable.
- Never prune a valid backup until its replacement has passed the required verification.
- Never restore unverified, unsafe, partially extracted, or path-traversing archive content.
- Never auto-install an update unless the explicit configuration enables it; never execute an unverified binary.

## CRITICAL - ALWAYS DO
- Keep email, templates, notifications, event controls, retention, and delivery behavior aligned with PART 17. SMTP failure must follow the specified non-fatal/degraded path; user-visible messages are localized.
- Use the persistent built-in scheduler with durable state, single-run leases, bounded retries, catch-up rules, interruption recovery, task timeouts, cancellation, and DST handling.
- Keep GeoIP always active when local data is available. Use the exact documented country/city/ASN sources and fields, update lifecycle, and attribution; treat it as an informational risk signal and apply only operator-authored country/content policies.
- Keep metrics public surface, authentication, metric names, labels, and cardinality bounded. Normalize unlisted HTTP methods to the documented fixed bucket; never label a metric with a client IP.
- Verify backup checksums, encryption/decryption, archive paths, manifest, restored database integrity, and failure recovery before reporting success. Preserve the configured retention ordering.
- For self-update, validate channel/version/HTTPS/checksum and staged files, persist rollback/readiness state, require readiness before final promotion, and recover failed attempts without losing the prior binary or pending audit/notification.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| Where is backup retention configured? | `server.backup.retention`, not scheduler task settings. | PART 21 |
| Is GeoIP required for public ZIP lookup? | No; ZIP lookup remains usable when GeoIP is unavailable. | PART 19 |
| Can metrics omit bearer authentication? | Only under the explicit, firewalled internal-network exception. | PART 20 |
| Can updates install automatically? | Only when the explicit update setting permits it. | PART 22 |

For complete details, see AI.md PART 17, 18, 19, 20, 21, and 22.
