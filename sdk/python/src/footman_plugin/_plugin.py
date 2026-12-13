"""The Plugin class: tools, settings, setup and the stdio loop."""

from __future__ import annotations

import inspect
import sys
from collections.abc import Awaitable, Callable, Sequence
from pathlib import Path
from typing import Any, Literal, TypeVar

import anyio
from mcp.server.mcpserver import Context, MCPServer
from mcp.server.stdio import stdio_server
from mcp.types import NotificationParams, ToolAnnotations

from . import _host
from ._config import Config
from ._manifest import PERMISSIONS, manifest_tools

Permission = Literal["read", "act", "destructive", "outward"]
EventHandler = Callable[[str, Any], Awaitable[None]]
F = TypeVar("F", bound=Callable[..., Any])


class _EventParams(NotificationParams):
    model_config = {"extra": "allow"}
    event: str = ""
    data: Any = None


class Plugin:
    """A Footman plugin: an MCP server that announces the Footman extensions.

    ``name`` is the plugin id from ``footman.toml``.
    """

    def __init__(self, name: str, *, version: str = "0.0.0", description: str | None = None) -> None:
        self.name = name
        self.config = Config()
        self._server = MCPServer(name, version=version, description=description)
        self._tools: dict[str, tuple[Permission, list[str]]] = {}
        self._setup: Callable[[], Any] | None = None
        self._event_handlers: dict[str, list[EventHandler]] = {}
        # The core sends footman/event as a notification while the plugin runs.
        self._low.add_notification_handler(_host.EVENT, _EventParams, self._on_event)

    @property
    def _low(self) -> Any:
        # MCPServer has no public hook for the initialize capabilities, so
        # this one private attribute is the whole coupling to the MCP SDK.
        return self._server._lowlevel_server  # pyright: ignore[reportPrivateUsage]

    # -- tools ---------------------------------------------------------

    def tool(
        self,
        permission: Permission,
        *,
        name: str | None = None,
        title: str | None = None,
        description: str | None = None,
        phrases: Sequence[str] = (),
    ) -> Callable[[F], F]:
        """Register a tool at a permission level.

        The level must be the one in ``footman.toml`` (see
        :meth:`check_manifest`). It is also sent as the MCP annotation the
        core falls back on: ``read`` is ``readOnlyHint``, ``destructive`` is
        ``destructiveHint`` and ``outward`` is ``openWorldHint``. A tool may
        take ``ctx: Context`` to reach :meth:`host`.
        """
        if permission not in PERMISSIONS:
            raise ValueError(f"permission must be one of {', '.join(PERMISSIONS)}, not {permission!r}")

        def deco(fn: F) -> F:
            tool_name = name or fn.__name__
            if tool_name in self._tools:
                raise ValueError(f"tool {tool_name!r} is already registered")
            self._tools[tool_name] = (permission, list(phrases))
            self._server.add_tool(
                fn, name=tool_name, title=title, description=description, annotations=_annotations(permission)
            )
            return fn

        return deco

    def host(self, ctx: Context) -> _host.Host:
        """The core, for ``confirm``, ``notify`` and the other extensions."""
        return _host.Host(ctx.request_context.session)

    # -- events --------------------------------------------------------

    def on_event(self, *events: str) -> Callable[[F], F]:
        """Handle bus events: ``async def handler(event, data)``. Subscribe with
        ``await plugin.host(ctx).subscribe("wake")``. With no names, it gets all."""

        def deco(fn: F) -> F:
            for e in events or ("*",):
                self._event_handlers.setdefault(e, []).append(fn)
            return fn

        return deco

    async def _on_event(self, ctx: Any, params: _EventParams) -> None:
        for h in self._event_handlers.get(params.event, []) + self._event_handlers.get("*", []):
            await h(params.event, params.data)

    # -- setup ---------------------------------------------------------

    def setup(self, fn: F) -> F:
        """Register the function ``footman plugin setup`` runs (``[setup]`` in
        the manifest is ``command = [..., "setup"]``). It runs in the user's
        terminal with the settings in ``plugin.config``; raise or ``sys.exit(1)``
        to fail. Make it safe to run again."""
        self._setup = fn
        return fn

    # -- manifest ------------------------------------------------------

    @property
    def tools(self) -> dict[str, Permission]:
        return {n: p for n, (p, _) in self._tools.items()}

    def check_manifest(self, path: str | Path) -> list[str]:
        """Problems between the registered tools and ``[[tools]]`` in the
        manifest, as plain sentences. An empty list means they match."""
        listed = manifest_tools(path)
        out: list[str] = []
        for n, (perm, _) in self._tools.items():
            if n not in listed:
                out.append(f'tool "{n}" is not in the manifest; add [[tools]] name = "{n}", permission = "{perm}"')
            elif listed[n] != perm:
                out.append(f'tool "{n}" is "{perm}" in the code but "{listed[n]}" in the manifest')
        for n in listed:
            if n not in self._tools:
                out.append(f'the manifest lists tool "{n}", which the plugin does not register')
        return out

    # -- running -------------------------------------------------------

    def _init_options(self) -> Any:
        return self._low.create_initialization_options(
            experimental_capabilities={"footman": {"version": _host.PROTOCOL_VERSION}}
        )

    async def serve(self, read_stream: Any, write_stream: Any) -> None:
        """Serve one connection on the given MCP streams (stdio uses this)."""
        await self._low.run(read_stream, write_stream, self._init_options())

    async def run_stdio(self) -> None:
        async with stdio_server() as (r, w):
            await self.serve(r, w)

    def run(self, argv: Sequence[str] | None = None) -> None:
        """The program's entry point: ``setup`` runs the setup function, anything
        else serves the host on stdio."""
        args = list(sys.argv[1:] if argv is None else argv)
        if args[:1] == ["setup"]:
            if self._setup is None:
                print(f"{self.name} has no setup step", file=sys.stderr)
                raise SystemExit(1)
            res = self._setup()
            if inspect.isawaitable(res):
                anyio.run(_await, res)
            return
        if args:
            print(f"usage: {self.name} [setup]", file=sys.stderr)
            raise SystemExit(2)
        anyio.run(self.run_stdio)


async def _await(a: Awaitable[Any]) -> None:
    await a


def _annotations(permission: Permission) -> ToolAnnotations | None:
    if permission == "read":
        return ToolAnnotations(read_only_hint=True)
    if permission == "destructive":
        return ToolAnnotations(read_only_hint=False, destructive_hint=True)
    if permission == "outward":
        return ToolAnnotations(read_only_hint=False, destructive_hint=False, open_world_hint=True)
    return None
