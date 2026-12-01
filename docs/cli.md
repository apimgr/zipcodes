# CLI reference

`zipcodes-cli` performs ZIP lookups and can invoke any API route on the configured server. The server address is selected in this order: `--server`, `ZIPCODES_SERVER_PRIMARY`, then `server.primary` in `cli.yml`.

```sh
zipcodes-cli --server https://YOUR_SERVER 90210
zipcodes-cli --server https://YOUR_SERVER api GET /api/v2/zipcodes/90210
```

Replace `https://YOUR_SERVER` with the URL of the server you operate; this project does not provide a hosted endpoint.

The client stores `cli.yml` under the operating system's per-user configuration directory in `apimgr/zipcodes/`. When `--server` is used and no primary server is already configured, that address is saved there. The URL must be absolute HTTP or HTTPS and must not contain credentials. This project does not define a hosted API endpoint.

## Client options

| Option | Purpose |
|---|---|
| `--config NAME` | Select a config profile under the per-user configuration directory, or use a path; `.yml` and `.yaml` are detected when the extension is omitted |
| `--server URL` | Select an API server |
| `--token TOKEN` | Validate and use an owner or operator Bearer token; save only when `auth.token` is empty or invalid |
| `--token-file FILE` | Read a Bearer token from a file for this run |
| `--output table\|json\|plain` | Choose the lookup output format |
| `--theme dark\|light\|auto` | Select the terminal theme for this run; `NO_COLOR` disables color |
| `--color auto\|yes\|no` | Control colored terminal output; automatic mode respects `NO_COLOR` |
| `--lang CODE` | Select the output language for this run |
| `--debug[=BOOL]` | Enable or disable diagnostic output; values use the shared truthy/falsy parser |
| `--update check\|yes` | Check for a CLI release or install the verified update |
| `--version` | Print version, commit, build time, Go version, and OS/architecture |
| `--help` | Show usage |
| `--shell completions [SHELL]` | Print completions for bash, zsh, fish, PowerShell, or pwsh; `sh`, `dash`, and `ksh` return a localized usage error |
| `--shell init [SHELL]` | Print the shell initialization command; for `sh`, `dash`, and `ksh`, this prints a comment-only no-op |

The CLI checks the server's discovered release for its OS and architecture. `--update check` reports availability without installing; `--update yes` installs immediately. When an update is available during ordinary use, interactive runs prompt and non-interactive runs install silently only when `update.auto: true`. Downloads use `/api/{api_version}/cli/binaries/{filename}` over HTTPS, are verified against the published SHA-256, and atomically replace the installed binary before restarting it with the original arguments. Temporary update files are kept in a private `${TMPDIR:-$HOME/.local/tmp}/apimgr/zipcodes/runs/{run-id}/` directory and removed after the update.

Display mode is detected automatically. With no command, a native GUI build opens its home screen on a supported local display; otherwise an interactive terminal opens the Bubble Tea menu. The menu and GUI expose the same ZIP command tree, in the same order as help: `lookup`, `search`, `nearby`, `city`, `state`, `autocomplete`, `stats`, `random`, and `dataset`, followed by the generic API request screen. The optional `display.mode` setting in `cli.yml` can be `auto`, `tui`, or `gui`. A GUI build is a separate optional artifact produced with `make build BUILD_GUI=1`; its filenames use `zipcodes-cli-gui-{os}-{arch}`. The default static client does not include GUI support; an explicit `display.mode: gui` reports `gui_unavailable` and never falls back to the TUI. Remote SSH/Mosh sessions use the TUI, and a command argument always selects CLI mode. `TERM=dumb` and headless runs do not start an interface.

The TUI reflows when the terminal is resized and uses compact, borderless layouts on small displays. Use Tab or the arrow keys/`j`/`k` to move, Shift+Tab to move backward, Enter or Space to open, `/` to filter commands, `?` for keyboard help, and `q` or Ctrl+C to quit. Very small terminals show a short, scrollable command list and essential navigation hints. The normal renderer uses the alternate screen and restores the terminal on exit. For screen-reader use, enable `tui.accessible` in `cli.yml` or set `ZIPCODES_TUI_ACCESSIBLE=true`; this mode uses linear, plain-text announcements without the alternate screen while retaining the same keyboard controls.

In CLI mode, a ZIP argument performs an exact lookup and must contain five digits; `lookup ZIPCODE` is the explicit form. The project commands map to the server's ZIP API: `search QUERY` and `autocomplete QUERY` accept multiword text, `nearby ZIPCODE [RADIUS_MILES]` accepts an optional radius, `city CITY` accepts a city name, `state STATE_ABBREVIATION` requires a two-letter state, and `stats`, `random`, and `dataset` take no arguments. User text is encoded into the URL. The `api` command accepts an HTTP method, a relative `/api/` path, and an optional JSON body. It sends the request to the configured server, uses the resolved Bearer token, and prints the response body (pretty-printed when it is JSON). Absolute URLs and paths outside `/api/` are rejected.

```sh
zipcodes-cli lookup 90210
zipcodes-cli search Los Angeles
zipcodes-cli nearby 90210 25
zipcodes-cli city Los Angeles
zipcodes-cli state CA
zipcodes-cli autocomplete Los
zipcodes-cli stats
zipcodes-cli random
zipcodes-cli dataset
zipcodes-cli api GET '/api/v2/zipcodes/search?q=Los%20Angeles&state=CA'
zipcodes-cli api POST /api/v2/server/preferences '{"theme":"dark"}'
```

For example, an exact lookup can still be run directly:

```sh
zipcodes-cli --server https://YOUR_SERVER 90210
```

The client stores `cli.yml` under the per-user `apimgr/zipcodes/` configuration directory with mode `0600` on Unix. It creates the full default config on first run. Use `--config NAME` for a profile in that directory (`dev` resolves to an existing `dev.yml` or `dev.yaml`), or supply a path. Config values include server timeout/retries, authentication, display and themes, output, TUI controls, logging, response cache, update preferences, and project-specific flag defaults. The defaults are `server.timeout: 30s`, `server.retry: 3`, `server.retry_delay: 1s`, `output.format: table`, `output.color: auto`, `output.pager: auto`, `tui.enabled: true`, `tui.theme: dark`, `tui.accessible: false`, `logging.level: warn`, `logging.rotate: weekly,50MB`, `logging.keep: none`, `cache.enabled: true`, `cache.ttl: 5m`, and `cache.max_size: 100MB`. Invalid boolean values use their defaults and log the selected configuration file's source line and setting.

Config precedence is command-line flags, environment, `cli.yml`, then compiled defaults. Relevant environment variables use the `ZIPCODES_` prefix: `SERVER_PRIMARY`, `SERVER_API_VERSION`, `SERVER_TIMEOUT`, `SERVER_RETRY`, `SERVER_RETRY_DELAY`, `TOKEN`, `OUTPUT_FORMAT`, `OUTPUT_COLOR`, `OUTPUT_PAGER`, `OUTPUT_QUIET`, `OUTPUT_VERBOSE`, `TUI_ENABLED`, `TUI_THEME`, `TUI_MOUSE`, `TUI_UNICODE`, `TUI_ACCESSIBLE`, `LOGGING_LEVEL`, `LOGGING_FILE`, `LOGGING_ROTATE`, `LOGGING_KEEP`, `CACHE_ENABLED`, `CACHE_TTL`, and `CACHE_MAX_SIZE`; `ZIPCODES_DEBUG` enables debug output. Environment and flag values are not saved.

The local response cache stores successful, public GET responses in the user's cache directory. Requests with an Authorization header and responses marked private, no-cache, no-store, or with any `Vary` header bypass it. Cache keys include the request URL, `Accept`, and `Accept-Language`. Entries expire according to `cache.ttl`; the cache evicts oldest entries to stay within `cache.max_size`. `output.pager` accepts `auto`, `always`, or `never`; automatic mode uses `less` (or `more`) for output longer than the terminal. `output.quiet` suppresses warnings and update notices while retaining command results and errors. `output.verbose` prints the resolved server, server request ID, and elapsed request time; it is configurable through `cli.yml` or `ZIPCODES_OUTPUT_VERBOSE`, with no verbose flag.

The client writes audit-format update events to `{log_dir}/cli.log` unless `logging.file` selects another path. `logging.events.server` controls whether those events are recorded; ordinary client log messages go to `cli-events.log` in the same directory. `logging.level`, `logging.rotate`, and `logging.keep` control the message threshold, rotation policy, and retention. Update events include a UTC timestamp, event name, and structured details; they are also printed to stderr. Log files are user-only. The resolved language is sent in `Accept-Language` on autodiscovery, auth checks, lookups, API calls, and binary updates. A valid `--server` value is saved only when the stored value is empty or invalid. A `--token` is validated against `/api/{api_version}/server/auth/check`, sent as a Bearer token, and saved only when the stored token is empty or invalid. First-run setup in GUI, TUI, and inline prompts tests the server URL and optional token, then offers Save to configuration and Set as default server. Saving writes `server.primary` and `auth.token` to the selected config; Set as default also writes them to the default `cli.yml` when `--config` selects a profile. With saving unchecked, neither config is written. The GUI additionally offers per-user automatic login startup for Linux, macOS, and Windows. TUI and inline setup remain available in terminal sessions.

Lookup output precedence is `--output`, `ZIPCODES_OUTPUT_FORMAT`, `output.format`, then `table`. The available formats are `table`, `json`, and `plain`. For example, `zipcodes-cli --server https://YOUR_SERVER --output json 90210` prints the server's ZIP record as JSON.

At startup, the client reads autodiscovery and checks the current platform against the server's published version and SHA-256. Interactive runs prompt before an available update; use `--update check` to report status or `--update yes` to download, verify, replace, and restart the CLI. A client below `server.update.cli_min_version` refuses ordinary requests and prints the required update command. The server must have the release binary, `version.txt`, and matching `sha256.txt` provisioned in its CLI directory; see the [API reference](api.md#autodiscovery).

## Server options

`--daemon` and `server.daemonize: true` detach manual starts. Service starts and detected container runs stay in the foreground so their supervisor retains control.

The `zipcodes` server binary accepts `--help`, `--version`, and `--status`; `--address`, `--port`, `--baseurl`, `--config`, `--data`, `--cache`, `--log` / `--logs`, `--backup`, and `--pid`; `--mode`, `--debug`, `--i2p`, `--color`, and `--lang`; `--update [yes|check|branch stable|beta|devel]`; `--service {start|restart|stop|reload|--install|--uninstall|--disable|--help}`; and `--maintenance` commands. `--baseurl` overrides `server.baseurl` for this run and accepts a safe absolute URL path prefix. Boolean options accept case-insensitive truthy values (`1`, `y`, `t`, `yes`, `true`, `on`, `ok`, `enable`, `enabled`, `yep`, `yup`, `yeah`, `aye`, `si`, `oui`, `da`, `hai`, `affirmative`, `accept`, `allow`, `grant`, `sure`, `totally`) and falsy values (`0`, `n`, `f`, `no`, `false`, `off`, `disable`, `disabled`, `nope`, `nah`, `nay`, `nein`, `non`, `niet`, `iie`, `lie`, `negative`, `reject`, `block`, `revoke`, `deny`, `never`, `noway`, `none`). Both `--flag=value` and `--flag value` are accepted. Mode precedence is `--mode`, `MODE`, `server.mode`, then `production`; debug precedence is an explicitly supplied `--debug`, `DEBUG`, the `debug` mode default, then disabled. The PID file defaults to `/var/run/apimgr/zipcodes/zipcodes.pid` in system mode and `{data_dir}/zipcodes.pid` in user mode; `--pid` overrides `PID_FILE`, which overrides that default. Container and Windows runs skip PID-file creation because their runtime supervises the process. The explicit I2P flag takes precedence over `I2P_ENABLED`, which takes precedence over `server.i2p.enabled` and its computed default. `--update` defaults to `yes`; `--maintenance update` is an alias. Run `zipcodes --update check` to check without installing. `--update branch {stable|beta|devel}` persists the channel in the server configuration. Branch aliases `daily`, `rolling`, `dev`, and `development` are normalized to `devel`.

`zipcodes --status` queries the local server health endpoint and prints the I2P eepsite state and address when available.

Help, version, status, shell integration, service help, maintenance help, and update help are handled before server startup. They do not require valid startup directory or base-URL overrides; update help does not make a network request. CLI usage errors, including invalid flags and `--color` values, write a localized error and `--help` hint to stderr and exit with code `2`.

`zipcodes --maintenance tor status` reports the managed Tor process and vanity search state. `zipcodes --maintenance tor validate` checks the Tor settings and generated `torrc`. Both commands query the running server when available and fall back to read-only local state.

As root, service installation configures the detected system service. A non-root install uses a systemd user unit or macOS LaunchAgent when available, runs as the current user, and cannot bind ports below 1024. `--service --disable` stops and disables the selected service while retaining its service file and application data. `--service --help` shows localized service commands and reports whether the service is installed, running, stopped, or disabled, whether it starts automatically, and its PID when available.

`zipcodes --maintenance email test` checks the configured SMTP relay and sends one test message to `server.contact.admin.email`. SMTP credentials belong in `secrets.yml`. The command exits with an error when SMTP is unavailable or the admin recipient is unset; it does not queue or attempt delivery without a successful SMTP check.

`zipcodes --maintenance security list [--status STATUS]` lists security-report metadata without report contents. `show TRACKING_ID` displays metadata, the CVE request flag, the researcher comment, and disclosure date, but never the report body. Maintainers initiate CVE assignment after triage when requested. `export TRACKING_ID [--output FILE]` writes the already encrypted report body to a mode-`0600` file named `TRACKING_ID.asc` by default; `--output -` writes the encrypted bytes to standard output. `update TRACKING_ID` accepts `--status`, `--comment`, `--disclosure-date YYYY-MM-DD`, and `--severity`; status can only move forward or to `wont_fix`. These actions require root or interactive operator-token confirmation. A status change sends a status-only notice when SMTP passes its relay check and an encrypted contact record exists; the notice is encrypted with the researcher's submitted OpenPGP key when available.

`zipcodes --maintenance data export --owner PREFIX [--output FILE]` writes one JSON export containing the owner's metadata and resources, but no token values or hashes. The default filename is `{project_name}-export-{owner_id}-{YYYYMMDD}.json` in the current directory with mode `0600`; `--output -` writes to standard output. `zipcodes --maintenance data delete --owner PREFIX [--yes]` deletes that owner's record, tokens, and resources in one transaction after confirmation; `--yes` skips the prompt for scripts. `zipcodes --maintenance compliance report` prints enabled standards, the configured retention period and the minimum audit-log retention required by enabled standards (the longest applicable minimum), aggregate counts, recent compliance events, last backup time, and audit-log integrity without personal data. These commands require root or the operator token. Compliance standards are configured in `yaml.d/privacy.yml`; see the [configuration reference](configuration.md).

`zipcodes --maintenance pgp generate` creates a two-year Ed25519/Curve25519 project keypair and stores its private key encrypted under the database `installation_secret`. Generation publishes to configured keyservers. `rotate` stages a replacement key, re-encrypts all retained PGP security reports in one database transaction, then atomically activates the new key; startup recovery resolves an interrupted rotation before accepting submissions. The previous encrypted private key is retained for 30 days for reports already in transit. `export public [FILE]` prints or writes the public key. `export private FILE` requires typing `EXPORT PRIVATE KEY` and entering a reason; operators authorized by `server.token` re-enter the token, while root does not. Exports are limited to one per hour per OS user and written mode `0600`; the audit event records the OS username, `local` operator IP, and reason. `import FILE` imports an armored private key when no project key exists and requires typing `IMPORT KEY`; an identity mismatch requires a separate `IMPORT MISMATCH` confirmation. `publish` submits the current public key to configured keyservers; due failures retry on the 15-minute `keyserver_retry` task, up to eight attempts. `delete` requires typing `DELETE KEY`, removes both keys, records a revocation state, and disables public-key publication.

`zipcodes --maintenance secret rotate installation_secret` rotates the project HMAC/PGP root secret and preserves the previous value for seven days so in-flight security IDs remain valid. `zipcodes --maintenance secret rotate encryption_key` rotates the at-rest AES key and re-encrypts stored tokens, AES-encrypted reports, and encrypted contact records in batches; the previous key remains available for 30 days. Both commands require root or an interactive operator-token check, then a typed confirmation. Cookie-signing and CSRF keys rotate automatically and cannot be selected by this command.

`zipcodes --maintenance scheduler list`, `show TASK`, and `history TASK` inspect persisted task state. `run TASK` executes the task synchronously in the CLI process using the same task implementation and shared database lock as the server, so it cannot overlap a live run. `enable TASK` and `disable TASK` write the task's `enabled` setting to `yaml.d/maintenance.yml`; the running server applies it on configuration reload. These commands require root or interactive operator-token confirmation. There is no public scheduler API; the debug-only internal `GET /debug/scheduler` endpoint is available only in debug mode.

`zipcodes --maintenance backup test [file]` verifies and extracts the named archive, or, when omitted, verifies the newest full backup and each present daily/hourly incremental with its base. Encrypted archives use `ZIPCODES_BACKUP_PASSWORD` when set; otherwise the command prompts without echoing the password. `zipcodes --maintenance restore [file]` restores the named archive or selects the newest full backup when omitted. A restore from an incremental archive must name that archive explicitly.

`zipcodes --maintenance setup` creates a default `server.yml` only for an incomplete first run with an empty local SQLite database. It resolves the effective database URL from `server.yml`, ordered `yaml.d/` files, `secrets.yml`, and first-run `DATABASE_URL` without writing those files. Existing SQLite data is checked read-only; the database is not created or migrated. Root can request read-only recovery guidance; creating a missing configuration in recovery mode requires typing `CREATE server.yml`. Existing configuration, credentials, drop-ins, and runtime data are never replaced. Remote databases cannot be checked without initialization, so first-run setup leaves configuration unchanged and reports that setup is complete.

`zipcodes --maintenance token list` lists token prefixes and metadata (kind, owner, name, creation time, last use, and status). `zipcodes --maintenance token revoke PREFIX [--yes]` revokes one linked token; selecting a primary token deletes its entire owner and resources. Without `--yes`, the command requires typing the linked token prefix or primary token's owner ID. Both commands require the server token or root. The command never displays raw token values, hashes, or encrypted token material. A deletion and its completion event are committed through a durable audit outbox; the event is fsynced to `audit.log` before the database mirror and retries if the file is temporarily unavailable.

`zipcodes --maintenance data delete --owner PREFIX [--yes]` deletes an owner's tokens and data in one database transaction. Without `--yes`, type the owner ID shown in the confirmation summary. The completion event is staged in the same transaction and retried from the audit outbox until it is appended to the authoritative audit log. ZIP reference rows are public system data and are not owner resources.

The scheduled `update_check` task runs daily at 06:00. It checks stable releases by default; beta and devel channels include all more stable releases. `server.update.defer_days` delays scheduled stable/beta notices and installs, while manual checks ignore the delay. `server.update.auto_install` is disabled by default. Update notices are operator-only and never appear in public API responses.

Automatic staged restarts rely on systemd, launchd, runit, s6, or rc.d supervising exit code 75. OpenRC and SysV leave a verified update staged until the next service or system start. Windows services do not auto-install; run the update command from an elevated prompt when appropriate.
