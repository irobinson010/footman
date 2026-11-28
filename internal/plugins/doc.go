// Package plugins defines the Tool interface that every action Footman can take
// sits behind, its ToolSpec and Permission levels, and the registry of
// built-in tools. External plugins are run by the host subpackage (stdio MCP,
// ADR-0053), which adapts each plugin tool to the same interface; manifest
// parses their footman.toml. fake holds a scriptable tool for tests.
package plugins
