#!/usr/bin/env bash
# Copyright (C) 2026 Michael Kao
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# .github/actions/local-services/start.sh — see action.yml. Inputs come as
# LS_* env vars; LS_PG_BIN overrides the PostgreSQL bin directory and
# LS_ROOT the state directory (default $RUNNER_TEMP/local-services).
set -euo pipefail

root="${LS_ROOT:-${RUNNER_TEMP:?RUNNER_TEMP unset}/local-services}"
mkdir -p "$root"

if [ "${LS_POSTGRES:-true}" = true ]; then
  bin="${LS_PG_BIN:-/usr/lib/postgresql/16/bin}"
  [ -x "$bin/initdb" ] || { echo "::error::PostgreSQL 16 not found at $bin"; exit 1; }
  if [ "$(id -u)" = 0 ]; then
    echo "::error::PostgreSQL refuses to run as root"; exit 1
  fi
  port="${LS_PG_PORT:-5432}" user="${LS_PG_USER:-postgres}"
  data="$root/pg-$port" sock="$root/pgsock-$port"
  mkdir -p "$sock"
  pwfile="$(mktemp)"
  printf '%s\n' "${LS_PG_PASSWORD:-postgres}" >"$pwfile"
  "$bin/initdb" -D "$data" -U "$user" --pwfile="$pwfile" \
    --auth-local=trust --auth-host=scram-sha-256 \
    --encoding=UTF8 --locale=C.UTF-8 >"$root/initdb-$port.log"
  rm -f "$pwfile"
  # fsync off: disposable data. mmap shared memory: the runner pods'
  # /dev/shm is the 64 MiB container default.
  "$bin/pg_ctl" -D "$data" -l "$root/postgres-$port.log" -w -t 60 start \
    -o "-p $port -k $sock -c listen_addresses=localhost -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c dynamic_shared_memory_type=mmap -c max_connections=200" \
    || { cat "$root/postgres-$port.log" >&2; exit 1; }
  # LS_PG_DB plus the database named after the role (psql's default), as
  # the postgres image creates them; initdb already made "postgres".
  for db in ${LS_PG_DB:+"$LS_PG_DB"} "$user"; do
    [ "$db" = postgres ] && continue
    if [ -z "$("$bin/psql" -h "$sock" -p "$port" -U "$user" -d postgres -Atc "select 1 from pg_database where datname = '$db'")" ]; then
      "$bin/createdb" -h "$sock" -p "$port" -U "$user" -O "$user" "$db"
    fi
  done
  for _ in $(seq 1 30); do
    if "$bin/pg_isready" -h localhost -p "$port" -U "$user" >/dev/null; then break; fi
    sleep 1
  done
  PGPASSWORD="${LS_PG_PASSWORD:-postgres}" "$bin/psql" -h localhost -p "$port" -U "$user" \
    -d "${LS_PG_DB:-$user}" -Atc 'select version()'
fi

if [ "${LS_REDIS:-false}" = true ]; then
  port="${LS_REDIS_PORT:-6379}"
  if ! command -v redis-server >/dev/null; then
    # Hosted ubuntu-24.04 only (the -home image bakes it; its pods have
    # no sudo). The package starts a system service on 6379: stop it.
    if ! sudo -n true 2>/dev/null; then
      echo "::error::redis-server is not installed and sudo is unavailable"; exit 1
    fi
    sudo apt-get update -qq
    sudo DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends redis-server >/dev/null
    sudo systemctl disable --now redis-server >/dev/null 2>&1 || true
  fi
  redis-server --port "$port" --bind 127.0.0.1 --save '' --appendonly no \
    --daemonize yes --dir "$root" --logfile "$root/redis-$port.log" --pidfile "$root/redis-$port.pid"
  for _ in $(seq 1 30); do
    if [ "$(redis-cli -p "$port" ping 2>/dev/null)" = PONG ]; then break; fi
    sleep 1
  done
  [ "$(redis-cli -p "$port" ping)" = PONG ] || { cat "$root/redis-$port.log" >&2; exit 1; }
  redis-server --version
fi
