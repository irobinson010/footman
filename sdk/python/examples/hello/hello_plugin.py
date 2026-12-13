"""An example Footman plugin: a greeting, with a spoken notice and a confirmation.

Run it through the host (see footman.toml) or test it with the fake host in
tests/test_example.py. Needs `pip install footman-plugin`.
"""

from __future__ import annotations

from footman_plugin import Context, Plugin

plugin = Plugin("hello-py", version="0.1.0", description="A small example plugin")


@plugin.tool("read", description="Greet someone. With no name, greets the name set in the plugin's settings.")
def greet(name: str = "") -> str:
    who = name or plugin.config.get("name", "friend")
    return f"Hello, {who}!"


@plugin.tool("outward", description="Send a greeting card to a person, after the user says yes.")
async def send_card(to: str, ctx: Context) -> str:
    host = plugin.host(ctx)
    if not await host.confirm(f"Send a card to {to}?", detail=f"A greeting card for {to}."):
        return "Not sent: the user did not confirm."
    await host.notify(f"Card sent to {to}", title="Hello plugin")
    return f"Card sent to {to}."


@plugin.setup
def setup() -> None:
    print("hello-py needs no setup. Its one setting, name, is optional.")


if __name__ == "__main__":
    plugin.run()
