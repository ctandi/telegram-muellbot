# Street index data

`streets.csv.gz` is the offline street index that the bot embeds (PLAN.md section 3.9).
It is generated; do not edit it. To rebuild it (and `internal/coverage/zips.gen.toml`):

    make coverage-data

Columns: `Name, ZIP, Municipality, RegionalKey`, one row per (street name, postal code),
sorted, for the municipalities listed in `internal/coverage/coverage.toml`.

## Licence and attribution

Street data (c) OpenStreetMap contributors, licensed under the
[Open Database License (ODbL) 1.0](https://opendatacommons.org/licenses/odbl/1-0/),
extracted by [OpenPLZ](https://github.com/openpotato/openplzapi.data)
(`src/de/osm/streets.csv`).

`streets.csv.gz` and `zips.gen.toml` are a derived database and stay under the ODbL.
The extraction program (`cmd/coverage-data`) is in this repository, so anyone can rebuild
the files from the public source. The attribution must stay visible to users
(`/help`, `/privacy`, the README and the status page footer).
