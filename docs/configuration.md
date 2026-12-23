# Configuration

Configuration keys not defined by the server schema are ignored with one warning naming the file, line, and dotted key path. Unlisted keys inside a defined section remain in their source file and are not migrated to another file. Dynamic map fields such as task IDs, provider environment variables, and webhook transport names accept their documented keys.

A setting with an invalid value, including a wrong YAML type or boolean spelling, uses that setting's built-in default and does not discard valid sibling settings. The warning identifies the effective source file, line, and dotted key.

String values support `${NAME}` and `${NAME:-default}` references. They are expanded from the environment after `server.yml`, byte-sorted `server.d/` drop-ins, and `secrets.yml` are merged; an unset name without a default becomes empty. The resolved value is used for the current load and reload, but the original reference is never written back to a configuration or secrets file.

Human-facing timestamps use locale layouts from the selected language file. Clearnet server pages, health text, and email notifications use the process `TZ` timezone, defaulting to `America/New_York`; Tor requests use UTC. CLI timestamps use the local IANA timezone. `scheduler.timezone` controls scheduled jobs only. API responses and logs keep machine-readable UTC timestamps.

`server.yml` is the base configuration. Optional `server.d/*.yml` and `server.d/*.yaml` files override it in byte-wise filename order, then `secrets.yml` supplies credentials. The server never creates files in `server.d/`. On first run it creates only `server.yml` and `secrets.yml`. For compatibility, if `server.d/` is absent and legacy `yaml.d/` exists, startup renames `yaml.d/` to `server.d/` without changing its contents. If both directories exist, `server.d/` is used and one warning is logged per start. If rename fails, `yaml.d/` remains in place and is read as the drop-in directory with one warning. Read-only commands use the legacy directory without renaming it. The application does not create either drop-in directory. Settings can be placed in any source file; there are no reserved area filenames. A CLI change updates the file that supplies that setting, and defaults are written to `server.yml`. Mode precedence is `--mode`, `MODE`, `server.mode`, then `production`. Debug precedence is explicit `--debug`, `DEBUG`, the `debug` mode default, then disabled; all boolean configuration and flag inputs use the project's shared truthy/falsy values. Directory overrides supplied by `--config`, `--data`, `--cache`, `--log`, or `--backup` preserve absolute paths, resolve relative paths against the process working directory, and reject control characters and any `..` segment.

Drop-in symlinks are followed only when their resolved targets remain inside `server.d/`; external or dangling links are ignored. An internal link's target is secured with the same private-file permissions as a regular drop-in. The directory is `0700` and drop-in files are `0600`; a private read-only file that cannot be secured is used with one warning, while an unsafe or unsecurable group/world-writable drop-in is ignored.

On read-only mounts, private configuration files that cannot be changed are still used when they are not group- or world-writable; startup logs one warning for each path. A group- or world-writable drop-in that cannot be secured is logged and ignored while startup continues. The same failure for `server.yml` or `secrets.yml` stops startup with a path-specific error.

On startup, recognized legacy key names are renamed in place in the file where they occur; settings are never split into area files or moved between `server.yml` and drop-ins. A credential found outside `secrets.yml` is the only exception and is moved to that file. Before a file is changed, a byte-for-byte mode-0600 `.bak` is saved beside that file. Read-only configuration paths are left unchanged with one warning. Legacy scalar scheduler schedules are copied only for known task IDs; unknown or malformed entries remain in their source and are preserved in that source's `.bak`, with one warning. An identical backup is not rewritten on later starts.

Legacy rotation material under `server.security` is imported into the database `app_secrets` table before its source entry is removed. Source precedence is `server.yml`, byte-sorted `server.d/` files, then `secrets.yml`; an existing `app_secrets` row remains authoritative. The legacy `installation_secret_previous_expires` and `encryption_key_previous_expires` keys become `installation_secret_previous_until` and `encryption_key_previous_until`.

| Setting | Default | Purpose |
|---|---:|---|
| `server.address` | `[::]` | Listener address; falls back to IPv4 wildcard when IPv6 is unavailable |
| `server.port` | random unused port in `64000`–`64999`; `80` in an application container | Listener port; the chosen value is saved to `server.yml` |
| `server.pidfile` | `true` | Create and validate the server PID file on startup; container runs skip PID files |
| `server.daemonize` | `false` | Detach the server process from the terminal when daemonization is enabled for the start mode |
| `server.fqdn` | empty | Hostname detected at first run for operator reference; it is not an absolute-URL source |
| `server.tor.binary` | auto-detected | Tor executable used for the app-owned hidden service; when no executable is available Tor remains disabled |
| `server.tor.expose` | `false` | Whether `/api/autodiscover` advertises the `.onion` address |
| `server.tor.contact_email` | empty | Email shown only on `.onion` responses; no clearnet contact is used as a fallback |
| `server.tor.use_network` | `false` | Routes app-determined outbound requests through the managed Tor SOCKS listener |
| `server.tor.max_circuits` | `32` | Tor pending-circuit limit, from 1 to 128 |
| `server.tor.startup_timeout` | `60` | Seconds to wait for the Tor control-port file, from 10 to 300 |
| `server.tor.circuit_timeout` | `60` | Tor circuit build timeout in seconds, from 10 to 300 |
| `server.tor.bootstrap_timeout` | `180` | Tor network bootstrap timeout in seconds, from 30 to 600 |
| `server.tor.safe_logging` | `true` | Scrubs sensitive data from Tor logs |
| `server.tor.max_streams_per_circuit` | `100` | Hidden-service stream limit, from 10 to 500 |
| `server.tor.close_circuit_on_stream_limit` | `true` | Closes a circuit when its stream limit is exceeded |
| `server.tor.bandwidth_rate` / `server.tor.bandwidth_burst` | `1 MB` / `2 MB` | Tor bandwidth rate and burst limits |
| `server.tor.max_monthly_bandwidth` | `100 GB` | Monthly Tor accounting limit, or `unlimited` |
| `server.tor.num_intro_points` | `3` | Hidden-service introduction points, from 3 to 10 |
| `server.tor.virtual_port` | `80` | Virtual port exposed by the hidden service, from 1 to 65535 |
| `server.i2p.enabled` | `true` in a container; otherwise `false` | Enables an I2P eepsite when an i2pd binary or SAM bridge is available; `--i2p` / `--i2p=false` overrides `I2P_ENABLED`, which overrides this setting |
| `server.i2p.expose` | `false` | Advertises a healthy `.b32.i2p` address in `/api/autodiscover` when enabled |
| `server.i2p.binary` | auto-detected | Optional path to the dedicated i2pd binary; when unavailable, the server may use the configured external SAM bridge |
| `server.i2p.sam_address` | `127.0.0.1:7656` | External SAMv3 bridge address used when no i2pd binary is available |
| `server.i2p.virtual_port` | `80` | Port exposed by the I2P eepsite |
| `server.i2p.inbound_length`, `server.i2p.outbound_length` | `3` | I2P tunnel hop counts, each from 0 to 7 |
| `server.i2p.inbound_quantity`, `server.i2p.outbound_quantity` | `5` | Parallel I2P tunnels, each from 1 to 16 |
| `server.i2p.signature_type` | `7` | SAM destination signature type |
| `server.i2p.bootstrap_timeout` | `300` | SAM session bootstrap timeout in seconds, from 30 to 600 |
| `server.ssl.enabled` | `false` | Enables the HTTPS listener and certificate selection |
| `server.ssl.cert` / `server.ssl.key` | auto-selected | Optional explicit certificate and private-key paths; otherwise certificates are selected from system Let's Encrypt, app-managed Let's Encrypt, and local certificate directories |
| `server.ssl.min_version` | `TLS1.2` | Minimum TLS protocol version: `TLS1.2` or `TLS1.3` |
| `server.ssl.letsencrypt.enabled` | `false` | Enables app-managed ACME issuance and renewal |
| `server.ssl.letsencrypt.email` | empty | Contact email registered with the ACME provider |
| `server.ssl.letsencrypt.challenge` | `http-01` | ACME challenge: `http-01`, `tls-alpn-01`, or `dns-01`; HTTP-01 and TLS-ALPN-01 use the existing server listeners |
| `server.ssl.letsencrypt.staging` | `false` | Uses the Let's Encrypt staging directory for test issuance |
| `server.ssl.letsencrypt.domains` | resolved FQDN plus every `DOMAIN` value | Certificate names in order; the first is primary. A nonempty list overrides automatic names and applies at the next issuance or renewal without restarting |
| `server.ssl.letsencrypt.dns_provider` | empty | lego DNS provider name; required for `dns-01` |
| `server.ssl.letsencrypt.dns_credentials` | `{}` | Flat map of provider environment-variable names to values; values are encrypted in `secrets.yml` with the server encryption key |
| `server.mode` | `production` | Application mode; overridden by `MODE`, then `--mode` |
| `server.host` | Resolved public FQDN | Certificate identity override; when unset, the statically resolved FQDN is used. It does not change `{fqdn}` URL resolution; `server.fqdn` remains reference-only |
| `output.color` | `auto` | ANSI color: `auto`, `on`, or `off`; any recognized truthy or falsey value is also accepted. A non-empty `NO_COLOR` always disables color. With `NO_COLOR` unset, `ZIPCODES_OUTPUT_COLOR` overrides this setting; non-terminal output never uses ANSI, and `TERM=dumb` disables configured color. Only `--color=on` can enable ANSI on a dumb terminal |
| `output.emoji` | unset | Explicitly enable or disable emojis. A non-empty `NO_COLOR`, `TERM=dumb`, or non-terminal output always suppresses them; otherwise `ZIPCODES_OUTPUT_EMOJI` overrides this setting |
| `lang` | empty (system locale detection) | Output language for server startup and command messages; `--lang` overrides this setting |
| `server.i18n.default_language` | `en` | Fallback after request language detection; choose a supported language in `available_languages` |
| `server.i18n.available_languages` | `en, es, fr, de, it, ar` | Supported locale codes used by request detection and language preferences; unsupported and duplicate entries are ignored |
| `server.database.driver` | `sqlite` | Database backend: `sqlite`/`sqlite2`/`sqlite3` or remote `libsql`/`turso`; a recognized URL scheme selects the backend, and an invalid driver value falls back to SQLite with a warning |
| `server.database.url` | `{data_dir}/db/server.db` | SQLite path, or `libsql://`/`https://` remote connection URL; private-network `http://` is allowed only for loopback/private hosts; credential URLs belong in `secrets.yml` |
| `server.database.pool.max_open` | `25` | Maximum pooled database connections (SQLite read pool; remote pool) |
| `server.database.pool.max_idle` | `5` | Maximum idle database connections; set `0` to close connections immediately when returned to the pool |
| `server.database.pool.max_lifetime` | `5m` | Maximum pooled connection lifetime |
| `server.database.pool.max_idle_time` | `1m` | Maximum idle connection time |
| `server.database.cache.path` | `{data_dir}/db/cache.db` | Local SQLite cache file; resolved relative to the current data directory when omitted |
| `server.database.cache.sync_interval` | `30s` | Interval for transactional reconciliation from remote tables |
| `server.database.cache.max_age` | `1h` | Maximum age for normal cache reads before querying the remote |
| `server.update.branch` | `stable` | Release channel: `stable`, `beta`, or `devel`; aliases normalize to `devel` |
| `server.update.auto_install` | `false` | Let the scheduled update check stage eligible releases when the process started elevated |
| `server.update.defer_days` | `0` | Delay scheduled stable/beta updates by 0–365 days; manual checks ignore this value |
| `server.update.cli_min_version` | `""` | Operator-managed minimum client version advertised by autodiscovery |
| `cli.binary_download.dir` | `{data_dir}/cli` | Operator-provisioned companion CLI release files (`version.txt`, `sha256.txt`, and platform binaries) |
| `cli.binary_download.require_auth` | `false` | Require a valid Bearer token to download companion CLI binaries |
| `server.max_radius_miles` | `100` | Maximum accepted radius |
| `server.baseurl` | `/` | Lowercase URL path prefix used for browser routes and embedded assets when mounted below a reverse proxy; repeated slashes are collapsed, traversal and unsupported segments are rejected, and `--baseurl` overrides it for the current run |
| `server.healthz.root.enabled` | `false` | Mount `/healthz` as a root-level alias to the `/server/healthz` frontend |
| `server.tokens.max_linked` | `25` | Maximum active linked API tokens per owner; zero disables the limit |
| `server.tokens.cookie_max_age` | `1y` | Lifetime of the owner-token browser cookie |
| `server.limits.max_body_size` | `10MB` | Maximum request body size |
| `server.limits.max_active_requests` | CPU-scaled | Maximum executing HTTP handlers; values must be 1–65,536. The default is `max(32, min(4096, logical CPUs × 64))`. Saturated requests receive 503 with `Retry-After: 1`; idle connections do not consume slots. Applies on graceful configuration reload. |
| `server.limits.read_timeout` | `30s` | HTTP read timeout |
| `server.limits.write_timeout` | `30s` | HTTP and handler timeout |
| `server.limits.idle_timeout` | `120s` | Keep-alive idle timeout |
| `server.compression.enabled` | `true` | Enables configured response compression |
| `server.compression.level` | `5` | Compression level from 1 to 9 |
| `server.compression.types` | HTML, CSS, JavaScript, JSON, XML | MIME types eligible for compression |
| `server.compliance.{gdpr,ccpa,hipaa,soc2,pci_dss,iso27001,fedramp,lgpd,pipeda,appi,pdpa}` | all `false` | Enables individual compliance controls; any enabled standard requires encrypted backups |
| `server.api_version` | `v1` | Version prefix used by the canonical API routes |
| `server.geoip.deny_countries` | `[]` | Deny requests from these ISO 3166-1 alpha-2 countries |
| `server.geoip.allow_countries` | `[]` | When nonempty, allow only these ISO country codes; takes precedence over `deny_countries` |
| `server.geoip.unknown_behavior` | `allow` | Allow or deny requests whose successful GeoIP lookup has no country |
| `server.geoip.tor_behavior` | `allow` | Allow or deny requests served through the active Tor hidden service |
| `server.geoip.presets` | `{}` | Operator-authored named ISO country lists; presets are never applied automatically |
| `server.geoip.content_restrictions` | `{}` | Map country codes or `UNKNOWN`/`TOR` selectors to denied public content IDs; ZIP records use `zipcode:NNNNN` |
| `server.security.allowlist` | `[]` | Trusted IP/CIDR entries; allowlisted IPs bypass rate limits and block enforcement and are never auto-blocked |
| `server.security.blocked_ips` | `[]` | Permanent IP/CIDR blocks; allowlist entries take precedence |
| `server.security.abuse_detection.request_flood.multiplier` | `10` | Multiplier of a per-class or global request limit that triggers flood handling |
| `server.security.abuse_detection.request_flood.window` | `60s` | Sliding window used by request-flood detection |
| `server.security.abuse_detection.request_flood.block_duration` | `1h` | Duration of automatic temporary IP blocks |
| `server.security.abuse_detection.auto_block_ip` | `true` | Persist a temporary block when a request flood is detected |
| `server.security.abuse_detection.auto_alert` | `true` | Send an email alert when request-flood handling triggers; disabling it does not disable the block or audit event |
| `server.security.blocklists.enabled` | `true` | Enables IP and domain blocklist checks |
| `server.security.blocklists.auto_update` | `true` | Enables recurring scheduled downloads; enabled sources without a usable local copy still download once at startup |
| `server.security.blocklists.action` | `reject` | `reject` returns 403; `drop` closes blocked connections |
| `server.security.blocklists.extra_sources` | `[]` | Additional HTTPS IP or domain feeds with unique lowercase IDs (1–64 characters); each source selects `auto`, `plain`, `cidr`, or `hosts` format (`auto` is the default; `cidr` and `hosts` require IP feeds). The FireHOL IPv4 feed is built in |

Blocklist downloads are limited to 64 MiB transferred and 256 MiB after gzip decompression. A limit violation or invalid/empty source leaves the previous validated list in use.

Blocklist source IDs start with a lowercase letter or digit, then use lowercase letters, digits, underscores, or hyphens; `firehol_level1` is reserved. `cidr` accepts addresses or address/prefix entries, while `hosts` reads only an unprefixed IP address from each hosts-file line. `auto` and `plain` accept one entry per line; text after whitespace, `#`, or `;` is ignored. IPv4-mapped IPv6 entries are normalized to IPv4 before trusted/private-range overlap checks. Each source update is limited to one attempt per hour unless the caller explicitly forces that source; forcing does not bypass download limits, parsing, validation, or atomic replacement. An oversized download retains the last good copy and records `last_error: too_large` in source status.
| `data.security_dir` | `{data_dir}/security` | Directory for downloaded security datasets |
| `data.cve.source` | NVD API v2 | NVD endpoint; records are stored in `cve/nvd.json` |
| `data.cve.api_key` | empty | Optional NVD key; kept in `secrets.yml` |
| `data.cve.filter_by_cpe` | `false` | CPE filtering remains disabled until dependency mapping is reliable |
| `data.trivy.enabled` | `false` | Enables the optional Trivy OCI database pull |
| `data.trivy.source` | `ghcr.io/aquasecurity/trivy-db:2` | OCI reference for the Trivy database |
| `server.security.reports.retention_days` | `365` | Days to retain closed security reports; open reports are never purged |
| `server.trusted_proxies.additional` | `[]` | Additional proxy IPs/CIDRs whose forwarding headers are trusted |
| `server.trusted_proxies.client_ip_header` | `auto` | Client IP header selection: `auto` or one pinned supported proxy header; chains are resolved from the nearest proxy toward the client |
| `server.rate_limit.read.requests` | `120` | Read requests per IP, or per valid token, per window |
| `server.rate_limit.read.window` | `60` | Read window in seconds (1–86400; invalid values reset to the field default) |
| `server.rate_limit.write.requests` | `10` | Write requests per IP, or per valid token, per window |
| `server.rate_limit.write.window` | `60` | Write window in seconds (1–86400; invalid values reset to the field default) |
| `server.rate_limit.health.requests` | `120` | Health requests per IP, or per valid token, per window |
| `server.rate_limit.health.window` | `60` | Health window in seconds (1–86400; invalid values reset to the field default) |
| `server.rate_limit.strict.requests` | `10` | Sensitive token actions per IP or owner per window |
| `server.rate_limit.strict.window` | `900` | Sensitive-action window in seconds (1–86400; invalid values reset to the field default) |
| `server.rate_limit.auth_failures.requests` | `5` | Failed token-authentication attempts per IP before lockout |
| `server.rate_limit.auth_failures.window` | `900` | Failed-authentication window in seconds (1–86400; invalid values reset to the field default) |
| `server.rate_limit.auth_failures.prefix_requests` | `20` | Failed comparisons for one stored token prefix across all IPs before further failures receive `429` (1–1,000,000) |
| `server.rate_limit.auth_failures.global_requests` | `1000` | Failed-authentication attempts across the server before further failures receive `429` (1–1,000,000); valid tokens are not blocked by these two budgets |
| `server.rate_limit.global_burst` | `240` | Global per-IP or per-token ceiling per minute |
| `metrics.enabled` | `true` | Enables the internal Prometheus, Grafana, and Loki endpoints |
| `metrics.root.enabled` | `true` | Enables root aliases at `/metrics` and `/metrics/{service}` |
| `metrics.allow_unauthenticated` | `false` | Disables service-token checks for firewalled metrics deployments only |
| `metrics.include_system` | `true` | Includes host CPU, memory, and disk metrics |
| `metrics.include_runtime` | `true` | Includes Go runtime gauges and GC counters |
| `metrics.loki.max_entries` | `1000` | Maximum recent structured HTTP log entries returned by Loki endpoint |
| `metrics.loki.max_age` | `1h` | Maximum age of entries returned by the Loki endpoint |
| `server.backup.retention.max_backups` | `1` | Number of daily full backups to retain (minimum 1) |
| `server.backup.retention.keep_weekly` | `0` | Additional Sunday full backups to retain |
| `server.backup.retention.keep_monthly` | `0` | First-of-month full backups to retain |
| `server.backup.retention.keep_yearly` | `0` | January 1 full backups to retain |
| `server.backup.retention.max_total_size` | `10%` | Backup-volume size cap, as a percentage or byte size; `0` disables it |
| `server.restore.max_archive_size` | `20GB` | Maximum size of one operator backup archive |
| `server.restore.max_expanded_size` | `50GB` | Maximum total expanded size, including an incremental base |
| `server.restore.max_files` | `1000000` | Maximum number of archive entries across the expansion |
| `server.restore.max_path_length` | `4096` | Maximum path length in bytes; restore does not apply a compression-ratio guard |
| `scheduler.timezone` | `America/New_York` | IANA timezone used by scheduled cron tasks; log rotation always uses UTC |
| `scheduler.catch_up_window` | `1h` | Maximum age of a missed scheduled run to execute on startup |
| `scheduler.{id}.timeout` | `1h` | Task run deadline; cancellation is passed to context-aware work, and a run returning after the deadline fails. Stale-lock leases are twice this value and never shorter than 10 minutes |
| `scheduler.geoip_update.schedule` | `0 3 * * 0` | Weekly GeoIP refresh schedule |
| `scheduler.ssl_renewal.schedule` | `0 3 * * *` | Daily certificate renewal schedule; the renewal window remains fixed at 30 days |
| `scheduler.blocklist_update.schedule` | `0 4 * * *` | Daily blocklist source refresh |
| `scheduler.cve_update.schedule` | `0 5 * * *` | Daily NVD and optional Trivy refresh |
| `scheduler.security_cleanup.schedule` | `30 3 * * *` | Closed security-report and retired PGP-key cleanup schedule |
| `scheduler.keyserver_retry.schedule` | `@every 15m` | Retry schedule for due PGP keyserver submissions |
| `scheduler.public_ip_refresh.schedule` | `@every 12h` | Refresh interface-derived public URL display addresses at startup and on this schedule |
| `scheduler.log_rotation.schedule` | `0 0 * * *` | Log rotation schedule; this task cannot be disabled |
| `scheduler.token_cleanup.schedule` | `@every 15m` | Expired CAPTCHA and optional idle-owner cleanup schedule |
| `scheduler.ip_block_cleanup.schedule` | `@every 1m` | Remove expired temporary IP blocks; this required task cannot be disabled |
| `scheduler.database_check.schedule` | `@every 1m` | Database connection probe cadence |
| `scheduler.disk_check.schedule` | `@every 5m` | Disk usage notification cadence |
| `scheduler.healthcheck_self.schedule` | `@every 5m` | Internal server health verification cadence |
| `scheduler.health_probe.schedule` | `@every 30s` | Refresh cached core health probes; this required built-in task cannot be disabled |

The built-in tasks `ssl_renewal`, `security_cleanup`, `keyserver_retry`, `token_cleanup`, `ip_block_cleanup`, `log_rotation`, `healthcheck_self`, and `health_probe` cannot be disabled. `tor_health` and `i2p_health` also cannot be disabled while their corresponding overlay is active. Invalid `enabled: false` configuration is reset to true with a warning; the maintenance CLI rejects attempts to disable an active required task. Optional tasks such as `backup_daily`, `backup_hourly`, `geoip_update`, and `public_ip_refresh` remain disableable.

| `scheduler.backup_daily.enabled` | `true` | Enables the daily backup task |
| `scheduler.backup_daily.schedule` | `0 2 * * *` | Daily backup schedule in the configured timezone |
| `scheduler.backup_hourly.enabled` | `false` | Enables hourly incremental backups |
| `scheduler.backup_hourly.schedule` | `@hourly` | Hourly incremental schedule |
| `scheduler.update_check.enabled` | `true` | Enables the daily operator-only update check |
| `scheduler.update_check.schedule` | `0 6 * * *` | Daily update check schedule |
| `server.notifications.database_error.enabled` | `true` | Enables startup and scheduled database connection notifications |
| `server.notifications.database_error.failures` | `3` | Consecutive database probe failures before notification |
| `server.notifications.database_error.repeat` | `24h` | Minimum repeat interval while the database remains unavailable |
| `server.notifications.webui.position` | `top-right` | Toast placement: `top-right`, `top-left`, `bottom-right`, or `bottom-left` |
| `server.notifications.webui.duration` | `3` | Seconds before success and info toasts dismiss; `0` keeps them visible until dismissed |
| `server.notifications.webui.warning_duration` | `5` | Seconds before warning toasts dismiss; `0` keeps them visible until dismissed |

Public toasts give visitors feedback for their own actions only. The newest five toasts are shown first; success and info messages use the configured duration, warnings use `warning_duration`, and errors stay until dismissed. Visitors can dismiss a toast with its close control, click the toast, or press Escape; hovering pauses the countdown. Ordinary form submissions render a localized flash message after the redirect and fade it without requiring JavaScript. Operator events are never shown in visitor toasts.

| `server.notifications.disk_low.enabled` | `true` | Enables disk threshold checks and notifications |
| `server.notifications.disk_low.threshold_percent` | `85` | Used-space percentage that triggers a disk warning |
| `server.notifications.disk_low.repeat` | `24h` | Minimum interval between per-volume WARN logs and email alerts while usage remains above threshold |
| `server.tokens.idle_purge_days` | `0` | Optional age for purging idle anonymous owners with no owned resources; zero disables the purge |
| `server.notifications.email.smtp.host` | autodetected | SMTP relay hostname or IP; an empty value triggers in-memory detection on each start and detected values are never written to configuration |
| `server.notifications.email.smtp.port` | `587` | SMTP relay port; automatic TLS uses implicit TLS on 465 and STARTTLS negotiation on other ports |
| `server.notifications.email.smtp.username` | empty | SMTP username; AUTH is used only after TLS is established |
| `server.notifications.email.smtp.password` | empty | SMTP password, stored as a secret and never logged |
| `server.notifications.email.smtp.tls` | `auto` | SMTP TLS mode: `auto`, `tls`, `starttls`, or `none` |
| `server.notifications.email.from.name` | application name | Sender display name |
| `server.notifications.email.from.email` | `no-reply@{fqdn}` | Sender address; when no FQDN is available, email delivery is disabled and a startup warning is logged |
| `server.notifications.email.reply_to` | empty | Optional Reply-To address |
| `server.notifications.email.events.*` | event-specific | Per-event operator email switches; SMTP must be configured and reachable |
| `server.notifications.email.events.security_alert` | `true` | Sends abuse and flood security-alert email; webhook delivery remains independent of this email switch |
| `server.notifications.email.events.ip_blocked` | `false` | Opts into email when request-flood protection creates a temporary IP block; plain rate-limit hits do not send this email |
| `server.notifications.email.events.ssl_expiring` | `true` | SSL expiry warnings are always logged at 30 and 14 days; enabled email is sent at 7, 3, and 1 day before expiration |
| `server.notifications.email.events.ssl_renewed` | `false` | Sends an optional email after successful application-managed certificate renewal; renewal is always logged |
| `server.notifications.email.events.ssl_renewal_failed` | `true` | Sends an email when scheduled certificate renewal fails |
| `server.contact.admin.email` | empty | Operator notification recipient; if unset, admin email notifications are skipped |
| `server.contact.security.email` | `security@{fqdn}` | Secondary security contact; an explicitly empty value falls back to the private admin recipient for internal delivery only and is omitted from public pages and `security.txt` |
| `server.contact.abuse.email` | empty | Public abuse report recipient; delivery falls back to general, then admin |
| `server.contact.general.email` | empty | Fallback recipient for abuse, DMCA, and privacy reports; also the DPO page's email fallback |
| `server.contact.dpo.name` | empty | Optional name shown on the data protection contact page |
| `server.contact.dpo.email` | empty | DPO email shown publicly; an empty value falls back to `server.contact.general.email`, never admin |
| `server.contact.{admin,security,abuse,general}.webhooks.*` | empty | Optional per-role HTTPS transports (`telegram`, `discord`, `slack`, `mattermost`, `pushover`, `gotify`, or `generic`); signing secrets are generated under the matching role in `secrets.yml` |
| `server.pages.contact.enabled` | `true` | Enables `/server/contact` and the instance-report line in security.txt |
| `server.pages.contact.captcha` | `simple` | CAPTCHA provider: self-hosted `simple`, `recaptcha`, or `hcaptcha`; external providers require site and secret keys and use the simple fallback over Tor and I2P |
| `server.pages.contact.captcha_site_key` | empty | Public widget key for reCAPTCHA or hCaptcha |
| `server.pages.contact.captcha_secret_key` | empty | Provider verification key; migrate it to `secrets.yml` and keep it out of responses and logs |
| `server.pages.contact.antispam.*` | project defaults | Fill and review timing, per-IP/email/global limits, markup/link rules, block lists, strike bans, and duplicate suppression |
| `server.privacy.data.sold` | `false` | Controls data-sharing statements and whether the conditional CCPA opt-out form is shown |
| `server.privacy.data.stored_on_server` | `true` | States whether data is stored on the instance |
| `server.privacy.data.sharing[]` | project defaults | Publicly listed data-sharing conditions, timing, and data categories |
| `server.privacy.retention.*` | `period` accepts one string or a language map; empty/unset uses translated built-in text; export and deletion are enabled | Public retention statement and whether export/deletion options are available |
| `server.privacy.consent.*` | project defaults | Consent banner visibility, sold/not-sold message, policy link, button labels, and preferences link |
| `server.privacy.cookies.{essential,preferences,analytics}.*` | project defaults | Cookie category descriptions and whether each nonessential category is offered |
| `server.privacy.third_party.services[]` | `[]` | Third-party services listed by name, purpose, data sent, and HTTPS privacy-policy URL |
| `server.tracking.{type,id,url}` | disabled | Optional analytics provider configuration; scripts are rendered only after Analytics consent |
| `web.hsts.{enabled,max_age_seconds,include_subdomains,preload}` | `true`, `63072000`, `true`, `true` | HSTS policy; emitted only on HTTPS requests when SSL and HSTS are enabled; a max age of `0` disables it |
| `web.reports.{rate_limit_per_minute,rate_limit_per_ip_burst}` | `60`, `10` | Shared per-IP browser-report token bucket: continuous refill rate in tokens per minute and maximum bucket capacity |
| `web.csp.enabled` | `true` | Enables the Content Security Policy header |
| `web.csp.mode` | production: `enforce`; development/debug: `report-only` | Explicit `enforce` or `report-only`; empty selects the mode-based default |
| `web.csp.*_src_extra` | `""` | Appends space-separated source expressions to the corresponding CSP directive |
| `web.csp.*_src_override` | `""` | Replaces a CSP directive; use only when an append is insufficient |
| `web.csp.{reports_enabled,reports_sample_rate}` | `true`, `1.0` | Enables CSP report directives and sets report sampling |
| `web.headers.{coop,coep,corp}` | `unsafe-none`, `unsafe-none`, `cross-origin` | Cross-origin isolation headers |
| `web.headers.{origin_agent_cluster,cross_domain_policies,dns_prefetch_control}` | `true`, `none`, `""` | Origin isolation and legacy cross-domain policy; empty DNS-prefetch omits that header |
| `web.headers.{honor_sec_gpc,honor_dnt,sec_fetch_validation,server_timing_in_debug_only}` | `true`, `false`, `true`, `true` | Privacy-signal and request-validation behavior |
| `web.headers.clear_site_data.{on_token_revocation,on_consent_withdrawal,execution_contexts}` | `true`, `true`, `false` | Clear browser cache/storage on the specified flows; execution-context clearing is opt-in |
| `web.headers.nel.{enabled,max_age_seconds,include_subdomains,sample_rate}` | `true`, `2592000`, `true`, `1.0` | Network Error Logging policy and failure sample rate |
| `server.maintenance.cleanup.disk_threshold` | `90` | Skip scheduled backups when disk use exceeds this percentage |
| `server.maintenance.self_healing.retry_interval` | `30s` | Delay between automatic database recovery attempts; self-healing is always enabled |
| `server.maintenance.self_healing.max_attempts` | `0` | Failed recovery attempts before stopping retries; `0` retries indefinitely |
| `server.maintenance.cleanup.log_retention_days` | `7` | Age threshold for log cleanup during disk-pressure recovery |
| `server.maintenance.notify.on_enter` | `true` | Send the configured maintenance notification when maintenance begins |
| `server.maintenance.notify.on_exit` | `true` | Send the configured recovery notification when maintenance ends |
| `metrics.duration_buckets` | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | Prometheus request duration histogram buckets in seconds |
| `metrics.size_buckets` | `[100, 1000, 10000, 100000, 1000000, 10000000]` | Prometheus request and response size histogram buckets in bytes |
| `log.level` | mode-based | Minimum server log level: `debug`, `info`, `warn`, or `error`; empty follows the runtime mode |
| `log.rotate` | `weekly,50MB` | Rotation schedule and size threshold inherited by log kinds that do not override it |
| `log.keep` | `none` | Retention inherited by log kinds; supports `none`, a count, days (`Nd`), weeks (`Nw`), months (`Nm`), or `forever` |
| `log.custom` | empty | Custom access format string used when access format is `custom` |
| `log.{access,server,error,audit,security,debug}.file` | `{kind}.log` | Log file name, restricted to a basename within the log directory |
| `log.{kind}.rotate` / `log.{kind}.keep` | kind defaults, then inherited | Per-file rotation (`never`, daily/weekly/monthly/yearly, size, or combined) and retention policy |
| `log.access.type` | `apache` | Access log format: `apache`, `nginx`, `json`, or `custom` |
| `log.access.rotate` | `monthly` | Access log rotation policy |
| `log.server.type` | `text` | Application event format: `text` or `json` |
| `log.error.type` | `text` | Error event format: `text` or `json` |
| `log.compress` | `false` | Compress rotated files of every log kind; audit can explicitly override this value |
| `log.audit.enabled` | `true` | Enables the machine-readable audit log file |
| `log.audit.type` | `json` | Audit log format; JSON Lines is required |
| `log.audit.rotate` | `daily` | Audit log rotation policy |
| `log.audit.compress` | unset | `true` or `false` overrides `log.compress` for audit rotations |
| `log.audit.group` | empty | Existing group allowed to read `audit.log` in system mode; ignored in user mode |
| `log.audit.events.{configuration,security,backup,server}` | `true` | Selects which event groups are written to `audit.log` |
| `log.audit.include_user_agent` | `true` | Includes a sanitized user agent when an audit event supplies one |
| `log.security.type` | `fail2ban` | Security event format: `fail2ban`, `syslog`, `cef`, `json`, or `text` |
| `log.debug.enabled` | `false` | Enables the development/debug log file |
| `log.debug.type` | `text` | Debug log format: `text` or `json` |
| `log.syslog.enabled` | `false` | Enables asynchronous remote RFC 5424 syslog delivery |
| `log.syslog.forward_debug` | `false` | Sends debug events to syslog only when explicitly enabled |
| `metrics.loki.url` | empty | Loki push endpoint; credentials must not be embedded in the URL |
| `metrics.loki.enabled` | `false` | Enables Loki delivery when a valid full push URL is configured |
| `metrics.loki.debug` | `false` | Sends debug events to Loki only when explicitly enabled |
| `metrics.loki.tenant` | empty | Optional `X-Scope-OrgID` tenant header |
| `metrics.loki.environment` | empty | Environment value included in Loki labels |
| `metrics.loki.token.push` | empty | Bearer token for Loki delivery; stored in `secrets.yml` |
| `metrics.loki.token.pull` | generated | Bearer token for `/server/metrics/loki`; stored in `secrets.yml` |
| `metrics.loki.username` / `metrics.loki.password` | empty | Basic authentication credentials, stored in `secrets.yml` |
| Loki queue | batch 1000, flush 1s, queue 10000 | Fixed bounded asynchronous delivery; labels are low-cardinality and credentials are redacted |
| `log.syslog.address` | empty | Collector hostname/IP with optional port; default port is 514 for UDP/TCP and 6514 for TLS |
| `log.syslog.transport` | `udp` | Remote transport: `udp`, `tcp` (RFC 6587 octet counting), or `tls` (RFC 5425) |
| `log.syslog.app_name` / `facility` | `zipcodes` / `user` | RFC 5424 application name and facility |
| `log.syslog.tls_verify_peer` | `true` | Verify the syslog server certificate for TLS transport |
| `log.syslog.tls_ca_file` | empty | Optional CA bundle, confined to `config_dir/ssl` |
| `log.syslog.tls_client_cert_file` / `log.syslog.tls_client_key_file` | empty | Optional mutual TLS files, confined to `config_dir/ssl`; client key mode must be `0600` |
| `server.cors.allowed_origins` | `[*]` | Allowed browser origins; `[*]` permits any origin without credential headers, and `[""]` disables CORS |
| `server.cors.allow_credentials` | `true` | Allow credential headers only for explicitly matched origins |
| `server.cors.max_age` | `86400` | Preflight cache lifetime in seconds |
| `server.seo.*` | Project defaults | Canonical URLs, robots directives, generated SEO/social tags, verification codes, sitemap limits, and feed title/item count |
| `server.seo.meta_tags` | `{}` | Custom name/content metadata, limited to 20 entries; validation retains the first 20 valid names in byte order and warns for each excess entry |
| `web.ui.theme` | `dark` | Default page theme (`dark`, `light`, or `auto`) |
| `web.ui.accent` | empty | Optional `#RRGGBB` accent color; runtime CSS derives dark and light colors that meet 4.5:1 contrast against the corresponding page backgrounds |
| `web.robots.allow` | `[/]` | Public paths allowed by `robots.txt` and eligible for the sitemap |
| `web.robots.deny` | `[/debug]` | Paths disallowed in `robots.txt` and excluded from the sitemap |
| `web.announcements.enabled` | `true` | Enables the server-rendered site announcement banner |
| `web.announcements.messages[]` | `[]` | Ordered announcements with an ID, type, text, optional UTC window, and dismissal setting |
| `web.security.publish_pgp_key` | `true` | Publishes the project security public key at `/.well-known/pgp-key.asc` and includes it in security.txt while a keypair exists |
| `web.security.keyservers` | `[keys.openpgp.org]` | Keyserver host names used for project key publication |
| `web.security.report_url` | empty | Optional private vulnerability reporting URL used by the security overview |
| `web.security.policy` | empty | Optional Markdown text replacing the default disclosure policy |
| `server.branding.title` | `Zipcodes API` | Public application name |
| `server.branding.tagline` | `United States ZIP code lookup` | Public application tagline; a string applies to every language, or a language map resolves per request |
| `server.branding.description` | Search and geographic data description | Public application description; a string applies to every language, or a language map resolves per request |
| `server.branding.logo` | empty | Optional HTTPS/data URI or asset filename used as the site logo |
| `server.branding.favicon` | empty | Optional HTTPS/data URI or asset filename used as the favicon |

Branding `data:` URIs must use base64 encoding, contain at most 256 KiB of decoded data, and declare `image/png`, `image/jpeg`, `image/webp`, `image/x-icon`, or `image/svg+xml`. Configuration validation and the branding API enforce the same size and media-type rules.

Localized tagline and description maps use language keys from `server.i18n.available_languages`. Each request selects the matching language, then `server.i18n.default_language`, then `en`, then the first configured map entry. Unknown language keys are ignored with a source-attributed warning. The resolved text is used in health responses, page metadata, `llms.txt`, and the web manifest. The branding title remains a single untranslated string.
| `server.pages.help.content` | Project-specific help summary in Markdown | Appended to the server-rendered help page and returned as Markdown in its JSON API |
| `server.pages.help.mcp` | Project-specific MCP tools and usage examples | Markdown shown in the MCP help page and JSON mirror |

A database open, schema initialization, migration, or startup integrity-check failure keeps configured listeners available in maintenance mode while self-healing retries run. Startup checks both structural integrity and foreign-key consistency before the database is activated. `/server/healthz` uses the normal server-rendered site shell and reports the reason, maintenance start time, recovery attempt count, and next retry when known; the machine health routes expose the matching state. A successful retry transfers requests to the normal application. When maintenance is cleared, the optional `maintenance_recovered` notification reports whether recovery came from self-healing or an operator restart, its UTC recovery time, normal status, and elapsed maintenance time. A private marker under the data directory preserves that state across restarts.

When an elevated startup cannot create a private feature directory for assets, TLS, security data, Tor, or I2P, it logs a warning and continues. The affected feature may report degraded health or remain unavailable; the directory failure does not stop other listeners.

Startup requires the configured config and data roots to be real directories, not symlinks. Elevated ownership changes do not follow symlink entries inside directory trees. Symlinked optional cache, log, or backup roots are disabled for that run so startup permission changes cannot affect their targets.

The in-process scheduler is always active. Schedules accept five-field cron expressions, including three-letter month and weekday names (case-insensitive, with ranges and lists), `@hourly`, `@daily`, `@weekly`, `@monthly`, and `@every` durations of ten seconds or longer. Task definitions and run history are stored in `server.db`; the scheduler uses the configured IANA timezone for scheduled cron tasks except `log_rotation`, which always uses UTC. A cron time in a spring-forward gap runs at the first valid instant after the gap; an autumn repeated time runs once at its first occurrence. Ordinary missed tasks run on startup only while within `catch_up_window`; every recovered interrupted task is queued immediately regardless of age, ordered by its original scheduled time. At startup, abandoned runs, already-interrupted rows, and unrecognized historical task statuses are normalized to `interrupted` when their locks are free, belong to this process, or are stale; live locks held by another process remain untouched, and normalization does not increment failure counts. The required `health_probe` refreshes cached core health checks every 30 seconds, while `healthcheck_self` runs the separate five-minute end-to-end check. Required built-in tasks cannot be disabled. The `database_check` probes both database connections, and `disk_check` measures the volumes containing the data, log, and backup directories. Scheduler task activity is written to configured log files and is suppressed from the console; unrelated application warnings remain visible. Configured task timeouts cancel context-aware work and are extended to run-start lease acquisition, PGP-lock waits, notification delivery, and log rotation. At the 30-second shutdown grace deadline, active contexts are canceled and timed-out runs remain persisted as interrupted. Shutdown waits up to 30 seconds; when that grace period expires, active task contexts are canceled and their persisted runs remain `interrupted` instead of being finalized as ordinary failures.

### TLS and Let's Encrypt

TLS listener settings (`enabled`, `cert`, `key`, and `min_version`) require a restart when changed. The TLS minimum defaults to TLS 1.2 and accepts TLS 1.3 as the other supported value. When explicit certificate paths are empty, the server selects a matching certificate from `/etc/letsencrypt/live/domain/`, `/etc/letsencrypt/live/{fqdn}/`, `{config_dir}/ssl/letsencrypt/{fqdn}/`, then `{config_dir}/ssl/local/{fqdn}/`. A certificate matches when its Subject Alternative Name or Common Name covers the configured hostname. System and local certificates remain operator-managed; only app-managed Let's Encrypt certificates renew automatically, when 30 days or fewer remain.

Let's Encrypt settings are read when the ACME client issues or renews a certificate and apply without restarting the TLS listener. An empty `server.ssl.letsencrypt.domains` uses the statically resolved FQDN followed by every comma-separated `DOMAIN` value; a configured list replaces that set and its first name is primary. HTTP-01 requires the existing HTTP listener to be reachable on port 80, and TLS-ALPN-01 requires the existing HTTPS listener on port 443; the app never opens a separate challenge socket. Use `server.port: "80,443"` or an appropriately forwarding reverse proxy, or select DNS-01 when those listener requirements do not fit. DNS-01 accepts any lego provider. Put its flat provider credential map under `server.ssl.letsencrypt.dns_credentials`; the application encrypts values into `secrets.yml` and never logs or returns them. Provider field names and requirements come from [lego's DNS provider documentation](https://go-acme.github.io/lego/dns/).

TLS startup failures degrade for the current run without downgrading an HTTPS port to plaintext. A single port 443 is HTTPS-only, and `server.ssl.enabled: true` selects TLS for a single configured listener. In dual-port mode the second listener is HTTPS regardless of `server.ssl.enabled`; the first is HTTP and redirects to HTTPS when that listener is available. If TLS cannot be configured or no valid certificate is found while ACME is disabled, the HTTPS listener is not started and one ERROR names the certificate paths checked. Any separate usable HTTP listener remains available; if no listener can serve, startup reports the failure. If DNS provider validation fails, ACME issuance is disabled for the run while a usable existing certificate can still serve HTTPS. A missing listener for the selected ACME challenge disables ACME for the run; it does not stop other usable listeners or rewrite the saved configuration.

The server merges built-in defaults, `server.yml`, regular `server.d/*.yml` and `server.d/*.yaml` files in byte-wise filename order, then `secrets.yml`. Settings may be kept in any source file; filenames such as `branding.yml`, `web.yml`, and `security.yml` are operator choices, not reserved application areas. Legacy keys are renamed in the file where they are found, and each changed file receives its own `.bak` backup. At debug level, startup logs each overridden dotted key with the winning file name; values are never included. GeoIP is always active. Its data sources, database categories, storage location (`{data_dir}/security/geoip`), and weekly update schedule are fixed by the application; country lists, operator-authored presets, and content restrictions are configurable. Disabling `scheduler.geoip_update` stops refreshes only and leaves existing databases in use. Legacy `server.geoip.enabled` values are removed during configuration migration. `geoip.content_restrictions` maps a country or `UNKNOWN`/`TOR` selector to denied IDs; ZIP records use `zipcode:NNNNN`. Restrictions filter records from API, GraphQL, raw dataset, autocomplete, and browser search responses without modifying stored ZIP data. Requests from private/internal clearnet addresses are not looked up or country-blocked; with a loaded Country database, they match the explicit `UNKNOWN` content selector. Missing GeoIP data fails open. Example `server.d/branding.yml`:

Unknown keys are ignored with one warning that identifies the source file, line, and key path; dynamic maps accept project-specific entries. Invalid YAML value types and keyed semantic validation failures fall back to the setting's default and identify the effective source location when available, including values in `secrets.yml`; valid sibling secrets remain active. Malformed files are ignored as described in the reload contract below. Read-only commands have no in-memory last-good configuration, so they use built-in defaults for an unparseable `server.yml`, log only its basename, and leave the file unchanged. Configuration migration writes each changed source and its backup atomically, preserving the effective merged configuration.

Legacy DNS provider aliases are compared before migration. Equal `server.ssl.dns01.provider` and `server.ssl.letsencrypt.provider` values migrate once; conflicting values remain in their original files and degrade configuration health. An existing `server.ssl.letsencrypt.dns_provider` wins and removes both aliases. Legacy encrypted DNS credentials are migrated by decrypting their JSON object and merging its lego environment-variable fields into the flat `dns_credentials` map. The provider remains a separate setting, and each migrated field is re-encrypted in `secrets.yml`. If decryption, validation, or collision checks fail, the legacy source and `server.yml.bak` are preserved; configuration health reports `degraded` while the service continues.

The privacy page and `/api/{api_version}/server/privacy` mirror read `server.privacy.*`; the API reports the configured analytics provider and whether analytics is enabled. `server.branding.content.privacy` is sanitized and appended after the built-in privacy sections. When `server.privacy.data.sold` is false (the default), no CCPA form is rendered and `POST /server/ccpa` returns `404`; when true, the privacy page exposes a CSRF-protected opt-out/opt-in form. `server.tracking.type` accepts `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare`, or empty/`none`. The `id` and `url` fields follow the provider validation table in AI.md PART 17. The provider is disabled by default; its external tags, `/server/tracking.js`, and Simple Analytics noscript pixel are emitted only after Analytics consent. Tracking is never rendered for Tor or I2P requests. The Content Security Policy adds only the selected provider's required source hosts.

SMTP settings can be overridden by `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS`, `SMTP_FROM_NAME`, and `SMTP_FROM_EMAIL`. The SMTP password is sensitive configuration and must remain in `secrets.yml` or the environment rather than being exposed in status output or logs.

Webhook URLs may be configured under their recipient role in any configuration source; startup moves configured URLs and signing-secret siblings into `secrets.yml` with mode `0600`. The runtime restores secret-stored URLs before generating a 32-byte signing secret for each configured transport whose matching `server.contact.{role}.webhooks.{transport}_secret` entry is empty. Share the secret only with the receiving endpoint. The server never includes webhook URLs or signing secrets in public responses or log messages.

While running, the configuration manager checks `server.yml`, `server.d/`, `secrets.yml`, and `assets/` every five seconds. A valid change reloads the merged configuration. A malformed file keeps its last successfully parsed contents; malformed first-time files are ignored. Changes to `server.port`, `server.address`, `server.daemonize`, the TLS listener settings (`server.ssl.enabled`, `cert`, `key`, and `min_version`), or database settings are reported as requiring a restart. `server.ssl.letsencrypt.*` changes apply to the next certificate issuance or renewal without restarting; changes to the renewal schedule, scheduler timezone, or catch-up window also update the live renewal task. Scheduler tasks whose cron schedule or timezone-dependent callbacks change are rebuilt on configuration reload; timezone changes recompute the next cron occurrence for the active health-probe, self-health, IP-block-cleanup, Tor-health, and I2P-health tasks instead of retaining a timestamp calculated in the old zone. `log_rotation` remains on UTC. Tor settings reload by restarting only the child process. Check `/server/healthz` or run `zipcodes --status` to see pending restart state and the affected settings.

```yaml
server:
  branding:
    title: Zipcodes API
    tagline: United States ZIP code lookup
    description: Search ZIP codes and explore their geographic data through a public API.
  seo:
    title_separator: " - "
    opengraph:
      enabled: true
      type: website
    twitter:
      enabled: true
      card: summary_large_image
  cache:
    type: memory
    url: ""
    host: localhost
    port: 6379
    username: ""
    password: ""
    db: 0
    tls: false
    tls_skip_verify: true
    tls_ca: ""
    tls_cert: ""
    tls_key: ""
    pool_size: 10
    min_idle: 2
    timeout: 5s
    prefix: "zipcodes:"
    ttl: 1h
web:
  ui:
    theme: dark
    accent: ""
```

When `web.ui.accent` is a valid color, `/static/css/runtime.css` uses it as the source for separate dark- and light-theme `--color-primary` values. It preserves the accent's hue and saturation while adjusting lightness in 1% steps until each value reaches 4.5:1 contrast against the theme background. The matching `--color-primary-bg` tint uses 15% opacity in dark mode and 12% in light mode. The generated stylesheet ETag changes when the accent changes.

Header and footer content accepts sanitized HTML. The configured header fragment is appended as the final child of `<header>`, after the built-in header actions. The about, privacy, and terms entries accept `html`, `md`, or `txt`; each body may be a single string or a language map with a `default` fallback. Headings in every branding body are shifted down two levels (`#`/`<h1>` becomes `<h3>`, `<h2>` becomes `<h4>`, capped at `<h6>`), so operator content cannot add another page-level `<h1>`. `CONFIG_DIR`, `DATA_DIR`, and `LOG_DIR` select the respective directories; `DATABASE_DIR` selects the SQLite database directory, `CACHE_DIR` selects the cache directory, and `BACKUP_DIR` selects the backup directory. Failure to create or secure the runtime cache directory logs one warning and leaves this optional on-disk cache unavailable for that run; the server continues with its other services. `PORT` and `LISTEN` override the listener port and address. `PID_FILE` selects the PID file path unless `--pid` is provided; `server.pidfile: false` disables PID checks and writes, and container and Windows runs skip PID files. `MODE` and `DEBUG` follow the precedence described above, `I2P_ENABLED` overrides `server.i2p.enabled` unless `--i2p` is explicitly provided, and `ZIPCODES_OUTPUT_COLOR` and `ZIPCODES_OUTPUT_EMOJI` override their `output.color` and `output.emoji` settings only when `NO_COLOR` is unset or empty and output policy permits them. `DOMAIN` supplies the public hostname for absolute URL resolution. If the request host is not trusted, resolution proceeds through `DOMAIN`, `os.Hostname()`, `$HOSTNAME`, the first public IPv6 address, and then the first public IPv4 address. `server.fqdn` is reference-only and is never used to guess a URL host; if no host resolves, absolute URLs remain empty rather than using `localhost`. On first run only, `APPLICATION_NAME` and `APPLICATION_TAGLINE` seed `server.yml`; `DATABASE_URL` or separate `DB_TYPE`, `DB_HOST`, and `DB_TOKEN` seed the database connection, with `DATABASE_DRIVER` as a deprecated `DB_TYPE` alias. `DATABASE_URL` wins and warns once when separate database variables are also set. libSQL's `DB_TOKEN` is saved as `server.database.token` in `secrets.yml`; `DB_PASSWORD`, `DB_PORT`, `DB_NAME`, and `DB_USER` are ignored with one warning because the supported drivers do not use them. `CACHE_URL` or separate `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, and `CACHE_PASSWORD` values seed the cache connection. Cache passwords are stored in `secrets.yml`; saved settings take precedence on later starts. Command-line flags also accept configuration, data, log, address, and port values. On Linux, root defaults are `/etc/apimgr/zipcodes`, `/var/lib/apimgr/zipcodes`, and `/var/log/apimgr/zipcodes`; a non-root process uses XDG paths. macOS and Windows use their standard application support/data directories. Containers set `CONFIG_DIR=/config/zipcodes`, `DATA_DIR=/data/zipcodes`, `CACHE_DIR=/data/zipcodes/cache`, `LOG_DIR=/data/log/zipcodes`, `DATABASE_DIR=/data/db/sqlite`, and `BACKUP_DIR=/data/backups/zipcodes` unless an operator overrides them.

SQLite is the default. Its URL is a local path and defaults to `{data_dir}/db/server.db` on native installs and `/data/db/sqlite/server.db` in containers. `DATABASE_DIR` overrides the SQLite database directory on every start. SQLite uses separate read-only and single-writer pools, WAL, `synchronous=NORMAL`, and a 10 second busy timeout. Keep the database on local storage; network and FUSE filesystems are unsupported.

Database calls are bounded by query type: ordinary reads use 5 seconds, reads with joins use 15 seconds, report and aggregate reads use 2 minutes, and inserts/updates/deletes use 10 seconds. Bulk operations use 60 seconds and migrations use 5 minutes. A multi-statement remote transaction is bounded as one 30-second `BeginTx` through commit/rollback span; SQLite write transactions use the 10-second write deadline.

For a remote libSQL/Turso database, set `server.database.driver: libsql` and use `libsql://host`, `https://host`, or a restricted private/loopback `http://host` URL with the separate `server.database.token` stored in `secrets.yml`. Configuration loading migrates legacy URL query credentials (`authToken`, `auth_token`, or `jwt`) into that token field and removes them from the saved URL; an existing separate token wins, with one warning naming the setting but never its value. Do not put tokens in URLs. libSQL URL query options such as `tls` are unsupported. A private CA must be installed in the host system trust store; `tls_ca` does not configure libSQL and is ignored with a warning. Plain `http://` is accepted only for loopback or private hosts, including hostnames that resolve exclusively to private addresses. On first run, `DATABASE_URL` seeds the full connection and selects its driver by scheme; otherwise `DB_TYPE` and `DB_HOST` can seed a separate connection, with `DB_TOKEN` stored as the libSQL token in `secrets.yml`. `DB_PASSWORD`, `DB_PORT`, `DB_NAME`, and `DB_USER` are ignored with one warning. `DATABASE_DRIVER` is a deprecated alias for `DB_TYPE`. `DATABASE_URL` wins over every separate database variable. Remote tables and indexes use the `srv_` prefix. Tokens are never included in logs or public configuration output. Remote contents are managed and backed up by the provider. Every remote primary uses a separate local SQLite mirror at `{data_dir}/db/cache.db`; it has no enable or offline-mode switch. Its sync interval defaults to 30 seconds and maximum read age to one hour. Set `path`, `sync_interval`, and `max_age` under `server.database.cache` to change those values. Reads use a fresh mirror first and query the remote when a mirrored table is older than `max_age`; while degraded, reads use synchronized local tables. `app_secrets` values in the mirror are stored as `enc:v1:` ciphertext using `security.encryption_key`. A classified remote connection failure retries eligible row writes in the local mirror, where SQLite triggers append row images to `mirror_journal` in the same transaction. Application-secret writes and secret rotations are refused while degraded until their encrypted write path is available. Ordered journal replay checks the base row and retains remote values on conflicts; conflict events contain table, row key, and timestamps only. Full reconciliation, maintenance responses during recovery, and recovery notifications remain unfinished. Local backups include a mirror snapshot as `server.db`; restoring seeds an empty remote database from that snapshot but leaves a populated remote database unchanged. If the mirror cannot initialize, the server logs one warning and keeps the remote database active.

Sensitive server credentials are stored separately in `secrets.yml` beside `server.yml`, not in `server.yml`. It contains the operator token and credentials for database, cache, DNS, encryption, and observability. Metrics credentials use `metrics.prometheus.token`, `metrics.grafana.token`, `metrics.loki.token.push`, and `metrics.loki.token.pull`. Rotating the security encryption key also re-encrypts the DNS credentials and atomically saves them with the new key. The server creates metric service tokens using the `mtr_` prefix and writes the file with owner-only permissions (`0600`); on first startup it prints the generated operator token once, but never prints metrics tokens. Protect and back up the secret file as sensitive data. Losing the encryption key prevents stored owner tokens from being revealed and prevents security-report status notices from being sent.

Backup encryption uses the operator-managed `server.backup.encryption_password` key in `secrets.yml`; it is never generated automatically. Without a password, backups are unencrypted and startup logs a warning. When any compliance standard is enabled, backup creation is refused until a password is configured. Encrypted archives use a cleartext `BKUP1` header authenticated as AES-GCM additional data: its fixed fields occupy 55 bytes, including a per-archive salt, three big-endian uint32 Argon2id parameters, nonce, eight lowercase hexadecimal key-ID characters, and a bounded UTF-8 incremental base filename. Readers reject parameters outside 8192–65536 KiB memory, 1–3 iterations, and 1–4 parallelism before deriving a key. Manifest `sha256` is the SHA-256 hex digest of sorted `{file sha256}  {path}` lines; each file record also stores its Unix-second `mtime`, size, and SHA-256. An incremental's `base_sha256` matches the base manifest's `sha256`. Scheduled backups use the header key ID to recognize a password change without decrypting old archives: that run writes a timestamped full and skips the incremental, while retaining the previous full and incremental pair until the next run replaces the incremental. Daily and hourly incremental slots are staged and verified before replacing their previous valid archive, and a failed full verification leaves the previous daily incremental intact. Keep old passwords to verify or restore older archives. Backups are written under `BACKUP_DIR` when set, otherwise to the platform backup location with a data-directory fallback. `--backup` overrides that directory. If the selected backup directory cannot be created or written, startup continues and logs one error; scheduled backups then fail against that same path, with no silent fallback. Run `zipcodes --maintenance backup [filename]` for a manual backup, `zipcodes --maintenance backup test [file]` to verify one, and `zipcodes --maintenance restore [file]` for a CLI-only restore. With no filename, `backup test` checks the newest full and each present daily/hourly incremental together with its base; restore selects the newest full. Encrypted backup tests use `ZIPCODES_BACKUP_PASSWORD` when set, otherwise prompt without echo; restore also prompts without echo for encrypted archives. Restore applies the configured size limits. A nonempty restore requires root confirmation or the service account plus the operator token. `--include-ssl` and `--include-data` add those optional content groups to a manual backup.

Every backup includes `app_secrets.json`, an export of the server-owned `app_secrets` rows, including `installation_secret` and previous-key rows. Restore replaces those rows for local databases; it imports them into a remote database only when the remote `app_secrets` rows are absent, even when other remote data already exists. Existing remote application-secret rows are never overwritten. The remote database itself is seeded from an archived SQLite snapshot only when it is empty. This file supports PGP key recovery when a remote database is not included in the archive. `backup test` verifies a backed-up PGP keypair against this secret snapshot without modifying live files, including for remote-database backups without a local `server.db`.

Startup cleanup removes only stale incomplete backup artifacts; retention runs after a verified backup is created. The daily backup scheduler defaults to 02:00 and the `security_cleanup` task defaults to 03:30 in `scheduler.timezone`; hourly incrementals are disabled by default. Security cleanup removes closed reports after `server.security.reports.retention_days` and never purges open reports. A scheduled backup is skipped when free space is below twice the previous full backup size or disk use is above `server.maintenance.cleanup.disk_threshold`. In remote mode the database provider owns remote backups; restore seeding is limited to an empty remote database.

Server configuration is operator-controlled through files and command-line options. Visitor theme and language preferences are managed by the server preferences pages and consent rules in AI.md. The CLI client has a separate per-user `cli.yml` with `server.primary`, `display.mode` (`auto` by default), and `theme.mode` (`auto` by default). Its display mode is detected from the environment; the client does not provide a `--tui` mode flag.

Rate limiting is always active; its request and window limits are configurable, but there is no `enabled` switch. Valid bearer tokens use token-specific buckets, while unauthenticated or invalid-token requests use the client IP. Repeated failed bearer authentication locks out the IP when its weighted counter reaches the configured threshold, even if a later request uses a valid token. Sensitive token actions have a separate strict limit. IP and Tor circuit identities remain exact in rate-limit keys and metadata; token-scoped identities use HMAC-SHA-256 keys so bearer credentials are never stored. The weighted current/previous fixed-window algorithm applies to both. Each request consumes both its endpoint-class counter and the identity's global-burst counter, even when the class limit already rejects it. Request-flood detection counts requests, including rejected `429` requests, by client IP; exceeding the configured multiple of a class or global limit creates a persistent temporary block when `auto_block_ip` is enabled; otherwise it throttles with `429`. Token-scoped API-abuse detection also counts rejected requests across source IPs; exceeding 10 times the token's endpoint-class limit in 60 seconds throttles that token and can send a separate security alert, without creating an IP block. Both abuse signals create audit events. Permanent blocks come from `server.security.blocked_ips`; `server.security.allowlist` takes precedence, and allowlisted IPs bypass rate limits and block enforcement. The required scheduler task releases temporary blocks on expiry and on allowlist changes. Counters use SQLite by default. Optional Valkey/Redis backends are selected with `server.cache.type` and either `server.cache.url` or host/port settings; credential-bearing URLs and passwords are stored in `secrets.yml`. External-cache snapshots flush to `server.db` every 30 seconds and on shutdown. If an external cache is unreachable, rate limits fall back to in-process weighted counters seeded from the latest database snapshot; health reports `checks.cache: error`, `features.cache.fallback: true`, and overall `degraded` status while local counters serve. The health probe continues checking the external backend while fallback is active. After connectivity returns, `checks.cache` becomes `ok`, but fallback stays active and overall health remains `degraded` until restart or a cache configuration change; the running process does not switch counters back to Redis/Valkey. `CACHE_URL` initializes the saved cache connection on first run only. The default database path is `db/server.db` beneath the data directory. `server.tokens.cookie_max_age` accepts a Go duration such as `24h` or `1y`; the latter is treated as 365 days. GeoIP is always active. Missing lookup data and private/internal addresses do not block requests. Country restrictions are empty by default and, when configured, run after per-IP rate limiting as a deny-only signal; unknown-location and Tor requests remain allowed unless their behavior is explicitly set to `deny`. They never replace authentication or authorization. Presets only reuse operator-authored lists and are not applied automatically. The `geoip_update` task controls database refresh only; disabling it leaves existing datasets in use. See [Security](security.md).

Redis and Valkey URLs enable TLS with `rediss://`, `valkeys://`, or the `tls=true` URL option; `tls=false` disables field-selected TLS. URL TLS options override matching separate settings. TLS uses certificate verification when `tls_skip_verify: false` or `tls_ca` is configured; the default TLS mode accepts self-signed certificates. Client certificate and key filenames resolve only inside `{config_dir}/ssl/`. A local Valkey or Redis-compatible service can use `unix:///run/valkey/valkey.sock?db=0`; an optional password may be supplied as `unix://:{password}@/run/valkey/valkey.sock`. Unix socket URLs accept only the optional nonnegative `db` query value and do not support TLS.

On first run, `CACHE_HOST=unix:///run/valkey/valkey.sock` stores the socket path in `server.cache.host`; `CACHE_USER`, `CACHE_PASSWORD`, and `CACHE_DB` remain separate settings, and `CACHE_PORT` is ignored for a socket host. Use `CACHE_URL` only when the Unix socket URL itself carries URL-specific options or credentials.

## Database maintenance

If the initial database open, creation, integrity check, migration, or embedded ZIP dataset load fails, the process serves maintenance responses with HTTP `503` on its bound HTTP listeners. During unprivileged binding, a failed configured port logs a warning while any successfully bound listener remains available; startup exits if none can be bound. Health is available at `/server/healthz` (HTML for browsers, text or JSON by negotiation), at `/healthz` only when the root alias is enabled, and at `/api/{api_version}/server/healthz` (with `/api/healthz` as the machine alias); the response includes the database check, maintenance reason, retry state, and `Retry-After`. Other routes return the canonical maintenance error as HTML, JSON, or plain text according to the normal content-negotiation rules. The server retries the database initializer, including migrations and loading the embedded ZIP dataset, at `server.maintenance.self_healing.retry_interval`. A `max_attempts` value of `0` retries indefinitely; after a positive limit is reached, the process remains in maintenance until restarted. Once initialization succeeds, the normal router takes over the existing listeners. TLS maintenance listeners keep TLS enabled; when Let's Encrypt is configured without a certificate, the existing ACME handler attempts issuance on the first TLS handshake.

Startup and runtime database failures use the same public-safe maintenance contract and configured self-healing policy. The chained audit log records `server.maintenance_entered`, `server.maintenance_exited`, and `server.self_healing_exhausted` with the database-connection reason and retry count where applicable. `server.maintenance.notify.on_enter` and `.on_exit` control email and admin-webhook notifications; exhausted recovery sends one operator-action notification. A critical local database write failure enters runtime maintenance, while a remote outage uses the synchronized local SQLite mirror when available and enters maintenance when it is not.

Every remote database uses a local SQLite mirror. When a previously synchronized mirror is available, the server starts or switches to degraded mode during a remote outage and serves reads and writes from the mirror; local writes are journaled for replay. After the remote returns, journal entries are replayed and every mirrored table is fully refreshed before normal remote operation resumes. During that refresh, HTTP write requests return `503 Service Unavailable` with `Retry-After: 5`; reads stay available. The mirror is stored at `server.database.cache.path` (default `{data_dir}/db/cache.db`) with owner-only file permissions and is never included in backups.

## Browser security headers

Responses include the configured cross-origin headers, the project's fixed Permissions-Policy, Content-Security-Policy, Reporting API endpoints, and a UUID v4 `X-Request-ID`. A valid incoming `X-Request-ID`, `X-Correlation-ID`, or `X-Trace-ID` is reused in that order; an invalid value is replaced. HSTS is sent only over HTTPS when both `server.ssl.enabled` and `web.hsts.enabled` are true; `web.hsts.max_age_seconds: 0` disables it. `web.headers.nel` controls NEL reporting. `web.csp` extends or replaces individual CSP directives; `connect-src`, `frame-ancestors`, and `form-action` automatically include origins resolved by the CORS policy, including configured origins, `DOMAIN` hosts, and trusted-proxy hosts. Development/debug runs use report-only mode when `mode` is empty, while production enforces the policy.

## Logs

The files are written under the runtime log directory: `access.log`, `server.log`, `error.log`, `audit.log`, `security.log`, and the opt-in `debug.log`. If the persistent log directory cannot be opened, the server continues with console logging at the configured log level and does not silently choose another directory; audit appends then report `audit log unavailable`, and the database mirror is never substituted for the authoritative file. Successful health checks never enter the access log, regardless of the configured log level; failed health checks remain visible in access and error output. Logs contain plain ASCII lines without terminal color or control codes. Apache and Nginx quoted access-log fields escape quotes and backslashes. Every access format includes the request ID: JSON uses `request_id`, standard text formats append `request_id=<uuid>`, and custom formats append it unless `{request_id}` is present in the template. Audit events are appended and synced to JSON Lines with raw ULID IDs and a SHA-256 predecessor chain before a best-effort `audit_log` database mirror is written; mirror failures emit `audit.mirror_failed` without dropping the file record. `audit.anchor` preserves the chain head when retention removes rotated audit files. Rotated audit files use UTC dates and a numeric suffix when multiple rotations occur on the same date; compressed archives retain the active log's mode and group. In user mode the log directory is `0700` and `audit.log` is `0600`; in system mode an existing configured audit group gets setgid `2750` directory traversal and `0640` file read access. Rotation is built in, so no external `logrotate` configuration is required. Older `server.logging.*` and `server.logs.*` names are migrated to `log.*` at startup.

Remote Loki and syslog delivery are disabled by default and use independent bounded asynchronous queues. Events are redacted before delivery; queue overflow drops the newest event, increments a Prometheus dropped-event counter, and produces a rate-limited local warning. Transient network failures are retried with bounded exponential backoff. Remote credentials are stored only in `secrets.yml`. Syslog TLS files must resolve beneath `config_dir/ssl`; backup/restore preserves those paths, and the client private key must be owner-only (`0600`).

## Inspecting effective configuration

Run `zipcodes --maintenance config show` to display the merged effective server configuration and the source that supplied each key. The read-only output includes defaults, `server.yml`, sorted drop-ins, `secrets.yml`, environment values, and explicit command-line overrides. Secret values are masked, and environment-only inputs are shown without modifying configuration files or runtime state.

Runtime database write failures that cannot be completed by a healthy local mirror enter read-only maintenance mode. Write requests receive HTTP 503 with `Retry-After` and maintenance headers; reads remain available where the database or mirror can serve them. The server retries a database transaction probe at `server.maintenance.self_healing.retry_interval`, exits maintenance after a successful probe, and stops retrying after a positive `server.maintenance.self_healing.max_attempts` limit.
