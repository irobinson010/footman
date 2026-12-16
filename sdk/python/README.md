# footman-plugin (Python)

A thin helper for writing [Footman](../../README.md) plugins in Python. It sits on the official MCP SDK (the `mcp` package, 2.3 or newer) and adds what a Footman plugin needs on top of MCP, as described in [docs/plugins/README.md](../../docs/plugins/README.md) and [docs/design.md](../../docs/design.md) §26:

- the handshake announcement (`experimental.footman`, version 1);
- the settings Footman passes in (`FOOTMAN_CONFIG_*`);
- tools registered at a permission level (`read`, `act`, `destructive`, `outward`), checked against `footman.toml`;
- the extensions `footman/confirm`, `footman/notify` and `footman/events.subscribe`, and `footman/job` for when the core offers it;
- a `setup` entry point for `[setup]` in the manifest;
- a fake host for tests, `footman_plugin.testing`.

It needs Python 3.10 or newer. Plain MCP servers need none of this: they work with Footman unchanged. Use this helper when you want the extensions or the permission levels.

## Install

```sh
pip install ./sdk/python            # from a checkout of Footman
pip install -e './sdk/python[test]' # to work on the helper and run its tests
```

The package is `footman-plugin`; it imports as `footman_plugin`. Footman starts a plugin with `PATH` from its own environment, so the `python3` named in `[run].command` must be the one the helper is installed for (a virtual environment's `bin/python`, for example, given as an absolute path in the manifest).

On Linux the plugin runs in Footman's sandbox (ADR-0080), which shows it the system's folders but not your home folder. A helper installed with `pip install --user`, or in a virtual environment under your home folder, is then out of its reach and the plugin fails to import it. List that environment's folder in the manifest (`[permissions.filesystem] read = ["~/venvs/footman"]`) and start its `python` by absolute path, or install the helper where the system's Python finds it. `footman plugin list` says whether the sandbox is on.

## A plugin in one file

```python
from footman_plugin import Context, Plugin

plugin = Plugin("hello-py", version="0.1.0")


@plugin.tool("read", description="Greet someone.")
def greet(name: str = "") -> str:
    return f"Hello, {name or plugin.config.get('name', 'friend')}!"


@plugin.tool("outward", description="Send a greeting card, after the user says yes.")
async def send_card(to: str, ctx: Context) -> str:
    host = plugin.host(ctx)
    if not await host.confirm(f"Send a card to {to}?"):
        return "Not sent: the user did not confirm."
    await host.notify(f"Card sent to {to}")
    return f"Card sent to {to}."


@plugin.setup
def setup() -> None:
    print("Nothing to set up.")


if __name__ == "__main__":
    plugin.run()
```

`footman.toml` runs it with `command = ["python3", "hello_plugin.py"]` and `[setup] command = ["python3", "hello_plugin.py", "setup"]`. The whole example is in [examples/hello](examples/hello); try it with `footman plugin install ./sdk/python/examples/hello`.

## Tools and permission levels

`@plugin.tool(level, name=None, title=None, description=None)` registers a function as an MCP tool; its signature becomes the input schema, its name the tool's name unless `name=` is given, and its docstring or `description=` the description. A parameter annotated `ctx: Context` is left out of the schema. The level must be the one in the manifest's `[[tools]]` table: the manifest is what the core uses first. The helper also sends the matching MCP annotation as the fallback the core reads for a tool the manifest does not list (`read` is `readOnlyHint`, `destructive` is `destructiveHint`, `outward` is `openWorldHint`; `act` sends none).

Keep them in step with a test:

```python
def test_manifest():
    assert plugin.check_manifest("footman.toml") == []
```

It lists, in plain sentences, a tool missing from the manifest, a level that differs and a manifest tool the code does not register.

Phrases that run a tool without the AI go in the manifest (`phrases = [...]` in `[[tools]]`, see the plugin guide). `tool()` also takes `phrases=`, but nothing reads it: it is not sent to the core and `check_manifest` does not compare it.

## Settings

`plugin.config` reads the `FOOTMAN_CONFIG_*` variables the host sets for the plugin's own `[config]` keys: `get(key, default)`, `require(key)`, `get_bool`, `get_int`, `get_float`, `get_list` (a `string-list`), `has`. A setting with a wrong type raises `ConfigError`; `require` names `footman plugin setup`. Settings are read when the plugin starts, so a change applies after Footman restarts.

## The extensions

Inside a tool, `host = plugin.host(ctx)` (with a `ctx: Context` parameter) gives the calls. Each is made only if the core announced it in `initialize` (`host.offers("footman/confirm")`); the rest of the plugin should cope without them.

| Call | Does | Without the extension |
|---|---|---|
| `await host.confirm(question, detail="", destructive=False)` | Ask yes or no, by voice or click. `destructive` means click only. Returns a bool. | Returns `False`. Treat no answer as no. |
| `await host.notify(text, title="", speak=False)` | Show a notice, or say it when Footman is idle. Returns `Notified(shown, spoken)`. Never put message text in it. | Does nothing. |
| `await host.subscribe("wake", "inbox.changed")` | Receive bus events. Needs `events = true` in the manifest. | Raises `ExtensionUnavailable`. |
| `await host.job(**params)` | `footman/job`. The core does not offer it yet. | Raises `ExtensionUnavailable`. |

A refusal from the core (too many notices a minute, no `events` permission) raises `HostError` with the JSON-RPC `code`. Events arrive in handlers you register with `@plugin.on_event("wake")`, as `async def handler(event, data)`.

Extension calls are made while a tool call is running. A plugin that must notify on its own (`[run] background = true`) can do it in a tool or event handler; a background loop with no request in flight is not covered by this helper yet.

## Setup

`@plugin.setup` registers the function that `plugin.run(["setup"])` runs, which is what `[setup]` in the manifest should start. It runs in the user's terminal with the settings in `plugin.config`. Exit non-zero (raise, or `sys.exit(1)`) to fail the install; make it safe to run twice.

## Testing

`footman_plugin.testing.FakeHost` runs the plugin in your test process, over in-memory streams, and plays the core: it announces the extensions, injects settings, answers `footman/confirm` as you tell it, and records notices. It follows the real host: an extension it does not announce answers `-32601`, subscribing needs `events=True`, and `footman/job` is never offered.

```python
import pytest
from footman_plugin.testing import FakeHost

@pytest.mark.anyio
async def test_card():
    async with FakeHost(plugin, config={"name": "Noah"}, confirm=True) as host:
        result = await host.call_tool("send_card", {"to": "Kate"})
        assert result.text == "Card sent to Kate."
        assert host.confirmations[0].question == "Send a card to Kate?"
        assert [n.text for n in host.notices] == ["Card sent to Kate"]
```

`confirm` is a bool or a function of the question (sync or async). `extensions=[...]` changes what the core announces; `await host.send_event("wake", {})` delivers an event. `host.list_tools()` returns each tool's annotations and schema. pytest needs `anyio_backend` to be `asyncio` (a fixture, as in this package's tests); anyio's pytest plugin comes with the `mcp` dependency.

## Tests of this package

```sh
pip install -e './sdk/python[test]'
python3 -m pytest sdk/python                    # offline, about a second
go test -run PythonSDK -v ./internal/plugins/   # the example through the real host
```

The Go test starts `examples/hello` through the plugin host and calls its tools, so the helper and the core cannot drift apart. It is skipped when `python3` or the `mcp` package is missing, so `go test ./...` does not need Python. CI runs both.

## Compatibility

The helper pins `mcp>=2.3,<3`. It uses one private attribute of the MCP SDK's `MCPServer` (`_lowlevel_server`), because the SDK has no public hook for adding `experimental.footman` to the `initialize` answer; the tests fail loudly if a new `mcp` release changes it. The protocol itself is unchanged: this helper adds nothing the Go host does not already speak.
