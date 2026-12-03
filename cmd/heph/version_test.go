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
