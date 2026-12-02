# GeoIP module

The server downloads `dbip-city-ipv4.mmdb`, `dbip-city-ipv6.mmdb`, `user-country.mmdb`, and `origin-asn.mmdb` from `sapics/ip-location-db` on first run. City records come from DB-IP under CC BY 4.0. Country and ASN records use ip-location-db data under PDDL. Upstream checksum files are not used because published values may not match their MMDB assets. Before replacing a live database, the downloader opens the candidate, checks its exact source-specific `database_type` and sane metadata, and verifies a lookup of a known public address. Invalid downloads preserve the live MMDB; without a live copy, GeoIP stays unavailable and degraded until a later valid update.

The fixed directory is `{data_dir}/security/geoip`. GeoIP lookup is always active; it has no enabled/disabled setting. The `geoip_update` scheduler task controls database refreshes only. Disabling that task leaves the last available datasets in use, including when they become stale. The application manages the ASN, Country, City IPv4, and City IPv6 datasets together.

The lookup is local and makes no request to a third-party API. It returns only fields available in the selected data files. Private, loopback, unspecified, and link-local addresses are not looked up. Missing databases do not block other application requests.

Visible attribution is included on `/server/about`:

- [IP Geolocation by DB-IP](https://db-ip.com/)

Country and ASN data are PDDL and require no attribution.

The application refreshes each database on the configured schedule and records each validated replacement in its own `{database}.last_updated` marker (`city_ipv4`, `city_ipv6`, `country`, or `asn`). A failed update sets only that database's `{database}.update_failed` marker and degrades only its health check; successful sibling downloads still update their own markers. Stale data also degrades after 21 days. Previous databases remain available after update failures. The next run time and the most recent 1,000 task results persist in the SQLite database.
