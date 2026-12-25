#!/usr/bin/env bash
# 開一個拋棄式 PostgreSQL（資料在記憶體、套完 db/migrations 全部檔案），把連線字串放進
# TEST_DATABASE_URL 後執行指令，結束時不論成敗都移除容器。不讀 .env、不碰正式資料庫。
# 用法：scripts/with-test-db.sh go -C gateway test ./internal/forwarder/
# 手動查看：scripts/with-test-db.sh bash -c 'psql "$TEST_DATABASE_URL"'（需本機有 psql）
set -u
[ $# -gt 0 ] || { echo "用法：$0 <指令> [參數...]" >&2; exit 2; }

MIGRATIONS="$(cd "$(dirname "$0")/../db/migrations" && pwd)" || exit 1
IMAGE="${TEST_PG_IMAGE:-docker.io/pgvector/pgvector:pg18-trixie}"   # 與 compose.yml 的 postgres 一致
NAME="omni-test-pg-$$"

trap 'podman rm -f -v -t 0 "$NAME" >/dev/null 2>&1' EXIT
trap 'exit 130' INT TERM

# port 只綁本機、由系統挑空的
podman run -d --name "$NAME" -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql \
    -e POSTGRES_USER=test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=omni_test \
    -v "$MIGRATIONS:/docker-entrypoint-initdb.d:ro" "$IMAGE" >/dev/null || exit 1

# 初始化期間只開 unix socket，TCP 通了才代表 migration 全部套完；migration 失敗容器會直接結束
ready=
for _ in $(seq 120); do
    if podman exec "$NAME" pg_isready -q -h 127.0.0.1 -U test -d omni_test 2>/dev/null; then ready=1; break; fi
    [ "$(podman inspect -f '{{.State.Running}}' "$NAME" 2>/dev/null)" = true ] || break
    sleep 0.5
done
if [ -z "$ready" ]; then
    echo "測試資料庫沒有起來（多半是 migration 有錯）：" >&2
    podman logs --tail 20 "$NAME" >&2
    exit 1
fi

# TEST_PG_CONTAINER：給在容器裡跑的測試共用網路用（podman run --network container:...）
TEST_PG_CONTAINER="$NAME" TEST_DATABASE_URL="postgres://test:test@$(podman port "$NAME" 5432/tcp)/omni_test?sslmode=disable" "$@"
