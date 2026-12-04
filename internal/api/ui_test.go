package api

import (
	"errors"
	"testing"
)

type fakeLinker struct {
	section string
	err     error
}

func (l *fakeLinker) Link(section string) (string, error) {
	l.section = section
	if l.err != nil {
		return "", l.err
	}
	return "http://127.0.0.1:7381/#login=abc&page=" + section, nil
}

func TestUILink(t *testing.T) {
	l := &fakeLinker{}
	f := newFixture(t, func(d *Deps) { d.UI = l })
	var res UILinkResult
	f.mustCall("ui.link", UILinkParams{Section: "plugins"}, &res)
	if res.URL != "http://127.0.0.1:7381/#login=abc&page=plugins" || l.section != "plugins" {
		t.Errorf("ui.link = %+v (section %q)", res, l.section)
	}

	l.err = errors.New("no port")
	err := f.call("ui.link", nil, &res)
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeFailed {
		t.Errorf("a failing linker gave %v, want a CodeFailed error", err)
	}
}

func TestUILinkWhenTheUIIsOff(t *testing.T) {
	f := newFixture(t)
	err := f.call("ui.link", nil, nil)
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeUnavailable {
		t.Errorf("ui.link with no UI gave %v, want CodeUnavailable", err)
	}
}

func TestListenOnReopensTheMicrophoneAfterAStop(t *testing.T) {
	f := newFixture(t)
	f.mustCall("system.stop_everything", nil, &StopResult{})
	var st StatusResult
	f.mustCall("status.get", nil, &st)
	if !st.Muted {
		t.Fatal("a stop did not mute")
	}
	// Listening off must not unmute: only the way back does.
	off, on := false, true
	f.mustCall("system.set_listening", ListeningParams{Wake: &off}, nil)
	f.mustCall("status.get", nil, &st)
	if !st.Muted {
		t.Error("listening off unmuted the microphone")
	}
	var res ListeningResult
	f.mustCall("system.set_listening", ListeningParams{Wake: &on}, &res)
	f.mustCall("status.get", nil, &st)
	if st.Muted {
		t.Errorf("listening on after a stop left the microphone muted (%+v)", res)
	}
}
