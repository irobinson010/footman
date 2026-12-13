"""The example plugin, against the fake host and its own manifest."""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

HELLO = Path(__file__).resolve().parent.parent / "examples" / "hello"
sys.path.insert(0, str(HELLO))
from hello_plugin import plugin  # noqa: E402

from footman_plugin.testing import FakeHost  # noqa: E402

pytestmark = pytest.mark.anyio


@pytest.fixture
def anyio_backend() -> str:
    return "asyncio"


def test_manifest_matches_code() -> None:
    assert plugin.check_manifest(HELLO / "footman.toml") == []


async def test_greet() -> None:
    async with FakeHost(plugin, config={"name": "Ann"}) as host:
        assert (await host.call_tool("greet")).text == "Hello, Ann!"
        assert (await host.call_tool("greet", {"name": "Bo"})).text == "Hello, Bo!"


async def test_send_card_needs_a_yes() -> None:
    async with FakeHost(plugin, confirm=True) as host:
        assert (await host.call_tool("send_card", {"to": "Kate"})).text == "Card sent to Kate."
        assert host.notices[0].text == "Card sent to Kate"
    async with FakeHost(plugin) as host:
        assert "Not sent" in (await host.call_tool("send_card", {"to": "Kate"})).text
        assert host.notices == []
