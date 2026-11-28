package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// readProc reads the process facts the probe keeps, from /proc, read-only. Of
// the command line it keeps only accessibility switches, and of the
// environment only a few accessibility variables.
func readProc(pid int) ProcDetails {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	var d ProcDetails
	if b, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
		d.Comm = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		d.Flags = a11ySwitches(splitNUL(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
		d.Env = a11yEnv(splitNUL(b))
	}
	return d
}

func splitNUL(b []byte) []string {
	var out []string
	for _, p := range bytes.Split(b, []byte{0}) {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

var a11yFlagPrefixes = []string{"--force-renderer-accessibility", "--disable-renderer-accessibility"}

// a11ySwitches keeps only the whitelisted switches from an argument list.
func a11ySwitches(args []string) []string {
	var out []string
	for _, a := range args {
		for _, p := range a11yFlagPrefixes {
			if strings.HasPrefix(a, p) {
				out = append(out, a)
			}
		}
	}
	return out
}

var a11yEnvKeys = map[string]bool{
	"QT_LINUX_ACCESSIBILITY_ALWAYS_ON": true,
	"GTK_A11Y":                         true,
	"ACCESSIBILITY_ENABLED":            true,
	"NO_AT_BRIDGE":                     true,
}

// a11yEnv keeps only whitelisted NAME=value pairs.
func a11yEnv(env []string) []string {
	var out []string
	for _, e := range env {
		k, _, ok := strings.Cut(e, "=")
		if ok && a11yEnvKeys[k] {
			out = append(out, e)
		}
	}
	return out
}
