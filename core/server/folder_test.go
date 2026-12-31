package server

import (
	"encoding/json"
	"testing"
)

func TestProjectFolder(t *testing.T) {
	for _, test := range []struct{ home, folder, want string }{
		{"/home/a", "", "/home/a/projects"},
		{"/home/a", " ~/kerja/ ", "/home/a/kerja"},
		{"/home/a", "~/kerja/../lain", "/home/a/lain"},
		{"/home/a", "/srv//projects/", "/srv/projects"},
		{"/home/a", "/home/ab", "/home/ab"},
		{"/home/a", "/home/a b/é", "/home/a b/é"},
		{"", "", "~/projects"}, // nobody connected yet
		{"", "~/kerja", "~/kerja"},
		// Not a folder of its own.
		{"/home/a", "/", ""},
		{"/home/a", "/srv/..", ""},
		{"/home/a", "~", ""},
		{"/home/a", "~/..", ""},
		{"/home/a", "/home", ""},
		{"/home/a", "/home/a", ""},
		{"", "~", ""},
		// Not a full path.
		{"/home/a", "projects", ""},
		{"/home/a", "~b/projects", ""},
		{"/home/a", "/srv/a\nb", ""},
		{"/home/a", "/srv/a\x00", ""},
	} {
		row := &Record{}
		row.Readiness, _ = json.Marshal(Readiness{Home: test.home})
		err := setProjectFolder(row, test.folder)
		if (err != nil) != (test.want == "") || err == nil && projectFolder(row) != test.want {
			t.Errorf("%q with home %q: %q, %v; want %q", test.folder, test.home, projectFolder(row), err, test.want)
		}
	}
	if got := projectFolder(&Record{ProjectFolder: "/C:/Users/a/projects"}); got != "/C:/Users/a/projects" {
		t.Errorf("a computer: %q", got)
	}
}
