# Zipcodes

Zipcodes is a public, read-only service for U.S. ZIP lookup, city/state search, and bounded geographic radius queries. It includes server-rendered search pages, a versioned REST API, GraphQL, OpenAPI documentation, always-active local GeoIP lookup, and a companion CLI.

## Quick start

With Docker Compose (copy the file to a deployment directory so the local bind-mounted runtime data stays outside the checkout):

```sh
mkdir -p "$HOME/.local/share/zipcodes-compose/volumes/config" "$HOME/.local/share/zipcodes-compose/volumes/data"
cp docker/docker-compose.yml "$HOME/.local/share/zipcodes-compose/docker-compose.yml"
docker compose -f "$HOME/.local/share/zipcodes-compose/docker-compose.yml" up -d
```

Open `http://172.17.0.1:64580/` on the Docker host. The search page works without JavaScript. See the [installation guide](installation.md) for binary installation, persistent storage, and service setup.

The companion CLI connects to an explicitly configured server:

```sh
zipcodes-cli --server https://YOUR_SERVER lookup 90210
```

Replace `https://YOUR_SERVER` with the URL of the server you operate; this project does not provide a hosted endpoint.

Run `zipcodes-cli` without arguments in an interactive terminal for repeated lookups. In scripts or non-interactive shells, use `lookup ZIPCODE` for an exact lookup or pass bare text for a search query.

## Product data

The checked-in dataset contains 33,100 geographic ZIP records from Ready APIs curated-us-zips, pinned to commit `64ac28b620a39d9efabe39f91dc03181a13a8a76` and licensed CC BY 4.0. It excludes APO/FPO/DPO ZIPs. Telephone area-code assignments are unavailable from the source, so `area_codes` is empty. See the [project license](https://github.com/apimgr/zipcodes/blob/main/LICENSE.md).

## Guides

- [Installation](installation.md)
- [Configuration](configuration.md)
- [API reference](api.md)
- [CLI reference](cli.md)
- [Security](security.md)
- [Integrations](integrations.md)
- [Development](development.md)
- [Translating](translating.md)

Source code is MIT licensed; built binaries are GPL-3.0-or-later. The ZIP dataset is separately licensed CC BY 4.0; see the [project license](https://github.com/apimgr/zipcodes/blob/main/LICENSE.md) and [dataset attribution](dataset-attribution.md).

## Links

- [Repository](https://github.com/apimgr/zipcodes)
- On a running instance: `/server/docs/swagger` (OpenAPI) and `/server/docs/graphql` (GraphQL)
