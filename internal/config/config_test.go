package config

import (
	"strings"
	"testing"
)

func TestStrictConfig(t *testing.T) {
	valid := `{"version":1,"upstreams":{"p":{"endpoints":["http://localhost:8081"]}},"routes":[{"id":"p","upstream":"p"}]}`
	if _, e := Parse([]byte(valid)); e != nil {
		t.Fatal(e)
	}
	for _, b := range []string{strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1), strings.Replace(valid, `"version":1`, `"version":1,"typo":3`, 1), strings.Replace(valid, `http://localhost:8081`, `http://user:secret@localhost`, 1), strings.Replace(valid, `"upstream":"p"`, `"upstream":"missing"`, 1), "version: 1\nversion: 1\n"} {
		if _, e := Parse([]byte(b)); e == nil {
			t.Fatalf("accepted %s", b)
		}
	}
}
