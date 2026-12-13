"""A fake Footman host for plugin tests: no process, no network.

.. code-block:: python

    async def test_hello():
        async with FakeHost(plugin, config={"name": "Ann"}) as host:
            result = await host.call_tool("greet", {})
            assert result.text == "Hello, Ann"
            assert host.notices == []

It follows the real host's rules: an extension the host does not announce
answers ``-32601``, ``footman/events.subscribe`` needs the events permission,
and a confirmation is a no unless you give ``confirm``.
"""

from __future__ import annotations

import inspect
from collections.abc import Awaitable, Callable, Mapping, Sequence
from dataclasses import dataclass, field
from types import TracebackType
from typing import Any

import anyio
from mcp.shared.memory import create_client_server_memory_streams
from mcp.shared.message import SessionMessage
from mcp.types import JSONRPCError, JSONRPCNotification, JSONRPCRequest, JSONRPCResponse

from . import _host
from ._config import Config, env_name
from ._plugin import Plugin

#: What the real core offers a plugin that asks for no events permission.
DEFAULT_EXTENSIONS = (_host.CONFIRM, _host.NOTIFY)
KNOWN_EVENTS = ("wake", "inbox.changed")

_MCP_VERSION = "2025-06-18"


class RpcError(Exception):
    """The plugin answered a request with a JSON-RPC error."""

    def __init__(self, code: int, message: str) -> None:
        super().__init__(f"{code}: {message}")
        self.code = code
        self.message = message


@dataclass
class Tool:
    name: str
    description: str
    annotations: dict[str, Any]
    input_schema: dict[str, Any]


@dataclass
class CallResult:
    """A ``tools/call`` result."""

    text: str
    is_error: bool
    raw: dict[str, Any]


@dataclass
class Confirmation:
    question: str
    detail: str
    destructive: bool


@dataclass
class Notice:
    text: str
    title: str
    speak: bool


ConfirmAnswer = Callable[[Confirmation], "bool | Awaitable[bool]"]


@dataclass
class FakeHost:
    """Runs ``plugin`` in this process and plays the core's side.

    ``config`` becomes the ``FOOTMAN_CONFIG_*`` settings for the run.
    ``extensions`` is what ``initialize`` announces. ``confirm`` answers
    ``footman/confirm`` (default: no). ``events`` is the manifest's
    ``events = true``.
    """

    plugin: Plugin
    config: Mapping[str, str] = field(default_factory=dict)
    extensions: Sequence[str] = DEFAULT_EXTENSIONS
    confirm: ConfirmAnswer | bool = False
    events: bool = False

    server_info: dict[str, Any] = field(default_factory=dict, init=False)
    capabilities: dict[str, Any] = field(default_factory=dict, init=False)
    confirmations: list[Confirmation] = field(default_factory=list, init=False)
    notices: list[Notice] = field(default_factory=list, init=False)
    subscriptions: list[str] = field(default_factory=list, init=False)
    notifications: list[tuple[str, dict[str, Any]]] = field(default_factory=list, init=False)

    async def __aenter__(self) -> FakeHost:
        self._next_id = 0
        self._waiting: dict[int, tuple[anyio.Event, list[Any]]] = {}
        self._saved_config = self.plugin.config
        self.plugin.config = Config({env_name(k): v for k, v in self.config.items()})
        self._streams = create_client_server_memory_streams()
        (cr, self._cw), (sr, sw) = await self._streams.__aenter__()
        self._cr = cr
        self._tg = anyio.create_task_group()
        await self._tg.__aenter__()
        self._tg.start_soon(self.plugin.serve, sr, sw)
        self._tg.start_soon(self._read_loop)
        try:
            await self._handshake()
        except BaseException:
            await self.__aexit__(None, None, None)
            raise
        return self

    async def __aexit__(
        self, exc_type: type[BaseException] | None, exc: BaseException | None, tb: TracebackType | None
    ) -> None:
        self._tg.cancel_scope.cancel()
        await self._tg.__aexit__(None, None, None)
        await self._streams.__aexit__(None, None, None)
        self.plugin.config = self._saved_config

    # -- the plugin's tools --------------------------------------------

    async def list_tools(self) -> list[Tool]:
        res = await self.request("tools/list", {})
        return [
            Tool(t["name"], t.get("description", ""), t.get("annotations", {}), t.get("inputSchema", {}))
            for t in res["tools"]
        ]

    async def call_tool(self, name: str, arguments: Mapping[str, Any] | None = None) -> CallResult:
        res = await self.request("tools/call", {"name": name, "arguments": dict(arguments or {})})
        text = "".join(c.get("text", "") for c in res.get("content", []) if c.get("type") == "text")
        return CallResult(text, bool(res.get("isError")), res)

    async def send_event(self, event: str, data: Any = None) -> None:
        """Deliver a ``footman/event`` the way the core does after a subscription."""
        await self.notify(_host.EVENT, {"event": event, "data": data})

    # -- the wire ------------------------------------------------------

    async def request(self, method: str, params: dict[str, Any]) -> dict[str, Any]:
        self._next_id += 1
        rid = self._next_id
        ev, box = anyio.Event(), []
        self._waiting[rid] = (ev, box)
        await self._send(JSONRPCRequest(jsonrpc="2.0", id=rid, method=method, params=params))
        with anyio.fail_after(10):
            await ev.wait()
        kind, value = box[0]
        if kind == "error":
            raise RpcError(value.code, value.message)
        return value

    async def notify(self, method: str, params: dict[str, Any]) -> None:
        await self._send(JSONRPCNotification(jsonrpc="2.0", method=method, params=params))

    async def _send(self, msg: Any) -> None:
        await self._cw.send(SessionMessage(msg))

    async def _handshake(self) -> None:
        res = await self.request(
            "initialize",
            {
                "protocolVersion": _MCP_VERSION,
                "capabilities": {
                    "experimental": {
                        "footman": {"version": _host.PROTOCOL_VERSION, "extensions": list(self.extensions)}
                    }
                },
                "clientInfo": {"name": "footman", "version": "fake"},
            },
        )
        self.server_info = res.get("serverInfo", {})
        self.capabilities = res.get("capabilities", {})
        await self.notify("notifications/initialized", {})

    async def _read_loop(self) -> None:
        async for item in self._cr:
            if isinstance(item, Exception):
                continue
            msg = item.message
            if isinstance(msg, JSONRPCResponse):
                self._settle(msg.id, ("result", msg.result))
            elif isinstance(msg, JSONRPCError):
                self._settle(msg.id, ("error", msg.error))
            elif isinstance(msg, JSONRPCRequest):
                self._tg.start_soon(self._answer, msg)
            else:
                params = msg.params or {}
                self.notifications.append((msg.method, dict(params)))
                if msg.method == _host.NOTIFY:
                    self._record_notice(params)

    def _settle(self, rid: Any, outcome: tuple[str, Any]) -> None:
        entry = self._waiting.pop(rid, None)
        if entry is not None:
            entry[1].append(outcome)
            entry[0].set()

    async def _answer(self, req: JSONRPCRequest) -> None:
        params: dict[str, Any] = dict(req.params or {})
        try:
            result = await self._handle(req.method, params)
        except RpcError as e:
            out: Any = JSONRPCError(jsonrpc="2.0", id=req.id, error={"code": e.code, "message": e.message})
        else:
            out = JSONRPCResponse(jsonrpc="2.0", id=req.id, result=result)
        await self._send(out)

    async def _handle(self, method: str, params: dict[str, Any]) -> dict[str, Any]:
        if method not in self.extensions or method == _host.JOB:
            raise RpcError(-32601, f"this Footman does not offer {method}")
        if method == _host.CONFIRM:
            question = str(params.get("question", "")).strip()
            if not question:
                raise RpcError(-32602, 'footman/confirm needs {"question": "..."}')
            c = Confirmation(question, str(params.get("detail", "")), bool(params.get("destructive")))
            self.confirmations.append(c)
            answer = self.confirm(c) if callable(self.confirm) else self.confirm
            if inspect.isawaitable(answer):
                answer = await answer
            return {"allowed": bool(answer)}
        if method == _host.NOTIFY:
            if not str(params.get("text", "")).strip():
                raise RpcError(-32602, 'footman/notify needs {"text": "..."}')
            self._record_notice(params)
            return {"shown": True, "spoken": bool(params.get("speak"))}
        if method == _host.EVENTS:
            if not self.events:
                raise RpcError(-32001, 'the plugin\'s footman.toml does not ask for the "events" permission')
            names = params.get("events")
            if not isinstance(names, list) or not names:
                raise RpcError(-32602, 'footman/events.subscribe needs {"events": ["name", ...]}')
            for n in names:
                if n not in KNOWN_EVENTS:
                    raise RpcError(-32602, f"unknown event {n!r} (known: {', '.join(KNOWN_EVENTS)})")
            self.subscriptions.extend(names)
            return {"subscribed": names}
        raise RpcError(-32601, f"unsupported method {method}")

    def _record_notice(self, params: Mapping[str, Any]) -> None:
        # A notice sent as a notification (no id) is recorded once, here;
        # a request is recorded by _handle. The read loop calls this only for
        # notifications.
        self.notices.append(Notice(str(params.get("text", "")), str(params.get("title", "")), bool(params.get("speak"))))
