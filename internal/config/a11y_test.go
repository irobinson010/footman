package config

import "testing"

func TestHandsfreeAccessibilityKey(t *testing.T) {
	c, err := Parse(nil)
	if err != nil || c.String("handsfree.accessibility") != "off" {
		t.Fatalf("default = %q, %v", c.String("handsfree.accessibility"), err)
	}
	for _, v := range []string{"off", "auto", "on"} {
		c, err := Parse([]byte("[handsfree]\naccessibility = \"" + v + "\"\n"))
		if err != nil || c.String("handsfree.accessibility") != v {
			t.Errorf("%s: %q, %v", v, c.String("handsfree.accessibility"), err)
		}
	}
	if _, err := Parse([]byte("[handsfree]\naccessibility = \"always\"\n")); err == nil {
		t.Error("accepted accessibility = always")
	}
	if _, err := Parse([]byte("[handsfree]\naccessibility = true\n")); err == nil {
		t.Error("accepted a boolean")
	}
}
