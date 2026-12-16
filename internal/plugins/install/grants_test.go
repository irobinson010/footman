package install

import (
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

func TestGrantRisk(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"/", "/ is the whole computer"},
		{"/home/kate", "/home/kate is your whole home folder"},
		{"/var/home/kate/", "/var/home/kate/ is your whole home folder"},
		{"/root", "/root is your whole home folder"},
		{"/home", "/home holds your whole home folder"},
		{"~/.ssh", "~/.ssh holds your SSH keys"},
		{"~/.ssh/id_ed25519", "~/.ssh/id_ed25519 is part of your SSH keys"},
		{"/home/kate/.gnupg", "/home/kate/.gnupg holds your GnuPG keys"},
		{"~/.local/share/keyrings", "~/.local/share/keyrings holds your saved passwords (the keyring folders)"},
		{"~/.local", "~/.local holds your saved passwords (the keyring folders)"},
		{"/run/user/1000", "/run/user/1000 holds your session's sockets"},
		{"/run/user/1000/bus", "/run/user/1000/bus is part of your session's sockets (D-Bus"},
		{"/run/user/1000/keyring/ssh", "is part of your session's sockets"},
		{"/run/user", "/run/user holds your session's sockets"},
		{"/run", "/run holds your session's sockets"},
		{"/tmp", "/tmp is the temporary folder every program shares"},
		{"/tmp/", "is the temporary folder every program shares"},
		{"/tmp/.X11-unix", "/tmp/.X11-unix holds your display's sockets"},
		{"/tmp/ssh-XXXXabcd/agent.123", "is part of ssh-agent's socket"},
		// Ordinary grants say nothing.
		{"~/Documents", ""},
		{"~/.config/notes", ""},
		{"/tmp/notes-export", ""},
		{"/run/media/kate/usb", ""},
		{"/srv/music", ""},
	} {
		got := grantRisk(c.path, false)
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
	}
}

func TestDescribeWarnsOfGrantsThatAmountToNoSandbox(t *testing.T) {
	man := &manifest.Manifest{}
	man.Plugin.Name, man.Plugin.Version = "notes", "1.0.0"
	man.Permissions.Filesystem = manifest.Filesystem{Read: []string{"~/Documents", "~/.ssh"}, Write: []string{"/run/user/1000", "~/.ssh"}}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "Be careful: with these, Footman's sandbox does little",
		"      ~/.ssh holds your SSH keys.", "      /run/user/1000 holds your session's sockets")
	if strings.Count(text, "~/.ssh holds") != 1 || strings.Contains(text, "~/Documents holds") {
		t.Errorf("summary:\n%s", text)
	}

	man.Permissions.Filesystem = manifest.Filesystem{Read: []string{"~/Documents"}}
	if text := strings.Join(Describe(man, "linux", "amd64"), "\n"); strings.Contains(text, "Be careful") {
		t.Errorf("an ordinary grant was warned of:\n%s", text)
	}
}

// Writing where the owner's session runs files from (autostart, systemd
// units, shell start-up files, ~/.local/bin) runs code outside the sandbox;
// reading there does not.
func TestGrantRiskOfWritingWhatTheSessionRuns(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"~/.config/autostart", "~/.config/autostart holds programs your desktop starts when you log in"},
		{"~/.config/autostart/notes.desktop", "is part of programs your desktop starts"},
		{"~/.config/systemd/user", "is part of services your session runs"},
		{"~/.bashrc", "~/.bashrc holds your shell settings"},
		{"/home/kate/.profile", "holds your login settings"},
		{"~/.local/bin", "~/.local/bin holds programs your shell runs by name"},
		{"~/.config", "~/.config holds programs your desktop starts when you log in, and services your session runs"},
		{"~/.config/notes", ""},
	} {
		if got := grantRisk(c.path, true); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("write %s: %q, want %q", c.path, got, c.want)
		}
		if c.path != "~/.config" { // ~/.config holds nothing secret to read
			if got := grantRisk(c.path, false); got != "" {
				t.Errorf("read %s: %q, want nothing", c.path, got)
			}
		}
	}
	man := &manifest.Manifest{}
	man.Plugin.Name, man.Plugin.Version = "notes", "1.0.0"
	man.Permissions.Filesystem = manifest.Filesystem{Read: []string{"~/.bashrc"}}
	if text := strings.Join(Describe(man, "linux", "amd64"), "\n"); strings.Contains(text, "Be careful") {
		t.Errorf("reading ~/.bashrc was warned of:\n%s", text)
	}
	man.Permissions.Filesystem = manifest.Filesystem{Read: []string{"~/.bashrc"}, Write: []string{"~/.bashrc"}}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "Be careful", "      ~/.bashrc holds your shell settings, which your shell runs.")
}
