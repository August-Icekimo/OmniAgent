---
slug: model-config-single-source
status: in-progress
domain: llm
size: S
priority: P1
created: 2026-12-05
---

# Model 設定單一來源與能力參數化

## Why
各家預設模型每幾週就換一次（例：ChatGPT 預設已變 Sol-6.2，我們仍釘 `gpt-6.1-sol`）。目前 model id 散在三處（`routing_config.json`、`config_loader.py` DEFAULT_CONFIG、各 client 建構子預設值），換一次要改三處、W38 已漏過一次；config 打包進 image，換 model 要重 build；真正會炸的是模型能力差異（claude-sonnet-5 拒收 temperature、SIWC 路徑不收 temperature/max_tokens），目前寫死在 client 程式碼。

## What (high-level)
- model id 只存在 `routing_config.json` 一處；client／DEFAULT_CONFIG 不再各留一份會過期的預設值（缺設定即明確報錯）。
- config 改為 volume 掛載，換 model = 改 JSON + restart brain，不必 rebuild。
- provider 設定可宣告模型能力（如 `supports_temperature`、是否送 `max_tokens`），client 依設定組參數，不靠寫死。
- 維持「釘版、不自動跟預設升級」原則；升級是改一行 JSON 的有意識動作，preflight 負責提醒退役。

## Acceptance hints
- `grep` model id 字串，程式碼（非 config、非測試）零命中。
- 只改 `routing_config.json` 的 chatgpt model 並 restart brain（不 build），新 model 生效且 preflight 通過。
- 對拒收 temperature 的 model 設 `supports_temperature: false`，實機呼叫不再 400。
- 實機驗證 SIWC 端點上 Sol-6.2 的正確 model id，決定是否升級。

## Decisions（2026-12-05 groom）
- 能力旗標先放 **provider 層**；同 provider 的 upgrade_model 真有差異時再加 per-model 覆寫。
- `agy/` 的 `AGY_MODEL` **不納入**（獨立服務、已是環境變數），本卡不動。
- Sol-6.2 的 SIWC model id 列為 apply 第一步實打確認；是否把 chatgpt 升到 Sol-6.2 屬 routing_config provider 變更，**改前先問 admin**。

## Open questions

## Links
- Related: model-endoflife-preflight-check（已歸檔，preflight 機制）
- Related spec: openspec/specs/llm/spec.md
