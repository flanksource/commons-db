#!/usr/bin/env bash
# Puts the PostgreSQL archive where embedded-postgres looks before downloading. The library asks Maven Central once
# and reports any refusal, such as a rate limit, as "no version found matching".
set -euo pipefail

version=17.5.0
sha256=646f3269075d1a23904127374e3cdbcef96beb32979fedee25d835877400fcbe # of the jar

module=$(GOWORK=off go mod download -json github.com/fergusstrange/embedded-postgres | jq -er .Dir)
if ! grep -qF "V17 = PostgresVersion(\"$version\")" "$module/config.go"; then
  echo "embedded-postgres no longer maps V17 to $version; update version and sha256 in $0" >&2
  exit 1
fi

name=embedded-postgres-binaries-linux-amd64
archive="${1:-$HOME/.embedded-postgres-go}/$name-$version.txz"
if [[ -s "$archive" ]]; then
  echo "Using the cached $archive"
  exit 0
fi

mkdir -p .tmp "$(dirname "$archive")"
jar=".tmp/$name-$version.jar"
curl --fail --location --silent --show-error --retry 6 --retry-all-errors --retry-max-time 300 \
  -o "$jar" "https://repo1.maven.org/maven2/io/zonky/test/postgres/$name/$version/$name-$version.jar"
echo "$sha256  $jar" | sha256sum -c -
unzip -p "$jar" '*.txz' > "$archive.tmp"
mv "$archive.tmp" "$archive"
