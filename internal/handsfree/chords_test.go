package handsfree

import "testing"

func TestClassifyChord(t *testing.T) {
	for _, c := range []struct {
		combo string
		want  ChordClass
	}{
		{"Ctrl+Enter", ChordSend},
		{"Ctrl+Shift+Enter", ChordSend},
		{"Alt+S", ChordSend},
		{"Enter", ChordPlain}, // by context, see ComposeConfig
		{"Shift+Enter", ChordPlain},
		{"Alt+Enter", ChordPlain},
		{"Ctrl+S", ChordPlain},
		{"Alt+Shift+S", ChordPlain},
		{"Alt+F4", ChordClose},
		{"Ctrl+W", ChordClose},
		{"Ctrl+Shift+W", ChordClose},
		{"Ctrl+Q", ChordClose},
		{"W", ChordPlain},
		{"Ctrl+T", ChordPlain},
		{"Super+R", ChordRun},
		{"Alt+F2", ChordRun},
		{"Super+D", ChordPlain},
		{"Super+Left", ChordPlain},
		{"Super", ChordPlain},
		{"Alt+Tab", ChordPlain},
	} {
		if got := ClassifyChord(c.combo); got != c.want {
			t.Errorf("ClassifyChord(%q) = %d, want %d", c.combo, got, c.want)
		}
	}
}

func TestSequenceClassifyTakesTheHighest(t *testing.T) {
	for _, c := range []struct {
		say  string
		want ChordClass
	}{
		{"control t then escape", ChordPlain},
		{"control w then control t", ChordClose},
		{"control q then control enter", ChordSend},
		{"super r then control w", ChordClose},
	} {
		seq, err := Parse(c.say)
		if err != nil {
			t.Fatal(err)
		}
		if got := seq.Classify(); got != c.want {
			t.Errorf("%q classified %d, want %d", c.say, got, c.want)
		}
	}
	if seq, _ := Parse("shift enter"); seq.HasPlainEnter() {
		t.Error("shift enter is not a plain Enter")
	}
	if seq, _ := Parse("tab then enter"); !seq.HasPlainEnter() {
		t.Error("enter is a plain Enter")
	}
}

func TestComposeConfig(t *testing.T) {
	var def ComposeConfig
	for _, c := range []struct {
		cfg               ComposeConfig
		app, window, role string
		want              bool
	}{
		{def, "org.mozilla.Thunderbird", "Write: Hi", "textarea", true},
		{def, "brave-browser", "Inbox - Gmail - Brave", "textfield", true},
		{def, "brave-browser", "Offer - Brave", "textfield", false},
		{def, "org.mozilla.Thunderbird", "Write: Hi", "button", false},
		{def, "org.mozilla.Thunderbird", "Write: Hi", "password", false},
		{def, "kate", "notes.txt", "textarea", false},
		{ComposeConfig{Apps: []string{"kate"}}, "kate", "notes.txt", "textarea", true},
		{ComposeConfig{Apps: []string{"kate"}}, "slack", "x", "textarea", false},
		{ComposeConfig{Apps: []string{}}, "slack", "x", "textarea", false},
		{ComposeConfig{Apps: []string{" "}}, "slack", "x", "textarea", false},
	} {
		if got := c.cfg.Compose(c.app, c.window, c.role); got != c.want {
			t.Errorf("%+v Compose(%q, %q, %q) = %v, want %v", c.cfg, c.app, c.window, c.role, got, c.want)
		}
	}
}
