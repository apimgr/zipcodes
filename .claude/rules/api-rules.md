# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never add unversioned API routes outside the exhaustive exceptions in AI.md.
- Never invent aliases, redirects, or compatibility routes absent from the authoritative inventories.
- Never expose credentials, internal addresses, filesystem paths, or sensitive config in health/API output.
- Never return raw database, filesystem, TLS, provider, or panic errors to clients.
- Never make a GraphQL query mutate state or expose a private/mutating operation as a public read.
- Never downgrade an HTTPS request or listener to plaintext after TLS setup fails.
- Never weaken certificate validation or store DNS credentials in plaintext configuration.

## CRITICAL - ALWAYS DO
- Keep AI.md template routes and IDEA.md project routes synchronized with the real router, route-drift tests, OpenAPI, GraphQL, MCP, and public docs.
- Use `/api/{api_version}/...` for canonical API routes. Keep only explicitly inventoried aliases and compatibility exceptions.
- Generate/maintain OpenAPI schemas from each route's actual success and error contract. Include operation IDs, parameters, security, status codes, and response schemas.
- Use query-only GraphQL for eligible public reads, with a typed field for each inventoried public read; reuse canonical handlers and preserve their errors and data.
- Preserve HEAD parity with GET status and representation headers while suppressing the body and avoiding GET-only state changes.
- Apply the documented API/frontend content-negotiation order, `.txt` representation rules, canonical errors, and `Vary` behavior.
- Set public caching only for explicitly public-safe successful reads. Use `no-store` on private responses, errors, and mutating routes.
- Keep health JSON and dotted text output canonical, ordered, public-safe, and aligned with OpenAPI and docs.
- In health tests, distinguish transport status from reported health. A full-health assertion requires `status == "healthy"` and every required, enabled component ready; assert `degraded` only when the test expects and identifies its check or reason. Diagnose unexpected degradation from checks, reasons, features, fixture configuration, runtime dependencies, startup, and logs.
- Support manual TLS certificates and the configured ACME challenge/renewal behavior. Validate domains and credential inputs before issuance; keep encrypted DNS values in the secrets store.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| Where are canonical API routes? | `/api/{api_version}/...`, except the exhaustive listed aliases and fixed third-party compatibility routes. | PART 14 |
| What is the API contract source? | AI.md template routes plus project routes inventoried in IDEA.md, implemented by the router and documented in OpenAPI/GraphQL. | PART 14 |
| Does a trailing slash add a route? | No. Canonical route paths omit it; normalization is not a route-inventory entry. | PART 14, PART 16 |

For complete details, see AI.md PART 13, 14, and 15.
