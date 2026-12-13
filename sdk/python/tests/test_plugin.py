from __future__ import annotations

from pathlib import Path

import pytest

from footman_plugin import Context, ExtensionUnavailable, HostError, Plugin
from footman_plugin.testing import FakeHost, RpcError

pytestmark = pytest.mark.anyio


@pytest.fixture
def anyio_backend() -> str:
    return "asyncio"


def make() -> Plugin:
    p = Plugin("demo", version="1.2.3")

    @p.tool("read")
    def ping() -> str:
        return "pong"

    @p.tool("destructive")
    def wipe() -> str:
        return "wiped"

    @p.tool("outward")
    async def send(ctx: Context) -> str:
        host = p.host(ctx)
        ok = await host.confirm("Send it?", detail="to Kate")
        if ok:
            await host.notify("sent", speak=True)
        return "sent" if ok else "no"

    @p.tool("act")
    async def tell(ctx: Context) -> str:
        n = await p.host(ctx).notify("hi", title="T", speak=True)
        return f"{n.shown} {n.spoken}"

    @p.tool("read")
    def cfg() -> str:
        return p.config.get("who", "nobody") or ""

    return p


async def test_handshake_announces_footman() -> None:
    async with FakeHost(make()) as host:
        assert host.capabilities["experimental"]["footman"]["version"] == 1
        assert host.server_info["name"] == "demo"
        assert host.server_info["version"] == "1.2.3"


async def test_permissions_become_annotations() -> None:
    async with FakeHost(make()) as host:
        tools = {t.name: t.annotations for t in await host.list_tools()}
    assert tools["ping"]["readOnlyHint"] is True
    assert tools["wipe"]["destructiveHint"] is True
    assert tools["send"]["openWorldHint"] is True
    assert "readOnlyHint" not in tools["tell"] and "destructiveHint" not in tools["tell"]


async def test_config_is_injected_and_restored() -> None:
    p = make()
    before = p.config
    async with FakeHost(p, config={"who": "Ann"}) as host:
        assert (await host.call_tool("cfg")).text == "Ann"
    assert p.config is before


async def test_confirm_yes_and_no() -> None:
    async with FakeHost(make(), confirm=True) as host:
        assert (await host.call_tool("send")).text == "sent"
        assert host.confirmations[0].question == "Send it?"
        assert host.confirmations[0].detail == "to Kate"
        assert [n.text for n in host.notices] == ["sent"] and host.notices[0].speak
    async with FakeHost(make()) as host:  # default: nobody answers
        assert (await host.call_tool("send")).text == "no"


async def test_confirm_callback_can_be_async() -> None:
    async def answer(c):  # type: ignore[no-untyped-def]
        return "Kate" in c.detail

    async with FakeHost(make(), confirm=answer) as host:
        assert (await host.call_tool("send")).text == "sent"


async def test_notify_result() -> None:
    async with FakeHost(make()) as host:
        assert (await host.call_tool("tell")).text == "True True"
        assert host.notices[0].title == "T"


async def test_missing_extensions_fall_back_safely() -> None:
    async with FakeHost(make(), extensions=[], confirm=True) as host:
        assert (await host.call_tool("send")).text == "no"
        assert (await host.call_tool("tell")).text == "False False"
        assert host.confirmations == []


async def test_job_is_not_offered() -> None:
    p = Plugin("j")

    @p.tool("act")
    async def go(ctx: Context) -> str:
        try:
            await p.host(ctx).job(name="x")
        except ExtensionUnavailable as e:
            return e.method
        return "ran"

    async with FakeHost(p, extensions=["footman/job"]) as host:  # even if announced, the fake refuses like the core
        assert (await host.call_tool("go")).text == "footman/job"


async def test_events() -> None:
    p = Plugin("ev")
    seen: list[tuple[str, object]] = []

    @p.on_event("wake")
    async def on_wake(event: str, data: object) -> None:
        seen.append((event, data))

    @p.tool("act")
    async def sub(ctx: Context) -> str:
        try:
            return ",".join(await p.host(ctx).subscribe("wake"))
        except HostError as e:
            return f"refused {e.code}"

    async with FakeHost(p, extensions=["footman/events.subscribe"], events=True) as host:
        assert (await host.call_tool("sub")).text == "wake"
        await host.send_event("wake", {"n": 1})
        await host.send_event("other", None)
        # a request after the notifications guarantees they were handled
        await host.list_tools()
    assert seen == [("wake", {"n": 1})]
    async with FakeHost(p, extensions=["footman/events.subscribe"], events=False) as host:
        assert (await host.call_tool("sub")).text == "refused -32001"


async def test_tool_errors_are_results() -> None:
    p = Plugin("e")

    @p.tool("read")
    def boom() -> str:
        raise RuntimeError("no")

    async with FakeHost(p) as host:
        assert (await host.call_tool("boom")).is_error
        with pytest.raises(RpcError):
            await host.request("nope/method", {})


def test_tool_registration_rules() -> None:
    p = Plugin("r")
    with pytest.raises(ValueError):
        p.tool("write")  # type: ignore[arg-type]

    @p.tool("read")
    def a() -> str:
        return ""

    with pytest.raises(ValueError):
        p.tool("read", name="a")(lambda: "")


def test_check_manifest(tmp_path: Path) -> None:
    p = make()
    m = tmp_path / "footman.toml"
    m.write_text(
        '[[tools]]\nname = "ping"\npermission = "read"\n'
        '[[tools]]\nname = "wipe"\npermission = "act"\n'
        '[[tools]]\nname = "ghost"\npermission = "read"\n'
    )
    problems = p.check_manifest(m)
    assert any('"wipe" is "destructive" in the code but "act"' in x for x in problems)
    assert any('"send" is not in the manifest' in x for x in problems)
    assert any('"ghost"' in x for x in problems)
    assert not any("ping" in x for x in problems)


def test_run_setup(capsys: pytest.CaptureFixture[str]) -> None:
    p = Plugin("s")
    with pytest.raises(SystemExit):
        p.run(["setup"])
    ran: list[int] = []

    @p.setup
    async def setup() -> None:
        ran.append(1)

    p.run(["setup"])
    assert ran == [1]
    with pytest.raises(SystemExit):
        p.run(["bogus"])
