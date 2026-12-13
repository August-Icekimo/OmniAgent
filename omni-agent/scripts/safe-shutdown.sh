#!/usr/bin/env bash
# 重啟/關機前的安全關閉：先停入口（gateway），再停 brain，
# 最後 CHECKPOINT 並停 postgres，避免 WAL 非正常關閉。
set -u
cd "$(dirname "$0")/.." || exit 1

PGUSER="${POSTGRES_USER:-omni}"
PGDB="${POSTGRES_DB:-omni_agent}"
PG=omni-agent-postgres-1

echo "==> 停止 gateway（不再接收新訊息）"
podman compose stop -t 30 gateway

echo "==> 停止 brain（等待進行中的 turn 結束）"
podman compose stop -t 60 brain

echo "==> 停止 skills / sandbox / searxng / agy"
podman compose stop -t 20 skills sandbox searxng agy

if podman ps --format '{{.Names}}' | grep -qx "$PG"; then
  echo "==> postgres CHECKPOINT"
  podman exec "$PG" psql -U "$PGUSER" -d "$PGDB" -c "CHECKPOINT;" || echo "警告：CHECKPOINT 失敗，仍繼續停止"
  echo "==> 停止 postgres（fast shutdown，最多等 60s）"
  podman compose stop -t 60 postgres
fi

echo "==> 結果"
podman ps -a --filter name=omni-agent --format '{{.Names}}\t{{.Status}}'
echo "完成，可安全重啟。"
