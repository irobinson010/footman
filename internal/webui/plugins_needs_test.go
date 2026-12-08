package webui

import (
	"errors"
	"testing"
)

// Optional settings that need another (a second email account, ADR-0074)
// feed the installer exactly the lines it will ask for.
func TestAnswersLeaveOutSettingsThatNeedAnUnsetOne(t *testing.T) {
	pv := &PluginPreview{PluginView: PluginView{
		Settings: []PluginSetting{
			{Key: "address", Type: "string", Label: "Address"},
			{Key: "password", Type: "secret", Label: "Password"},
			{Key: "second_name", Type: "string", Label: "Second name", Optional: true},
			{Key: "second_address", Type: "string", Label: "Second address", Needs: "second_name"},
			{Key: "second_password", Type: "secret", Label: "Second password", Needs: "second_name"},
		},
		Missing: []string{"address", "password"},
	}}
	m := &PluginManager{}

	in, secrets, err := m.answers(pv, PluginRequest{Settings: map[string]string{"address": "sam@example.com"}, Secrets: map[string]string{"password": "p1"}})
	if err != nil {
		t.Fatal(err)
	}
	if in != "sam@example.com\n\n" || len(secrets) != 1 || secrets[0] != "p1" {
		t.Errorf("no second account: input %q, secrets %q", in, secrets)
	}

	in, secrets, err = m.answers(pv, PluginRequest{
		Settings: map[string]string{"address": "sam@example.com", "second_name": "work", "second_address": "sam@work.example.com"},
		Secrets:  map[string]string{"password": "p1", "second_password": "p2"}})
	if err != nil {
		t.Fatal(err)
	}
	if in != "sam@example.com\nwork\nsam@work.example.com\n" || len(secrets) != 2 || secrets[1] != "p2" {
		t.Errorf("with a second account: input %q, secrets %q", in, secrets)
	}

	// A name without its address or password is refused, not half saved.
	_, _, err = m.answers(pv, PluginRequest{
		Settings: map[string]string{"address": "sam@example.com", "second_name": "work"},
		Secrets:  map[string]string{"password": "p1"}})
	if !errors.Is(err, ErrBadRequest) {
		t.Errorf("a name with no address: %v", err)
	}
}
