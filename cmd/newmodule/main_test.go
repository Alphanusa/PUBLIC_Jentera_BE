package main

import "testing"

// A name whose last part is _test, an OS, or an architecture would make Go leave
// the module's files (module_<name>.go, <name>.go) out of normal builds, so its
// routes and migrations would be silently missing.
func TestConstrainedFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"product":        false,
		"order_item":     false,
		"linux_box":      false,
		"order_test":     true,
		"order_linux":    true,
		"upload_windows": true,
		"bar_amd64":      true,
		"foo_js":         true,
		"x_linux_arm64":  true,
	} {
		if got := constrainedFileName(name); got != want {
			t.Errorf("constrainedFileName(%q) = %v, want %v", name, got, want)
		}
	}
}
