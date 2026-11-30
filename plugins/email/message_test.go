package main

import (
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestHTMLToText(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"paragraphs and entities", "<p>Hello &amp; welcome</p><p>Second&nbsp;line</p>", "Hello & welcome\n\nSecond line"},
		{"breaks", "one<br>two<br/>three", "one\ntwo\nthree"},
		{"lists", "<ul><li>a</li><li>b</li></ul>", "- a\n- b"},
		{"script and style vanish", "<style>p{x:y}</style><script>alert(1)</script><p>text</p>", "text"},
		{"head and title vanish", "<html><head><title>T</title></head><body>body</body></html>", "body"},
		{"links keep their text", `<a href="https://example.com/x">click here</a>`, "click here"},
		{"table cells", "<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>", "a b\nc"},
		{"whitespace collapses", "<div>  many    spaces \n\n\n and lines </div>", "many spaces and lines"},
		{"plain text passes through", "just text", "just text"},
	} {
		if got := htmlToText(tc.in); got != tc.want {
			t.Errorf("%s: htmlToText(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestTrimQuoted(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"gmail style", "Sounds good.\n\nOn Tue, 24 Nov 2026 at 10:00, Sam Lee <sam@example.com> wrote:\n> Are you coming?\n> Reply soon.", "Sounds good."},
		{"wrapped attribution", "Yes.\n\nOn Tue, 24 Nov 2026 at 10:00 AM, Sam Lee <sam.lee.with.a.long@example.com>\nwrote:\n> Are you coming?", "Yes."},
		{"quoted lines only", "Inline answer\n> quoted\nmore", "Inline answer\nmore"},
		{"outlook header block", "Thanks!\n\nFrom: Sam Lee <sam@example.com>\nSent: Tuesday, November 24, 2026 10:00 AM\nTo: Kate\nSubject: Hi\n\nOld text", "Thanks!"},
		{"original message rule", "Fine.\n\n-----Original Message-----\nFrom: x\nOld", "Fine."},
		{"signature", "See you.\n\n-- \nSam Lee\nSomewhere Inc.", "See you."},
		{"phone footer", "On my way.\n\nSent from my iPhone", "On my way."},
		{"german", "Ja.\n\nAm 24.11.2026 um 10:00 schrieb Sam Lee <sam@example.com>:\n> Kommst du?", "Ja."},
		{"nothing left falls back", "> only a quote\n> of something", "> only a quote\n> of something"},
		{"ordinary text kept", "On Friday we meet.\nBring snacks.", "On Friday we meet.\nBring snacks."},
		{"a from: line alone is kept", "From: the desk\nplease note", "From: the desk\nplease note"},
	} {
		if got := trimQuoted(tc.in); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestCapText(t *testing.T) {
	s := strings.Repeat("word ", 100)
	got, cut := capText(s, 50)
	if len([]rune(got)) > 50 || cut == 0 || strings.HasSuffix(got, " ") || strings.HasSuffix(got, "wor") {
		t.Errorf("got %q, cut %d", got, cut)
	}
	if got, cut := capText("short", 50); got != "short" || cut != 0 {
		t.Errorf("short text changed: %q %d", got, cut)
	}
	if got, _ := capText(strings.Repeat("é", 100), 10); len([]rune(got)) != 10 {
		t.Errorf("multi-byte text cut by bytes: %q", got)
	}
}

func TestClean(t *testing.T) {
	if got := clean("Hi\r\nBcc: x\t\u2028there\x00", 100); got != "Hi Bcc: x there" {
		t.Errorf("%q", got)
	}
	if got := clean(strings.Repeat("a", 300), 10); got != "aaaaaaaaaa..." {
		t.Errorf("%q", got)
	}
}

func TestParseMessageMultipartAlternative(t *testing.T) {
	raw := "From: =?UTF-8?Q?Jos=C3=A9_N=C3=BA=C3=B1ez?= <jose@example.org>\r\nTo: me@example.com\r\nSubject: =?UTF-8?B?Q2Fmw6k=?=\r\nDate: Wed, 25 Nov 2026 09:30:00 +0000\r\n" +
		"Message-ID: <abc@example.org>\r\nIn-Reply-To: <prev@example.com>\r\nReferences: <a@x> <b@x>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=B\r\n\r\n--B\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nplain version\r\n--B\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n<p>html version</p>\r\n--B--\r\n"
	p, err := parseMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "Café" || p.From[0].Name != "José Núñez" || p.MessageID != "abc@example.org" || p.InReplyTo != "prev@example.com" ||
		len(p.References) != 2 || p.References[1] != "b@x" || p.Date.IsZero() {
		t.Errorf("headers = %+v", p)
	}
	if p.Text != "plain version" {
		t.Errorf("the plain part should win: %q", p.Text)
	}
}

func TestParseMessageCharsetsAndEncodings(t *testing.T) {
	raw := "From: a@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nCaf=E9 =E0 la carte\r\n"
	p, err := parseMessage([]byte(raw))
	if err != nil || p.Text != "Café à la carte" {
		t.Errorf("%q, %v", p.Text, err)
	}
	raw = "From: a@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\nSGVsbG8gd29ybGQ=\r\n"
	if p, _ := parseMessage([]byte(raw)); p.Text != "Hello world" {
		t.Errorf("base64: %q", p.Text)
	}
	// A message cut off in the middle (the fetch was capped) still reads.
	raw = "From: a@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\nContent-Type: text/plain\r\n\r\nthe start of it\r\n--B\r\nContent-Type: application/zip\r\nContent-Disposition: attachment; filename=big.zip\r\n\r\nUEsDBAoAAAAA"
	p, err = parseMessage([]byte(raw))
	if err != nil || p.Text != "the start of it" || len(p.Attachments) != 1 || p.Attachments[0] != "big.zip" {
		t.Errorf("cut message: %+v, %v", p, err)
	}
	// HTML only.
	raw = "From: a@example.com\r\nSubject: x\r\nContent-Type: text/html\r\n\r\n<div>only <b>html</b></div>\r\n"
	if p, _ := parseMessage([]byte(raw)); p.Text != "only html" {
		t.Errorf("html only: %q", p.Text)
	}
}

func TestWhen(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-3 * time.Hour), "today 09:00"},
		{now.AddDate(0, 0, -1), "yesterday 12:00"},
		{now.AddDate(0, 0, -5), "Fri 20 Nov"},
		{now.AddDate(-1, 0, 0), "Tue 25 Nov 2025"},
		{time.Time{}, "unknown date"},
	} {
		if got := when(tc.t, now); got != tc.want {
			t.Errorf("when(%v) = %q, want %q", tc.t, got, tc.want)
		}
	}
}

func TestReplySubject(t *testing.T) {
	for in, want := range map[string]string{
		"Hello":          "Re: Hello",
		"Re: Hello":      "Re: Hello",
		"RE: Re: Hello":  "Re: Hello",
		"AW: Hallo":      "Re: Hallo",
		"":               "Re:",
		"Hi\r\nBcc: x@y": "Re: Hi Bcc: x@y",
	} {
		if got := replySubject(in); got != want {
			t.Errorf("replySubject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOutgoingBuild(t *testing.T) {
	o := outgoing{
		From:    mail.Address{Name: "Sam Lee", Address: "sam@example.com"},
		To:      []*mail.Address{{Name: "José Núñez", Address: "jose@example.org"}},
		Subject: "Café ☕",
		Body:    "Grüße\nsecond line",
		Date:    time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
	}
	raw, id, err := o.build()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(id, "@example.com") || len(id) < 20 {
		t.Errorf("message id = %q", id)
	}
	// What was built reads back the same.
	p, err := parseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "Café ☕" || p.To[0].Name != "José Núñez" || p.From[0].Address != "sam@example.com" || p.Text != "Grüße\nsecond line" || p.MessageID != id {
		t.Errorf("round trip = %q %q %q %q %q id=%q", p.Subject, p.To[0].Name, p.From[0].Address, p.Text, p.MessageID, id)
	}
	if strings.Count(string(raw), "\n") != strings.Count(string(raw), "\r\n") {
		t.Error("bare line feeds in the message")
	}
}
