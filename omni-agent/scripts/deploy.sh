#!/usr/bin/env bash
# 部署單一服務到線上：測試＋資料庫結構比對 → build → 等沒有進行中的 turn → 只重啟該服務 → 等健康 → 核對版本。
# 任何一步失敗就停。不會套 migration，也不會自動退版（會印出退版指令）。
# 用法：scripts/deploy.sh <gateway|brain|skills|sandbox|agy>
set -u
cd "$(dirname "$0")/.." || exit 1
SVC="${1:-}"
case "$SVC" in
    gateway | brain | skills | sandbox | agy) ;;
    *) echo "用法：$0 <gateway|brain|skills|sandbox|agy>" >&2; exit 2 ;;
esac
CTR="omni-agent-$SVC-1" IMG="docker.io/library/omni-agent-$SVC"   # 要寫全名：短名稱會標到 localhost/，compose 用不到
LOG="$(mktemp -d)" || exit 1
trap 'rm -rf "$LOG"' EXIT
die() { echo "✗ $*" >&2; exit 1; }

[ -z "$(git status --porcelain -- "$SVC")" ] || echo "注意：$SVC/ 有未 commit 的改動，會一起部署"

echo "==> 測試與資料庫結構比對"
scripts/test.sh >"$LOG/test" 2>&1 & t=$!
scripts/check-drift.sh db >"$LOG/db" 2>&1 & d=$!
ok=1
wait $t || { ok=; cat "$LOG/test"; }
wait $d || { ok=; cat "$LOG/db"; }
[ -n "$ok" ] || die "測試或資料庫比對沒過，沒有部署"

echo "==> build $SVC"
old="$(podman inspect -f '{{.Image}}' "$CTR")" || die "找不到容器 $CTR"
podman compose build "$SVC" >"$LOG/build" 2>&1 || { tail -30 "$LOG/build"; die "build 失敗，線上沒有動"; }
new="$(podman image inspect -f '{{.Id}}' "$IMG:latest")" || die "找不到 image $IMG"
rollback="podman tag $IMG:previous $IMG:latest && podman compose up -d --no-deps $SVC"
[ "$old" = "$new" ] || podman tag "$old" "$IMG:previous" || die "無法保留舊版 image，沒有重啟"

echo "==> 等進行中的 turn 結束（最多 60 秒）"
busy=
for _ in $(seq 30); do
    busy="$(podman exec omni-agent-postgres-1 sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "select count(*) from turns where status in ('\''assembling'\'','\''processing'\'')"')" || die "查不到 turn 狀態，沒有重啟"
    [ "$busy" = 0 ] && break
    sleep 2
done
[ "$busy" = 0 ] || die "還有 $busy 個 turn 在處理，沒有重啟；稍後再跑一次"

echo "==> 重啟 $SVC"
podman compose up -d --no-deps "$SVC" >"$LOG/up" 2>&1 || { cat "$LOG/up"; die "啟動失敗。退版：$rollback"; }

healthy() {
    [ "$(podman inspect -f '{{.State.Running}} {{.Image}}' "$CTR" 2>/dev/null)" = "true $new" ] || return 1
    case "$SVC" in
        gateway) curl -fsS -m 3 "http://$(podman port "$CTR" 8086/tcp | head -1 | sed 's/^0\.0\.0\.0/127.0.0.1/')/health" ;;
        skills) podman exec "$CTR" wget -qO- -T 3 http://127.0.0.1:8001/health ;;
        brain) podman exec "$CTR" python -c 'import urllib.request as u; u.urlopen("http://127.0.0.1:8000/health", timeout=3)' ;;
        *) podman exec "$CTR" curl -fsS -m 3 http://127.0.0.1:8000/health ;;
    esac >/dev/null 2>&1
}
up=
for _ in $(seq 60); do healthy && { up=1; break; }; sleep 1; done
if [ -z "$up" ]; then
    podman logs --tail 30 "$CTR"
    die "$SVC 60 秒內沒有恢復健康。退版：$rollback"
fi

echo "==> 核對版本"
scripts/check-drift.sh "$SVC" || die "已啟動，但版本對不上"
echo "✓ $SVC 部署完成"
[ "$old" = "$new" ] && echo "（image 和線上相同，容器沒有重啟）" || echo "退版：$rollback"
