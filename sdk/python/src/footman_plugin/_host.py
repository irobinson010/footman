"""The footman/* extensions, as the plugin calls them."""

from __future__ import annotations

from dataclasses import dataclass
from typing import TYPE_CHECKING, Any, cast

from mcp.shared.exceptions import MCPError
from pydantic import BaseModel, ConfigDict

if TYPE_CHECKING:
    from mcp.server.session import ServerSession

CONFIRM = "footman/confirm"
NOTIFY = "footman/notify"
JOB = "footman/job"
EVENTS = "footman/events.subscribe"
EVENT = "footman/event"

#: Version of the extensions this helper speaks.
PROTOCOL_VERSION = 1

_METHOD_NOT_FOUND = -32601


class HostError(Exception):
    """The host refused an extension call (too many, or not allowed)."""

    def __init__(self, code: int, message: str) -> None:
        super().__init__(message)
        self.code = code


class ExtensionUnavailable(HostError):
    """This Footman does not offer the extension, or offers it to no one."""

    def __init__(self, method: str) -> None:
        super().__init__(_METHOD_NOT_FOUND, f"this Footman does not offer {method}")
        self.method = method


class _Raw(BaseModel):
    """A request or notification the SDK has no type for. The session only
    reads ``method`` and ``params`` from it when it puts it on the wire."""

    method: str
    params: dict[str, Any] | None = None


class _Result(BaseModel):
    model_config = ConfigDict(extra="allow")


@dataclass(frozen=True)
class Notified:
    """What the host did with a notice."""

    shown: bool
    spoken: bool


class Host:
    """The Footman core, as seen from one connection.

    Get it inside a tool with ``plugin.host(ctx)``. Each call is made only if
    the host announced the method in ``initialize``; the others raise
    :class:`ExtensionUnavailable` (``job``) or fall back to the safe answer
    (``confirm`` says no, ``notify`` is dropped).
    """

    def __init__(self, session: ServerSession) -> None:
        self._session = session

    @property
    def extensions(self) -> frozenset[str]:
        """The footman/* methods the host offers this plugin."""
        params = self._session.client_params
        exp = params.capabilities.experimental if params is not None else None
        footman = (exp or {}).get("footman")
        if not isinstance(footman, dict):
            return frozenset()
        names = cast("dict[str, Any]", footman).get("extensions")
        if not isinstance(names, list):
            return frozenset()
        return frozenset(n for n in cast("list[Any]", names) if isinstance(n, str))

    def offers(self, method: str) -> bool:
        return method in self.extensions

    async def _call(self, method: str, params: dict[str, Any]) -> dict[str, Any]:
        if not self.offers(method):
            raise ExtensionUnavailable(method)
        try:
            res = await self._session.send_request(cast(Any, _Raw(method=method, params=params)), _Result)
        except MCPError as e:
            if e.code == _METHOD_NOT_FOUND:
                raise ExtensionUnavailable(method) from e
            raise HostError(e.code, e.message) from e
        return res.model_dump()

    async def confirm(self, question: str, *, detail: str = "", destructive: bool = False) -> bool:
        """Ask the user a short yes/no question and wait.

        ``destructive`` makes it a click only. The answer is False when the
        host does not offer the method or nobody answers: treat that as no.
        """
        params: dict[str, Any] = {"question": question, "destructive": destructive}
        if detail:
            params["detail"] = detail
        try:
            res = await self._call(CONFIRM, params)
        except ExtensionUnavailable:
            return False
        return res.get("allowed") is True

    async def notify(self, text: str, *, title: str = "", speak: bool = False) -> Notified:
        """Show a short notice, or say it aloud when Footman is idle (``speak``).

        Never put message text in it. Past the host's rate limit it raises
        :class:`HostError`; when the host does not offer it, nothing happens.
        """
        params: dict[str, Any] = {"text": text, "speak": speak}
        if title:
            params["title"] = title
        try:
            res = await self._call(NOTIFY, params)
        except ExtensionUnavailable:
            return Notified(False, False)
        return Notified(res.get("shown") is True, res.get("spoken") is True)

    async def subscribe(self, *events: str) -> list[str]:
        """Ask for bus events (``wake``, ``inbox.changed``). Needs ``events = true``
        in the manifest. Handle them with ``@plugin.on_event``."""
        res = await self._call(EVENTS, {"events": list(events)})
        return [str(e) for e in res.get("subscribed", [])]

    async def job(self, **params: Any) -> dict[str, Any]:
        """``footman/job``. The core does not offer it yet, so this raises
        :class:`ExtensionUnavailable` until it does."""
        return await self._call(JOB, params)
