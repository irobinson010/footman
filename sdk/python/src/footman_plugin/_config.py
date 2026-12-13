"""Settings the host passes to the plugin as FOOTMAN_CONFIG_* variables."""

from __future__ import annotations

import json
import os
import re
from collections.abc import Mapping

PREFIX = "FOOTMAN_CONFIG_"


class ConfigError(Exception):
    """A setting is missing or is not the type its manifest declares."""


def env_name(key: str) -> str:
    """The variable that carries ``key``: upper case, every other character ``_``."""
    return PREFIX + re.sub(r"[^A-Za-z0-9]", "_", key).upper()


class Config:
    """The plugin's own settings, read from the environment the host built.

    A key the user did not set and that has no default in the manifest is
    absent, so every getter takes a default.
    """

    def __init__(self, env: Mapping[str, str] | None = None) -> None:
        self._env = os.environ if env is None else env

    def has(self, key: str) -> bool:
        return env_name(key) in self._env

    def get(self, key: str, default: str | None = None) -> str | None:
        """The value as written, or ``default``."""
        return self._env.get(env_name(key), default)

    def require(self, key: str) -> str:
        """The value, or a :class:`ConfigError` that says how to set it."""
        value = self.get(key)
        if value is None:
            raise ConfigError(f"the setting {key!r} is not set; run `footman plugin setup <plugin>`")
        return value

    def get_bool(self, key: str, default: bool = False) -> bool:
        value = self.get(key)
        if value is None:
            return default
        if value in ("true", "false"):
            return value == "true"
        raise ConfigError(f"the setting {key!r} should be true or false, not {value!r}")

    def get_int(self, key: str, default: int | None = None) -> int | None:
        value = self.get(key)
        if value is None:
            return default
        try:
            return int(value)
        except ValueError:
            raise ConfigError(f"the setting {key!r} should be a whole number") from None

    def get_float(self, key: str, default: float | None = None) -> float | None:
        value = self.get(key)
        if value is None:
            return default
        try:
            return float(value)
        except ValueError:
            raise ConfigError(f"the setting {key!r} should be a number") from None

    def get_list(self, key: str, default: list[str] | None = None) -> list[str]:
        """A ``string-list`` setting, which the host writes as a JSON array."""
        value = self.get(key)
        if value is None:
            return list(default or [])
        try:
            data = json.loads(value)
        except ValueError:
            data = None
        if not isinstance(data, list) or not all(isinstance(x, str) for x in data):
            raise ConfigError(f"the setting {key!r} should be a list of strings")
        return data
