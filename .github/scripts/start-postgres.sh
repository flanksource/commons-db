#!/usr/bin/env bash
set -euo pipefail

: "${GITHUB_ENV:?missing GitHub Actions environment file}"
POSTGRES_PASSWORD=$(openssl rand -hex 24)
export POSTGRES_PASSWORD
echo "::add-mask::$POSTGRES_PASSWORD"
container=$(docker run --detach --rm --publish 127.0.0.1::5432 \
  --env POSTGRES_PASSWORD --env POSTGRES_DB=postgres --env POSTGRES_USER=postgres \
  ghcr.io/flanksource/postgres:16 -c 'listen_addresses=*')
echo "COMMONS_DB_CONTAINER=$container" >> "$GITHUB_ENV"
address=$(docker port "$container" 5432/tcp)
url="postgres://postgres:$POSTGRES_PASSWORD@$address/postgres?sslmode=disable"
echo "::add-mask::$url"

# Verify the published TCP endpoint and major version before handing it to dbtest.
deadline=$((SECONDS + 300))
while (( SECONDS < deadline )); do
  if major=$(PGCONNECT_TIMEOUT=2 psql "$url" -XAtq -c "SELECT current_setting('server_version_num')::int / 10000" 2>&1); then
    if [[ "$major" != 16 ]]; then
      echo "Expected PostgreSQL 16, got $major" >&2
      exit 1
    fi
    echo "COMMONS_DB_URL=$url" >> "$GITHUB_ENV"
    exit 0
  fi
  if [[ "$(docker inspect -f '{{.State.Running}}' "$container")" != true ]]; then
    echo "PostgreSQL exited during startup" >&2
    exit 1
  fi
  sleep 1
done
echo "PostgreSQL did not become ready within five minutes. Last connection error: $major" >&2
docker logs --tail 40 "$container" >&2
exit 1
