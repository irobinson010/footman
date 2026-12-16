// Package sdk is reserved for a public Go helper library for writing plugins
// that speak the Footman plugin protocol (MCP over stdio plus the footman/*
// extensions, ADR-0005 and ADR-0058). It has no API yet. Until it does, a Go
// plugin speaks the protocol itself, as the plugins in plugins/ do, and
// plugins in Python can use sdk/python. The protocol and footman.toml are
// described in docs/plugins/README.md.
package sdk
