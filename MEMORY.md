# Codex 專案記憶 — OmniAgent

用途為 Codex 跨工作階段的開發脈絡、使用者偏好與經驗累積。工程規範以 [omni-agent/AGENT.md](omni-agent/AGENT.md) 為準，功能需求與開發紀錄依循 [WORKFLOW.md](WORKFLOW.md)。

## 使用者與協作脈絡

- 2026-12-23：Icekimo 說明此專案原本以 Claude 為主要開發代理人，並同意建立 Codex 專用入口與持久化記憶。應繼承既有的專案知識與協作流程。
- 專案使用繁體中文的 commit message，格式為 `<type>(<scope>): <description>`。參考 [Claude Code supplement](omni-agent/CLAUDE.md)。

## 已確認的專案知識

- Cindy 是服務全體家庭成員的 HomeLab AI 管家；核心架構為 Go Gateway、Python FastAPI + LangGraph Brain，以及 PostgreSQL + pgvector 單一資料層。
- 人格由 [SOUL.md](omni-agent/SOUL.md) 定義，開發工作遵循 OpenSpec 與 WIP=1 規範。
- 2026-12-23：根目錄的 README 對模型路由仍保留較早的描述。模型設定應查閱 [routing_config.json](omni-agent/brain/config/routing_config.json)，目前設定的 fallback 順序為 ChatGPT、Gemini、Claude。實際可用性需依運行環境確認。

## 開發脈絡（2026-12-23）

- 當時最新的 sprint 紀錄為 [2026-W49](omni-agent/openspec/backlog/sprints/2026-W49.md)，其中模型設定單一來源已完成歸檔，群組對話參與仍待實機驗收，Local LLM 退役決策已延長觀察期。
- 重新開始工作時，查閱最新 sprint、相關 change 文件、Git 歷史及實際程式碼，確認目前狀態。
