package config

import (
	"bytes"
	"os"
	"testing"
)

func TestExampleAndInvalidConfig(t *testing.T) {
	const path = "../../configs/server.example.yaml"
	cfg, err := Load(path)
	if err != nil || cfg.Tenant.Workspace.Name != "workspace-pvc" {
		t.Fatalf("Load example: %v, %v", cfg, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{
		bytes.Replace(data, []byte("  audience:"), []byte("  typo:"), 1),
		bytes.Replace(data, []byte(`audience: "next-hephaestus-cli"`), []byte(`audience: ""`), 1),
		bytes.Replace(data, []byte(`cpu: "2"`), []byte(`cpu: "0"`), 1),
		append(bytes.Clone(data), []byte("\n---\n{}\n")...),
	} {
		if _, err := Decode(bytes.NewReader(invalid)); err == nil {
			t.Errorf("accepted invalid configuration")
		}
	}
}
