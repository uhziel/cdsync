package baidu

import "testing"

func TestParseRemote(t *testing.T) {
	cases := []struct {
		in, sub, path string
		wantErr       bool
	}{
		{in: "bd:", sub: "", path: "/apps/cdsync"},
		{in: "bd:/", sub: "", path: "/apps/cdsync"},
		{in: "bd:backups", sub: "backups", path: "/apps/cdsync/backups"},
		{in: "bd:/backups/photos/", sub: "backups/photos", path: "/apps/cdsync/backups/photos"},
		{in: "bd:a//b", sub: "a/b", path: "/apps/cdsync/a/b"},
		{in: "bd:backups/./x", sub: "backups/x", path: "/apps/cdsync/backups/x"},
		{in: "bd:../etc", wantErr: true},
		{in: "bd:a/../../b", wantErr: true},
		{in: "/apps/cdsync", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, c := range cases {
		r, err := ParseRemote(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseRemote(%q) 应该报错", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRemote(%q): %v", c.in, err)
			continue
		}
		if r.Sub != c.sub || r.Path() != c.path {
			t.Errorf("ParseRemote(%q) = sub %q, path %q; want %q, %q", c.in, r.Sub, r.Path(), c.sub, c.path)
		}
	}
}

func TestRemoteString(t *testing.T) {
	for in, want := range map[string]string{"bd:/": "bd:", "bd:a//b/": "bd:a/b"} {
		r, err := ParseRemote(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.String(); got != want {
			t.Errorf("%q 规范化为 %q, want %q", in, got, want)
		}
	}
}
