package permissions_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
)

type confirmerFunc func(context.Context, permissions.Request) (permissions.Decision, error)

func (f confirmerFunc) Confirm(ctx context.Context, r permissions.Request) (permissions.Decision, error) {
	return f(ctx, r)
}

// A plugin's question is always attributed to the plugin by name, and one it
// calls destructive can only be answered with a click.
func TestPluginConfirmAttributesAndGatesTheQuestion(t *testing.T) {
	var got permissions.Request
	ask := permissions.PluginConfirm(confirmerFunc(func(_ context.Context, r permissions.Request) (permissions.Decision, error) {
		got = r
		return permissions.Decision{Allowed: true, How: permissions.HowClick}, nil
	}))

	ok, err := ask(context.Background(), host.ConfirmRequest{Plugin: "mail", Name: "Mail", Question: "Send it?", Detail: "To bob: hi"})
	if err != nil || !ok {
		t.Fatalf("allowed = %v, %v", ok, err)
	}
	if got.Level != plugins.Act || got.ClickOnly {
		t.Errorf("level %v, click-only %v; want a spoken yes to suffice", got.Level, got.ClickOnly)
	}
	if !strings.HasPrefix(got.Title, "Mail") || !strings.Contains(got.Detail, "Mail plugin asks:\nTo bob: hi") || !strings.Contains(got.Question, "The Mail plugin asks: Send it?") {
		t.Errorf("not attributed to the plugin: %+v", got)
	}

	// No detail: the click prompt shows the question itself.
	if _, err := ask(context.Background(), host.ConfirmRequest{Name: "Mail", Question: "Send it?"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.Detail, "Send it?") {
		t.Errorf("detail = %q", got.Detail)
	}

	if _, err := ask(context.Background(), host.ConfirmRequest{Name: "Mail", Question: "Delete all?", ClickOnly: true}); err != nil {
		t.Fatal(err)
	}
	if got.Level != plugins.Destructive || !got.ClickOnly {
		t.Errorf("destructive question: level %v, click-only %v", got.Level, got.ClickOnly)
	}
}

func TestPluginConfirmDenialAndErrorsFailClosed(t *testing.T) {
	deny := permissions.PluginConfirm(confirmerFunc(func(context.Context, permissions.Request) (permissions.Decision, error) {
		return permissions.Decision{How: permissions.HowTimeout}, nil
	}))
	if ok, err := deny(context.Background(), host.ConfirmRequest{Name: "Mail", Question: "q"}); ok || err != nil {
		t.Errorf("timeout = %v, %v; want denied", ok, err)
	}
	boom := errors.New("no broker")
	fail := permissions.PluginConfirm(confirmerFunc(func(context.Context, permissions.Request) (permissions.Decision, error) {
		return permissions.Decision{}, boom
	}))
	if ok, err := fail(context.Background(), host.ConfirmRequest{Name: "Mail", Question: "q"}); ok || !errors.Is(err, boom) {
		t.Errorf("error = %v, %v; want denied with the error", ok, err)
	}
}
