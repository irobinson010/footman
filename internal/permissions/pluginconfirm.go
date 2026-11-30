package permissions

import (
	"context"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
)

// PluginConfirm answers a plugin's footman/confirm through c, normally the
// Broker: a notification with Allow and Deny, a spoken question when replies
// are spoken, and a spoken yes or no unless the plugin said the question is
// destructive, which only a click answers (ADR-0058). The question is
// attributed to the plugin by name, so a plugin cannot pass itself off as
// Footman. Wire it to host.Config.Confirm.
func PluginConfirm(c Confirmer) func(context.Context, host.ConfirmRequest) (bool, error) {
	return func(ctx context.Context, r host.ConfirmRequest) (bool, error) {
		level := plugins.Act
		if r.ClickOnly {
			level = plugins.Destructive
		}
		detail := r.Detail
		if detail == "" {
			detail = r.Question
		}
		d, err := c.Confirm(ctx, Request{
			Kind:      KindTool,
			Level:     level,
			Title:     r.Name + " asks",
			Detail:    r.Name + " plugin asks:\n" + detail,
			Reason:    "the " + r.Name + " plugin is asking you a question",
			Question:  "The " + r.Name + " plugin asks: " + r.Question,
			ClickOnly: r.ClickOnly,
		})
		return d.Allowed, err
	}
}
