package main

import (
	"strings"
	"testing"
)

func TestTokenCommands(t *testing.T) {
	out, err := runCLI(t, "token", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"create", "ls", "revoke"} {
		if !strings.Contains(out, name) {
			t.Errorf("missing command %s", name)
		}
	}
}
