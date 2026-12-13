"""Check the plugin's tools against its footman.toml."""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Any

if sys.version_info >= (3, 11):
    import tomllib
else:  # pragma: no cover
    import tomli as tomllib

PERMISSIONS = ("read", "act", "destructive", "outward")


def manifest_tools(path: str | Path) -> dict[str, str]:
    """``{tool name: permission}`` from the ``[[tools]]`` tables of a manifest."""
    with open(path, "rb") as f:
        data: dict[str, Any] = tomllib.load(f)
    out: dict[str, str] = {}
    for t in data.get("tools", []):
        out[str(t.get("name", ""))] = str(t.get("permission", ""))
    return out
