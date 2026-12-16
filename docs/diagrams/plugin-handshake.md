# Plugin handshake

The core ↔ plugin conversation from [design §26](../design.md#26-plugins-draft). Both sides speak JSON-RPC 2.0 over stdio with MCP's message shapes. The core's `initialize` carries `capabilities.experimental.footman`: the extension version and the `footman/*` methods it offers this plugin. A Footman-native plugin announces `experimental.footman` in its `initialize` result, and plain MCP servers simply don't.

*Figure: the plugin is started once to list its tools, starts again on first use, asks the user through the core during a tool call, and is shut down after the idle timeout.*

```mermaid
sequenceDiagram
    participant Core as Footman core
    participant Plugin as Plugin process
    participant User

    Note over Core,Plugin: At load, only when there is no valid tool cache
    Core->>Plugin: spawn run.command (in the bubblewrap sandbox on Linux)
    Core->>Plugin: initialize (experimental.footman: version 1, extensions)
    Plugin-->>Core: result (announces experimental.footman)
    Core->>Plugin: notifications/initialized
    Core->>Plugin: tools/list
    Plugin-->>Core: tools (cached in tools.json until the manifest or program changes)
    Core->>Plugin: close stdin

    Note over Core,Plugin: Lazy start on first use
    Core->>Plugin: spawn, initialize, notifications/initialized

    Note over Core,Plugin: A tool call that needs confirmation
    Core->>Plugin: tools/call send_notes (with a progressToken)
    Plugin->>Core: footman/confirm "Send the notes to Kate?"
    Core->>User: ask by voice or in the web UI
    User-->>Core: yes
    Core-->>Plugin: footman/confirm result {"allowed": true}
    Plugin-->>Core: notifications/progress
    Plugin-->>Core: tools/call result
    Core-->>User: spoken or shown reply

    Note over Core,Plugin: Idle shutdown after idle_timeout (default 5m) with no calls
    Core->>Plugin: close stdin
    Core-->>Plugin: SIGTERM, then SIGKILL, if still running
```

A plugin with `[run] background = true` that the owner approved (ADR-0075) is started when Footman loads it instead, is never stopped for being idle, and is started again after a crash.
