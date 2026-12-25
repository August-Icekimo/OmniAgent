#!/usr/bin/env bash
# 比對線上與 repo 是否一致：資料庫結構 vs db/migrations、容器裡的程式 vs 工作目錄。
# 對線上只讀；不重啟、不套 migration、不改 image tag。有不一致時結束碼為 1。
# 用法：scripts/check-drift.sh [db|gateway|brain|skills|sandbox|agy ...]   不給參數＝全部
set -u
cd "$(dirname "$0")/.." || exit 1
ALL=(db gateway brain skills sandbox agy)
[ $# -gt 0 ] || set -- "${ALL[@]}"
for t in "$@"; do
    [[ " ${ALL[*]} " == *" $t "* ]] || { echo "不認得：$t（可用：${ALL[*]}）" >&2; exit 2; }
done
TMP="$(mktemp -d)" || exit 1
trap 'rm -rf "$TMP"' EXIT

SCHEMA_SQL="
select 'column '||table_name||'.'||column_name||' '||data_type||' null='||is_nullable||' default='||coalesce(column_default,'')
  from information_schema.columns where table_schema='public'
union all select indexdef from pg_indexes where schemaname='public'
union all select 'constraint '||conrelid::regclass||' '||conname||' '||pg_get_constraintdef(oid)
  from pg_constraint where connamespace='public'::regnamespace
order by 1"

check_db() {
    podman exec omni-agent-postgres-1 sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "$1"' _ "$SCHEMA_SQL" >"$TMP/db.live" || return 1
    SCHEMA_SQL="$SCHEMA_SQL" scripts/with-test-db.sh bash -c \
        'podman exec "$TEST_PG_CONTAINER" psql -v ON_ERROR_STOP=1 -U test -d omni_test -Atc "$SCHEMA_SQL"' >"$TMP/db.repo" || return 1
    [ -s "$TMP/db.live" ] && [ -s "$TMP/db.repo" ] || { echo "讀不到資料庫結構"; return 1; }
    diff -U0 --label 線上 --label db/migrations "$TMP/db.live" "$TMP/db.repo" | grep -v '^@@'
    [ "${PIPESTATUS[0]}" = 0 ] || { echo "「+」是 migration 有、線上沒有（多半漏套）；「-」是只在線上有"; return 1; }
}

# Python 服務：逐檔比對 hash（brain/config 是掛載進去的，內容必定相同，另看有沒有重啟）
check_python() {
    local svc="$1" list='find . -type f -not -path "*/__pycache__/*" -not -path "./config/*" -not -name Dockerfile -not -name "test_*.py" -exec sha256sum {} +'
    podman exec -w /app "omni-agent-$svc-1" sh -c "$list" | LC_ALL=C sort -k2 >"$TMP/$svc.live"
    [ "${PIPESTATUS[0]}" = 0 ] && [ -s "$TMP/$svc.live" ] || { echo "讀不到容器裡的檔案"; return 1; }
    (cd "$svc" && sh -c "$list") | LC_ALL=C sort -k2 >"$TMP/$svc.repo"
    # sandbox／agy 的 Dockerfile 只 COPY 部分檔案；test_*.py 已排除
    diff <(awk '{print $2, $1}' "$TMP/$svc.live") <(awk '{print $2, $1}' "$TMP/$svc.repo") |
        awk '/^[<>]/ {print $2}' | sort -u >"$TMP/$svc.diff"
    [ -s "$TMP/$svc.diff" ] || return 0
    echo "這些檔案和容器裡的不同（需要重新部署）："; sed 's/^/  /' "$TMP/$svc.diff"
    return 1
}

# Go 服務：用同一份 Dockerfile 重新編譯，比對執行檔 hash（同樣的程式碼與工具鏈會編出相同的檔案）
check_go() {
    local svc="$1" built="$2" live="$3" cache="${XDG_CACHE_HOME:-$HOME/.cache}/omni-agent/$1" id a b
    mkdir -p "$cache/build" "$cache/mod" || return 1
    id="$(podman build -q --target builder -v "$cache/build:/root/.cache/go-build" -v "$cache/mod:/go/pkg/mod" "$svc" 2>"$TMP/$svc.err")" ||
        { echo "編譯失敗："; tail -5 "$TMP/$svc.err"; return 1; }
    a="$(podman run --rm --network none --entrypoint sha256sum "$id" "$built" | cut -d' ' -f1)"
    b="$(podman exec "omni-agent-$svc-1" sha256sum "$live" | cut -d' ' -f1)"
    [ -n "$a" ] && [ -n "$b" ] || { echo "讀不到執行檔"; return 1; }
    [ "$a" = "$b" ] || { echo "執行檔和目前程式碼編出來的不同（需要重新部署）"; return 1; }
}

check() {
    case "$1" in
        db) check_db ;;
        gateway) check_go gateway /gateway /root/gateway ;;
        skills) check_go skills /app/skills-server /root/skills-server ;;
        brain)
            local rc=0
            check_python brain || rc=1
            if [ -n "$(find brain/config -type f -not -path '*/__pycache__/*' -newermt "$(podman inspect -f '{{.State.StartedAt.Format "2006-01-02T15:04:05Z07:00"}}' omni-agent-brain-1)")" ]; then
                echo "brain/config 在 brain 啟動後改過（需要重啟才會生效）"; rc=1
            fi
            return $rc ;;
        *) check_python "$1" ;;
    esac
}

pids=()
for t in "$@"; do check "$t" >"$TMP/out.$t" 2>&1 & pids+=($!); done
rc=0 i=0
for t in "$@"; do
    if wait "${pids[$i]}"; then echo "一致    $t"; else echo "不一致  $t"; sed 's/^/    /' "$TMP/out.$t"; rc=1; fi
    i=$((i + 1))
done
exit $rc
