package backend

import "testing"

func TestRedactRemote(t *testing.T) {
	tests := map[string]string{
		"https://user:secret@example.com/x.git": "https://user:xxxxx@example.com/x.git",
		"https://user@example.com/x.git":        "https://user@example.com/x.git",
		"https://example.com/x.git":             "https://example.com/x.git",
		"git@github.com:x/y.git":                "git@github.com:x/y.git",
		"ssh://git@10.0.0.1/x.git":              "ssh://git@10.0.0.1/x.git",
	}
	for in, want := range tests {
		if got := redactRemote(in); got != want {
			t.Errorf("redactRemote(%q) = %q, want %q", in, got, want)
		}
	}
}
