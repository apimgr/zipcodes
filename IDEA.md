## Project description

Zipcodes is a public service for finding United States ZIP codes and exploring their geographic relationships. It serves residents, developers, and organizations that need geographic ZIP data through a browser and machine-readable interfaces. The project also provides a companion client for people who work from a terminal or desktop.

## Project variables

project_name: zipcodes
project_org: apimgr
internal_name: zipcodes
internal_org: apimgr
app_name: Zipcodes API
repo: https://github.com/apimgr/zipcodes
license: MIT
binary: zipcodes
client_binary: zipcodes-cli
owner_token: zipcodes_owner_token_qwhzkfta

## Business logic

### Product scope & non-goals

**The product must provide:**

- Geographic records for 33,100 United States ZIP codes, including city, state, county, coordinates, and IANA time zone.
- Exact ZIP lookup; search by ZIP, city, and state; autocomplete; state and city listings; random lookup; dataset statistics; and geographic radius search.
- A public, read-only REST API and GraphQL API for ZIP data, with interactive API documentation.
- A mobile-friendly browser interface for searching ZIP codes and viewing public service information. Core search and forms must work without JavaScript.
- Approximate caller location lookup using GeoIP data. GeoIP is always active when its local datasets are available. It never mutates stored ZIP records; the AI.md per-country content-restriction policy may filter ZIP records from responses.
- Public privacy, terms, security disclosure, contact, and service information pages.
- Optional, operator-configured analytics for the supported providers; tracking remains off until a visitor consents to the Analytics category and is never loaded on Tor or I2P pages.
- A companion client for exact lookups, text search, and requests to a server selected by the user. Bare arguments form a search query, including a five-digit ZIP; `lookup ZIPCODE` performs an exact lookup. Prefix a command-name search term with `--`, such as `-- lookup`, to search for that word. Search queries accept an optional `--limit` from 1 to 250 before bare text or after the explicit `search` command, defaulting to 20 through `defaults.limit`. The client verifies server identity before connecting, uses the first compatible configured server, and opens setup only when no candidate matches. An owner token issued by an unauthenticated owner-scoped creation is saved in the private per-user CLI configuration and reused on later runs; externally supplied tokens are not saved by that flow. The client must support command-line use and interactive terminal use. Screen-reader users use the plain, line-oriented CLI output; the full-screen TUI redraw is not the screen-reader path. Separate optional builds may provide a native GUI.
- English, Spanish, French, Arabic, German, and Italian interface translations. Arabic uses a right-to-left layout.
- Operators may provide a shared or language-specific tagline and description for public service information; the brand title remains a single name across languages.
- Public feeds and discovery documents that accurately describe the instance's available interfaces.
- Operators may set a distinct TLS certificate hostname; when unset, TLS uses the resolved public FQDN. The reference-only `server.fqdn` value does not select the public host or certificate identity.

### Homepage

- Title: the configured localized tagline, or translated “Home” when no tagline is configured; never the app name.
- Description: use the configured tagline, with the localized welcome description as the fallback.
- Section `search` — title: “Explore ZIP codes”; description: “Use the tools below to find ZIP code records.”
  - Item `search` — label: “Search ZIP codes”; URL: `/search`; description: “Find records by ZIP code, city, state, or distance.”
  - Item `api-docs` — label: “API documentation”; URL: `/server/docs/swagger`; description: “Explore the REST and GraphQL interfaces.”
- The homepage has no actions or additional sections. Search remains a link to the server-rendered `/search` page, which works without JavaScript.

The checked-in dataset comes from Ready APIs curated-us-zips at commit `64ac28b620a39d9efabe39f91dc03181a13a8a76` and is licensed CC BY 4.0. It excludes APO/FPO/DPO ZIPs. The source does not contain telephone area-code assignments, so `area_codes` is empty until a suitable source is adopted.

**The product must not provide:**

- User accounts, registration, or end-user login.
- A web-based administration panel. Server administration remains an operator function.
- Paid plans, paid API keys, or differentiated access tiers.
- Non-US postal-code lookup or real-time ZIP dataset updates.
- Guessed ZIP records or area codes inferred from geographic data.
- A project-hosted public API endpoint. Users select the server to which their client connects.

### Roles & permissions

There are no end-user accounts or human roles in the product. Anonymous visitors may use public search and service information. Anonymous API credentials may be used for owner-scoped client features, but they do not create accounts, profiles, or login sessions. A primary owner token has global owner scope; linked tokens default to read-write and may be created read-only, and neither scope changes the public, read-only ZIP data contract. Restoring a different primary token while an owner token is saved combines the anonymous identities and keeps the prior primary usable as a linked token. A server operator configures and maintains an instance without a web administration panel. Breaking specification changes do not migrate old settings or database schemas: the versioned startup reset clears stale project-owned state, preserves only the database connection settings and explicitly retained private files, and requires operators to configure the server and client again. ZIP lookup data and GeoIP responses are publicly readable unless a configured AI.md per-country content restriction filters a ZIP record from that response; security report contents and operator maintenance data remain private to maintainers. Critical database write failures during service enter read-only maintenance mode: write requests receive HTTP 503, health exposes only fixed public-safe guidance, and recovery retries follow the configured self-healing interval and attempt limit.

### Data model & sensitivity

- **ZIP record:** five-digit ZIP code, city, state abbreviation and name, county, latitude, longitude, IANA time zone, and area-code list. The source does not provide telephone area codes, so the list is empty. These records contain no personal information.
- **GeoIP result:** queried IP address and any available country, region, city, coordinates, and ASN information. The public `region` is the trimmed DB-IP `state1` value when present, otherwise the trimmed `state2` value; `state2` is not exposed separately. This result shape is shared by JSON, plain text, GraphQL, and server-rendered GeoIP responses. Location is approximate and must not be retained as a side effect of lookup.
- **Contact and security report:** report category, submitted description, optional contact details, and tracking/status information. Security report contents and researcher contact details are confidential; public status contains progress only.

**Business rules:** ZIP records are read-only; lookups return only source-backed records and never infer missing ZIP or area-code data. A ZIP record is the declared `zipcode` public content resource, and its immutable canonical ID is the five-digit ZIP. AI.md per-country content restrictions may filter records from every response surface without changing the stored dataset. Private/internal client addresses are not looked up or country-blocked, and no GeoIP content restriction applies to them. `UNKNOWN` restrictions apply to public clearnet addresses whose successful Country lookup has no country. Radius searches are bounded by the selected server's configured maximum. Missing GeoIP data does not affect ZIP lookup.

When a recovered remote database mirror is undergoing its final full reconciliation, reads remain available and HTTP write requests receive a temporary `503 Service Unavailable` response with `Retry-After: 5`. API JSON uses `MAINTENANCE` with `details.reason: database_sync`; the response is not cached.

### Privacy, trust, and abuse requirements

- Treat submitted requests and uploaded contact information as untrusted.
- Do not store or expose a visitor's location as a side effect of GeoIP lookup. Missing GeoIP data must not prevent ZIP lookups; content restrictions fail open when GeoIP data is unavailable.
- Keep private vulnerability report contents confidential. Public report status may expose progress, but not the submitted report body.
- Protect service availability from abusive request volume and unbounded geographic queries.
- Keep public discovery and documentation free of private configuration and credentials.
- Do not imply that an instance provides a transport, contact channel, or public overlay address unless that capability is configured and available.
- Honor `Sec-GPC: 1` by default and honor `DNT: 1` only when its setting is enabled. Either honored signal suppresses optional cookies and behavioral analytics and is shown on privacy/preferences pages; only GPC sets the CCPA sale/sharing opt-out.

ZIP records contain no personal information. The product may process a request's network address for service operation, abuse prevention, and approximate GeoIP lookup. Exact client IP addresses are retained in rate-limit state for up to 48 hours and in automatic-block records until the temporary block expires; allowlisted addresses are excluded from those controls. Tor requests use the exported circuit ID or the `tor` sentinel instead of the local daemon address. Security reporting may contain sensitive researcher contact details and vulnerability information; those reports must remain confidential to maintainers.

### Trust boundaries & external services

Search terms, ZIP and coordinate parameters, request headers, contact forms, and uploaded report material are untrusted. The embedded ZIP dataset is the pinned Ready APIs curated-us-zips source. GeoIP databases come from ip-location-db and DB-IP and may be unavailable or stale. Configured email, webhook, and overlay services are external and are not implied to exist unless configured and healthy.

### Threat model & abuse cases

Protect report contents and researcher contact data from public disclosure; protect service availability from high-volume requests, oversized inputs, and geographic searches with excessive radius; prevent request-controlled HTML or paths from becoming executable or exposing private files; and keep caller location from being retained or treated as an identity signal. The ZIP dataset itself is public.

### Security decisions & exceptions

No product-specific exception to AI.md. Public ZIP and GeoIP lookups are read-only; owner-scoped credentials do not create user accounts or grant access to operator administration. GeoIP never mutates ZIP data and must not act as the sole access-control signal; AI.md per-country content restrictions may filter public ZIP records from responses.

### API routes

| Path | Method | Authentication | GraphQL field | Description |
|------|--------|----------------|---------------|-------------|
| `/api/{api_version}/homepage` | GET | None | `homepage` | Return the localized homepage data also rendered by `/`. |
| `/api/{api_version}/search` | GET | None | `search` | Return the JSON data model used by the `/search` page for text or radius searches. |
| `/api/{api_version}/zipcodes/{code}` | GET | None | `zipcodesCode` | Look up one five-digit ZIP and return its record. |
| `/api/{api_version}/zipcodes/search` | GET | None | `zipcodesSearch` | Search ZIP, city, state, or city/state with pagination. |
| `/api/{api_version}/zipcodes/autocomplete` | GET | None | `zipcodesAutocomplete` | Return bounded matching suggestions. |
| `/api/{api_version}/zipcodes/city/{city}` | GET | None | `zipcodesCityCity` | List ZIP records for a city with pagination. |
| `/api/{api_version}/zipcodes/state/{state}` | GET | None | `zipcodesStateState` | List ZIP records for a state abbreviation with pagination. |
| `/api/{api_version}/zipcodes/nearby` | GET | None | `zipcodesNearby` | Return ZIP records within the allowed radius of a ZIP or coordinate origin. |
| `/api/{api_version}/zipcodes/stats` | GET | None | `zipcodesStats` | Return dataset counts. |
| `/api/{api_version}/zipcodes/random` | GET | None | `zipcodesRandom` | Return one random record. |
| `/api/{api_version}/zipcodes.json` | GET | None | `zipcodes` | Return the complete embedded ZIP dataset as JSON. |
| `/api/{api_version}/me` | GET | None | `me` | Return caller IP and available approximate GeoIP fields. |
| `/api/{api_version}/geoip` | GET | None | `geoip` | Look up an IP; private/reserved IPs are not geolocated. |
| `/api/{api_version}/geoip/batch` | POST | None | - (POST operation; GraphQL exposes public reads through query fields only) | Accept up to 100 IP addresses and return bounded location results. |

### Page routes

| Path | Method | Page or action | Auth | Purpose | Form fields | Paired API route |
|------|--------|---------------|------|---------|-------------|------------------|
| `/` | GET | Homepage | None | Render the localized, validated homepage data declared below. | None | `GET /api/{api_version}/homepage` |
| `/geoip` | GET | GeoIP lookup page | None | Show the request caller's approximate location and look up one entered IPv4 or IPv6 address without storing the result. | `ip` (optional) | `GET /api/{api_version}/geoip` |
| `/me` | GET | Caller location page | None | Show the request caller's IP and available approximate GeoIP fields. | None | `GET /api/{api_version}/me` |
| `/search` | GET | ZIP search page | None | Render ZIP search results as HTML from optional `q`, `zip`, `radius`, `lat`, and `lng` query values. JSON uses the same response as its paired API route. | `q`, `zip`, `radius`, `lat`, `lng` (optional query fields) | `GET /api/{api_version}/search` |
| `/server/well-known` | GET | Well-known resource overview | None | Show implemented `/.well-known` entries, their requirement tier, current availability and response source; preview the exact body served for a selected entry. This page is read-only and does not enumerate tokens or unsupported paths. | `entry` (required for selection), `token` (only for an HTTP-01 challenge preview) | None |
| `/server/docs/graphql` | POST | GraphQL query form action | CSRF token | Submit the no-JavaScript GraphQL query and render the read-only result. | `query`, `csrf_token` | `POST /api/{api_version}/server/graphql` |

### UI components

| Component | Block and elements | Variants | States |
|-----------|-------------------|----------|--------|
| ZIP service status | `.status-banner`, `.status-icon`, `.status-text` | `.status-ok`, `.status-warning`, `.status-error`, `.status-info`, `.status-neutral` | Healthy, degraded, restart-required, or unavailable; announced with `role="status"`. Degraded credential states list their human-readable reason beneath the status. |
| Health refresh | `.health-refresh`, `.auto-refresh` | Manual same-URL refresh; 30-second automatic refresh with Pause/Resume | The manual link and localized last-checked timestamp work without JavaScript. The `app.js` enhancement starts paused for reduced-motion or previously paused visitors; the countdown is not a live region. |
| URL endpoint list | `.node-list`, `.node-item` | Responsive flex rows | The list sets `--code-block-flex` and `--code-block-min-width` on its URL code blocks so long endpoints fit beside their status badges without a cross-component selector. |
| Owner token management | `.token-management-layout`, `.token-list`, `.token-actions`, `.token-primary`, `.token-browser`, `.token-linked`, `.token-create`, `.token-revoke` | Primary, browser, and linked token sections | Raw token is shown only after creation, reveal, or rotation; destructive actions require confirmation. |
| Theme button | `.theme-button` with the shared `.icon` component | Header theme modes | Sets `--theme-button-icon-fill` and `--theme-button-icon-stroke` so the icon component renders the theme symbol without a cross-component selector. |
| Preferences actions | `.preferences-actions`, `.preferences-reset` | Destructive reset action | Reset confirmation uses the native popover open state and submits only its Erase action. |
| Contact honeypot | `.honeypot`, `.honeypot-field` | None | Visually clipped to a 1px box using `--component-honeypot-offset`, `aria-hidden`, `tabindex="-1"`, enabled for form submission, and excluded from keyboard navigation without creating horizontal overflow. |
| Visitor feedback | `.flash-message`, `.toast-flash` | `.flash-success`, `.flash-info`, `.flash-warning`, `.flash-error` | One-time redirect feedback uses `.toast-visible` while entering and `.toast-removing` when dismissed; errors use `role="alert"` and other messages use `role="status"`. |
| Submit loading label | `.submit-loading-text` inside a submitting `.btn` | None | The `is-loading` state shows the translated action label while preserving the button width; its spinner alignment uses `--component-button-loading-icon-offset`; the original child nodes return when the page is restored. |
| Update banner | `.update-banner` inside `.banner-dock` | None | Hidden until an installed-app update is available; labels are translated by the server. |
| Component gallery preview | `.gallery-preview`, `.gallery-links`, `.gallery-hover`, `.gallery-active`, `.gallery-focus`, `.gallery-disabled`, `.gallery-loading` | Dark/light/automatic theme and left-to-right/right-to-left direction | Debug-only fixture wrapper for component and layout conformance; gallery state classes provide stable interaction targets and `.is-closing` is the modal exit state. The `components` layer sets documented component properties `--section-card-min-width`, `--section-card-padding-inline`, `--toast-position`, `--toast-flex-wrap`, `--toast-opacity`, `--toast-transform`, `--toast-removing-transform`, `--toast-rtl-transform`, `--toast-transition`, `--toast-gap`, `--toast-padding`, `--nav-link-min-width`, `--nav-link-max-width`, `--nav-link-overflow-wrap`, `--toggle-min-width`, `--toggle-max-width`, `--toggle-flex-wrap`, and `--toggle-track-flex` on the preview wrapper. |
| Page heading | `.page-title`, `.page-lead` inside `.page-header` | None | Optional lead text follows the page title. |
| Footer link | `.site-footer-link` | None | Links retain the shared minimum touch target. |
| Copy button | `.copy-btn` | None | `.is-copied` is a transient success state after copying to the clipboard. |
| Copyable long values | `.copy-value`, `.onion-address`, `.i2p-address` | None | Values next to a copy control stay on one line in a horizontally scrollable box, so long credentials and overlay addresses never widen or wrap the page. |
| Cookie preference cancel action | `.cookie-preferences-cancel` | Secondary button | Visible only when JavaScript upgrades the native dialog; no-JavaScript form remains available. |
| Form help text | `.form-help` | None | Supporting text stays readable beneath its associated field in every theme. |
| Contact review | `.contact-review` | None | The review step keeps its confirmation content within the page container. |

### JavaScript features

| Feature | File | Page | User action and why HTML/CSS cannot do it |
|---------|------|------|-------------------------------------------|
| Health page auto-refresh | `static/js/app.js` | `/server/healthz` | Visitors can pause or resume the 30-second page refresh; JavaScript is required to refresh in place and honor the reduced-motion preference. The manual same-URL refresh link remains available without JavaScript. |
