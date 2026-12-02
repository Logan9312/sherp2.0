from pathlib import Path
import tomllib
from typing import Any

DEFAULT_CONFIG_PATH = Path("bot_config.toml")

__LOADED_CONFIG: dict[str, Any] | None = None


def load_config(path: str | Path = DEFAULT_CONFIG_PATH) -> dict[str, Any]:
    try:
        with open(path, "rb") as f:
            return tomllib.load(f)
    except FileNotFoundError:
        return {}


def reset_config_cache() -> None:
    global __LOADED_CONFIG
    __LOADED_CONFIG = None


def get_config() -> dict[str, Any]:
    global __LOADED_CONFIG
    if __LOADED_CONFIG is not None:
        return __LOADED_CONFIG

    __LOADED_CONFIG = load_config(DEFAULT_CONFIG_PATH)
    return __LOADED_CONFIG
