# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never interpolate untrusted input into SQL, paths, commands, HTML, or logs.
- Never expose secrets, private report content, internal paths, DSNs, or private blobs in public responses.
- Never reveal whether an unknown, expired, or revoked bearer token was once valid.
- Never let request or scheduled-task failures panic or terminate the server.
- Never bypass CSRF, origin, content-type, body-size, or authentication checks on a mutating route.
- Never use external cron or require a Tor/I2P provider for ordinary server operation.
- Never infer a Tor request from an exit-node IP or an untrusted proxy header.

## CRITICAL - ALWAYS DO
- Return the canonical success/error envelope and use the status code for the actual failure; log internal causes with request context, not in public error text.
- Parameterize database statements. Use idempotent startup schema creation/column updates in the specified order; do not add migration-version tables or migration files.
- Carry cancellation and operation deadlines through database queries and the complete transaction, including commit and rollback.
- Keep the local SQLite mirror available when a remote database is configured; preserve the specified journal, reconciliation, offline-read, and maintenance behavior.
- Treat the authoritative audit file as the durable event record; fsync it before the best-effort database mirror, and preserve pending outbox work for retry.
- Apply the documented public-endpoint safety tiers: omit true secrets and user-correlated data; expose only the specified public-safe operational fields.
- Preserve client-IP provenance through trusted-proxy resolution. Apply bounded rate-limit and abuse state, and never add per-address metric labels.
- Use constant-time secret comparisons, keyed token storage, signed double-submit CSRF, bounded request bodies, and the documented origin/fetch-metadata checks.
- Keep security headers, report ingestion, CSP, audit rotation/integrity, retention, and privacy rules consistent across routes.
- Keep Tor and I2P app-scoped and isolated. For Tor, substitute the exported circuit identity or `tor`; never record loopback as the client.
- Make overlay and notification failures follow their specified retry/degraded behavior without leaking credentials or changing unrelated listeners.

## KEY RULES
- Error and cache contracts are owned by PART 9; route-specific response schemas and status rules are in PART 14.
- Database schema and timeout rules are in PART 10; security, logging, and audit contracts are in PART 11.
- Overlay routing, privacy, service ownership, and recovery are in PART 31.

For complete details, see AI.md PART 9, 10, 11, and 31.
