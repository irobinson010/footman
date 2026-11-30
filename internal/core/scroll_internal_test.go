package core

import "testing"

// ui_scroll drives the screen (ADR-0046 section 9).
func TestUIScrollToolSpec(t *testing.T) {
	s := uiScrollTool{}.Spec()
	if !s.Drives || s.Name != UIScrollTool || len(s.Schema) == 0 || s.Description == "" {
		t.Errorf("spec = %+v", s)
	}
}
