package core

import (
	"testing"

	"github.com/irobinson010/footman/internal/plugins"
)

// Every text tool drives the screen (so the gate asks once untrusted content
// is in the task), and only the find tool is Read.
func TestTextToolsDriveTheScreen(t *testing.T) {
	tools := textEditTools(nil)
	if len(tools) != 5 {
		t.Fatalf("%d tools", len(tools))
	}
	for _, tl := range tools {
		s := tl.Spec()
		if !s.Drives {
			t.Errorf("%s does not set Drives", s.Name)
		}
		if (s.Name == "text_find") != (s.Permission == plugins.Read) {
			t.Errorf("%s has permission %v", s.Name, s.Permission)
		}
		if len(s.Schema) == 0 || s.Description == "" {
			t.Errorf("%s has no schema or description", s.Name)
		}
	}
}
