#!/usr/bin/env bash
# 一次跑完所有離線測試：gateway（Go）＋ brain（在 brain image 裡、斷網、repo 唯讀掛載）。
# 需要資料庫的測試用拋棄式 PostgreSQL（with-test-db.sh），不碰正式資料庫與執行中的容器。
# 測的是工作目錄的程式碼；image 只提供 Python 相依套件，
# 改了 brain/requirements.txt 要先 rebuild。需要外部服務的測試見 AGENT.md「Testing」。
# 用法：scripts/test.sh        換 image：BRAIN_IMAGE=... scripts/test.sh
set -u
REPO="$(cd "$(dirname "$0")/../.." && pwd)" || exit 1
IMAGE="${BRAIN_IMAGE:-omni-agent-brain:latest}"
failed=() names=() pids=()
LOGS="$(mktemp -d)" || exit 1
trap 'rm -rf "$LOGS"' EXIT

# 各項彼此獨立，同時跑；輸出先存檔，最後依序印出
run() {
    local name="$1"; shift
    "$@" >"$LOGS/${#names[@]}" 2>&1 &
    pids+=($!)
    names+=("$name")
}

in_brain() {
    podman run --rm --network none -v "$REPO:/repo:ro" -w /repo --entrypoint python "$IMAGE" -B "$@"
}

# 需要資料庫的 brain 測試：共用拋棄式 PostgreSQL 容器的網路
in_brain_db() {
    "$REPO/omni-agent/scripts/with-test-db.sh" bash -c '
        repo="$1" image="$2"; shift 2
        podman run --rm --network "container:$TEST_PG_CONTAINER" \
            -e TEST_DATABASE_URL=postgres://test:test@127.0.0.1:5432/omni_test \
            -v "$repo:/repo:ro" -w /repo --entrypoint python "$image" -B "$@"' _ "$REPO" "$IMAGE" "$@"
}

# -count=1：不吃快取
run "gateway" "$REPO/omni-agent/scripts/with-test-db.sh" go -C "$REPO/omni-agent/gateway" test -count=1 ./...

if podman image exists "$IMAGE"; then
    for t in confirm_cases confirm_safety reply_options reply_sanitize router terminal; do
        run "test_$t.py" in_brain "test_$t.py"
    done
    run "test_turn_failures.py" in_brain_db test_turn_failures.py
    # 其餘部分要外網與 Gemini 額度，這裡只跑純邏輯
    run "test_video_fetch.py（unit）" in_brain -c 'import test_video_fetch as t; t.unit()'
else
    echo "找不到 image $IMAGE，brain 測試沒有跑（先 podman compose build brain）" >&2
    failed+=("brain（沒跑）")
fi

for i in "${!names[@]}"; do
    wait "${pids[$i]}" || failed+=("${names[$i]}")
    echo "==> ${names[$i]}"
    cat "$LOGS/$i"
done

echo
if [ ${#failed[@]} -gt 0 ]; then
    printf '失敗：%s\n' "${failed[@]}"
    exit 1
fi
echo "全部通過"
