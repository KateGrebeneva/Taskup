#!/bin/sh
# Сквозная проверка без Docker. Нужны go, g++, libssl-dev, redis-server, PostgreSQL, python3.
# ВНИМАНИЕ: очищает локальный Redis на порту 6379 (запускается свой экземпляр).
set -e
cd "$(dirname "$0")/.."
if redis-cli ping >/dev/null 2>&1; then echo "Порт 6379 занят: остановите свой Redis"; exit 1; fi
mkdir -p bin
for s in auth core web mcp; do go build -o bin/$s ./cmd/$s; done
make -C telegram && mv telegram/bot bin/bot
export WEB_SECRET=w1 TG_SECRET=t1 MCP_SECRET=m1 DEV_LOGIN=1 ADMIN_EMAILS=alice@dev.local TG_TOKEN=x TG_API=http://127.0.0.1:9999
redis-server --port 6379 --save '' --daemonize yes >/dev/null
sleep 1
# временный PostgreSQL на порту 55432 с паролем (проверяет и вход SCRAM)
PGBIN=$(ls -d /usr/lib/postgresql/*/bin | tail -1)
PGDIR=$(mktemp -d)
AS=""
if [ "$(id -u)" = 0 ]; then chown postgres "$PGDIR"; AS="runuser -u postgres --"; fi
echo secret > "$PGDIR.pw"; chmod 644 "$PGDIR.pw"
$AS $PGBIN/initdb -D "$PGDIR/data" -U taskup --pwfile="$PGDIR.pw" --auth=scram-sha-256 -E UTF8 >/dev/null
$AS $PGBIN/pg_ctl -D "$PGDIR/data" -o "-p 55432 -k $PGDIR" -l "$PGDIR/log" -w start >/dev/null
export DATABASE_URL=postgres://taskup:secret@127.0.0.1:55432/postgres PGPASSWORD=secret
python3 tests/stack.py & PIDS=$!
for s in auth core web mcp; do bin/$s 2>bin/$s.log & PIDS="$PIDS $!"; sleep 1; done
bin/bot puller & PIDS="$PIDS $!"
bin/bot worker & PIDS="$PIDS $!"
trap 'kill $PIDS; redis-cli shutdown nosave; $AS $PGBIN/pg_ctl -D "$PGDIR/data" stop >/dev/null' EXIT
sleep 1
python3 tests/e2e.py
