"""A thin helper for writing Footman plugins in Python.

It sits on the official MCP SDK (the ``mcp`` package) and adds what a Footman
plugin needs on top of MCP: the handshake announcement, settings, tools with a
permission level, the ``footman/*`` extensions, a setup entry point and a
fake host for tests (``footman_plugin.testing``).
"""

from mcp.server.mcpserver import Context

from ._config import Config, ConfigError, env_name
from ._host import ExtensionUnavailable, Host, HostError, Notified
from ._plugin import Permission, Plugin

__all__ = [
    "Config",
    "ConfigError",
    "Context",
    "ExtensionUnavailable",
    "Host",
    "HostError",
    "Notified",
    "Permission",
    "Plugin",
    "env_name",
]
