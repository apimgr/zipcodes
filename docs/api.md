# API reference

ZIP lookup routes are public and read-only. The default REST API base path is `/api/{api_version}` (default `/api/v1`); `GET /api/{api_version}` returns the API name, version, base URL, and endpoint links. `GET /api/{api_version}/homepage` returns the canonical homepage data also rendered at `/`. The trailing-slash form redirects `301` to the slash-free API root. Operators can configure `server.api_version`, and clients discover the active version from `/api/autodiscover`. Separate preference and owner-token routes manage visitor settings and anonymous owner credentials; their access requirements are described below. Interactive OpenAPI documentation is served at `/server/docs/swagger`; the OpenAPI JSON is `/api/{api_version}/server/swagger` (also `/api/swagger`). The GraphQL interface is `/server/docs/graphql`; submit queries to `/api/{api_version}/server/graphql` or `/api/graphql`. The old root `/graphql` path is not served.

Health responses use the canonical payload across JSON, plain text, and the server-rendered `/server/healthz` page. `active_connections` is sampled per response and may differ between requests; other health fields come from the shared snapshot and remain byte-identical inside its refresh window. When `status` is `degraded`, `degraded_reasons` can contain `server_token_invalid` (malformed operator token) or `secrets_unreadable` (unparseable `secrets.yml`). JSON carries the ordered identifiers as an array, plain text prints them after `status`, and HTML uses translated labels. The response never includes the affected key, path, secret value, or parser details.

The HTML health page always provides a localized last-checked timestamp and a manual refresh link to the same URL. With JavaScript, `app.js` adds a 30-second refresh countdown and a Pause/Resume control; reduced-motion and previously paused visitors start paused. The countdown is not announced as a live region.

The public ZIP resource type is `zipcode`, keyed by the immutable five-digit ZIP code. When an operator configures `server.geoip.content_restrictions`, restricted ZIPs are omitted from REST, GraphQL, autocomplete, raw-dataset, and browser search results for matching country/`UNKNOWN`/`TOR` selectors; a direct restricted ZIP lookup returns not found. Restrictions do not mutate the stored dataset, and unavailable GeoIP data fails open.

API routes are declared once in the shared route registry. The registry mounts the handlers and supplies operation IDs, summaries, authentication metadata, `llms.txt` entries, and text-serialization defaults. Internal metrics, debug, and Tor-control routes are marked internal and omitted from public API output. `go generate ./src/swagger` writes OpenAPI JSON and code-first GraphQL SDL candidates under `$PROJECT_TMP_DIR/runs/{run-id}/generated-api/`, then compares them with the committed snapshots. Drift fails generation without changing the checkout; after reviewing an intentional API change, `OPENAPI_PROMOTE=1 go generate ./src/swagger` promotes both snapshots. The server embeds the OpenAPI JSON for its filtered spec endpoint and embeds the GraphQL SDL shown in the server-rendered GraphQL documentation page. Build, test, and provider workflows run comparison mode; the route drift test compares OpenAPI with the router and the AI.md/IDEA.md inventories.

Metrics authentication failures return the standard JSON error envelope with `UNAUTHORIZED`, `FORBIDDEN`, or `BAD_REQUEST`; invalid bearer credentials also include `WWW-Authenticate: Bearer`. Metrics tokens are accepted only in the Authorization header, and rejected query-string token values are removed before error handling.

Every GET route also accepts HEAD. HEAD follows the GET route's resolution, authentication, status, and representation headers while returning no body; it does not mutate product state, consume one-time security links, update owner-token activity, issue or refresh cookies, or trigger build-stamp/cache-purge behavior. `Allow` and CORS method lists include HEAD wherever GET is allowed.

Ordinary JSON API routes return the standard `{ "ok": true, "data": ... }` envelope, with list pagination as a sibling field; errors use `{ "ok": false, "error": "CODE", "message": "..." }` and include non-empty structured `details` only when useful context is needed. API routes default to JSON. Exact `Accept: application/json` and `Accept: text/plain` media ranges are recognized case-insensitively; `application/jsonp`, `application/json-seq`, wildcards, and other media types are not explicit choices. A matching range with `q=0` is treated as absent, while other parameters such as `charset` are ignored. Explicit JSON takes priority over explicit text and client detection; explicit text takes priority over client detection. Detected non-interactive HTTP tools, and a `.txt` representation, return the standardized text serializer while preserving the JSON response's HTTP status. `.txt` takes priority over `Accept`. The `.txt` suffix is a representation of its API route, not a separate route. Binary downloads keep their binary body and do not have a `.txt` representation. GraphQL and MCP keep their protocol response formats.

During the final full reconciliation of a recovered remote database mirror, HTTP write requests receive `503 Service Unavailable` and `Retry-After: 5` until reconciliation finishes. API JSON responses use error code `MAINTENANCE`, with `details.reason` set to `database_sync` and a request ID; API text and browser responses use their normal text and HTML error formats. Responses are marked `Cache-Control: no-store`; reads remain available.

On frontend routes, recognized interactive text browsers receive server-rendered HTML without JavaScript, PWA assets, or script-dependent controls. Core navigation and forms continue to use ordinary links and server-side GET/POST requests. An absent or unrecognized `User-Agent` defaults to browser HTML.

Successful public ZIP lookup and static server-information responses, including text representations, use `Cache-Control: public, max-age=30`, matching the API response-cache TTL. Localized public server-information responses vary on `Accept-Language`; negotiated formats vary on `Accept` and `User-Agent`. Health responses carry per-request values and use `Cache-Control: private, no-store`; API errors, visitor-specific responses, GeoIP responses, MCP, metrics, and authenticated API responses are not stored.

## Autodiscovery

## Homepage

`GET /api/{api_version}/homepage` returns the homepage content declared in `IDEA.md` as `{ "ok": true, "data": { "title": "Home", "description": "...", "badge": null, "lead_component": null, "actions": [], "stats": [], "sections": [...] } }`. The title is the configured localized tagline or translated `Home` when no tagline is configured. The data object always has exactly `title`, `description`, `badge`, `lead_component`, `actions`, `stats`, and `sections`; unused optional values are null and empty lists remain arrays. A badge has a non-empty `label` and a `status` of `ok`, `info`, `warning`, or `neutral`. A lead component is a lowercase slug. Each stat has a unique lowercase slug `id`, a non-empty `label`, and a non-empty `value`. Actions have a unique lowercase slug `id`, `label`, `url`, and `primary`; at most two are allowed and only the first can be primary. A section has a unique lowercase slug `id`, a title and description, and exactly one of `items`, `commands`, or `component`. Item sections contain an `items` array (which may be empty); each item has a unique lowercase slug `id`, `label`, `url` (a same-origin path, HTTPS URL, or `null`), and `description`. Quick Start sections contain commands with unique lowercase slug `id`, non-empty `lang`, and non-empty `command`. Component sections name one component and have empty title and description. Action URLs are same-origin absolute paths or HTTPS URLs. The `/` page renders the same localized, validated data model; search is linked from the homepage and the search form remains on `/search`.

`GET /api/autodiscover` returns a standard `{ok, data}` response. `data` contains `api.current_version`, the project `name` and `version`, request-derived public `urls`, `cli_versions`, and `cli_min_version`. The server publishes CLI versions only for operator-provisioned release files in `{data_dir}/cli` (or `cli.binary_download.dir`) whose entries in `sha256.txt` match the recomputed file hashes; `version.txt` supplies each published version. `GET /api/{api_version}/cli/binaries/{filename}` streams a verified release binary and records `cli.update_started`; downloads are public unless `cli.binary_download.require_auth` is enabled. The unversioned compatibility route is `GET /cli/binaries/{filename}`. `cli_min_version` is empty unless configured. Discovery adds `data.onion` or `data.i2p` only when the corresponding overlay is healthy and its `tor.publish_address` or `i2p.publish_address` setting is `true`; both settings default to `false`. Overlay addresses are separate from the clearnet `urls` list.

## Browser reports

`POST /api/{api_version}/server/reports/{name}` accepts public browser reports for `csp`, `nel`, `default`, `deprecation`, `intervention`, `crash`, and `error`. The `csp` route accepts `application/csp-report` for legacy CSP reports and `application/reports+json` for modern batches; `error` accepts an `application/json` object; the other routes accept `application/reports+json` batches. All report types share one per-IP token bucket: `web.reports.rate_limit_per_minute` is the continuous refill rate (60 tokens per minute by default), and `web.reports.rate_limit_per_ip_burst` is the capacity (10 by default). The bucket starts full; each accepted or rejected report attempt consumes one token across report types. The bucket is checked before media-type or body parsing, so unsupported-media requests to recognized report routes also consume a token. Request bodies are limited to 64 KiB and parsed only after the bucket check. Valid reports are processed; malformed bodies and report shapes are silently discarded. Non-rate-limited requests with supported media types return an empty `204 No Content`; rate-limited requests return an empty `429 Too Many Requests` with `Retry-After`. Neither response reflects report data. CSP reports are recorded in the security audit log with HTTP(S) blocked URIs reduced to scheme, host, and non-default port; paths, credentials, queries, and fragments are omitted. `data:`, `blob:`, `inline`, and `eval` values become fixed categories, private addresses and filesystem paths are redacted, and only a valid directive token is retained. A mixed modern batch records each CSP violation with sanitized fields and records the count of other reports separately. Invalid names return `404`; unsupported media types return `415` with the canonical API error envelope.

Unknown report names, unsupported media types, and unsupported methods use the canonical JSON error envelope.

## ZIP code routes

| Method | Route | Purpose |
|---|---|---|
| GET | `/api/{api_version}/search` | Return the JSON data model used by the browser `/search` page |
| GET | `/api/{api_version}/zipcodes/{code}` | Look up one five-digit ZIP code |
| GET | `/api/{api_version}/zipcodes/search?q={query}` | Search ZIP, city, state, or city/state |
| GET | `/api/{api_version}/zipcodes/autocomplete?q={query}` | Return suggestions |
| GET | `/api/{api_version}/zipcodes/city/{city}` | List ZIP codes for a city |
| GET | `/api/{api_version}/zipcodes/state/{state}` | List ZIP codes for a state abbreviation |
| GET | `/api/{api_version}/zipcodes/nearby?zip={zip}&radius={miles}` | Search around an origin ZIP |
| GET | `/api/{api_version}/zipcodes/nearby?lat={lat}&lng={lng}&radius={miles}` | Search around coordinates |
| GET | `/api/{api_version}/zipcodes/stats` | Return dataset counts |
| GET | `/api/{api_version}/zipcodes/random` | Return a random ZIP record |
| GET | `/api/{api_version}/zipcodes.json` | Download the full embedded dataset |

`GET /api/{api_version}/search` accepts optional `q`, `zip`, `radius`, `lat`, and `lng` query values. It returns `{ok:true,data:{results,nearby,count,stats}}`, byte-identical to `/search` with `Accept: application/json`. A non-empty radius selects the bounded ZIP-or-coordinate search; without a radius, `q` selects the text search. ZIP content restrictions filter both result lists before `count` is calculated.

Radius must be greater than zero and may not exceed the server's configured maximum (100 miles by default). Coordinate inputs are bounded to latitude -90..90 and longitude -180..180. ZIP codes must contain exactly five digits.

## GeoIP routes

| Method | Route | Purpose |
|---|---|---|
| GET | `/api/{api_version}/me` | Return the caller IP and available location data |
| GET | `/api/{api_version}/geoip?ip={address}` | Look up an IP address |
| POST | `/api/{api_version}/geoip/batch` | Machine-only: look up a bounded batch of IP addresses |

The server-rendered `/geoip` page displays the request caller's approximate location and supports a no-JavaScript lookup of one IPv4 or IPv6 address. The `/me` page shows the caller-only response from `/api/{api_version}/me`. JSON requests to each page return the byte-identical response from its paired API route. Results are not stored.

GeoIP location results include `region` when available. It is the trimmed city-database `state1` value, falling back to trimmed `state2` only when `state1` is empty; the raw `state2` field is never exposed. REST JSON, plain text, GraphQL, and the server-rendered page use this same mapping.

GeoIP lookups return IP-only results when data is unavailable. Private/internal addresses are never looked up or country-blocked, and no GeoIP content restriction applies to them. `UNKNOWN` content restrictions apply only to public clearnet addresses whose Country lookup succeeds without a country result. Country restrictions are disabled by default and act only as a deny-only risk signal. Configured per-country content restrictions may filter public ZIP records from responses without changing stored data; unavailable GeoIP data fails open.

## Server information routes

The browser-facing pages include `/`, `/search`, `/geoip`, `/me`, `/server/about`, `/server/help`, `/server/healthz`, `/server/privacy`, `/server/terms`, `/server/security`, `/server/security/policy`, `/server/security/thanks`, `/server/security/report/{tracking_id}`, `/server/contact`, `/server/dpo`, `/server/help/mcp`, `/server/well-known`, `/server/preferences`, `/server/preferences/tokens`, and `/server/preferences/sync`. Interactive API pages are `/server/docs/swagger` and `/server/docs/graphql`. Corresponding versioned API routes are listed in the OpenAPI document; machine-only endpoints such as MCP and token check have no paired page requirement.

Several browser actions also have standalone form routes. `POST /server/consent` saves or declines cookie categories; `POST /server/ccpa` records an opt-in or opt-out only when `server.privacy.data.sold` is enabled; and `POST /server/announcements/dismiss` stores dismissal of a configured dismissible announcement. These same-origin forms require CSRF protection and redirect back to a safe local page. The CCPA route returns `404` while the feature is disabled. They are browser form actions, not JSON API endpoints.

The server also publishes `/robots.txt`, `/sitemap.xml`, `/favicon.ico`, `/.well-known/security.txt`, and `/.well-known/llms.txt`. While Global Privacy Control is honored, `/.well-known/gpc.json` returns `gpc: true` and the ISO 8601 date of the running build. The read-only `/server/well-known` page lists implemented entries and previews the exact response for the selected entry; HTTP-01 previews require a visitor-supplied token and never enumerate active challenge tokens. The sitemap lists public HTML pages only; it does not list API endpoints. `/.well-known/pgp-key.asc` is available only when a project keypair exists and `web.security.publish_pgp_key` is enabled.

Operators may place `security.txt` and `llms.txt` in `{data_dir}/web/.well-known/` to replace the matching generated response body on clearnet requests. Tor and I2P requests bypass these files and receive generated content so operator-authored clearnet URLs are not exposed on overlay hosts.


`GET /api/{api_version}/server/auth/check` is a machine-only endpoint. Send an owner or operator token in `Authorization: Bearer <token>`; a valid token returns `{ "ok": true, "data": { "kind": "owner" | "operator" } }`. Missing, invalid, or expired tokens return `401`. The endpoint never returns the token and does not update owner-token activity state.

`/feed.xml` (Atom 1.0) and `/rss.xml` (RSS 2.0) are always available. ZIP records do not have individual public pages or creation times, so both feeds contain no entries. They use request-derived absolute URLs and support ETag conditional requests. `/.well-known/llms.txt` and `/llms.txt` describe anonymous ZIP lookup, primary owner-token creation for MCP, and configured public contact addresses. `web.llms.include_endpoints` controls route discovery, `include_schemas` adds OpenAPI request/response contracts, and `custom_sections` appends bounded Markdown with escaped HTML and HTTPS or relative links. A clearnet operator file at `{data_dir}/web/.well-known/llms.txt` replaces the generated body; overlay requests always receive generated content.

HTML pages support server-rendered search and require no JavaScript. Theme changes use a CSRF-protected same-origin form. Preferences form, sync, and API writes set theme, language, and application preference cookies only when the visitor has accepted the Preferences cookie category. Language resolution checks a supported `?lang=` value, then the language cookie, then the best supported `Accept-Language` match, and finally `server.i18n.default_language` (English by default). A saved language is managed from the preferences page and follows the same consent rule as other preference cookies.

Browser forms use a 32-byte random nonce and full HMAC-SHA-256 in an 86-character canonical unpadded base64url token. The MAC includes a domain separator and binds the token to the current owner-token cookie; `/api/**` routes do not issue or validate CSRF tokens.

GraphQL is query-only. Public query names follow the OpenAPI operation IDs: the leading `get` is removed and the rest is lower camel case. ZIP operations include `search(q:, zip:, radius:, lat:, lng:)` for the browser search-page data model, `zipcodesCode(code:)`, `zipcodesSearch(q:, page:, limit:)`, `zipcodesAutocomplete(q:, limit:)`, `zipcodesCityCity(city:, page:, limit:)`, `zipcodesStateState(state:, page:, limit:)`, `zipcodesNearby(zip:, lat:, lng:, radius:, page:, limit:)`, `zipcodesStats`, `zipcodesRandom`, and `zipcodes` for the full dataset. `me` and `geoip(ip:)` expose GeoIP data. Public server reads include `apiRoot`, `apiAutodiscover`, `health`, `homepage`, `serverAbout`, `serverDpo`, `serverHelp`, `serverHelpMcp`, `serverPrivacy`, `serverSecurity`, `serverSecurityPolicy`, `serverSecurityThanks`, and `serverTerms`. The non-trailing API root returns typed discovery data through `apiRoot { name version apiVersion baseUrl links { about health openapi graphql zipcodes geoip discovery } }`; only the trailing-slash redirect and OpenAPI documents are excluded because they have no typed read result. Every public health alias resolves through the single `health` field and canonical versioned health response; `checks` is a list of `{name, status, message}` and `stats` is a list of `{name, value}`. The preference import GET is absent from GraphQL because it writes consent-gated visitor cookies; personalized reads and one-use contact challenge reads are also excluded. The POST batch GeoIP operation remains available through REST and OpenAPI only. Public server reads return typed objects matching their response data: `apiAutodiscover` uses typed fields and ordered `{key, value}` entries for platform-version maps; privacy, security, MCP help, and other page data use nested GraphQL object/list types rather than a JSON scalar. Resolver errors keep the REST error code and HTTP status in `extensions` and return `null` for the affected field. ZIP records expose the fields corresponding to the OpenAPI `Zipcode` schema: `zip`, `zipCode`, `city`, `state`, `stateFull`, `county`, `timezone`, `areaCodes`, `latitude`, and `longitude`. GraphQL introspection includes translated type and field descriptions based on the request language. The API accepts a GraphQL query by `GET` query parameter (with optional JSON `variables` and `operationName`) or `POST` with a JSON body or `application/graphql` body. A GET without `query` returns `422` with an `application/graphql-response+json` error map. For example:

GeoIP GraphQL results expose `ip`, `country`, `countryCode`, `city`, `region`, `latitude`, `longitude`, `timezone`, `asn`, and `asnOrg`; `region` follows the same state1/state2 fallback as REST.

```graphql
query GetHomepage {
  homepage {
    title
    description
    badge { label status }
    leadComponent
    actions { id label url primary }
    stats { id label value }
    sections {
      id
      title
      description
      items { id label url description }
    }
  }
}
```

```graphql
query GetZipcode {
  zipcodesCode(code: "90210") {
    zip
    city
    state
    county
    timezone
  }
}
```

## MCP

The remote Streamable HTTP endpoint is `/api/{api_version}/server/mcp`; `/api/mcp` and `/mcp` are direct aliases. It accepts authenticated JSON-RPC 2.0 `POST` requests using the same owner or operator Bearer tokens as the REST API. It targets protocol revision `2026-07-28`, has no initialize handshake or session, and requires `MCP-Protocol-Version`, `Mcp-Method`, and `Accept: application/json, text/event-stream`. Tool names, descriptions, and input schemas are generated from the OpenAPI operations. Token-management and issuance operations, the cookie-bound `/server/preferences/**` family, and the MCP endpoint itself are excluded from the tool list. The OpenAPI document applies the same response schemas to all three aliases: parsed MCP errors use JSON-RPC, while unparsed request, method, or origin rejections use the canonical API error envelope. On a running instance, `/server/help/mcp` provides the client setup guide.

## Privacy and analytics

`GET /api/{api_version}/server/privacy` reports the configured analytics provider and whether its Analytics consent category is enabled. Analytics is disabled unless `server.tracking.type` selects a supported provider and the visitor's consent cookie grants Analytics. Provider tags are external scripts; provider-specific JavaScript is served from same-origin `GET /server/tracking.js` with `Cache-Control: no-cache`, and that endpoint returns `404` when disabled, unconsented, or requested through Tor or I2P. Simple Analytics' noscript pixel follows the toast and dialog regions and is subject to the same consent and overlay restrictions.

## Contact and security reporting

`GET /api/{api_version}/server/contact` describes the available report types, form fields, fill token, and CAPTCHA challenge. Its simple arithmetic question follows the visitor's selected language; when reCAPTCHA or hCaptcha is configured, the descriptor includes this simple challenge as a JavaScript-free fallback. `POST` uses a submit, review, and confirm flow; it does not deliver on the first request. Abuse, DMCA, and privacy submissions use SMTP or a configured role webhook; the request fails when no transport accepts delivery. Security reports use a rotating `security_id`, are encrypted with the project OpenPGP key when present and otherwise with the server AES-256-GCM key before database storage, and still succeed when SMTP is unavailable. Security webhooks receive an event summary only; SMTP delivery attaches the encrypted report. The response returns a `tracking_id`; the status URL requires a separate one-use-per-day token sent only in the acknowledgment email. The security key fingerprint and public download URL appear in the `/api/{api_version}/server/security` mirror when publication is enabled; `/.well-known/security.txt` is the only security.txt route.

The optional `cve_requested` security-report checkbox is retained in the encrypted report body and as report metadata. When requested, maintainers initiate CVE assignment after triage.

## Preferences

The browser preferences page is `/server/preferences`. Its single form supports appearance, language, cookie consent, and application preferences. The Language section lists supported languages by native name; Automatic returns to `Accept-Language` detection. Preference cookies (`theme`, `lang`, and application preference cookies) are written only after the visitor accepts the Preferences cookie category. Without that consent, valid changes are ignored and no preference cookies are set. The header theme toggle is subject to the same gate. `GET /api/{api_version}/server/preferences` returns the current `theme`, `lang`, and `prefs` values. `POST /api/{api_version}/server/preferences` accepts JSON or form values and applies valid preferences only when consent is present; otherwise `data.consent_required` is `true` and `applied` is empty.

The browser form works without JavaScript: Save submits the current values, Cancel discards them, and Reset opens a native confirmation popover. Reset expires app-owned noncredential cookies, sends `Clear-Site-Data: "storage"`, and preserves credential cookies such as the owner, CSRF, and one-time token-view cookies. Browser saves and sync imports redirect with `303` even when no preference value is accepted; an invalid or missing CSRF token returns `403`. The same cookie-consent choices are available inline at `/server/privacy#cookie-preferences` without JavaScript. Consent and CCPA state remain device-local and are never included in sync data.

Preference export/import is available at `/server/preferences/sync` and `/server/preferences/sync/import`. The sync page exports `theme`, `lang`, and every valid `{project_name}_pref_{key}` cookie as a canonical URL and base64url code. App preference keys match `^[a-z][a-z0-9_]{0,63}$`; without a documented enum, values match `^[A-Za-z0-9_.-]{1,64}$`. The API `prefs` object uses bare keys. Import is additive and accepts the shared URL, a query string, or a short code; it applies only valid values and remains subject to the destination device's Preferences consent. The API equivalents are `GET /api/{api_version}/server/preferences/sync` and `GET /api/{api_version}/server/preferences/sync/import`. The import route can set preference cookies, so the entire cookie-bound `/server/preferences/**` route family is excluded from MCP. The API preference save accepts partial JSON or form updates and returns `422 VALIDATION_FAILED` only when no submitted preference value is valid; valid values apply while invalid ones are reported in `ignored`.

## Owner tokens

Owner tokens identify an anonymous owner; they do not create user accounts. A primary token has `global` scope and can manage linked tokens. Linked tokens default to `read-write` or can be created with `read` scope; read scope permits GET, HEAD, and OPTIONS resource methods, and the MCP tool list contains only GET operations for read tokens. A read token calling an MCP write tool receives `403` with `WWW-Authenticate: Bearer error="insufficient_scope"`. Linked tokens cannot manage tokens. API token routes accept a primary owner token in `Authorization: Bearer …`; cookies are not used for these API routes. Missing credentials return `401`; valid linked credentials on a management route return `403` with the insufficient-scope challenge. The web token page uses the owner cookie and CSRF-protected POST forms, renders without JavaScript, and localizes its controls in English, Spanish, French, German, Arabic, and Italian.

Restoring a primary token while this browser already holds another owner's primary token links the existing owner into the restored owner in one transaction. The previous primary remains usable as a linked read-write token, existing linked tokens keep their scope and expiry, and name conflicts receive a numeric suffix. The ZIP dataset is public reference data and is not moved between owners. If the combined active linked-token count exceeds the configured maximum, the merge is refused without changing either owner.

The server-rendered token page supports these form actions:

| Method | Route | Purpose |
|---|---|---|
| POST | `/server/preferences/token/create` | Issue a primary token for a new owner |
| POST | `/server/preferences/token/restore` | Restore using a primary token; merge a different saved owner into it |
| POST | `/server/preferences/token/forget` | Clear this browser's owner-token cookie without revoking the token |
| POST | `/server/preferences/token/reveal` | Show the primary token |
| POST | `/server/preferences/token/rotate` | Rotate the primary token |
| POST | `/server/preferences/token/revoke` | Revoke the primary token and delete its owner |
| POST | `/server/preferences/tokens` | Create a linked token |
| POST | `/server/preferences/tokens/{id}/reveal` | Reveal a linked token |
| POST | `/server/preferences/tokens/{id}/rotate` | Rotate a linked token |
| POST | `/server/preferences/tokens/{id}/update` | Rename a linked token or change its expiry |
| POST | `/server/preferences/tokens/{id}/revoke` | Revoke a linked token |

| Method | Route | Access | Purpose |
|---|---|---|---|
| GET | `/server/preferences/tokens` | Owner cookie for management; otherwise shows create/restore forms | Token management page |
| POST | `/api/{api_version}/server/preferences/tokens/primary` | No token required | Create an owner and issue its primary token; returns `201`, or `409` if a valid token is already supplied |
| GET | `/api/{api_version}/server/preferences/tokens` | Primary owner Bearer token | List tokens with values masked/omitted |
| POST | `/api/{api_version}/server/preferences/tokens/primary/reveal` | Primary owner Bearer token | Reveal the primary token |
| POST | `/api/{api_version}/server/preferences/tokens/primary/rotate` | Primary owner Bearer token; JSON `confirm` must match its last four characters | Replace the primary token |
| DELETE | `/api/{api_version}/server/preferences/tokens/primary` | Primary owner Bearer token; JSON `confirm` must match its last four characters | `200`; delete the owner and all its tokens/resources |
| POST | `/api/{api_version}/server/preferences/tokens` | Primary owner Bearer token; JSON `name`, optional `scope` (`read` or `read-write`, default `read-write`), and `expires` or `expires_on` | Create a linked token; `global` is rejected |
| POST | `/api/{api_version}/server/preferences/tokens/{id}/reveal` | Primary owner Bearer token | Reveal a linked token |
| POST | `/api/{api_version}/server/preferences/tokens/{id}/rotate` | Primary owner Bearer token; JSON `confirm` must match the token's last four characters | Replace a linked token |
| PATCH | `/api/{api_version}/server/preferences/tokens/{id}` | Primary owner Bearer token; JSON `name`, `expires` or `expires_on` (use at most one expiry field) | Rename a linked token or change its expiry |
| DELETE | `/api/{api_version}/server/preferences/tokens/{id}` | Primary owner Bearer token | `200`; revoke a linked token |

Linked-token expiry accepts `never`, `7d`, `30d`, `90d`, `1y`, or a future `YYYY-MM-DD` date through `expires_on`. The default limit is 25 active linked tokens per owner. Token objects include their scope; the primary reports `global`, while linked tokens report `read` or `read-write`. Scope cannot be changed after creation. Raw token values are returned only by issue, reveal, and rotate actions; save them securely. The primary token may be restored in a browser from `/server/preferences/tokens`. Revoking the primary deletes the owner and its associated data; rotating it preserves the owner and linked tokens.

`/server/healthz` is the canonical health frontend: browsers receive HTML, HTTP tools receive human-readable text, and `Accept: application/json` receives JSON. Health JSON and API text expose only the normalized database engine (`sqlite`, `libsql`, `postgres`, `mysql` for MySQL/MariaDB, or `mssql`) and locality (`local` or `remote`), never the DSN, host, or filesystem path. Frontend text has translated, column-aligned `Status`, `Version`, `Build`, `Go`, `Uptime`, `Mode`, `Database type`, `Database locality`, and `Checked` rows followed by `Features`, `Checks`, and `Statistics`; when restart is required, it includes a translated `Restart required` section with the changed setting names in their configured order. Durations, timestamps, and counts use human-readable forms; rendered timestamps use locale layouts and digits in the request timezone (Tor uses UTC; clearnet uses `TZ`, default `America/New_York`). `/api/{api_version}/server/healthz` and `/api/healthz` are machine endpoints; they return JSON by default and support canonical dot-notation text with `.txt` or `Accept: text/plain`. The root `/healthz` alias is disabled by default and can be enabled with `healthz.root_alias: true`; it uses the same content negotiation as `/server/healthz`. Health responses are bare and are not wrapped in the standard API envelope. During startup database recovery, browser requests to `/server/healthz` render the shared site shell with the failure reason, maintenance start time, self-healing state, recovery attempt count, and last/next retry times; text requests use the translated human layout, and API text keeps dotted fields in canonical order. All health representations return 503 until recovery, and machine JSON/text expose the maintenance state and normalized database engine/locality without connection details. The scheduler refreshes health probes and database-backed statistics every 30 seconds; a health request reads cached results and in-memory request counters without running a probe or query. Stats always include the three core request counters, followed by registered project counters such as `stats.zipcodes_total` and `stats.states_total` in registration order. A live configuration change that requires a restart adds `pending_restart` and `restart_reason` to health responses and changes the status to `restart_required` while the service remains available. API text emits `pending_restart: true` after `status`, followed by one `restart_reason: <setting>` line per changed setting in configured order. Request totals are persisted in batches of at most 60 seconds, requests are grouped into rolling hourly buckets, and health and metrics scrapes are excluded from request totals. GeoIP checks report `geoip_city_ipv4`, `geoip_city_ipv6`, `geoip_country`, and `geoip_asn` independently; missing data degrades only that non-critical dataset check and makes overall status `degraded`. The OpenAPI and GraphQL endpoints are described above. Other JSON API responses use `ok` and `data` on success; errors use `ok`, `error`, `message`, and optional `details`.
