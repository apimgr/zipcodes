# Zipcodes

[![CI](https://github.com/apimgr/zipcodes/actions/workflows/ci.yml/badge.svg)](https://github.com/apimgr/zipcodes/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/apimgr/zipcodes)](https://github.com/apimgr/zipcodes/releases)
[![License](https://img.shields.io/badge/license-MIT%20source%20%7C%20GPL--3.0%20binaries-blue.svg)](LICENSE.md)

## About

Zipcodes is a public, read-only service for searching United States ZIP codes by code, city, state, or geographic distance. It provides a browser search page, REST and GraphQL APIs, always-active local GeoIP lookup when database files are available, and a companion client.

## Features

- Exact ZIP lookup, city/state search, autocomplete, statistics, and radius search.
- Public read-only REST and GraphQL APIs with interactive documentation.
- A server-rendered homepage linking to the mobile-friendly ZIP search at `/search` and API documentation.
- A read-only `/.well-known` resource overview at `/server/well-known` with availability, source, and exact response previews, including `/.well-known/gpc.json` while Global Privacy Control is honored.
- Contact and private security-report workflows that work without JavaScript.
- Always-active caller GeoIP lookup when local databases are available, plus optional Tor and I2P service exposure.
- Companion CLI with interactive terminal mode and separate optional GUI builds.
- Six embedded interface languages: English, Spanish, French, Arabic, German, and Italian.

## Production

### Binary installation

Download the latest release from [GitHub Releases](https://github.com/apimgr/zipcodes/releases/latest).

### Linux

| Architecture | Server | CLI |
|---|---|---|
| amd64 | `zipcodes-linux-amd64` | `zipcodes-cli-linux-amd64` |
| arm64 | `zipcodes-linux-arm64` | `zipcodes-cli-linux-arm64` |

```sh
arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -q -LSsf "https://github.com/apimgr/zipcodes/releases/latest/download/zipcodes-linux-${arch}" -o zipcodes
chmod +x zipcodes
```

Move the binary to a directory on your `PATH` if you want to run `zipcodes` from any directory.

### macOS

| Architecture | Server | CLI |
|---|---|---|
| Intel (x86_64) | `zipcodes-darwin-amd64` | `zipcodes-cli-darwin-amd64` |
| Apple Silicon (arm64) | `zipcodes-darwin-arm64` | `zipcodes-cli-darwin-arm64` |

```sh
arch=$(uname -m | sed 's/x86_64/amd64/')
curl -q -LSsf "https://github.com/apimgr/zipcodes/releases/latest/download/zipcodes-darwin-${arch}" -o zipcodes
chmod +x zipcodes
xattr -d com.apple.quarantine zipcodes 2>/dev/null || true
```

Move the binary to a directory on your `PATH` if you want to run `zipcodes` from any directory.

### Windows

| Architecture | Server | CLI |
|---|---|---|
| amd64 | `zipcodes-windows-amd64.exe` | `zipcodes-cli-windows-amd64.exe` |
| arm64 | `zipcodes-windows-arm64.exe` | `zipcodes-cli-windows-arm64.exe` |

Download the matching executable from the release page and add its directory to `PATH`.

### FreeBSD

| Architecture | Server | CLI |
|---|---|---|
| amd64 | `zipcodes-freebsd-amd64` | `zipcodes-cli-freebsd-amd64` |
| arm64 | `zipcodes-freebsd-arm64` | `zipcodes-cli-freebsd-arm64` |

Download the matching binary, then run `chmod +x zipcodes-freebsd-*` before starting it.

### System service

On supported systems, install the service with `sudo zipcodes --service --install`. See the [installation guide](docs/installation.md#system-service) for service management and platform details.

### Docker

The production Compose file is `docker/docker-compose.yml`. It uses the published image and local `volumes/config` and `volumes/data` bind mounts. Keep the runtime directories outside the checkout by copying the Compose file into a deployment directory first.

```sh
mkdir -p "$HOME/.local/share/zipcodes-compose/volumes/config" "$HOME/.local/share/zipcodes-compose/volumes/data"
cp docker/docker-compose.yml "$HOME/.local/share/zipcodes-compose/docker-compose.yml"
docker compose -f "$HOME/.local/share/zipcodes-compose/docker-compose.yml" up -d
```

The default host port is `172.17.0.1:64580`. `docker compose down` leaves the local bind-mounted data in place. See the [installation guide](docs/installation.md) before changing exposure or storage settings.

### Server setup

Run `zipcodes --help` for server options. On first start, the server creates its configuration and data files. Server configuration is operator-managed; the application has no web admin panel. See the [installation guide](docs/installation.md) to configure persistent directories.

## Client

Install the `zipcodes-cli` binary for your operating system and architecture from the same release page. Choose a server explicitly; this project does not define a hosted endpoint.

```sh
zipcodes-cli --server https://YOUR_SERVER lookup 90210
zipcodes-cli --server https://YOUR_SERVER --format json lookup 90210
zipcodes-cli --server https://YOUR_SERVER Beverly Hills
zipcodes-cli --server https://YOUR_SERVER --limit 10 Beverly Hills
zipcodes-cli --server https://YOUR_SERVER api GET '/api/v1/zipcodes/nearby?zip=90210&radius=10'
```

Replace `https://YOUR_SERVER` with the URL of the server you operate. This project does not provide a hosted API endpoint.

With no command in an interactive terminal, a GUI-enabled build opens its GUI when a local display is available; otherwise the client opens its TUI. First-run setup can save the connection to the selected config and, for a named profile, copy it to the default config. The GUI also offers per-user automatic login startup. The native GUI does not yet expose operating-system screen-reader accessibility APIs. The full-screen TUI redraws and is not the screen-reader path; use the CLI commands below, which provide plain, line-oriented output. Set `tui.theme` in `cli.yml` to `dark`, `light`, or `system`; system mode follows `COLORFGBG` and defaults to dark when terminal detection is unavailable. `--update check` or `--update yes` checks or installs a verified client update. Optional GUI builds are separate `zipcodes-cli-gui-{os}-{arch}` release files. See the [CLI reference](docs/cli.md) for options, configuration, and token use.

## Configuration

The server reads `server.yml`, byte-sorted `server.d/` drop-ins, and the separate `secrets.yml`. Drop-ins may contain any settings; filenames are not reserved for particular sections. Run `zipcodes --maintenance config show` to inspect merged settings and their sources; secret values are masked. Run `zipcodes --maintenance backup` to create a verified archive, `zipcodes --maintenance backup test [file]` to verify archives without changing live files, and `zipcodes --maintenance restore [file]` to restore one. Without a filename, restore selects the newest full backup; backup test checks that full and each present daily/hourly incremental with its base. Backups include the server-owned application secrets required to recover project security keys. Remote database contents and the local SQLite mirror are not included. Every remote database uses a local mirror at `db.cache.path` (default `{data_dir}/db/cache.db`) for outage reads and writes; journaled writes replay when the remote returns.

This project does not convert old settings or database schemas. With `SPEC.md` enabling `app_reset`, an existing installation below the current specification reset cutoff is reset once at server start. First-run configuration without stored application data is left alone. The reset keeps only database connection settings, config TLS files, config/data Tor and I2P directories, and the audit log chain. The CLI also resets its own configuration, profiles, tokens, data, cache, and logs. Remote databases keep unrelated tables, and configured paths outside app-owned directories are left untouched. No backup is made. Operators must configure the server and CLI again. See the [configuration reference](docs/configuration.md) for the full reset contract.

## API

- REST base: `/api/{api_version}` (default `v1`); discover the active version at `/api/autodiscover`.
- OpenAPI JSON: `/api/{api_version}/server/swagger`; browser reference: `/server/docs/swagger`.
- GraphQL: `/api/{api_version}/server/graphql`; browser interface: `/server/docs/graphql`.
- The homepage is at `/`; read-only ZIP search is available at `/search` and works without JavaScript.

The project does not publish a hosted API URL. See the [API reference](docs/api.md), [security guide](docs/security.md), and [integrations guide](docs/integrations.md) for discovery, authentication, monitoring, and reporting details.

## Other

The checked-in dataset contains 33,100 geographic ZIP records from Ready APIs curated-us-zips, pinned to `64ac28b620a39d9efabe39f91dc03181a13a8a76` and licensed CC BY 4.0. It excludes APO/FPO/DPO ZIPs. The source does not provide telephone area codes, so `area_codes` is empty. See [LICENSE.md](LICENSE.md) and the [dataset attribution](docs/dataset-attribution.md) for attribution and terms.

## Development

Builds and Go checks run in Docker using `casjaysdev/go:latest`; do not run Go tools on the host. Use `make build` for the eight server and CLI platform combinations, `make test` for tests, vet, vulnerability checking, and coverage, and `make build BUILD_GUI=1` for optional GUI client artifacts. See the [development guide](docs/development.md) for the other check scripts and dataset update process. Contributors can use the [translation guide](docs/translating.md) to update one of the six supported languages.

## Disclaimer

This software is provided "as is" without warranty of any kind. Use it at your own risk.

- **No warranty:** The authors are not responsible for damages, data loss, or other issues arising from use of this software.
- **No professional advice:** This software does not provide legal, financial, medical, or other professional advice.
- **Third-party services:** External APIs and services are subject to their own terms.
- **Security:** The project follows security practices, but no software can be guaranteed free of vulnerabilities.
- **Production use:** Evaluate the software and its configuration before deploying it in production.

By using this software, you acknowledge that you have read and understood this disclaimer.

## License

Source code is MIT licensed; built binaries are GPL-3.0-or-later. The embedded ZIP dataset is separately licensed CC BY 4.0. See [LICENSE.md](LICENSE.md) for project and third-party attribution.
