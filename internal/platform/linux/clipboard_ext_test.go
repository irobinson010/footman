//go:build linux

package linux

import (
	"context"
	"errors"
	"testing"

	"github.com/irobinson010/footman/internal/platform"
)

func TestClipboardSaveRestore(t *testing.T) {
	ctx := context.Background()
	var calls []runSpec
	run := func(_ context.Context, s runSpec) (runResult, error) {
		calls = append(calls, s)
		if s.Name == "wl-paste" && len(s.Args) > 0 && s.Args[0] == "--list-types" {
			return runResult{Stdout: "image/png\ntext/html\ntext/plain;charset=utf-8\n"}, nil
		}
		return runResult{Stdout: "hello"}, nil
	}
	c := &Clipboard{run: run}
	st, err := c.Save(ctx)
	if err != nil || st.MIME != "text/plain;charset=utf-8" || string(st.Data) != "hello" {
		t.Fatalf("Save = %+v, %v", st, err)
	}
	if err := c.Restore(ctx, st); err != nil {
		t.Fatal(err)
	}
	last := calls[len(calls)-1]
	if last.Name != "wl-copy" || last.Args[1] != "text/plain;charset=utf-8" || last.Stdin != "hello" {
		t.Errorf("Restore ran %+v", last)
	}

	// An image-only clipboard is saved with its own type.
	c.run = func(_ context.Context, s runSpec) (runResult, error) {
		if s.Args[0] == "--list-types" {
			return runResult{Stdout: "image/png\n"}, nil
		}
		return runResult{Stdout: "PNGDATA"}, nil
	}
	if st, err = c.Save(ctx); err != nil || st.MIME != "image/png" || string(st.Data) != "PNGDATA" {
		t.Errorf("image Save = %+v, %v", st, err)
	}

	// Nothing copied is an empty state, restored by clearing.
	c.run = func(_ context.Context, s runSpec) (runResult, error) {
		return runResult{Stderr: "Nothing is copied"}, errors.New("exit 1")
	}
	if st, err = c.Save(ctx); err != nil || !st.Empty {
		t.Errorf("empty Save = %+v, %v", st, err)
	}
	var got runSpec
	c.run = func(_ context.Context, s runSpec) (runResult, error) { got = s; return runResult{}, nil }
	if err := c.Restore(ctx, platform.ClipboardState{Empty: true}); err != nil || got.Args[0] != "--clear" {
		t.Errorf("empty Restore ran %+v, %v", got, err)
	}
}

func TestReadPrimary(t *testing.T) {
	var got runSpec
	c := &Clipboard{run: func(_ context.Context, s runSpec) (runResult, error) {
		got = s
		return runResult{Stdout: "picked"}, nil
	}}
	text, err := c.ReadPrimary(context.Background())
	if err != nil || text != "picked" || got.Args[0] != "--primary" {
		t.Errorf("ReadPrimary = %q, %v (%+v)", text, err, got)
	}
}
