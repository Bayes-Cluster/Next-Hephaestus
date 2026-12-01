package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSecretEnvDotenv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("export TOKEN='abc=123' # note\nEMPTY=\n"), 0600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	if err := loadSecretEnv(path, values); err != nil {
		t.Fatal(err)
	}
	if empty, ok := values["EMPTY"]; values["TOKEN"] != "abc=123" || !ok || empty != "" {
		t.Fatal("dotenv assignments were not decoded")
	}
}
