#!/usr/bin/env bash
# run-integration.sh — e2e-тесты Go API: Postgres + mock Node bridge + Go.
#
# Требуется: Go (PATH), Node 18+, psql и запущенный PostgreSQL.
# По умолчанию берёт portable-кластер из /tmp/pg17 (порт 5433) —
# поменяйте переменные ниже под своё окружение.
set -euo pipefail

export PATH=/tmp/gotest/go/bin:$PATH
REPO="$(cd "$(dirname "$0")/../.." && pwd)"
export JWT_SECRET="integration_test_secret_0123456789_abcdef0123456789"
export DATABASE_URL="postgres://chesshome@127.0.0.1:5433/chesshome"
export INTERNAL_BRIDGE_SECRET="bridge_test_secret_0123456789abcdef"
export BROADCAST_PUSH_KEY="broadcast_push_key_test"
export DURKA_ADMIN_KEY="durka_admin_key_test"
export GO_API_PORT=8082
export NODE_INTERNAL_URL="http://127.0.0.1:10010"
export MOCK_BRIDGE_PORT=10010
export MOCK_BRIDGE_URL="http://127.0.0.1:10010"

PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done
}
trap cleanup EXIT

# 1) PostgreSQL (portable, порт 5433)
if ! /tmp/pg17/bin/pg_ctl -D /tmp/pgdata status >/dev/null 2>&1; then
  /tmp/pg17/bin/pg_ctl -D /tmp/pgdata -l /tmp/pg.log -o "-p 5433 -c listen_addresses=127.0.0.1" start >/dev/null
fi
# Свежая схема
/tmp/pg17/bin/psql -h 127.0.0.1 -p 5433 -U chesshome -d chesshome -q -f "$REPO/scripts/go-integration/test-schema.sql"

# 2) Mock Node bridge
node "$REPO/scripts/go-integration/mock-node-bridge.js" &
PIDS+=($!)
sleep 0.4

# 3) Go API
cd "$REPO/go-service"
go build -o /tmp/chesshome-go-test . 
/tmp/chesshome-go-test &
PIDS+=($!)

# Ждём готовности API
for i in $(seq 1 50); do
  if curl -s -o /dev/null "http://127.0.0.1:8082/api/durka/leaderboard"; then break; fi
  sleep 0.2
done

# 4) Тесты
node "$REPO/scripts/go-integration/integration-test.mjs"
