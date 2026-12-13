package permissions

import (
	"encoding/json"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins"
)

// SetSettingTool is the built-in tool that changes a setting by voice.
const SetSettingTool = "set_setting"

// tightensSetting reports whether the call is the built-in set_setting tool
// making a change that only tightens security (config.Tightens) from the
// current value, so the gate lets it through whatever permissions.act says:
// a deny or confirm policy must not stop the owner tightening by voice
// (ADR-0039, #98). Anything else, including a change that loosens, a value
// that does not parse or a setting that is not voice-settable, is not
// tightening here, and Settings.Set applies the voice policy on its own.
// Who is speaking is not decided here: the speaker check (ADR-0077) runs
// before the gate, and set_setting is security-sensitive, so a guest or
// unknown voice never gets this far.
func tightensSetting(spec plugins.ToolSpec, args json.RawMessage, cfg *config.Config) bool {
	if spec.Plugin != "" || spec.Name != SetSettingTool {
		return false
	}
	var a struct{ Key, Value string }
	if err := json.Unmarshal(args, &a); err != nil || a.Key == "" {
		return false
	}
	v, err := config.ParseValue(a.Key, a.Value)
	if err != nil {
		return false
	}
	return config.Tightens(a.Key, cfg.Get(a.Key), v)
}
