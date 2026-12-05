import json
import logging
import os
from typing import Any, Dict

logger = logging.getLogger(__name__)

# model id 的唯一來源是 routing_config.json；程式碼不留任何預設值（CLAUDE.md：Never hardcode model names）。
# 缺檔／壞檔／缺必要欄位一律 raise，讓 brain 啟動失敗並在 log 指出原因，
# 不再靜默退回一份會過期的內建預設（W38 曾因此漏改）。
CONFIG_PATH = os.path.join(os.path.dirname(__file__), "routing_config.json")


class RoutingConfigError(RuntimeError):
    """routing_config.json 缺檔、JSON 錯誤或缺必要欄位。"""


def _validate(config: Dict[str, Any], path: str) -> None:
    providers = config.get("providers")
    if not isinstance(providers, dict) or not providers:
        raise RoutingConfigError(f"{path}: 缺少 providers")
    for name, cfg in providers.items():
        if not isinstance(cfg, dict) or not cfg.get("model"):
            raise RoutingConfigError(f"{path}: providers.{name}.model 未設定")
    if not (config.get("embedding") or {}).get("model"):
        raise RoutingConfigError(f"{path}: embedding.model 未設定")


def load_routing_config(path: str | None = None) -> Dict[str, Any]:
    """載入並驗證路由設定檔；任何問題都 raise RoutingConfigError。"""
    path = path or CONFIG_PATH
    try:
        with open(path, "r", encoding="utf-8") as f:
            config = json.load(f)
    except FileNotFoundError:
        raise RoutingConfigError(f"{path}: 檔案不存在") from None
    except json.JSONDecodeError as e:
        raise RoutingConfigError(f"{path}: JSON 格式錯誤（第 {e.lineno} 行第 {e.colno} 欄：{e.msg}）") from None
    _validate(config, path)
    return config


def get_embedding_model() -> str:
    return load_routing_config()["embedding"]["model"]
