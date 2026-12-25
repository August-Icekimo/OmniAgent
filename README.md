# OmniAgent (全能家管代理人)

OmniAgent 是一個基於 Go 與 Python 混合架構的多平台 AI 代理系統，旨在整合家庭私有雲 (HomeLab) 服務、通訊軟體 (LINE, Telegram) 以及最強大的大腦 (Claude/Gemini) 來實現主動式的家庭生活管理。

## 核心架構

本專案採用三層核心架構 (Logical Architecture)，並部署於跨裝置的 HomeLab 節點中。

### 1. 邏輯架構 (Three Tiers)

1.  **Security Gateway (安全閘道)**: 處理外部流量、WAF 過慮與身分驗證。
2.  **The Senses (感知閘道)**: 接收 Webhooks、轉換訊息協定並進行系統壓力管理。
3.  **The Brain (核心大腦)**: 運行 LangGraph 狀態機、處理記憶檢索、調度 LLM 並執行 MCP Skills。

### 2. 物理部署 (Three Nodes)

*   **Synology NAS (Frontend)**: 運行 Security Gateway (Caddy + Coraza WAF)。
*   **Debian 13 Node (主力運算)**: 運行 The Senses, The Brain 與 The Hippocampus (PostgreSQL)。
*   **Mac Mini M4 (推論效能)**: 運行 mlx-lm 提供本地端 OpenAI-compatible API。

```mermaid
graph TD
    subgraph "Synology NAS (Security Gateway)"
        EXT["外部流量 (LINE, TG, etc.)"]
        CADDY["Caddy + WAF"]
        CADDY -- "過濾後流量" --> SENSES
    end

    subgraph "Debian Node (Senses & Brain)"
        SENSES["The Senses (Go)"]
        BRAIN["The Brain (Python)"]
        DB[("The Hippocampus<br/>(PostgreSQL + pgvector)")]
        
        SENSES -- "StandardMessage" --> DB
        DB -- "SKIP LOCKED" --> BRAIN
        BRAIN -- "對話狀態/記憶" --> DB
    end

    subgraph "Mac Mini M4 (Local MLX)"
        MLX["mlx-lm (Local LLM)"]
    end

    subgraph "Cloud LLM (Optional)"
        CHATGPT["ChatGPT (OpenAI)"]
        CLAUDE["Claude (Anthropic)"]
        GEMINI["Gemini (Google)"]
    end

    %% 流程
    SENSES -- "即時回應" --> CADDY
    BRAIN -- "驅動技能" --> SKILLS["MCP Skills<br/>(HomeAssistant/Proxmox/WoL)"]
    BRAIN -- "網路搜尋" --> SEARXNG["SearXNG<br/>(自架、內網)"]
    BRAIN -- "終端機命令" --> SANDBOX["Sandbox<br/>(受限容器、內網)"]
    BRAIN -- "智慧路由" --> MLX
    BRAIN -- "智慧路由" --> CHATGPT
    BRAIN -- "智慧路由" --> CLAUDE
    BRAIN -- "智慧路由" --> GEMINI
    CADDY -- "加密推送" --> EXT
```

## 核心功能

1.  **多平台統一身份 (Unified Identity)**: 透過 `users` 表格與 `The Hippocampus`，將不同平台的 `line_id` 與 `telegram_id` 綁定至同一個用戶，實現跨平台的上下文記憶與權限控管。
2.  **層次化記憶系統 (Memory System)**:
    *   **短期記憶**: 存儲最近的對話上下文於 `conversations` 表。
    *   **長期記憶**: 透過 `pgvector` 與 `Embedding` 實現語意召回，自動摘要家人的偏好與重要瑣事。
3.  **智慧模型路由 (ModelRouter)**: 內建原廠 SDK 適配器（ChatGPT, Gemini, Claude, Local MLX），依 `brain/config/routing_config.json` 的順序自動換手（目前為 ChatGPT → Gemini → Claude），支援 Prompt/Context Caching 且具備自動模型升級策略 (Escalation Strategy)。
4.  **靈魂與人格注入 (SoulLoader)**: 透過 `SOUL.md` 與資料庫動態載入，定義 AI 的人格與情緒模組，讓回應具備一致且獨特的人格特質。
5.  **自適應壓力感應 (StressManager)**: Go Gateway 監控系統負載，動態調整處理策略 (Graceful Degradation 或 Model Escalation)。
6.  **即時網路搜尋 (Web Search)**: 透過自架的 SearXNG（內網限定）查詢新聞、天氣、時事等即時資訊，避免模型憑舊知識臆測。
7.  **終端機技能 (Terminal Skill)**: 在獨立的受限沙箱容器執行 shell 命令查看系統狀態。僅限管理者本人 (`role=admin`)；安全唯讀命令 (allowlist) 免確認直接執行，其餘命令需先確認，危險命令一律阻擋。沙箱為唯讀檔案系統、非 root、不持有任何 secret、僅內網可達。
8.  **安全與隱私**: 全機地端部署 (Self-hosted)，核心資料與狀態均存在本地 PostgreSQL，對外通訊皆經過加密並受 WAF 保護。


## 快速開始

### 1. 建立專案結構
若您是第一次部署，請在專案根目錄執行初始化腳本：
```bash
bash init-omni-agent.sh ./my-omni-agent
cd ./my-omni-agent
```

### 2. 配置環境變數
將 `.env.example` 複製為 `.env` 並填入您的金鑰：
```bash
cp .env.example .env
# 編輯 .env 填入 ANTHROPIC_API_KEY, TELEGRAM_BOT_TOKEN 等
```

### 3. 啟動服務
本專案全面使用 Podman (或 Docker) 容器化管理：
```bash
podman compose up -d --build
```

### 4. 驗證
*   **Gateway**: `curl http://localhost:8086/health`
*   **Brain**: `curl http://localhost:8000/health`

## 測試與部署
在 `omni-agent/` 目錄下執行：
```bash
scripts/test.sh               # 跑完所有離線測試
scripts/check-drift.sh        # 唯讀比對：線上的資料庫結構與程式是否和 repo 一致
scripts/deploy.sh <service>   # 測試、build、只重啟單一服務並核對版本
```
細節請參閱 [AGENT.md](omni-agent/AGENT.md) 的 Operations 章節。

## 開發與 phase 歷程
詳細的開發歷程、測試結果與技術規格請參閱 `docs/` 資料夾下的 walkthrough 與 feature 文件。

專案長期規劃與各 Phase 主題請參閱 [ROADMAP.md](omni-agent/openspec/backlog/ROADMAP.md)。
