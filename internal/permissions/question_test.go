package permissions_test

import (
	"encoding/json"
	"testing"

	"github.com/irobinson010/footman/internal/permissions"
)

func TestQuestion(t *testing.T) {
	for _, c := range []struct{ name, args, want string }{
		{"open_url", `{"url":"https://www.example.com/a/b?q=1"}`, "Shall I open example.com?"},
		{"open_url", `{"url":"example.org"}`, "Shall I open example.org?"},
		{"open_url", `{"urls":["https://www.example.com/a","https://example.org/b","http://third.example/c"]}`, "Shall I open example.com, example.org and third.example?"},
		{"open_url", `{"url":"https://a.example","urls":["https://b.example"]}`, "Shall I open a.example and b.example?"},
		{"open_url", `{"urls":["https://www.example.com/a"]}`, "Shall I open example.com?"},
		{"open_app", `{"app":"Firefox"}`, "Shall I open Firefox?"},
		{"quick_action", `{"action":"volume down"}`, "Shall I do this: volume down?"},
		{"open", `{"command":"open youtube."}`, "Shall I open youtube?"},
		{"delete_file", `{"path":"/tmp/x"}`, "Shall I go ahead with delete file?"},
		{"send_email", ``, "Shall I go ahead with send email?"},
		{"signal__send_message", `{"contact":"Kate","text":"running  late\nsee you soon"}`, "Send to Kate: running late see you soon?"},
		{"ui_click", `{"action":"click","name":"Send","app":"Thunderbird"}`, "Click Send in Thunderbird?"},
		{"ui_click", `{"action":"click","name":"Send"}`, "Click Send?"},
		{"signal__reply", `{"text":"on my way"}`, "Send this reply: on my way?"},
		{"signal__reply", `{"contact":"Sam Lee","text":"ok"}`, "Send to Sam Lee: ok?"},
		{"email__send_message", `{"account":"work","contact":"Kate","text":"on my way"}`, "Send from work to Kate: on my way?"},
		{"email__reply", `{"account":"work","contact":"Kate","text":"ok"}`, "Send from work to Kate: ok?"},
		{"email__reply", `{"account":"work","text":"ok"}`, "Send this reply from work: ok?"},
	} {
		if got := permissions.Question(c.name, json.RawMessage(c.args)); got != c.want {
			t.Errorf("Question(%s, %s) = %q, want %q", c.name, c.args, got, c.want)
		}
	}
}
