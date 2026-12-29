# Configuration

All server settings are file-based. There is no web admin panel or API that mutates server configuration. `server.yml`, sorted `server.d/` drop-ins, and `secrets.yml` are the only configuration sources.

## Files

| File | Location and purpose |
|---|---|
| `server.yml` | Base configuration. Root/system installs use `/etc/{internal_org}/{internal_name}/server.yml`; regular users use `~/.config/{internal_org}/{internal_name}/server.yml`; containers use `/config/{project_name}/server.yml`. Created on first run. |
| `server.d/*.yml` and `server.d/*.yaml` | Optional overrides in byte-wise filename order. Any filenames are allowed. Hidden files, backups (`*.bak`, `*~`, `*.orig`), other extensions, and subdirectories are ignored. The server never creates the directory or its files. |
| `secrets.yml` | One credentials file, merged after the drop-ins. Server credentials live here and are not split into area files. |

Startup resolves and validates configuration and data directories before reading configuration. A regular file at a default app-owned directory path is logged, removed, and replaced by the required directory. A regular file at a custom path is preserved and startup reports the path error; a symlink to a file is never replaced. If the optional branding-assets path cannot be resolved or is not a directory, branding assets stay disabled for that run and a warning names the path.

The configured log and cache directories are required app paths. Startup resolves each symlink target and checks that the target is a directory before using it; an unresolved link, wrong type, or creation failure stops startup with a path-specific error. The backup directory is the only app directory with a startup fallback.

The updater accepts `{data_dir}/update/` as an operator-managed symlink. It resolves the target for staging and recovery, preserves the link, and requires the target to be a private directory owned by the data-directory owner. Symlinks inside that staging directory are untrusted entries: the updater may read through them only where the update contract requires a read, and it refuses to replace or remove them.

## Precedence

From lowest to highest: built-in defaults → `server.yml` → `server.d/` files in byte-wise filename order → `secrets.yml` → every-start environment variables → command-line flags. Maps merge key by key; a higher-layer scalar or list replaces the lower value.

For example, `server.port: 8080` in `server.yml` is replaced by `server.port: 8081` in `server.d/20-listener.yml`; `PORT=8082` overrides both, and `--port 8083` wins for that run. `server.port` is not a credential and is ignored if placed in `secrets.yml`.

## Missing, empty, and invalid values

Missing and null values do not set a layer. Empty strings, lists, and maps also fall through unless a key below defines an explicit meaning for empty. Invalid types or values are ignored with one warning naming the source file, line, and key; a lower layer applies. A malformed file is skipped at startup and the last good copy stays active during reload.

These keys define a specific meaning for an explicit empty value:

| Key | Meaning of an explicit empty value |
|---|---|
| `server.port` | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it |
| `server.baseurl` | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
| `db.driver` | `sqlite`, `libsql` (`turso` alias), PostgreSQL (`postgres`, `pgsql`, `postgresql`), MySQL/MariaDB (`mysql`, `mariadb`), or SQL Server (`sqlserver`, `mssql`); empty keeps the SQLite default. |
| `db.url` | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.port` | Port for a remote database connection; libSQL uses the port in its URL when one is present. |
| `db.sslmode` | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; empty: TLS only when the connection string asks for it ("TLS") |
| `log.level` | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.custom` | Format string of the ACCESS log when `log.access.type` is `custom` (`custom` is accepted for the access log only; every other kind keeps the formats of its own row in "Log Files", and a `type: custom` set on another kind is invalid and ignored with one warning, the kind keeping its default). `log.access.custom` wins over this key. When the type is `custom` and both are empty, the access log uses its default layout, `apache`, with ONE warning; a configuration is never rejected for it ("Startup Never Fails") |
| `log.access.custom` | The access log's own format string, used when `log.access.type` is `custom`; it wins over `log.custom`; an empty value falls back to `log.custom`, and when both are empty the access log uses `apache` with ONE warning |
| `log.audit.compress` | `true` or `false` for the audit log; empty follows `log.compress` (only useful when `log.audit.keep` is not `none`) |
| `log.syslog.address` | Syslog target: `host`, `host:port` (an IPv6 literal in brackets, `[::1]:514`) or an absolute Unix socket path; a missing port takes the default of `log.syslog.transport` (UDP and TCP 514, TLS 6514); empty = no syslog |
| `log.audit.group` | System mode: an existing group that may read the audit log; empty = none |
| `output.color` | Color of the server's own terminal output: `auto`, or any truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `output.emoji` | Truthy or falsey forces emojis on or off; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `metrics.loki.url` | Full Loki push URL, which MUST end in `/loki/api/v1/push` ("Loki sink"); empty = no Loki forwarding |
| `ssl.key` | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.letsencrypt.email` | ACME account e-mail; empty uses `contact.admin.email` |
| `web.cors` | `*` (default: origin resolution continues), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.ui.accent` | Brand color `#RRGGBB`; empty = built-in |
| `web.security.policy` | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
| `security.encryption_key` | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `url_detection.min_samples` | Trusted-proxy requests before a learned host counts (an integer from 1 to 1000; an invalid value is handled like every invalid configuration value, "Unset, empty and invalid values") |
| `url_detection.sample_window` | Time window for pattern analysis (a duration from `1m` to `24h`; an invalid value is handled like every invalid configuration value, "Unset, empty and invalid values") |
| `notify.email.smtp_host` | SMTP host; empty autodetects a local server |
| `notify.email.from_name` | Sender name; empty = the application title |
| `notify.email.from_email` | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | Reply-To address of outgoing e-mail; empty = none |
| `contact.admin.email` | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.general.email` | General contact e-mail; empty means there is no PUBLIC general address (`{api_contact}` is omitted and the privacy page's DPO fallback shows no address) while delivery to the `general` recipient still goes to `contact.admin.email` ("Resolution Order Per Role") |
| `update.cli_min_version` | Lowest CLI version the server accepts; empty = no minimum |
| `tor.contact_email` | E-mail shown on Tor responses; empty = none |
| `tor.binary` | Path to Tor binary (auto-detected if empty) Leave empty for auto-detection (recommended) |
| `i2p.binary` | Path of `i2pd`; empty = detect |
| `privacy.retention.period` | How long user data is kept (shown on the privacy page; empty = the translated built-in text) |
| `branding.content.{name}.body` | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |

A malformed `server.token` does not stop startup: operator authentication fails closed and health reports `server_token_invalid`. An unreadable or unparseable `server.yml` layer is skipped, and unreadable or unparseable `secrets.yml` leaves its secrets unavailable and health degraded; neither silently replaces the file. A private file with group or other access that the process cannot remove stops startup; see the file-permission rules below.

## Where changes are saved

A CLI command, first-run setup, generated value, or rotation writes to the file that supplies the effective setting. If only a built-in default supplies a non-secret setting, it is written to `server.yml`. Credentials are written to `secrets.yml`. A server configuration update changes only the requested key and preserves unrelated settings and comments. Credential updates atomically write `secrets.yml` with mode `0600`. Atomic updates and migrations resolve top-level `server.yml` and `secrets.yml` symlinks and write beside their targets; staged encryption-key rotation and backup restore preserve the original links. A symlinked drop-in remains read-only and is never rewritten. If the supplying file is read-only, the change is refused; the server does not write the value elsewhere. A renamed legacy key is renamed in its original file. The only setting moved between files is a credential found outside `secrets.yml`, which is backed up before migration.

At startup, configuration files are secured to mode `0600` and `server.d/` to `0700`. An already-private read-only file is used with one warning. An unsecurable group/world-readable `server.yml` or `secrets.yml` stops startup; an unsafe drop-in is ignored. During reload, an unsafe file is rejected and the last good configuration remains active.

## Environment variables

Every-start variables override files and are never written to configuration. Init-only variables seed files on the first run and are ignored at later starts. Explicit `${NAME}` and `${NAME:-default}` references in configuration strings are resolved on every load.


**Which variables are read when.** An environment variable is read at EVERY start only when it locates the app's files, binds its listener, names the host, selects the run mode or shapes terminal output: values a service definition or a container sets per deployment, which must win over the files and must never be stored. Every other variable is INIT-ONLY: it is read once, on the first run, to seed `server.yml` (a credential goes to `secrets.yml`), and is ignored afterwards; a later change of an init-only variable has no effect, and the setting is changed in the files instead ("Configuration Files"). An every-start variable is never written to any file, overrides every file, and appears in `--maintenance config show` with the variable named as its source (a variable that has no configuration key, such as `DATABASE_DIR`, is listed there in its own `environment` group with its name, effective value and source `environment`), except `PID_FILE` and `DEBUG`: the PID file path is an operational path with no configuration key (`server.pid` only turns the PID file on or off) and the debug flag is a per-run opt-in that deliberately has no `server.yml` key ("Debug Flag"), so neither is stored and `--maintenance config show` does not list them. No other variable is read (there is no generic `{PROJECT_NAME}_*` override, and the client binaries follow the same rule with their own closed lists), with one explicit exception: a variable that the operator names in a `${NAME}` reference inside a configuration value ("Connection Strings" → "References") is read at every configuration load. That is the operator's own indirection, so the name needs no declaration and is never written to a file. The closed lists govern configuration overrides only: operational detection inputs are read where their own sections define them and never feed a key or appear in `--maintenance config show` as a source. They are `DISPLAY` and `WAYLAND_DISPLAY` (display and privilege detection), `container`, `KUBERNETES_SERVICE_HOST`, `INVOCATION_ID`, `RC_SVCNAME`, `SVDIR` and `S6_LOGGING` (container and service-manager detection) and, for CLI output only, `LANG` and `LC_ALL` (the system-locale step of language selection; a configured language key or flag outranks them).

### Every-Start Variables

| Variable | Description |
|----------|-------------|
| `NO_COLOR` | Disable ANSI color output when set and non-empty (see PART 8) |
| `TERM` | Terminal type; `TERM=dumb` disables ANSI color and terminal-control sequences and forces CLI mode (see PART 7); `--color=on` may enable ANSI color on a terminal only |
| `DOMAIN` | FQDN override (highest priority for hostname resolution) |
| `HOSTNAME` | Set by the operating system or the container runtime, never by the operator for this app: read only as the hostname fallback after `os.Hostname()` ("URL Variable Resolution"), never stored |
| `PORT` | Listen port, read at EVERY startup (same format as `--port`): precedence is the `--port` flag, then `PORT`, then the early config peek of `server.port`, then the context default. In a container this is the one listener override: one value that is a single port or the dual `{http},{https}` form |
| `LISTEN` | Listen address, read at EVERY startup: precedence is the `--address` flag, then `LISTEN`, then the early config peek of `server.address`, then `[::]` |
| `MODE` | `production` (default; shortcut `prod`) · `development` (shortcuts `dev`, `devel`) · `debug` (explicit opt-in only — see MODE vs DEBUG in PART 6) |
| `DEBUG` | Truthy value turns the debug flag on (`--debug` wins; precedence and the `/debug/*` endpoints are defined in PART 6 → Debug Flag). Independent of `MODE`: `MODE=debug` only defaults the flag on |
| `PID_FILE` | PID file path (`--pid`; precedence: the flag, then `PID_FILE`, then the platform default; PART 8); an operational path with no configuration key, see "Which variables are read when" |
| `TZ` | The server timezone (default `America/New_York`; PART 30 → "Time zone for formatting"); a process setting, never stored |
| `{PROJECT_NAME}_OUTPUT_COLOR` | Every binary (server, CLI client, agent) reads it at every start for its own terminal output: loaded as `output.color` (PART 8 output policy) |
| `{PROJECT_NAME}_OUTPUT_EMOJI` | Every binary (server, CLI client, agent) reads it at every start for its own terminal output: loaded as `output.emoji` (PART 8 output policy) |

**URL Variable Resolution (Reverse Proxy Preferred):**
- `{fqdn}`: Reverse Proxy Headers (trusted proxy peer only) → request `Host` (valid hostname, and in the `DOMAIN` list when `DOMAIN` is set) → `DOMAIN` → `os.Hostname()` → `$HOSTNAME` → Global IP; when nothing resolves it stays EMPTY (one startup WARN), never `localhost`
- `{proto}`: `X-Forwarded-Proto` → `X-Forwarded-Ssl` → `X-Url-Scheme` → `Front-End-Https` → TLS detection → `http`
- `{port}`: `X-Forwarded-Port` → `X-Real-Port` → Host header → Server port → Proto default
- `{baseurl}`: `X-Forwarded-Prefix` → `X-Forwarded-Path` → `X-Script-Name` → `server.baseurl` → `/`

**Note:** Loopback addresses avoided; global IPs preferred. See PART 8 (BuildURL / URL Variable Resolution) for full details.

### Directory Variables (Every Startup)

| Variable | Flag | Description |
|----------|------|-------------|
| `CONFIG_DIR` | `--config` | Configuration directory (holds `server.yml`) |
| `DATA_DIR` | `--data` | Data directory |
| `LOG_DIR` | `--log` | Log directory |
| `DATABASE_DIR` | (none) | SQLite database directory (changeable) |
| `BACKUP_DIR` | `--backup` | Backup directory (changeable) |
| `CACHE_DIR` | `--cache` | Cache directory (precedence: `--cache`, then this variable, then the platform default; PART 4) |

**Directory variables are applied on EVERY startup, never "once".** Precedence: flag, then environment variable, then the matching `{section}.dir` key (`data.dir`, `log.dir`, `cache.dir`, `backup.dir`), then the platform default (PART 4). `CONFIG_DIR` and `--config` locate `server.yml` itself, so `config.dir` can only come from them and the app never writes it to the file; a `config.dir` line an operator writes there is accepted and ignored (it is informational and never used to find the file); `DATABASE_DIR` has no key.

**`DATABASE_DIR` locates the SQLite files.** `{db_dir}` is `DATABASE_DIR` when it is set, otherwise `{data_dir}/db` natively and in a container alike (container detection is not part of the default); the default SQLite file is `{db_dir}/server.db` (and `{db_dir}/users.db` where the project has it). Every path in this specification written as `{data_dir}/db/server.db` is that default with `DATABASE_DIR` unset; the container image sets `DATABASE_DIR=/data/db/sqlite`, so the same file is `/data/db/sqlite/server.db` there. A configured `db.url` always wins over the default path.

### Command-Scoped Variables

**Read only by the command named, never by the running server and never written to any file.** They are the complete set besides the tables above, plus one internal marker, `{PROJECT_NAME}_UPDATE_ATTEMPT`, which only the self-updater sets and only the update candidate reads at its start; there is still no generic `{PROJECT_NAME}_*` override.

| Variable | Read by | Description |
|----------|---------|-------------|
| `{PROJECT_NAME}_BACKUP_PASSWORD` | `--maintenance restore` and `--maintenance backup test` | The archive password, for non-interactive use ("Restore Password Handling"); never logged |
| `{PROJECT_NAME}_BACKUP_PASSWORD_NEW` | `--maintenance restore` | The new scheduled-backup password a restore of an encrypted archive requires ("Restore Password Handling"); never logged |
| `{PROJECT_NAME}_UPDATE_ATTEMPT` | The re-executed update candidate only | INTERNAL marker, never an operator setting: set only by the elevated updater for the new binary it starts during a self-update, so that one attempt skips pending-update recovery ("Rollback After an Unhealthy Update"); any other value is ignored |

### Init-Only Variables (First Run Only)

| Variable | Seeds |
|----------|-------|
| `APPLICATION_NAME` | `branding.title` |
| `APPLICATION_TAGLINE` | `branding.tagline` |
| `DB_TYPE`, `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, `DB_TOKEN` | The separate database settings (`driver`, `host`, `port`, `name`, `username`, and the password or libSQL token, saved to `secrets.yml`) when `DATABASE_URL` is not set ("Connection Strings" → "Separate settings (`DB_*`)"). `DATABASE_DRIVER` is a deprecated alias of `DB_TYPE` |
| `DATABASE_URL` | The full database connection string, saved to `secrets.yml` when it carries a credential, otherwise to `server.yml` ("Connection Strings") |
| `CACHE_URL` | The full cache connection string (`valkey://`, `valkeys://`, `redis://`, `rediss://`, or a Unix socket as `unix://`), saved the same way |
| `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, `CACHE_PASSWORD` | The separate cache settings (`type`, `host`, `port`, `db`, `username`, and the password, saved to `secrets.yml`) when `CACHE_URL` is not set ("Connection Strings" → "Separate settings (`CACHE_*`)") |
| `I2P_ENABLED` | `i2p.enabled`, on the first run only like every variable in this table (it is not an every-start variable) |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_TLS` | `notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, `notify.email.smtp_tls` (an unset `SMTP_HOST` leaves SMTP autodetection on) |
| `SMTP_PASSWORD` | `notify.email.smtp_password`, in `secrets.yml` |
| `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL` | `notify.email.from_name`, `.from_email` |

**Init-only variables are used ONCE, on the first run and only when set, to seed `server.yml` (and `secrets.yml` for a credential), then ignored.** A first run without them writes only the generated values. The database and cache connection variables are init-only also because the saved connections belong to the installation's setup: a database changed in the files or by a CLI command must not be reverted by an environment variable at the next start.


## Upgrading

If `server.yaml` exists, startup migrates it to `server.yml`. For the older `yaml.d/` layout, startup renames it to `server.d/` when possible; when both directories exist, `server.d/` wins with one warning. Recognized legacy keys are renamed in place in their source file, with a byte-for-byte mode-`0600` `.bak` beside each changed source. Legacy credentials are the only values moved to `secrets.yml`. Unknown or malformed legacy schedule entries remain in their source and are preserved in the backup.

## Reference

The sections below list the complete server configuration catalogue, including project-specific settings, public health toggles, and supported well-known endpoints. Visitor preferences are state, not server configuration.

### Configuration key reference

The key, type, default, restart behavior, and purpose below follow the canonical AI.md catalogue. The type is shown separately from the default; grouped keys and dynamic maps are described by their catalogue row.

- A key of a PROJECT-SPECIFIC feature (a raw-service port, a limit on the project's own content) is not in these tables: the project lists it in IDEA.md `## Business logic` under a section named for the feature, with its default and meaning, and it follows the rules of this list; it is not an unknown key, and a key this specification defines is never redefined there. The key may sit inside a section the specification defines (an option of one compliance standard, for example) as long as no key of that name is defined here.
- Keys follow "Key Layout and Examples": up to four levels, short singular sections, a group for related settings, `_` only inside one setting's name.
- Secrets (`*.password`, `*.token`, `*.api_key`, `*_secret_key`, `security.encryption_key`, `ssl.letsencrypt.dns_credentials`) belong in `secrets.yml`, which uses the same key paths. The one entry of `ssl.letsencrypt.dns_credentials` that is not a secret is the key file path `DNSUPDATE_TSIG_FILE`: a path is no credential, so it stays in `server.yml` or a drop-in and never moves to `secrets.yml` ("Secrets File").
- Client keys (`cli.yml`) are defined in "Client Configuration Key Reference" (PART 32), never in these tables; the SERVER's own `cli.binary_download.*` keys (the CLI distribution) are the `cli.*` section below.
- Reload: every key is live-reloadable except the restart-required settings of "Smart Config Reload" (a listener, a directory, the database connection, and the process-level keys `server.mode` (fixed at start), `server.daemonize`, `server.pid`, `log.audit.group` and `log.audit.file`), which apply at the next start.
#### `server.*`: Server identity

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `server.port` | string | `{random}` | Yes | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it |
| `server.address` | list | `"[::]"` | Yes | Listen address; quote it, a bare `[::]` is a YAML list (default dual-stack) |
| `server.mode` | string | `production` | Yes | `production`, `development` or `debug` (explicit opt-in) |
| `server.fqdn` | string | `{hostname}` | No | Host name detected at first run, informational: `DOMAIN` fixes the public host |
| `server.api_version` | string | `v1` | No | API version prefix of `/api/{api_version}/` routes |
| `server.pid` | boolean | `true` | Yes | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | boolean | `false` | Yes | Detach from the terminal at start (a service manager is the normal way) |
| `server.baseurl` | string | `/` | No | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | string | `(generated)` | No | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
#### `config.*`: Directories

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `config.dir` | string | `{config_dir}` | Yes | Configuration directory (`--config`, then `CONFIG_DIR`, then the platform default; the file locates itself through these, so the app never writes this key to the file, and a value an operator writes here is accepted but informational and never used to find the file) |
#### `data.*`: Directories

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `data.dir` | string | `{data_dir}` | Yes | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.cve.source` | string | `"https://services.nvd.nist.gov/rest/json/cves/2.0"` | No | NVD (NIST National Vulnerability Database) |
| `data.cve.api_key` | string | `""` | No | Optional NVD API key (secret) |
| `data.trivy.enabled` | boolean | `false` | No | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.source` | string | `"ghcr.io/aquasecurity/trivy-db:2"` | No | Trivy database source (OCI layer, schema version 2) |
#### `cache.*`: Cache

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `cache.dir` | string | `{cache_dir}` | Yes | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `cache.type` | string | `memory` | No | `none`, `memory`, `valkey` or `redis` (valkey or redis for an external cache) |
| `cache.url` | string | `""` | No | Connection URL; when set it wins over host, port, password and db |
| `cache.host` | string | `localhost` | No | Individual connection settings (alternative to url) |
| `cache.port` | number | `6379` | No | Cache port |
| `cache.username` | string | `""` | No | ACL username (Redis 6+) |
| `cache.password` | string | `""` | No | Cache password (secret) |
| `cache.db` | number | `0` | No | Cache database number |
| `cache.tls` | boolean | `false` | No | TLS settings (for secure connections) |
| `cache.tls_skip_verify` | boolean | `true` | No | true = accept any certificate (self-signed); a set `cache.tls_ca` with no mode stated verifies the certificate instead ("TLS", `verify-full`) |
| `cache.tls_ca` | string | `""` | No | Private CA and client certificate |
| `cache.tls_cert` | string | `""` | No | Client certificate for TLS |
| `cache.tls_key` | string | `""` | No | Client key for TLS |
| `cache.pool_size` | number | `10` | No | Connection pool |
| `cache.min_idle` | number | `2` | No | Minimum idle connections |
| `cache.timeout` | duration/size | `5s` | No | Operation timeout |
| `cache.prefix` | string | `"{project_name}:"` | No | Key prefix to avoid collisions (use unique prefix per app) |
| `cache.ttl` | duration/size | `1h` | No | TTL of an entry a project writes without naming its own; every content type of "Cache TTL Defaults" keeps its own fixed TTL, which this key never changes |
#### `db.*`: Database

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `db.driver` | string | `sqlite` | Yes | `sqlite`, `libsql` (`turso` alias), PostgreSQL (`postgres`, `pgsql`, `postgresql`), MySQL/MariaDB (`mysql`, `mariadb`), or SQL Server (`sqlserver`, `mssql`); empty keeps the SQLite default. |
| `db.url` | string | `""` | Yes | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.token` | string | `""` | Yes | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
| `db.host` | string | `localhost` | Yes | Database host used to construct a first-run libSQL URL when no full URL is configured |
| `db.port` | string | `""` | Yes | Port used when constructing a first-run libSQL URL; otherwise specify it in `db.url` |
| `db.name` | string | `{project_name}` | Yes | Database name |
| `db.username` | string | `{project_name}` | Yes | Database user |
| `db.password` | string | `""` | Yes | Database password (secret); `${DB_PASSWORD}` ties it to the environment |
| `db.sslmode` | string | `""` | Yes | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; applies to PostgreSQL, MySQL/MariaDB and SQL Server; empty keeps the connection URL's TLS settings |
| `db.cache.path` | string | `{data_dir}/db/cache.db` | Yes | Local SQLite mirror file kept beside a remote primary database |
| `db.cache.sync_interval` | duration/size | `30s` | Yes | How often the mirror pulls changes from the remote |
| `db.cache.max_age` | duration/size | `1h` | Yes | Mirror age after which a read goes to the remote while it is reachable |
| `db.pool.max_open` | number | `25` | Yes | Max open connections |
| `db.pool.max_idle` | number | `5` | Yes | Max idle connections |
| `db.pool.max_lifetime` | duration/size | `5m` | Yes | Max connection lifetime |
| `db.pool.max_idle_time` | duration/size | `1m` | Yes | Max idle time before close |
| `db.ssl_ca` | string | `""` | Yes | Private CA file name under `{config_dir}/ssl/` (not used by `libsql`) |
| `db.ssl_cert` | string | `""` | Yes | Client certificate file name under `{config_dir}/ssl/`; requires `db.ssl_key` (not used by `libsql`) |
| `db.ssl_key` | string | `""` | Yes | Client key file name under `{config_dir}/ssl/`; requires `db.ssl_cert` (not used by `libsql`) |
#### `log.*`: Logging

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `log.dir` | string | `{log_dir}` | Yes | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `log.level` | string | `""` | No | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.access.type` | string | `apache` | No | Access log layout: `apache` (Combined), `apache_common`, `nginx`, `json`, or `custom` |
| `log.access.file` | string | `access.log` | No | Access log file name inside `log.dir` |
| `log.error.file` | string | `error.log` | No | Error log file name inside `log.dir` |
| `log.custom` | string | `""` | No | Format string of the ACCESS log when `log.access.type` is `custom` (`custom` is accepted for the access log only; every other kind keeps the formats of its own row in "Log Files", and a `type: custom` set on another kind is invalid and ignored with one warning, the kind keeping its default). `log.access.custom` wins over this key. When the type is `custom` and both are empty, the access log uses its default layout, `apache`, with ONE warning; a configuration is never rejected for it ("Startup Never Fails") |
| `log.access.custom` | string | `""` | No | The access log's own format string, used when `log.access.type` is `custom`; it wins over `log.custom`; an empty value falls back to `log.custom`, and when both are empty the access log uses `apache` with ONE warning |
| `log.rotate` | string | `weekly,50MB` | No | Rotation policy for every log: any combination the "Rotation Options" table lists (`never`, `daily`, `weekly`, `monthly`, `yearly`, a size alone such as `50MB` or `1GB`, or a time and a size joined by a comma, whichever comes first) |
| `log.keep` | string | `none` | No | Rotated files kept: `none` deletes each file right after rotation, `N` keeps N files, `Nd`, `Nw` and `Nm` keep files for N days, weeks or months, `forever` never deletes ("Retention Options") |
| `log.compress` | boolean | `false` | No | Compress rotated files of every log kind with gzip (only useful when `log.keep` is not `none`); `log.audit.compress` is the only per-kind override (when it is `true` or `false` it wins for the audit log; the other kinds always follow `log.compress`) |
| `log.access.rotate` | string | `monthly` | No | Rotation policy of the access log, overriding `log.rotate` |
| `log.server.type` | string | `text` | No | Server log format |
| `log.error.type` | string | `text` | No | Error log format |
| `log.audit.enabled` | boolean | `true` | No | Write the audit log |
| `log.audit.type` | string | `json` | No | Audit log format |
| `log.audit.rotate` | string | `daily` | No | Rotation policy of the audit log |
| `log.audit.compress` | string | `""` | No | `true` or `false` for the audit log; empty follows `log.compress` (only useful when `log.audit.keep` is not `none`) |
| `log.security.type` | string | `fail2ban` | No | Security log format |
| `log.debug.enabled` | boolean | `false` | No | Debug log has an enabled flag since it's for troubleshooting only |
| `log.debug.type` | string | `text` | No | Debug log format |
| `log.protocol.tor.daemon.file` | basename | `tor.log` | No | Tor daemon protocol log inside `log.dir`; the stream uses shared rotation and retention |
| `log.protocol.tor.daemon.type` | `text` | `text` | No | Tor daemon log format |
| `log.protocol.tor.access.file` | basename | `tor-access.log` | No | Tor hidden-service request outcomes, distinct from ordinary HTTP access logs |
| `log.protocol.tor.access.type` | `text` | `text` | No | Tor hidden-service access record format |
| `log.protocol.tor.error.file` | basename | `tor-error.log` | No | Failed Tor hidden-service requests |
| `log.protocol.tor.error.type` | `text` | `text` | No | Tor hidden-service error record format |
| `log.protocol.i2p.daemon.file` | basename | `i2pd.log` | No | i2pd daemon protocol log inside `log.dir`; the stream uses shared rotation and retention |
| `log.protocol.i2p.daemon.type` | `text` | `text` | No | i2pd daemon log format |
| `log.protocol.i2p.access.file` | basename | `i2pd-access.log` | No | I2P destination request outcomes, distinct from ordinary HTTP access logs |
| `log.protocol.i2p.access.type` | `text` | `text` | No | I2P destination access record format |
| `log.protocol.i2p.error.file` | basename | `i2pd-error.log` | No | Failed I2P destination requests |
| `log.protocol.i2p.error.type` | `text` | `text` | No | I2P destination error record format |
| `log.protocol.email.delivery.file` | basename | `mail.log` | No | SMTP connection checks and mail delivery outcomes; recipient and message contents are not written |
| `log.protocol.email.delivery.type` | `text` | `text` | No | SMTP delivery record format |
| `log.syslog.enabled` | boolean | `false` | No | requires a valid address when enabled |
| `log.syslog.forward_debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `log.syslog.address` | string | `""` | No | Syslog target: `host`, `host:port` (an IPv6 literal in brackets, `[::1]:514`) or an absolute Unix socket path; a missing port takes the default of `log.syslog.transport` (UDP and TCP 514, TLS 6514); empty = no syslog |
| `log.syslog.transport` | string | `udp` | No | `udp`, `tcp` or `tls` |
| `log.syslog.app_name` | string | `"{project_name}"` | No | Syslog APP-NAME |
| `log.syslog.facility` | string | `user` | No | Syslog facility |
| `log.syslog.tls_verify_peer` | boolean | `true` | No | Verify the syslog server certificate (TLS only) |
| `log.syslog.tls_ca_file` | string | `""` | No | CA bundle for the syslog server |
| `log.syslog.tls_client_cert_file` | string | `""` | No | Client certificate for mutual TLS to syslog |
| `log.syslog.tls_client_key_file` | string | `""` | No | Client key for mutual TLS to syslog |
| `log.audit.file` | string | `audit.log` | Yes | Audit log file name inside `log.dir`: 1–64 characters of `[A-Za-z0-9._-]`; a name that ends in `.anchor` or equals another log file of the server (`server.log`, `access.log`, `error.log`, `security.log`, `debug.log`) is invalid, because the anchor `{stem}.anchor` or the other stream would share the file |
| `log.audit.keep` | string | `none` | No | none, N, Nd, Nw, Nm, or `forever` (never deleted) ("Audit Log Retention") |
| `log.audit.group` | string | `""` | Yes | System mode: an existing group that may read the audit log; empty = none |
| `log.audit.include_user_agent` | boolean | `true` | No | Add `actor.user_agent` to audit entries that come from a request ("Audit Log Format") |
#### `output.*`: Terminal output

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `output.color` | string | `auto` | No | Color of the server's own terminal output: `auto`, or any truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `output.emoji` | string | unset | No | Truthy or falsey forces emojis on or off; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` overrides it (PART 8) |
#### `metrics.*`: Metrics and Loki

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `metrics.loki.url` | string | `""` | No | Full Loki push URL ending in `/loki/api/v1/push`; HTTPS is recommended, and HTTP is accepted only for loopback or private-network hosts |
| `metrics.loki.token.push` | string | `""` | No | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metrics.loki.token.pull` | string | `""` | No | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metrics.loki.enabled` | boolean | `false` | No | Forward logs to Loki; requires a valid `metrics.loki.url` |
| `metrics.loki.debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `metrics.loki.tenant` | string | `""` | No | Loki tenant ID (`X-Scope-OrgID`) |
| `metrics.loki.username` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.password` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.environment` | string | `""` | No | Value of the `environment` label |
| `metrics.enabled` | boolean | `true` | No | Serve the metrics endpoint |
| `metrics.root.enabled` | boolean | `true` | No | Also serve metrics at the root path |
| `metrics.allow_unauthenticated` | boolean | `false` | No | Skip metrics token checks, for firewalled internal networks only |
| `metrics.prometheus.token` | string | `""` | No | Per-service bearer tokens - generated into secrets.yml when unset |
| `metrics.grafana.token` | string | `""` | No | Bearer token for Grafana scrapes (secret) |
| `metrics.include_system` | boolean | `true` | No | Include system metrics (CPU, memory, disk) |
| `metrics.include_runtime` | boolean | `true` | No | Include runtime metrics |
| `metrics.duration_buckets` | list | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | No | Histogram buckets for request duration (seconds) |
| `metrics.size_buckets` | list | `[100, 1000, 10000, 100000, 1000000, 10000000]` | No | Histogram buckets for request size (bytes) |
#### `ssl.*`: TLS

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `ssl.enabled` | boolean | `false` | Yes | Serve HTTPS directly (false: plain HTTP behind a reverse proxy) |
| `ssl.letsencrypt.enabled` | boolean | `false` | No | Obtain and renew certificates from Let's Encrypt |
| `ssl.cert` | string | `""` | Yes | Manual certificate path (PEM, full chain; user managed, no auto-renewal); when set and loadable the pair is used INSTEAD of auto-detection |
| `ssl.key` | string | `""` | Yes | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.min_version` | string | `"TLS1.2"` | Yes | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | string | `""` | No | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | string | `http-01` | No | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | boolean | `false` | No | Use staging server for testing |
| `ssl.letsencrypt.domains` | list | `[]` | No | Certificate domains |
| `ssl.letsencrypt.dns_provider` | string | `""` | No | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns_credentials` | map | `{}` | No | ONE flat map of the provider's lego environment variable names to string values (secrets, kept in `secrets.yml`; the one exception is the key file path `DNSUPDATE_TSIG_FILE`, which stays in `server.yml` or a drop-in), for example `DNSUPDATE_TSIG_KEY: "acme"` |
#### `limit.*`: Limits

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `limit.read.requests` | number | `120` | No | per minute per IP (per token when authenticated) |
| `limit.read.window` | number | `60` | No | Window in seconds of the `read` class |
| `limit.write.requests` | number | `10` | No | per minute per IP (per token when authenticated) |
| `limit.write.window` | number | `60` | No | Window in seconds of the `write` class |
| `limit.health.requests` | number | `120` | No | per minute per IP (per token when authenticated) (health/status endpoints) |
| `limit.health.window` | number | `60` | No | Window in seconds of the `health` class |
| `limit.strict.requests` | number | `10` | No | Token issue, reveal, rotate and revoke: requests per window |
| `limit.strict.window` | number | `900` | No | Window in seconds of the `strict` class |
| `limit.auth_failures.requests` | number | `5` | No | Failed authentications per IP before lockout |
| `limit.auth_failures.window` | number | `900` | No | Window in seconds of the `auth_failures` class |
| `limit.auth_failures.prefix_requests` | number | `20` | No | Failed comparisons against one token prefix, all IPs together |
| `limit.auth_failures.global_requests` | number | `1000` | No | failed attempts server-wide |
| `limit.global_burst` | number | `240` | No | per minute per IP (per token when authenticated) (absolute ceiling across all endpoint types) |
| `limit.max_body_size` | duration/size | `10MB` | No | Largest accepted request body |
| `limit.max_active_requests` | string | `CPU-scaled` | No | Optional override; omitted, it is `max(32, min(4096, logical CPUs × 64))` |
| `limit.read_timeout` | duration/size | `30s` | No | HTTP read timeout |
| `limit.write_timeout` | duration/size | `30s` | No | HTTP write timeout |
| `limit.idle_timeout` | duration/size | `120s` | No | HTTP keep-alive idle timeout |
#### `compression.*`: Compression

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `compression.enabled` | boolean | `true` | No | Compress responses (gzip, brotli) when the client accepts it |
| `compression.level` | number | `5` | No | Compression level 1-9 |
| `compression.types` | list | `[text/html, text/css, text/javascript, application/json, application/xml]` | No | MIME types to compress |
#### `web.*`: Web

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `web.cors` | string | `"*"` | No | `*` (default: origin resolution continues), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.hsts.enabled` | boolean | `true` | No | Send the `Strict-Transport-Security` header |
| `web.hsts.max_age_seconds` | number | `63072000` | No | HSTS lifetime in seconds (2 years, preload-list eligible) |
| `web.hsts.include_subdomains` | boolean | `true` | No | Add `includeSubDomains` to the HSTS header |
| `web.hsts.preload` | boolean | `true` | No | Add `preload` to the HSTS header |
| `web.reports.rate_limit_per_minute` | number | `60` | No | Public reports endpoints: refill rate per IP |
| `web.reports.rate_limit_per_ip_burst` | number | `10` | No | Token-bucket capacity per IP |
| `web.headers.coop` | string | `"unsafe-none"` | No | Modern / privacy / cross-origin headers — see subsections below |
| `web.headers.coep` | string | `"unsafe-none"` | No | Cross-Origin-Embedder-Policy |
| `web.headers.corp` | string | `"cross-origin"` | No | Cross-Origin-Resource-Policy |
| `web.headers.origin_agent_cluster` | boolean | `true` | No | Send the `Origin-Agent-Cluster` header |
| `web.headers.cross_domain_policies` | string | `"none"` | No | X-Permitted-Cross-Domain-Policies |
| `web.headers.dns_prefetch_control` | string | `""` | No | "" = omit (browser default) |
| `web.headers.honor_sec_gpc` | boolean | `true` | No | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | boolean | `false` | No | DNT is dead in modern browsers — off by default |
| `web.headers.sec_fetch_validation` | boolean | `true` | No | Reject cross-site state-changing requests on frontend routes only (a CSRF defense layer) |
| `web.headers.server_timing_in_debug_only` | boolean | `true` | No | `true`: Server-Timing is emitted in debug mode only; `false`: it is never emitted, not even in debug mode. The production prohibition is absolute and no value of this key lifts it ("Server-Timing (Debug Mode Only)") |
| `web.headers.clear_site_data_on_consent_withdrawal` | boolean | `true` | No | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | boolean | `false` | No | `true`: token-revocation responses also send `executionContexts`, which reloads open SPA tabs (Forget, which revokes nothing, never does) |
| `web.headers.nel_enabled` | boolean | `true` | No | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | number | `2592000` | No | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | boolean | `true` | No | NEL covers subdomains |
| `web.headers.nel_sample_rate` | number | `1.0` | No | 0.0..1.0 — sample failures to control volume |
| `web.csp.enabled` | boolean | `true` | No | Send the `Content-Security-Policy` header |
| `web.csp.mode` | string | `enforce` | No | enforce \| report-only |
| `web.csp.reports_enabled` | boolean | `true` | No | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | number | `1.0` | No | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | string | `- / - /api` | No | `robots.txt` Allow lines |
| `web.robots.deny` | string | `- /server/{admin_path}` | No | `robots.txt` Disallow lines |
| `web.security.report_url` | string | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | No | Primary contact — GitHub private vulnerability reporting |
| `web.security.keyservers` | string | `- keys.openpgp.org` | No | PGP keyservers the security key is published to |
| `web.security.expires` | string | `"{1year}"` | No | Auto-calculated 1 year from generation |
| `web.llms.include_endpoints` | boolean | `true` | No | Auto-generate endpoint list from routes |
| `web.llms.include_schemas` | boolean | `false` | No | Include request/response schemas (verbose) |
| `web.llms.custom_sections` | list | `[]` | No | Up to 10 `{title, content}` Markdown sections appended in order; titles are 1–80 characters and content is at most 4096 characters. HTML is escaped and links are limited to HTTPS or relative paths. Invalid entries are skipped with one warning. |
| `web.ui.theme` | string | `dark` | No | Default theme for visitors without a theme cookie |
| `web.ui.accent` | string | `""` | No | Brand color `#RRGGBB`; empty = built-in |
| `web.announcements.enabled` | boolean | `true` | No | Show announcement banners |
| `web.announcements.messages` | list | `[]` | No | List of announcement messages |
| `web.csrf.enabled` | boolean | `true` | No | CSRF protection; disable only for an API-only deployment with no browser forms |
| `web.csrf.secure` | string | `auto` | No | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.csrf.exempt_paths` | list | `[]` | No | Frontend paths exempt from CSRF (globs); `/api/**` never needs one |
| `web.headers.clear_site_data_on_token_revocation` | boolean | `true` | No | Send `Clear-Site-Data` when a token is revoked |
| `web.security.policy` | string | `""` | No | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
#### `security.*`: Security

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `security.encryption_key` | string | `""` | No | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `security.encryption_key_version` | number | `1` | No | Version of the at-rest key, raised by each rotation; kept in `secrets.yml` next to the key (not a secret itself) |
| `security.blocklists.enabled` | boolean | `true` | No | Master enable/disable for all blocklist enforcement |
| `security.blocklists.extra_sources` | list | `[]` | No | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | list | `[]` | No | A YAML list of IPs and CIDR ranges that bypass blocklists and country blocking. Each entry is an object with a required `cidr` (an IP or a CIDR) and an optional `description`, as in "Allowlist" of PART 12; a bare string entry is accepted as the `cidr` of an entry with no description. An entry whose `cidr` does not parse is invalid and skipped with one warning. The entries of the configuration example are illustrative, never defaults |
| `security.reports.retention_days` | number | `365` | No | Days closed security reports are kept |
| `security.blocked_ips` | list | `[]` | No | IPs and CIDR ranges blocked at start (list) |
#### `import.*`: Archive import

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `import.max_archive_size` | string | `1G` | No | Largest archive accepted by a user-facing import (only when IDEA.md declares one) |
| `import.max_expanded_size` | string | `4G` | No | Largest total expanded size of an import |
| `import.max_files` | number | `10000` | No | Most files in an import archive |
| `import.max_file_size` | duration/size | `512M` | No | Largest single extracted file |
| `import.max_ratio` | number | `100` | No | Largest expanded-to-compressed ratio (100 = 100:1) |
#### `restore.*`: Restore

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `restore.max_archive_size` | duration/size | `20GB` | No | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | duration/size | `50GB` | No | Largest total size of the expanded base plus incremental |
| `restore.max_files` | number | `1000000` | No | Most entries in the expansion |
| `restore.max_path_length` | number | `4096` | No | Longest entry path in bytes |
#### `proxy.*`: Proxy

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `proxy.trusted` | list | `[]` | No | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | string | `auto` | No | Header that carries the client IP |
#### `url_detection.*`: URL detection

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `url_detection.learning` | boolean | `true` | No | Enable smart domain learning |
| `url_detection.min_samples` | number | `3` | No | Trusted-proxy requests before a learned host counts (an integer from 1 to 1000; an invalid value is handled like every invalid configuration value, "Unset, empty and invalid values") |
| `url_detection.sample_window` | duration/size | `5m` | No | Time window for pattern analysis (a duration from `1m` to `24h`; an invalid value is handled like every invalid configuration value, "Unset, empty and invalid values") |
| `url_detection.log_changes` | boolean | `true` | No | Log domain changes to application log |
| `url_detection.live_reload` | boolean | `true` | No | Allow live reload without restart |
#### `token.*`: Tokens

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `token.cookie_max_age` | string | `1y` | No | Owner cookie lifetime; sliding, refreshed on use |
| `token.idle_purge_days` | number | `0` | No | Delete owners with no resources after this many idle days; 0 = never |
| `token.max_linked` | number | `25` | No | Most active linked tokens per owner |
#### `notify.*`: Notifications

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `notify.email.smtp_host` | string | `""` | No | SMTP host; empty autodetects a local server |
| `notify.email.smtp_port` | number | `587` | No | SMTP port |
| `notify.email.smtp_username` | string | `""` | No | SMTP user |
| `notify.email.smtp_password` | string | `""` | No | SMTP password (secret) |
| `notify.email.smtp_tls` | string | `auto` | No | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from_name` | string | `""` | No | Sender name; empty = the application title |
| `notify.email.from_email` | string | `""` | No | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | string | `""` | No | Reply-To address of outgoing e-mail; empty = none |
| `notify.database_error.enabled` | boolean | `true` | No | Notify on repeated database errors |
| `notify.database_error.failures` | number | `3` | No | Failures before notifying |
| `notify.database_error.repeat` | duration/size | `24h` | No | Minimum time between repeats |
| `notify.disk_low.enabled` | boolean | `true` | No | Notify when free disk space is low |
| `notify.disk_low.threshold_percent` | number | `85` | No | Used-space percent that triggers it |
| `notify.disk_low.repeat` | duration/size | `24h` | No | Minimum time between repeats |
| `notify.webui.position` | string | `top-right` | No | Toast position |
| `notify.webui.duration` | number | `3` | No | Success and info toast seconds (0 = manual) |
| `notify.webui.warning_duration` | number | `5` | No | Warning toast seconds (0 = manual) |
| `notify.email.events_startup` | boolean | `false` | No | E-mail on startup |
| `notify.email.events_shutdown` | boolean | `false` | No | E-mail on shutdown |
| `notify.email.events_backup_complete` | boolean | `false` | No | E-mail on backup complete |
| `notify.email.events_backup_failed` | boolean | `true` | No | E-mail on backup failed |
| `notify.email.events_ssl_expiring` | boolean | `true` | No | E-mail on ssl expiring |
| `notify.email.events_ssl_renewed` | boolean | `false` | No | E-mail on ssl renewed |
| `notify.email.events_ssl_renewal_failed` | boolean | `true` | No | E-mail on ssl renewal failed |
| `notify.email.events_security_alert` | boolean | `true` | No | E-mail on security alert |
| `notify.email.events_scheduler_error` | boolean | `true` | No | E-mail on scheduler error |
| `notify.email.events_update_available` | boolean | `false` | No | E-mail on update available |
| `notify.email.events_update_installed` | boolean | `true` | No | E-mail on update installed |
| `notify.email.events_update_failed` | boolean | `true` | No | E-mail on update failed |
| `notify.email.events_update_staged` | boolean | `true` | No | E-mail on update staged |
| `notify.email.events_ip_blocked` | boolean | `false` | No | E-mail on an IP block other than the abuse-detection block, which always emails (through the `security_alert` template) |
#### `contact.*`: Contacts

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `contact.admin.email` | string | `"webmaster@{fqdn}"` | No | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks_telegram` | string | `""` | No | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks_discord` | string | `""` | No | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks_slack` | string | `""` | No | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks_generic` | string | `""` | No | Generic webhook URL for admin contact messages |
| `contact.security.email` | string | `"security@{fqdn}"` | No | RFC 2142 standard role mailbox |
| `contact.security.webhooks_telegram` | string | `""` | No | Telegram webhook URL for security contact messages |
| `contact.security.webhooks_discord` | string | `""` | No | Discord webhook URL for security contact messages |
| `contact.security.webhooks_slack` | string | `""` | No | Slack webhook URL for security contact messages |
| `contact.security.webhooks_generic` | string | `""` | No | Generic webhook URL for security contact messages |
| `contact.abuse.email` | string | `""` | No | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks_telegram` | string | `""` | No | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks_discord` | string | `""` | No | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks_slack` | string | `""` | No | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks_generic` | string | `""` | No | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | string | `""` | No | Data protection officer name |
| `contact.dpo.email` | string | `""` | No | Data protection officer e-mail |
| `contact.general.email` | string | `""` | No | General contact e-mail; empty means there is no PUBLIC general address (`{api_contact}` is omitted and the privacy page's DPO fallback shows no address) while delivery to the `general` recipient still goes to `contact.admin.email` ("Resolution Order Per Role") |
| `contact.general.webhooks_telegram` | string | `""` | No | Telegram webhook URL for general contact messages |
| `contact.general.webhooks_discord` | string | `""` | No | Discord webhook URL for general contact messages |
| `contact.general.webhooks_slack` | string | `""` | No | Slack webhook URL for general contact messages |
| `contact.general.webhooks_generic` | string | `""` | No | Generic webhook URL for general contact messages |
#### `scheduler.*`: Scheduler

The first run assigns independent cryptographically random minutes from 03:00 through 05:59 to the daily blocklist, CVE, and update checks and a Sunday minute in the same range to GeoIP refresh. These values are persisted in the highest-precedence source that supplies each setting. Existing custom schedules are preserved; the former built-in fixed defaults are randomized during migration.

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `scheduler.geoip_update.enabled` | boolean | `true` | No | Run the geoip update task |
| `scheduler.geoip_update.schedule` | string | random minute on Sunday from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.geoip_update.retry_on_fail` | boolean | `true` | No | Retry the geoip update task after a failure |
| `scheduler.geoip_update.retry_delay` | duration/size | `1h` | No | Wait before the retry |
| `scheduler.blocklist_update.enabled` | boolean | `true` | No | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.retry_on_fail` | boolean | `true` | No | Retry the blocklist update task after a failure |
| `scheduler.blocklist_update.retry_delay` | duration/size | `1h` | No | Wait before the retry |
| `scheduler.cve_update.enabled` | boolean | `true` | No | Run the cve update task |
| `scheduler.cve_update.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.cve_update.retry_on_fail` | boolean | `true` | No | Retry the cve update task after a failure |
| `scheduler.cve_update.retry_delay` | duration/size | `5m` | No | Wait before the retry |
| `scheduler.log_rotation.enabled` | boolean | `true` | No | Run the log rotation task |
| `scheduler.log_rotation.schedule` | string | `"0 0 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.token_cleanup.enabled` | boolean | `true` | No | Run the token cleanup task |
| `scheduler.token_cleanup.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | boolean | `true` | No | Run the backup daily task |
| `scheduler.backup_daily.schedule` | string | `"0 2 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ssl_renewal.enabled` | boolean | `true` | No | Run the ssl renewal task |
| `scheduler.ssl_renewal.schedule` | string | `"0 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.healthcheck_self.enabled` | boolean | `true` | No | Run the healthcheck self task |
| `scheduler.healthcheck_self.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.tor_health.enabled` | boolean | `true` | No | Run the tor health task |
| `scheduler.tor_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.timezone` | string | `America/New_York` | No | Timezone of scheduled tasks |
| `scheduler.catch_up_window` | duration/size | `1h` | No | Catch-up window |
| `scheduler.{id}.timeout` | duration | Smaller of `1h` and half the interval between runs, with a `10s` minimum | No | Maximum run time for a task; an explicit positive duration overrides the default. A timed-out run is recorded as failed with `task exceeded its {timeout} deadline` |
| `scheduler.cookie_key_rotation.schedule` | string | `"20 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.cookie_key_rotation.enabled` | boolean | `true` | No | Run the mandatory cookie signing key rotation task; it cannot be disabled |
| `scheduler.update_check.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | boolean | `true` | No | Run the update check task |
| `scheduler.public_ip_refresh.schedule` | string | `"@every 12h"` | No | Cron expression or `@every {duration}` |
| `scheduler.public_ip_refresh.enabled` | boolean | `true` | No | Run the public ip refresh task |
| `scheduler.keyserver_retry.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.keyserver_retry.enabled` | boolean | `true` | No | Run the keyserver retry task |
| `scheduler.backup_hourly.schedule` | string | `"@hourly"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | boolean | `false` | No | Run the backup hourly task |
| `scheduler.database_check.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.disk_check.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.security_cleanup.enabled` | boolean | `true` | No | Run the security cleanup task |
| `scheduler.security_cleanup.schedule` | string | `"30 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ip_block_cleanup.enabled` | boolean | `true` | No | Run the ip block cleanup task |
| `scheduler.ip_block_cleanup.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.health_probe.enabled` | boolean | `true` | No | Run the health probe task |
| `scheduler.health_probe.schedule` | string | `"@every 30s"` | No | Cron expression or `@every {duration}` |
| `scheduler.i2p_health.enabled` | boolean | `true` | No | Run the i2p health task |
| `scheduler.i2p_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.disk_check.enabled` | boolean | `true` | No | Run the disk check task |
| `scheduler.database_check.enabled` | boolean | `true` | No | Run the database check task |
#### `maintenance.*`: Maintenance

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `maintenance.self_healing.retry_interval` | duration/size | `30s` | No | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | number | `0` | No | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | number | `90` | No | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | number | `7` | No | Days of logs kept by cleanup |
| `maintenance.notify.on_enter` | boolean | `true` | No | Email when maintenance mode starts (the `maintenance_entered` template, to `contact.admin.email`; needs email configured) |
| `maintenance.notify.on_exit` | boolean | `true` | No | The one switch of the `maintenance_recovered` email, sent to `contact.admin.email` when the server leaves maintenance mode (needs email configured); it gates no other notification, and the `server.maintenance_exited` audit event is written either way |
#### `backup.*`: Backup

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `backup.dir` | string | `{backup_dir}` | Yes | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.encryption.password` | string | `""` | No | Backup password (secret, kept in `secrets.yml`); when set, backups are encrypted with it |
| `backup.encryption.enabled` | boolean | `false` | No | Derived and read-only: `true` exactly when a backup password is set, so it is `false` until the operator sets one (the password is optional) |
| `backup.retention.max_backups` | number | `1` | No | Most backups kept (1-365) |
| `backup.retention.keep_weekly` | number | `0` | No | Weekly backups kept (0-52) |
| `backup.retention.keep_monthly` | number | `0` | No | Monthly backups kept (0-12) |
| `backup.retention.keep_yearly` | number | `0` | No | Yearly backups kept (0-10) |
| `backup.retention.max_total_size` | duration/size | `"10%"` | No | Hard cap on the total size of all backups |
#### `cli.*`: CLI distribution

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `cli.binary_download.dir` | string | `{data_dir}/cli` | No | Directory holding the release files the server distributes (a directory: a change needs a restart) |
| `cli.binary_download.require_auth` | boolean | `false` | No | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |
#### `update.*`: Updates

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `update.branch` | string | `stable` | No | Release channel |
| `update.auto_install` | boolean | `false` | No | Install updates the update check finds (false: notify only) |
| `update.defer_days` | number | `0` | No | Adopt a release only after it is this many days old (0-365) |
| `update.cli_min_version` | string | `""` | No | Lowest CLI version the server accepts; empty = no minimum |
#### `tor.*`: Tor

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `tor.enabled` | boolean | `true` | No | Truthy or falsy: start the hidden service when the `tor` binary exists; false never starts Tor |
| `tor.contact_email` | string | `""` | No | E-mail shown on Tor responses; empty = none |
| `tor.binary` | string | `""` | No | Path to Tor binary (auto-detected if empty) Leave empty for auto-detection (recommended) |
| `tor.expose` | boolean | `false` | No | Publish the `.onion` address in `/api/autodiscover` |
| `tor.use_network` | boolean | `false` | No | Send outbound requests through Tor |
#### `i2p.*`: I2P

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `i2p.enabled` | boolean | `false` | No | Truthy or falsy; the default is true in an application container and false elsewhere |
| `i2p.expose` | boolean | `false` | No | Publish the `.b32.i2p` address in `/api/autodiscover` |
| `i2p.binary` | string | `""` | No | Path of `i2pd`; empty = detect |
| `i2p.sam_address` | string | `""` | No | External SAM bridge `host:port`, used only when no `i2pd` binary exists |
#### `geoip.*`: GeoIP

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `geoip.deny_countries` | list | `[]` | No | Block these ISO country codes |
| `geoip.allow_countries` | list | `[]` | No | Allow only these ISO country codes (wins over deny) |
| `geoip.unknown_behavior` | string | `allow` | No | `allow` or `block` for a request whose successful lookup finds no country (`UNKNOWN`); independent of the country allowlist, so `allow` keeps those requests unrestricted even when an allowlist is set |
| `geoip.tor_behavior` | string | `allow` | No | `allow` or `block` for Tor requests: the requests classified by "Tor Request Detection" (the `Host` matches `tor.onion_address`); no exit-node list is used |
| `geoip.content_restrictions` | map | `{}` | No | Map of ISO country code to restricted content IDs |
| `geoip.presets` | map | `{}` | No | Named country lists reused in allow and deny |
#### `privacy.*`: Privacy

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `privacy.data.sold` | boolean | `false` | No | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | boolean | `true` | No | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | list | `[{condition: analytics, when: "Tracking configured (tracking.type set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | No | When data MAY be shared with third parties |
| `privacy.retention.period` | string | `""` | No | How long user data is kept (shown on the privacy page; empty = the translated built-in text) |
| `privacy.retention.export_available` | boolean | `true` | No | Can users export their data? |
| `privacy.retention.deletion_available` | boolean | `true` | No | Can users delete their account? |
| `privacy.consent.show_until_acknowledged` | boolean | `true` | No | Show the banner until the visitor acts |
| `privacy.consent.message` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | No | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_if_sold` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | No | Banner message when `privacy.data.sold` is `true` (dynamic) |
| `privacy.consent.policy_text` | string | `"Privacy Policy"` | No | Privacy policy link |
| `privacy.consent.policy_url` | string | `"/server/privacy"` | No | Privacy policy URL |
| `privacy.consent.policy_version` | number | `"1"` | No | Policy version recorded with every consent event |
| `privacy.consent.buttons_decline` | string | `"Decline"` | No | Decline button text |
| `privacy.consent.buttons_accept` | string | `"I Agree"` | No | Accept button text |
| `privacy.consent.show_preferences` | boolean | `true` | No | Show "Manage Preferences" link for granular control |
| `privacy.consent.preferences_text` | string | `"Manage Preferences"` | No | Preferences link text |
| `privacy.cookies.preferences_enabled` | boolean | `true` | No | Offer the preferences cookie category |
| `privacy.cookies.analytics_enabled` | boolean | `true` | No | Offer the analytics cookie category |
| `privacy.third_party.services` | list | `[]` | No | Third-party services declared to visitors (list) |
#### `compliance.*`: Compliance

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `compliance.gdpr` | boolean | `false` | No | All disabled by default - enable individually |
| `compliance.ccpa` | boolean | `false` | No | Declare CCPA compliance |
| `compliance.hipaa` | boolean | `false` | No | Declare HIPAA compliance |
| `compliance.soc2` | boolean | `false` | No | Declare SOC2 compliance |
| `compliance.pci_dss` | boolean | `false` | No | Declare PCI_DSS compliance |
| `compliance.iso27001` | boolean | `false` | No | Declare ISO27001 compliance |
| `compliance.fedramp` | boolean | `false` | No | Declare FEDRAMP compliance |
| `compliance.lgpd` | boolean | `false` | No | Declare LGPD compliance |
| `compliance.pipeda` | boolean | `false` | No | Declare PIPEDA compliance |
| `compliance.appi` | boolean | `false` | No | Declare APPI compliance |
| `compliance.pdpa` | boolean | `false` | No | Declare PDPA compliance |
#### `tracking.*`: Tracking

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `tracking.type` | string | `""` | No | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `tracking.id` | string | `""` | No | Tracking/Site ID (format depends on type) |
| `tracking.url` | string | `""` | No | Self-hosted analytics URL (required for matomo, piwik, owa, umami) |
#### `third_party.*`: Third-party services

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `third_party.maps.enabled` | boolean | `false` | No | The project's source sets the default |
| `third_party.maps.provider` | string | `openstreetmap` | No | openstreetmap or custom |
| `third_party.maps.tile_url` | string | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | No | Map tile URL template |
| `third_party.maps.attribution` | string | `"© OpenStreetMap contributors"` | No | Map attribution text |
| `third_party.maps.proxy` | boolean | `false` | No | `true`: the server fetches the tiles and no browser contacts the provider (required for Tor and I2P visitors) |
| `third_party.maps.geocoder_url` | string | `"https://nominatim.openstreetmap.org"` | No | Geocoder URL |
#### `branding.*`: Branding

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `branding.title` | string | `{app_name}` | No | The application name shown everywhere (brand, page titles, About, email `{app_name}`): the IDEA.md project variable `app_name` (the display name, for example `Jokes API`; `project_name` when `app_name` is absent), never the lowercase slug unless that is the display name; setting the key overrides it |
| `branding.tagline` | string | `""` | No | Short slogan: one string, or a map of language tag to string |
| `branding.description` | string | `""` | No | Longer description for page metadata (meta and OpenGraph description, manifest, `llms.txt`, health); it never replaces the visible About content, which comes from IDEA.md |
| `branding.favicon` | string | `""` | No | https URL, data |
| `branding.logo` | string | `""` | No | https URL, data |
| `branding.content.{name}.format` | string | `md` | No | `md` (default), `html` or `txt`; `header` and `footer` are `html` only. `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | string | (empty) | No | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |

On `.onion` and `.b32.i2p` pages, absolute clearnet links in operator content render as plain text. Relative links and links to the matching overlay network stay clickable.

#### `seo.*`: SEO

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `seo.keywords` | list | `[]` | No | Meta keywords (list) |
| `seo.author` | string | `""` | No | Author/organization name |
| `seo.og_image` | string | `""` | No | OpenGraph image URL for social sharing |
| `seo.twitter_handle` | string | `""` | No | Twitter @handle for cards |
| `seo.title_separator` | string | `" - "` | No | Separator between the title and the tagline in <title> |
| `seo.meta_tags` | map | `{}` | No | Extra <meta name="..." content="..."> tags |
| `seo.canonical` | string | `""` | No | Absolute https URL that replaces the request origin in canonical and og:url links |
| `seo.noindex` | boolean | `false` | No | true = every page is marked noindex,nofollow (a private instance) |
| `seo.opengraph.enabled` | boolean | `true` | No | false = no og:* tags |
| `seo.opengraph.type` | string | `website` | No | og:type |
| `seo.opengraph.site_name` | string | `""` | No | og:site_name |
| `seo.twitter.enabled` | boolean | `true` | No | false = no twitter:* tags |
| `seo.twitter.card` | string | `summary_large_image` | No | summary or summary_large_image |
| `seo.twitter.creator` | string | `""` | No | @handle of the content creator |
| `seo.verification.google` | string | `""` | No | Google Search Console verification code |
| `seo.verification.bing` | string | `""` | No | Bing Webmaster Tools |
| `seo.verification.yandex` | string | `""` | No | Yandex Webmaster |
| `seo.verification.baidu` | string | `""` | No | Baidu Webmaster |
| `seo.verification.pinterest` | string | `""` | No | Pinterest verification |
| `seo.verification.facebook` | string | `""` | No | Facebook domain verification |
| `seo.verification.custom` | list | `[]` | No | Custom meta tags (see below) |
| `seo.sitemap.max_urls` | number | `50000` | No | Sitemap protocol limit |
| `seo.sitemap.include_images` | boolean | `false` | No | Add <image:image> entries for each page's images (see "Sitemap images") |
| `seo.feed.max_items` | number | `50` | No | Entries per feed |
| `seo.feed.title` | string | `""` | No | Channel/feed title |
#### `page.*`: Pages

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `page.contact.enabled` | boolean | `true` | No | Enable the report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha` | string | `simple` | No | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha_site_key` | string | `""` | No | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha_secret_key` | string | `""` | No | Captcha secret (secret) |
| `page.contact.success_message` | string | `"Thank you for your message. We'll respond soon."` | No | Success message after form submission |
| `page.help.content` | string | `""` | No | Help page content (markdown supported) Project-specific - must be defined per application |
| `page.help.mcp` | string | `""` | No | MCP help section (#project), appended after the base MCP help sections |
#### `i18n.*`: Languages

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `i18n.default_language` | string | `en` | No | Language used when the visitor has no preference |
| `i18n.available_languages` | list | `[en, es, fr, de, it, ar]` | No | Languages offered in the language picker (enabled languages); the shown default is the required minimum, and every extra locale the project embeds and registers is added to it |
#### `debug.*`: Debug

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `debug.pprof` | boolean | `true` | No | Serve pprof under `/debug/pprof/` in debug mode |
| `debug.log_queries` | boolean | `true` | No | Log SQL queries in debug mode |
| `debug.log_cache` | boolean | `true` | No | Log cache operations in debug mode |
| `debug.log_bodies` | boolean | `false` | No | Log request and response bodies in debug mode |
| `debug.max_body_log_size` | duration/size | `10KB` | No | Largest body logged |
| `debug.block_profile_rate` | number | `1` | No | Block profile rate (0 = off) |
| `debug.mutex_profile_fraction` | number | `1` | No | Mutex profile fraction (0 = off) |
| `debug.runtime_endpoints` | boolean | `true` | No | Serve runtime endpoints in debug mode |
#### `healthz.*`: Health

| Key | Type | Default | Restart | Purpose |
|---|---|---|---|---|
| `healthz.root.enabled` | boolean | `false` | No | Also mount `/healthz` on the same handler as `/server/healthz` |

### TLS and Let's Encrypt

TLS listener settings (`enabled`, `cert`, `key`, and `min_version`) require a restart when changed. The TLS minimum defaults to TLS 1.2 and accepts TLS 1.3 as the other supported value. When explicit certificate paths are empty, the server selects a matching certificate from `/etc/letsencrypt/live/domain/`, `/etc/letsencrypt/live/{fqdn}/`, `{config_dir}/ssl/letsencrypt/{fqdn}/`, then `{config_dir}/ssl/local/{fqdn}/`. A certificate matches when its Subject Alternative Name or Common Name covers the configured hostname. System and local certificates remain operator-managed; only app-managed Let's Encrypt certificates renew automatically, when 30 days or fewer remain.

Let's Encrypt settings are read when the ACME client issues or renews a certificate and apply without restarting the TLS listener. An empty `ssl.letsencrypt.domains` uses the statically resolved FQDN followed by every comma-separated `DOMAIN` value; a configured list replaces that set and its first name is primary. HTTP-01 requires the existing HTTP listener to be reachable on port 80, and TLS-ALPN-01 requires the existing HTTPS listener on port 443; the app never opens a separate challenge socket. Use `server.port: "80,443"` or an appropriately forwarding reverse proxy, or select DNS-01 when those listener requirements do not fit. DNS-01 accepts any lego provider. Put its flat provider credential map under `ssl.letsencrypt.dns_credentials`; the application encrypts values into `secrets.yml` and never logs or returns them. Provider field names and requirements come from [lego's DNS provider documentation](https://go-acme.github.io/lego/dns/).

TLS startup failures degrade for the current run without downgrading an HTTPS port to plaintext. A single port 443 is HTTPS-only, and `ssl.enabled: true` selects TLS for a single configured listener. In dual-port mode the second listener is HTTPS regardless of `ssl.enabled`; the first is HTTP and redirects to HTTPS when that listener is available. Set `server.port` to `0,443` or `none:443` for HTTPS-only when 443 is the HTTPS port; a falsey first value is valid only as the HTTP half of a dual-port value, and a single `0` remains invalid. Comma and colon are equivalent pair separators. If TLS cannot be configured or no valid certificate is found while ACME is disabled, the HTTPS listener is not started and one ERROR names the certificate paths checked. Any separate usable HTTP listener remains available; if no listener can serve, startup reports the failure. If DNS provider validation fails, ACME issuance is disabled for the run while a usable existing certificate can still serve HTTPS. A missing listener for the selected ACME challenge disables ACME for the run; it does not stop other usable listeners or rewrite the saved configuration.

The server merges built-in defaults, `server.yml`, regular `server.d/*.yml` and `server.d/*.yaml` files in byte-wise filename order, then `secrets.yml`. Settings may be kept in any source file; filenames such as `branding.yml`, `web.yml`, and `security.yml` are operator choices, not reserved application areas. Legacy keys are renamed in the file where they are found, and each changed file receives its own `.bak` backup. At debug level, startup logs each overridden dotted key with the winning file name; values are never included. GeoIP is always active. Its data sources, database categories, storage location (`{data_dir}/security/geoip`), and weekly update schedule are fixed by the application; country lists, operator-authored presets, and content restrictions are configurable. Disabling `scheduler.geoip_update` stops refreshes only and leaves existing databases in use. Legacy `server.geoip.enabled` values are removed during configuration migration. `geoip.content_restrictions` maps a country or `UNKNOWN`/`TOR` selector to denied IDs; ZIP records use `zipcode:NNNNN`. Restrictions filter records from API, GraphQL, raw dataset, autocomplete, and browser search responses without modifying stored ZIP data. Private/internal clearnet addresses are not looked up or country-blocked, and no content restriction applies to them; `UNKNOWN` applies only to a public clearnet address whose successful Country lookup has no country. Missing GeoIP data fails open. Example `server.d/branding.yml`:

Unknown keys are ignored with one warning that identifies the source file, line, and key path; dynamic maps accept project-specific entries. Invalid YAML value types and keyed semantic validation failures fall back to the setting's default and identify the effective source location when available, including values in `secrets.yml`; valid sibling secrets remain active. Malformed files are ignored as described in the reload contract below. Read-only commands have no in-memory last-good configuration, so they use built-in defaults for an unparseable `server.yml`, log only its basename, and leave the file unchanged. Configuration migration writes each changed source and its backup atomically, preserving the effective merged configuration.

Legacy DNS provider aliases are compared before migration. Equal `server.ssl.dns01.provider` and `server.ssl.letsencrypt.provider` values migrate once; conflicting values remain in their original files and degrade configuration health. An existing `ssl.letsencrypt.dns_provider` wins and removes both aliases. Legacy encrypted DNS credentials are migrated by decrypting their JSON object and merging its lego environment-variable fields into the flat `dns_credentials` map. The provider remains a separate setting, and each migrated field is re-encrypted in `secrets.yml`. If decryption, validation, or collision checks fail, the legacy value remains in its original source file, that source file’s adjacent `.bak` backup is preserved, and configuration health reports `degraded` while the service continues.

The privacy page and `/api/{api_version}/server/privacy` mirror read `privacy.*`; the API reports the configured analytics provider and whether analytics is enabled. `branding.content.privacy` is sanitized and appended after the built-in privacy sections. When `privacy.data.sold` is false (the default), no CCPA form is rendered and `POST /server/ccpa` returns `404`; when true, the privacy page exposes a CSRF-protected opt-out/opt-in form. `tracking.type` accepts `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare`, or empty/`none`. The `id` and `url` fields follow the provider validation table in AI.md PART 17. The provider is disabled by default; its external tags, `/server/tracking.js`, and Simple Analytics noscript pixel are emitted only after Analytics consent. Tracking is never rendered for Tor or I2P requests. The Content Security Policy adds only the selected provider's required source hosts.

SMTP settings can be overridden by `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS`, `SMTP_FROM_NAME`, and `SMTP_FROM_EMAIL`. The SMTP password is sensitive configuration and must remain in `secrets.yml` or the environment rather than being exposed in status output or logs.

Webhook URLs may be configured under their recipient role in any configuration source; startup moves configured URLs and signing-secret siblings into `secrets.yml` with mode `0600`. The runtime restores secret-stored URLs before generating a 32-byte signing secret for each configured transport whose matching `contact.{role}.webhooks_{transport}_secret` entry is empty. Share the secret only with the receiving endpoint. The server never includes webhook URLs or signing secrets in public responses or log messages.

While running, the configuration manager checks `server.yml`, `server.d/`, `secrets.yml`, and `{data_dir}/assets/` every five seconds. A valid change reloads the merged configuration. Branding files live in `{data_dir}/assets/`; startup copies legacy files from `{config_dir}/assets/` into that directory with private permissions, verifies each copy, and removes the old directory when there are no name conflicts. A malformed file keeps its last successfully parsed contents; malformed first-time files are ignored. Changes to `server.port`, `server.address`, `server.daemonize`, the TLS listener settings (`ssl.enabled`, `cert`, `key`, and `min_version`), or database settings are reported as requiring a restart. `ssl.letsencrypt.*` changes apply to the next certificate issuance or renewal without restarting; changes to the renewal schedule, scheduler timezone, or catch-up window also update the live renewal task. Scheduler tasks whose cron schedule or timezone-dependent callbacks change are rebuilt on configuration reload; timezone changes recompute the next cron occurrence for the active health-probe, self-health, IP-block-cleanup, Tor-health, and I2P-health tasks instead of retaining a timestamp calculated in the old zone. `log_rotation` remains on UTC. Tor settings reload by restarting only the child process. Check `/server/healthz` or run `zipcodes --status` to see pending restart state and the affected settings.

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

Header and footer content accepts sanitized HTML. The configured header fragment is appended as the final child of `<header>`, after the built-in header actions. The about, privacy, and terms entries accept `html`, `md`, or `txt`; each body may be a single string or a language map with a `default` fallback. Headings in every branding body are shifted down two levels (`#`/`<h1>` becomes `<h3>`, `<h2>` becomes `<h4>`, capped at `<h6>`), so operator content cannot add another page-level `<h1>`. `CONFIG_DIR` and `DATA_DIR` select the respective directories; `LOG_DIR` overrides `log.dir`, whose precedence is `--log`/`--logs`, `LOG_DIR`, `log.dir` in the merged startup configuration, then the platform default; `DATABASE_DIR` selects the SQLite database directory, `CACHE_DIR` selects the cache directory, and `BACKUP_DIR` selects the backup directory. The runtime log and cache directories are required app paths: an unresolved link, wrong path type, or failure to create either directory stops startup with a path-specific error. Only the backup directory uses the documented startup fallback. `PORT` and `LISTEN` override the listener port and address. `PID_FILE` selects the PID file path unless `--pid` is provided; `server.pid: false` disables PID checks and writes, and container and Windows runs skip PID files. `MODE` and `DEBUG` follow the precedence described above. `I2P_ENABLED` seeds `i2p.enabled` on the first run only; later starts use the saved configuration. `ZIPCODES_OUTPUT_COLOR` and `ZIPCODES_OUTPUT_EMOJI` override their `output.color` and `output.emoji` settings only when `NO_COLOR` is unset or empty and output policy permits them. `DOMAIN` supplies the public hostname for absolute URL resolution. If the request host is not trusted, resolution proceeds through `DOMAIN`, `os.Hostname()`, `$HOSTNAME`, the first public IPv6 address, and then the first public IPv4 address. `server.fqdn` is reference-only and is never used to guess a URL host; if no host resolves, absolute URLs remain empty rather than using `localhost`. On first run only, `APPLICATION_NAME` and `APPLICATION_TAGLINE` seed `server.yml`; `DATABASE_URL` or separate `DB_TYPE`, `DB_HOST`, and `DB_TOKEN` seed the database connection, with `DATABASE_DRIVER` as a deprecated `DB_TYPE` alias. `DATABASE_URL` wins and warns once when separate database variables are also set. libSQL's `DB_TOKEN` is saved as `db.token` in `secrets.yml`; `DB_PASSWORD`, `DB_PORT`, `DB_NAME`, and `DB_USER` are ignored with one warning because the supported drivers do not use them. `CACHE_URL` or separate `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, and `CACHE_PASSWORD` values seed the cache connection. Cache passwords are stored in `secrets.yml`; saved settings take precedence on later starts. Command-line flags also accept configuration, data, log, address, and port values. On Linux, root defaults are `/etc/apimgr/zipcodes`, `/var/lib/apimgr/zipcodes`, and `/var/log/apimgr/zipcodes`; a non-root process uses XDG paths. macOS and Windows use their standard application support/data directories. Containers set `CONFIG_DIR=/config/zipcodes`, `DATA_DIR=/data/zipcodes`, `CACHE_DIR=/data/zipcodes/cache`, `LOG_DIR=/data/log/zipcodes`, `DATABASE_DIR=/data/db/sqlite`, and `BACKUP_DIR=/data/backups/zipcodes` unless an operator overrides them.

SQLite is the default. Its URL is a local path and defaults to `{data_dir}/db/server.db` on native installs and `/data/db/sqlite/server.db` in containers. `DATABASE_DIR` overrides the SQLite database directory on every start. SQLite uses separate read-only and single-writer pools, WAL, `synchronous=NORMAL`, and a 10 second busy timeout. Keep the database on local storage; network and FUSE filesystems are unsupported.

Database calls are bounded by query type: ordinary reads use 5 seconds, reads with joins use 15 seconds, report and aggregate reads use 2 minutes, and inserts/updates/deletes use 10 seconds. Bulk operations use 60 seconds and migrations use 5 minutes. A multi-statement remote transaction is bounded as one 30-second `BeginTx` through commit/rollback span; SQLite write transactions use the 10-second write deadline.

For PostgreSQL, set `db.driver: postgres` and provide a `postgres://` or `postgresql://` connection URL in `db.url` (or first-run `DATABASE_URL`). MySQL/MariaDB use `mysql://` or `mariadb://`; SQL Server accepts `sqlserver://` or `mssql://` URLs and the native semicolon-separated ADO.NET connection string. A recognized URL scheme selects its driver automatically. URL credentials are saved in `secrets.yml` and masked in errors. PostgreSQL uses the pure-Go pgx `database/sql` driver, MySQL/MariaDB use `go-sql-driver/mysql` and `DATETIME` columns for wide date ranges, and SQL Server uses `go-mssqldb`. All remote drivers use a connection pool, `srv_` table and index names, and the required local SQLite mirror and recovery journal.

For a remote libSQL/Turso database, set `db.driver: libsql` and use `libsql://host`, `https://host`, or a restricted private/loopback `http://host` URL with the separate `db.token` stored in `secrets.yml`. Configuration loading migrates legacy URL query credentials (`authToken`, `auth_token`, or `jwt`) into that token field and removes them from the saved URL; an existing separate token wins, with one warning naming the setting but never its value. Do not put tokens in URLs. libSQL URL query options such as `tls` are unsupported. A private CA must be installed in the host system trust store; `tls_ca` does not configure libSQL and is ignored with a warning. Plain `http://` is accepted only for loopback or private hosts, including hostnames that resolve exclusively to private addresses. On first run, `DATABASE_URL` seeds the full connection and selects its driver by scheme; otherwise `DB_TYPE` and `DB_HOST` can seed a separate connection, with `DB_TOKEN` stored as the libSQL token in `secrets.yml`. `DB_PASSWORD`, `DB_PORT`, `DB_NAME`, and `DB_USER` are ignored with one warning. `DATABASE_DRIVER` is a deprecated alias for `DB_TYPE`. `DATABASE_URL` wins over every separate database variable. Remote tables and indexes use the `srv_` prefix. Tokens are never included in logs or public configuration output. Remote contents are managed and backed up by the provider. Every remote primary uses a separate local SQLite mirror at `{data_dir}/db/cache.db`; it has no enable or offline-mode switch. Its sync interval defaults to 30 seconds and maximum read age to one hour. Set `path`, `sync_interval`, and `max_age` under `db.cache` to change those values. Reads use a fresh mirror first and query the remote when a mirrored table is older than `max_age`; while degraded, reads use synchronized local tables. `app_secrets` values in the mirror are stored as `enc:v1:` ciphertext using `security.encryption_key`. A classified remote connection failure retries eligible row writes in the local mirror, where SQLite triggers append row images to `mirror_journal` in the same transaction. Application-secret writes and secret rotations are refused while degraded until their encrypted write path is available. Ordered journal replay checks the base row and retains remote values on conflicts; conflict events contain table, row key, and timestamps only. When the remote returns, the server replays journal entries in sequence, each in its own remote transaction. It skips entries already applied before a crash, applies an entry only when the remote row still matches its recorded base, and keeps the remote row while recording a conflict otherwise. After the journal empties, the server replaces each mirrored table from a fresh remote snapshot, one local transaction per table. Writes during this full reconciliation receive HTTP 503 with `MAINTENANCE`, `details.reason: database_sync`, and `Retry-After: 5`. The service leaves degraded mode only after reconciliation and recovery auditing succeed, then emits the `database_recovered` notification. The derived mirror is never included in a local backup archive. An archive created with SQLite can seed an empty remote database during restore; a remote database and its mirror are not archived. The mirror is required for every remote primary. If it cannot initialize, the server enters database maintenance and retries initialization; it never runs the remote database without its local mirror.

Sensitive server credentials are stored separately in `secrets.yml` beside `server.yml`, not in `server.yml`. It contains the operator token and credentials for database, cache, DNS, encryption, mail, and observability. The SMTP password uses `notify.email.smtp_password`. Metrics credentials use `metrics.prometheus.token`, `metrics.grafana.token`, `metrics.loki.token.push`, and `metrics.loki.token.pull`. Rotating the security encryption key also re-encrypts the DNS credentials and atomically saves them with the new key. The server creates metric service tokens using the `mtr_` prefix and writes the file with owner-only permissions (`0600`); on first startup it prints the generated operator token once, but never prints metrics tokens. Protect and back up the secret file as sensitive data. Losing the encryption key prevents stored owner tokens from being revealed and prevents security-report status notices from being sent.

Backup encryption uses the operator-managed `backup.encryption.password` key in `secrets.yml`; it is never generated automatically. Without a password, backups are unencrypted and startup logs a warning. When any compliance standard is enabled, backup creation is refused until a password is configured. Encrypted archives use a cleartext `BKUP1` header authenticated as AES-GCM additional data: its fixed fields occupy 55 bytes, including a per-archive salt, three big-endian uint32 Argon2id parameters, nonce, eight lowercase hexadecimal key-ID characters, and a bounded UTF-8 incremental base filename. Readers reject parameters outside 8192–65536 KiB memory, 1–3 iterations, and 1–4 parallelism before deriving a key. Manifest `sha256` is the SHA-256 hex digest of sorted `{file sha256}  {path}` lines; each file record also stores its Unix-second `mtime`, size, and SHA-256. An incremental's `base_sha256` matches the base manifest's `sha256`. Scheduled backups use the header key ID to recognize a password change without decrypting old archives: that run writes a timestamped full and skips the incremental, while retaining the previous full and incremental pair until the next run replaces the incremental. Daily and hourly incremental slots are staged and verified before replacing their previous valid archive, and a failed full verification leaves the previous daily incremental intact. Keep old passwords to verify or restore older archives. Backups keep a stable primary directory selected from `--backup`, `BACKUP_DIR`, `backup.dir`, or the platform default. A default primary is saved in `{data_dir}/backup.state` after the first successful backup. When the primary is unavailable, the server writes to `{data_dir}/backup/`, verifies each backup, and records a `.{internal_name}-backup` marker in directories that hold backups. At startup, before each backup, and during `disk_check`, available primary storage receives fallback archives through a temporary copy, SHA-256 verification, and rename; the fallback copy is removed only after the primary copy verifies. Restore and `backup test` search both locations. Run `zipcodes --maintenance backup [filename]` for a manual backup, `zipcodes --maintenance backup test [file]` to verify one, and `zipcodes --maintenance restore [file]` for a CLI-only restore. With no filename, `backup test` checks the newest full and each present daily/hourly incremental together with its base; restore selects the newest full. Encrypted backup tests use `ZIPCODES_BACKUP_PASSWORD` when set, otherwise prompt without echo; restore also prompts without echo for encrypted archives. Restore applies the configured size limits. A nonempty restore requires root confirmation or the service account plus the operator token. `--include-ssl` and `--include-data` add those optional content groups to a manual backup.

Each backup manifest records the normalized source database driver (`sqlite`, `postgres`, `mysql`, `libsql`, or `mssql`). MySQL and MariaDB are recorded as `mysql`; SQL Server aliases are recorded as `mssql`. Older manifests without `source_driver` are treated as SQLite only when their contents include `server.db`. On restore to a remote database, every archived SQLite snapshot is integrity-checked, but only an SQLite-source archive (including a matching legacy archive) can seed an empty remote database; the snapshot is not installed as a local database file.

Every backup includes `app_secrets.json`, an export of the server-owned `app_secrets` rows, including `installation_secret` and previous-key rows. Restore replaces those rows for local databases; it imports them into a remote database only when the remote `app_secrets` rows are absent, even when other remote data already exists. Existing remote application-secret rows are never overwritten. The remote database itself is seeded from an archived SQLite snapshot only when it is empty. This file supports PGP key recovery when a remote database is not included in the archive. `security_pgp_key_metadata` is stored transactionally with security reports: SQLite backups carry the row with `server.db`, while remote restore leaves the live row in place or lets startup adopt the restored key when the row is absent. `backup test` verifies a backed-up PGP keypair against this secret snapshot without modifying live files, including for remote-database backups without a local `server.db`.

Startup cleanup removes only stale incomplete backup artifacts; retention runs after a verified backup is created. The daily backup scheduler defaults to 02:00, `security_cleanup` defaults to 03:30, and `cookie_key_rotation` defaults to 03:20 in `scheduler.timezone`; hourly incrementals are disabled by default. Security cleanup removes closed reports after `security.reports.retention_days` and never purges open reports. A scheduled backup is skipped when free space is below twice the previous full backup size or disk use is above `maintenance.cleanup.disk_threshold`. In remote mode the database provider owns remote backups; restore seeding is limited to an empty remote database.

Server configuration is operator-controlled through files and command-line options. Visitor theme and language preferences are managed by the server preferences pages and consent rules in AI.md. The CLI client has a separate per-user `cli.yml` with `server.primary`, `display.mode` (`auto` by default), and `tui.theme` (`dark` by default; `light` and `system` are also accepted). System terminal theme detection reads the background index from `COLORFGBG`, defaulting to dark when detection is unavailable. Its display mode is detected from the environment; the client does not provide a `--tui` mode flag.

Rate limiting is always active; its request and window limits are configurable, but there is no `enabled` switch. Valid bearer tokens use token-specific buckets, while unauthenticated or invalid-token requests use the client IP. Repeated failed bearer authentication locks out the IP when its weighted counter reaches the configured threshold, even if a later request uses a valid token. Sensitive token actions have a separate strict limit. IP and Tor circuit identities remain exact in rate-limit keys and metadata; token-scoped identities use HMAC-SHA-256 keys so bearer credentials are never stored. The weighted current/previous fixed-window algorithm applies to both. Each request consumes both its endpoint-class counter and the identity's global-burst counter, even when the class limit already rejects it. Abuse detection has no configuration settings and is always enabled with a fixed 10x multiplier, 60-second window, one-hour temporary IP blocks, and email alerts. Per-class thresholds normalize each configured class limit to 60 seconds and round up; the global threshold is 10 times `limit.global_burst` across endpoint classes. Rejected `429` requests count toward the IP threshold. Exceeding it always creates a persistent temporary block; Tor floods are throttled and alerted without a clearnet block. Token-scoped API-abuse detection counts rejected requests across source IPs and gives only that token a persistent 15-minute throttle keyed by its token hash; it sends a sanitized alert at most once per token per hour and does not create an IP block. Permanent blocks come from `security.blocked_ips`; `security.allowlist` takes precedence, and allowlisted IPs bypass rate limits and block enforcement. The required scheduler task releases temporary blocks on expiry and on allowlist changes. Counters use SQLite by default. Optional Valkey/Redis backends are selected with `cache.type` and either `cache.url` or host/port settings; credential-bearing URLs and passwords are stored in `secrets.yml`. External-cache snapshots flush to `server.db` every 30 seconds and on shutdown. If an external cache is unreachable, rate limits fall back to in-process weighted counters seeded from the latest database snapshot; health reports `checks.cache: error`, `features.cache.fallback: true`, and overall `degraded` status while local counters serve. The health probe continues checking the external backend while fallback is active. After connectivity returns, `checks.cache` becomes `ok`, but fallback stays active and overall health remains `degraded` until restart or a cache configuration change; the running process does not switch counters back to Redis/Valkey. `CACHE_URL` initializes the saved cache connection on first run only. The default database path is `db/server.db` beneath the data directory. `token.cookie_max_age` accepts a Go duration such as `24h` or `1y`; the latter is treated as 365 days. GeoIP is always active. Missing lookup data and private/internal addresses do not block requests. Country restrictions are empty by default and, when configured, run after per-IP rate limiting as a deny-only signal; unknown-location and Tor requests remain allowed unless their behavior is explicitly set to `deny`. They never replace authentication or authorization. Presets only reuse operator-authored lists and are not applied automatically. The `geoip_update` task controls database refresh only; disabling it leaves existing datasets in use. See [Security](security.md).

Redis and Valkey URLs enable TLS with `rediss://`, `valkeys://`, or the `tls=true` URL option; `tls=false` disables field-selected TLS. URL TLS options override matching separate settings. TLS uses certificate verification when `tls_skip_verify: false` or `tls_ca` is configured; the default TLS mode accepts self-signed certificates. Client certificate and key filenames resolve only inside `{config_dir}/ssl/`. A local Valkey or Redis-compatible service can use `unix:///run/valkey/valkey.sock?db=0`; an optional password may be supplied as `unix://:{password}@/run/valkey/valkey.sock`. Unix socket URLs accept only the optional nonnegative `db` query value and do not support TLS.

On first run, `CACHE_HOST=unix:///run/valkey/valkey.sock` stores the socket path in `cache.host`; `CACHE_USER`, `CACHE_PASSWORD`, and `CACHE_DB` remain separate settings, and `CACHE_PORT` is ignored for a socket host. Use `CACHE_URL` only when the Unix socket URL itself carries URL-specific options or credentials.

## Database maintenance

If the initial database open, creation, integrity check, migration, or embedded ZIP dataset load fails, the process serves maintenance responses with HTTP `503` on its bound HTTP listeners. During unprivileged binding, a failed configured port logs a warning while any successfully bound listener remains available; startup exits if none can be bound. Health is available at `/server/healthz` (HTML for browsers, text or JSON by negotiation), at `/healthz` only when the root alias is enabled, and at `/api/{api_version}/server/healthz` (with `/api/healthz` as the machine alias); the response includes the database check, maintenance reason, retry state, and `Retry-After`. Other routes return the canonical maintenance error as HTML, JSON, or plain text according to the normal content-negotiation rules. The server retries the database initializer, including migrations and loading the embedded ZIP dataset, at `maintenance.self_healing.retry_interval`. A `max_attempts` value of `0` retries indefinitely; after a positive limit is reached, the process remains in maintenance until restarted. Once initialization succeeds, the normal router takes over the existing listeners. TLS maintenance listeners keep TLS enabled; when Let's Encrypt is configured without a certificate, the existing ACME handler attempts issuance on the first TLS handshake.

Startup database recovery persists `{data_dir}/maintenance-state.json` as a mode-0600 service-owned file. Its UUIDv7 episode ID, fixed reason, UTC start time, and phase survive restarts. Recovery appends one authoritative `server.maintenance_exited` audit event keyed by the episode ID, records whether the recovery email was suppressed or attempted, then removes and directory-syncs the state file. An audit or state-write failure keeps startup in maintenance; a restart never retries a terminal notification phase. The chained audit log also records `server.maintenance_entered` and `server.self_healing_exhausted` with the database-connection reason and retry count where applicable. `maintenance.notify.on_enter` and `.on_exit` control maintenance email notifications; exhausted recovery sends one operator-action notification. A critical local database write failure enters runtime maintenance, while a remote outage uses the synchronized local SQLite mirror when available and enters maintenance when it is not.

Every remote database uses a local SQLite mirror. When a previously synchronized mirror is available, the server starts or switches to degraded mode during a remote outage and serves reads and writes from the mirror; local writes are journaled for replay. After the remote returns, journal entries are replayed and every mirrored table is fully refreshed before normal remote operation resumes. During that refresh, HTTP write requests return `503 Service Unavailable` with `Retry-After: 5`; reads stay available. The mirror is stored at `db.cache.path` (default `{data_dir}/db/cache.db`) with owner-only file permissions and is never included in backups.

Run `./tests/database_compatibility.sh` manually after changing a SQL driver, schema, or date/time mapping, and at least quarterly when all remote test endpoints are available. Set `ZIPCODES_TEST_LIBSQL_URL`, `ZIPCODES_TEST_POSTGRES_URL`, `ZIPCODES_TEST_MYSQL_URL`, `ZIPCODES_TEST_MARIADB_URL`, and `ZIPCODES_TEST_MSSQL_URL`; set `ZIPCODES_TEST_LIBSQL_TOKEN` when the libSQL endpoint requires authentication. The suite uses temporary compatibility tables and drops them after each driver check. GitHub, Gitea, and Forgejo scheduled CI use repository secrets with these names. GitLab uses masked CI/CD variables and a UTC schedule at `0 6 1 1,4,7,10 *` with `SCHEDULE_TARGET=database_compatibility`; Jenkins uses Secret Text credentials named `zipcodes-test-{libsql-url,libsql-token,postgres-url,mysql-url,mariadb-url,mssql-url}` and its first-of-quarter UTC schedule. Configure each provider's database endpoints before the first scheduled run. The test is not part of `make test` or ordinary push/pull-request checks.

## Browser security headers

Responses include the configured cross-origin headers, the project's fixed Permissions-Policy, Content-Security-Policy, Reporting API endpoints, and a UUID v4 `X-Request-ID`. A valid incoming `X-Request-ID`, `X-Correlation-ID`, or `X-Trace-ID` is reused in that order; an invalid value is replaced. HSTS is sent only over HTTPS when both `ssl.enabled` and `web.hsts.enabled` are true; `web.hsts.max_age_seconds: 0` disables it. `web.headers.nel` controls NEL reporting. `web.csp` extends or replaces individual CSP directives; `connect-src`, `frame-ancestors`, and `form-action` automatically include origins resolved by the CORS policy, including configured origins, `DOMAIN` hosts, and trusted-proxy hosts. Development/debug runs use report-only mode when `mode` is empty, while production enforces the policy.

## Logs

The files are written under the runtime log directory: `access.log`, `server.log`, `error.log`, `audit.log`, `security.log`, and the opt-in `debug.log`. If the persistent log directory cannot be opened, the server continues with console logging at the configured log level and does not silently choose another directory; audit appends then report `audit log unavailable`, and the database mirror is never substituted for the authoritative file. Successful health checks never enter the access log, regardless of the configured log level; failed health checks remain visible in access and error output. Logs contain plain ASCII lines without terminal color or control codes. Apache and Nginx quoted access-log fields escape quotes and backslashes. Every access format includes the request ID: JSON uses `request_id`, standard text formats append `request_id=<uuid>`, and custom formats append it unless `{request_id}` is present in the template. Audit events are appended and synced to JSON Lines with raw ULID IDs and a SHA-256 predecessor chain before a best-effort `audit_log` database mirror is written; mirror failures emit `audit.mirror_failed` without dropping the file record. `audit.anchor` preserves the chain head when retention removes rotated audit files. Rotated audit files use UTC dates and a numeric suffix when multiple rotations occur on the same date; compressed archives retain the active log's mode and group. In user mode the log directory is `0700` and `audit.log` is `0600`; in system mode an existing configured audit group gets setgid `2750` directory traversal and `0640` file read access. Rotation is built in, so no external `logrotate` configuration is required. Older `server.logging.*` and `server.logs.*` names are migrated to `log.*` at startup.

Remote Loki and syslog delivery are disabled by default and use independent bounded asynchronous queues. Events are redacted before delivery; queue overflow drops the newest event, increments a Prometheus dropped-event counter, and produces a rate-limited local warning. Transient network failures are retried with bounded exponential backoff. Remote credentials are stored only in `secrets.yml`. Syslog TLS files must resolve beneath `config_dir/ssl`; backup/restore preserves those paths, and the client private key must be owner-only (`0600`).

## Inspecting effective configuration

Run `zipcodes --maintenance config show` to display the merged effective server configuration and the source that supplied each key. The read-only output includes defaults, `server.yml`, sorted drop-ins, `secrets.yml`, environment values, and explicit command-line overrides. Secret values are masked, and environment-only inputs are shown without modifying configuration files or runtime state.

Runtime database write failures that cannot be completed by a healthy local mirror enter read-only maintenance mode. Write requests receive HTTP 503 with `Retry-After` and maintenance headers; reads remain available where the database or mirror can serve them. The server retries a database transaction probe at `maintenance.self_healing.retry_interval`, exits maintenance after a successful probe, and stops retrying after a positive `maintenance.self_healing.max_attempts` limit.
