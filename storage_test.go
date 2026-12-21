package main

import (
	"strings"
	"testing"
)

func TestClassifyStorage(t *testing.T) {
	root := "100 90 0:50 / / rw,relatime master:1 - overlay overlay rw\n"
	mount := func(src, point, fs string) string {
		return root + "101 100 8:1 " + src + " " + point + " rw,relatime - " + fs + " /dev/sda1 rw\n"
	}
	anon := "/var/lib/docker/volumes/7be5b2c7d6e02f899dae46fe2b49e387018c38b102cdaf213ba46b190201f8f1/_data"
	cases := []struct {
		name, info string
		ok         bool
		says       string
	}{
		{"nothing mounted", root, false, "inside the container"},
		{"anonymous volume", mount(anon, "/data", "ext4"), false, "unnamed"},
		{"tmpfs", mount("/", "/data", "tmpfs"), false, "memory"},
		{"named volume", mount("/var/lib/docker/volumes/letterbox-data/_data", "/data", "ext4"), true, ""},
		{"host folder", mount("/home/me/letterbox", "/data", "ext4"), true, ""},
		{"unrelated mount with a similar name", mount("/srv/x", "/database", "ext4"), false, "inside the container"},
		{"unreadable", "", true, ""},
	}
	for _, c := range cases {
		s := classifyStorage(c.info, "/data")
		if s.Persistent != c.ok || !strings.Contains(s.Warning, c.says) {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
}
