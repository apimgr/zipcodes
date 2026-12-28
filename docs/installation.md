# Installation

## Docker Compose

The production Compose file uses the published image and local `volumes/config` and `volumes/data` bind mounts. Copy it into a deployment directory so runtime data stays outside the source checkout:

```sh
mkdir -p "$HOME/.local/share/zipcodes-compose/volumes/config" "$HOME/.local/share/zipcodes-compose/volumes/data"
cp docker/docker-compose.yml "$HOME/.local/share/zipcodes-compose/docker-compose.yml"
docker compose -f "$HOME/.local/share/zipcodes-compose/docker-compose.yml" up -d
docker compose -f "$HOME/.local/share/zipcodes-compose/docker-compose.yml" logs -f zipcodes
```

The default host port is `172.17.0.1:64580`; change the `ports` mapping in the copied Compose file if that address is unavailable or the service should be exposed elsewhere. Review the bind address and firewall before exposing a public service. Stop it with `docker compose -f "$HOME/.local/share/zipcodes-compose/docker-compose.yml" down`; the bind-mounted configuration and data remain in the deployment directory.

## Binary

Download the server and, if needed, CLI binaries for the target OS and architecture from [GitHub Releases](https://github.com/apimgr/zipcodes/releases). On Linux AMD64, for example:

```sh
curl -q -LSsfO https://github.com/apimgr/zipcodes/releases/latest/download/zipcodes-linux-amd64
chmod 755 zipcodes-linux-amd64
./zipcodes-linux-amd64 --address 127.0.0.1 --port 8080
```

The server initializes its SQLite database from the embedded dataset. It creates its configuration, data, and log directories on first startup; see [Configuration](configuration.md) for directory overrides and defaults. `zipcodes --help` lists the supported options.

## System service

On a supported host, install a system service with `sudo zipcodes --service --install`; then manage it through the host service manager or use `--service start`, `--service stop`, `--service restart`, and `--service reload`. A non-root install on Linux with systemd creates a unit under `~/.config/systemd/user/`; on macOS it creates a LaunchAgent under `~/Library/LaunchAgents/`. These user services run as the calling account and cannot bind ports below 1024. User-service startup follows the user's login session; systemd lingering controls whether it survives logout. Use `--service --disable` to stop and disable the selected service, or `--service --uninstall` to remove it. After confirmation, uninstall removes the resolved targets of app-owned symlink paths and their links; nested symlinks inside those targets are removed without deleting the paths they point to. Set the listener address and port explicitly for deployment. Run `zipcodes --service --help` for platform-specific details.

The system systemd installer retains `ProtectSystem=true` and adds exact optional writable paths for configured local SQLite storage, remote SQLite cache storage, and the effective backup directory. It carries the resolved config/data/backup paths into the unit. Unknown database URL schemes, paths hidden by `ProtectHome=yes`, and overly broad writable paths fail installation instead of weakening the sandbox.

Generated systemd and OpenRC definitions set `HOME` to the resolved application data directory. That directory is owned by the service account and remains the home path after the server drops privileges.

On Windows, run `zipcodes.exe --service --install` from an elevated terminal. The installer registers and starts the service under its Virtual Service Account. The service reports startup and running state to the Service Control Manager; Stop or Shut down requests cancel the server context and allow its graceful shutdown path to finish. Use `zipcodes.exe --service stop` or the Windows Services console to stop it.

For a Linux systemd host, the installer is an optional wrapper for a locally built server binary. Pass the build's project temp directory explicitly because `sudo` may change `HOME`:

```sh
sudo env PROJECT_TMP_DIR="${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/apimgr/zipcodes}" scripts/install.sh
```

The installer reads `${PROJECT_TMP_DIR}/go/bin/zipcodes`, or the path in `ZIPCODES_BINARY`, installs it at `/usr/local/bin/zipcodes`, and delegates service setup to the server's `--service --install` command.

## CLI

The companion `zipcodes-cli` binary requires `--server URL`, `ZIPCODES_SERVER_PRIMARY`, or `server.primary` in its per-user `cli.yml`. No hosted service URL is defined by this repository; see the [CLI reference](cli.md).
