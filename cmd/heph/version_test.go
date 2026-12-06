package main

import (
	"bytes"
	"testing"
)

func TestVersion(t *testing.T) {
	t.Setenv("HEPH_TOKEN", "unused")
	t.Setenv("HEPH_SERVER", "")
	for _, arg := range []string{"version", "--version"} {
		t.Run(arg, func(t *testing.T) {
			root := newRoot()
			var stdout bytes.Buffer
			root.SetOut(&stdout)
			root.SetArgs([]string{arg})
			if err := root.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, want := stdout.String(), "dev\n"; got != want {
				t.Fatalf("heph %s = %q, want %q", arg, got, want)
			}
		})
	}
}

// --json prints the version as an object instead of a bare line.
func TestVersionJSON(t *testing.T) {
	t.Setenv("HEPH_TOKEN", "unused")
	root := newRoot()
	var stdout bytes.Buffer
	root.SetOut(&stdout)
	root.SetArgs([]string{"--json", "version"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := stdout.String(), "{\n  \"version\": \"dev\"\n}\n"; got != want {
		t.Fatalf("heph --json version = %q, want %q", got, want)
	}
}
