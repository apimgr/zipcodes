# Integrations

Zipcodes exposes public read-only ZIP and GeoIP lookups, plus authenticated owner-token management and MCP connections:

- REST API under `/api/{api_version}` (default `/api/v1`, discoverable from `/api/autodiscover`) with an OpenAPI document at `/api/{api_version}/server/swagger` and browser UI at `/server/docs/swagger`.
- Remote MCP Streamable HTTP at `/api/{api_version}/server/mcp`, with `/api/mcp` and `/mcp` aliases. It uses the existing owner/operator Bearer tokens and exposes eligible OpenAPI operations, excluding token management and the cookie-bound `/server/preferences/**` family; see [API reference](api.md#mcp).
- Read-only GraphQL at `/api/{api_version}/server/graphql`, with a browser interface at `/server/docs/graphql`.
- The PWA manifest at `/manifest.json` and service worker at `/sw.js`.
- `/robots.txt` and the generated `/sitemap.xml` for public page discovery.
- Empty Atom (`/feed.xml`) and RSS (`/rss.xml`) feeds because ZIP records have no public per-record page or publication timestamp.
- `/.well-known/llms.txt` with request-derived absolute links to the API and its documentation.
- A companion `zipcodes-cli` that connects to an operator-selected server.
- `/.well-known/security.txt` for vulnerability reporting information.

The service worker keeps only eligible public about/help pages as offline fallbacks. Each copy is keyed by the rendered theme, language, and consent variant; authenticated, personalized, and form pages are never cached. HTML continues to send `Cache-Control: no-store`; the worker uses the internal variant marker and clears stale copies when a response is no longer eligible.

API clients can optionally use anonymous owner credentials to associate activity with an owner. A primary owner token manages linked tokens; linked tokens are for automation and cannot manage tokens. This is credential-based identity only: there are no user accounts, login sessions, or federated identity flows. See [API reference](api.md) and [Security](security.md) for token routes and handling.

The project does not provide identity federation, user accounts, native app association links, or a hosted API address. The CLI server URL is supplied with `--server`, `ZIPCODES_SERVER_PRIMARY`, or `server.primary` in its `cli.yml`.

## I2P eepsite

`server.i2p.enabled` controls the optional I2P eepsite. It defaults on in containers and off elsewhere; an explicit `--i2p` or `--i2p=false` takes precedence over `I2P_ENABLED`, which takes precedence over `server.yml`. When enabled, the server prefers a dedicated i2pd process and otherwise uses a reachable SAMv3 bridge. The private destination key is stored under `{data_dir}/i2p/site/site-keys.dat` with mode `0600`; the public `.b32.i2p` address is stored separately in `{data_dir}/i2p/site/hostname` and remains stable across restarts. I2P forwarding uses a separate loopback backend listener and does not add a PROXY header. Runtime state is exposed by the server health response; see [configuration](configuration.md#configuration) for the settings and limits.

## Tor hidden service

When a Tor executable is available, the server starts its own Tor process with app-scoped configuration and data directories. The generated v3 hidden service forwards to a dedicated loopback backend that requires Tor's PROXY protocol header; it does not share the public listener. Outbound SOCKS access is disabled by default; when enabled it binds to loopback and explicitly accepts only loopback clients. Tor is configured as a client and hidden service, never as a relay or exit node. Bootstrap runs separately from the clearnet listeners, and Tor startup failures leave the public server available. The server checks the Tor control endpoint every 30 seconds and restarts the managed process if the check fails. Set `server.tor.expose: true` to include a healthy `.onion` address in `/api/autodiscover`; Tor and I2P addresses are omitted by default. See [configuration](configuration.md#configuration) for the Tor options and limits.

Tor requests use onion URLs and UTC timestamps, suppress clearnet email addresses and project-host links, and identify clients with Tor's opaque circuit token (`tor:{id}`) rather than logging the local daemon address. The fallback identity is `tor`. If `server.tor.contact_email` is set, it is the only email shown on onion responses. Clearnet HTML document responses advertise the matching onion URL with `Onion-Location`; JSON, assets, redirects, and onion responses do not receive that header.

## Contact webhooks

Contact roles can deliver notifications through `server.contact.{admin,security,abuse,general}.webhooks`. Supported names are `telegram`, `discord`, `slack`, `mattermost`, `pushover`, `gotify`, and `generic`. Each configured HTTPS destination receives the adapter-specific request format described in [configuration](configuration.md), plus an HMAC-SHA256 signature, Unix timestamp, UUIDv7 delivery ID, event name, and application User-Agent. Signing secrets are generated per role and transport in `secrets.yml`; they are not exposed in public pages, APIs, or logs.

Webhook payloads contain event summaries only; they never contain report bodies or reporter contact details. Security webhooks include the tracking ID and the CLI command operators use to retrieve the encrypted report. The full encrypted security report is delivered by email. Abuse, DMCA, and privacy reports are delivered by email to their resolved role recipients; webhook notifications contain summaries only. Admin notifications also contain summaries and must not include user-submitted content.

Webhook delivery runs asynchronously. Failed sends retry after 1 minute, 5 minutes, 15 minutes, 1 hour, 6 hours, and 24 hours, reusing the same delivery ID; after the final failure, the server logs `notify.webhook_failed` without printing the endpoint URL or signing secret.

GeoIP lookup is always active when local database files are available; its refresh task controls downloads only. The server fetches the fixed ip-location-db assets over HTTPS into `{data_dir}/security/geoip`. It does not use upstream checksums because published `.sha256` values may not match their MMDB assets. Before atomic replacement, each candidate must open as MMDB, have its expected `database_type` and sane metadata, and answer a lookup for a known public address. City IPv4, city IPv6, country, and ASN use independent freshness markers and health checks. An invalid update keeps the affected live database; without a live copy that dataset stays unavailable and degraded until the next valid update. Missing lookup data leaves ZIP lookups available and makes country and content restrictions fail open. Configured per-country content restrictions may filter matching public ZIP records from responses without modifying the stored dataset.

## Runtime cache

`server.cache.type` selects the optional runtime cache driver: `memory` (default), `valkey`, or `redis`. External drivers use `server.cache.url` or the host/port fields; credential-bearing URLs are resolved from `secrets.yml`. Owner-token lookup results are cached by the SHA-256 token hash for at most 30 seconds; cached values contain authorization metadata only, and token rotation, update, revocation, and owner deletion invalidate affected entries. Cache failures fall back to the database. Dataset warming stores metadata summaries: `security:blocklist` contains source IDs, rule counts, and update times, while `geoip:info` contains database filenames, types, build epochs, and file sizes. Blocklist summaries expire after one hour and GeoIP metadata after seven days. Both are written at startup and after successful dataset updates; this is event-driven refresh, not a periodic task. Database contents and individual blocklist rules are never cached there.

## Email notifications

Operator email uses the configured SMTP relay. On first run, an empty SMTP host triggers ordered detection of loopback, Docker bridge, default gateway, detected FQDN, public IPv4, and the `mail.` and `smtp.` FQDNs on ports 25, 465, and 587. A successful EHLO probe selects the relay; the detected host and port appear in the startup banner and remain in memory for the process without being written to configuration. Startup and configuration reloads probe it again. If no working relay is available, email is disabled and messages are neither sent nor queued; ZIP lookup remains available.

`server.notifications.email.smtp.tls: auto` uses implicit TLS only on port 465. On other ports the client starts with SMTP/EHLO and upgrades with STARTTLS when offered. Authentication credentials are never sent unless TLS is active. Explicit modes are `tls`, `starttls`, and `none`. Certificate verification is relaxed only for configured private IP literals; hostnames remain verified even if DNS resolves them to a private address. `SMTP_*` environment variables override the corresponding YAML settings.

Built-in operator templates are embedded under `src/server/template/email/`. Overrides belong in `{config_dir}/template/email/{template}.tmpl`; each has a `Subject:` line, a `---` separator, and a plain-text body using `{variable}` substitutions. Overrides are read on each render, so edits take effect without restarting. Removing an override restores the embedded version. Unknown variables, empty subjects/bodies, malformed syntax, and header line breaks reject the override or message. The message is delivered separately to each recipient and contains plain-text and HTML MIME alternatives. There are no account, login, password-reset, or verification emails.

Callers translate subject and body strings before rendering, then supply the translated values as ordinary variables. The template engine does not execute translation functions. Integrations should pass event context through the notification event hooks and must keep recipient selection in the owning security/contact subsystem.

Scheduled task failures send the `scheduler_error` template when that event is enabled. Backup and SSL renewal failures use their dedicated templates when enabled, preventing duplicate generic failure messages.

## Monitoring

Prometheus metrics are served at `/server/metrics` and `/server/metrics/prometheus`; `/metrics` is enabled as a scrape-friendly alias by default. Grafana dashboard JSON is available at `/server/metrics/grafana`. The read-only `/server/metrics/loki` endpoint reports outbound Loki delivery state, queue depth, last success time, and a stable failure code; it never returns log content or destination credentials. The same service routes are mounted under the configured API version and `/api/metrics` aliases.

HTTP metric method labels retain `GET`, `POST`, `PUT`, `DELETE`, `PATCH`, `OPTIONS`, and `HEAD`; extension methods are grouped as `OTHER` so arbitrary method names cannot create unbounded metric series.

The `rate_limit` cache metrics count a hit when a weighted counter already exists before an operation and a miss when the operation creates it. `cache_size` is the number of indexed active counter entries. `cache_bytes` is logical stored payload size: cache-key bytes plus serialized hash-field names and values, not Redis allocator or Go heap usage. Each backend bounds active identity groups to 100,000 using a least-recently-used policy; evicting an identity removes every class counter for its HMAC-derived identity group. Counter keys remain independently HMAC-derived from identity and class, and raw client identities are not stored in counter metadata. Expired entries and Redis memory-evicted entries increment `cache_evictions_total` when the bounded index reconciliation detects and removes them. Redis reconciliation is scoped to the application's key prefix and checks at most 100 indexed keys per scrape. A one-time incremental scan indexes legacy rate-limit keys in batches of at most 100 per scrape; legacy counters without group metadata are retained as individual stale entries up to 100,000 keys, with oldest entries removed first. Size/byte gauges retain the last complete sample until the full verification cycle completes; while migration or verification is incomplete or errors, `cache_reconciliation_errors{cache="rate_limit"}` is set to 1. The Grafana dashboard includes rate-limit cache activity, size, bytes, and expiration panels.

Each service has its own Bearer token in `secrets.yml` under `server.metrics.auth.tokens`. The server generates independent `mtr_` credentials for Prometheus, Grafana, and Loki. Send them in `Authorization: Bearer ...`; query-string credentials are rejected. `server.metrics.auth.allow_unauthenticated` can disable auth only for a metrics service protected by a private network or firewall. Metrics are operational data and should not be exposed through a public reverse proxy. See [configuration](configuration.md) for histogram and retention settings.
