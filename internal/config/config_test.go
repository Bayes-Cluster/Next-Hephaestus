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

func TestImageDefaultPorts(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ports string
		valid bool
	}{
		{"[1024, 65535]", true},
		{"[8888, 8888]", false},
		{"[1023]", false},
		{"[65536]", false},
		{"[8888.5]", false},
	} {
		t.Run(tc.ports, func(t *testing.T) {
			fixture := bytes.Replace(data, []byte("images:\n"), []byte("images:\n  - name: notebook\n    image: notebook:v1\n    default_ports: "+tc.ports+"\n"), 1)
			if _, err := Decode(bytes.NewReader(fixture)); (err == nil) != tc.valid {
				t.Fatalf("default_ports %s, valid = %t, got %v", tc.ports, tc.valid, err)
			}
		})
	}
}

func TestWildcardProxyHTTPConfig(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`proxy_wildcard_domain: ""`), []byte(`proxy_wildcard_domain: "*.apps.heph.dev.test"`), 1)
	data = bytes.Replace(data, []byte("https://heph.example.com"), []byte("http://heph.dev.test"), 1)
	if _, err := Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	insideAppDomain := bytes.Replace(data, []byte("http://heph.dev.test"), []byte("http://console.apps.heph.dev.test"), 1)
	if _, err := Decode(bytes.NewReader(insideAppDomain)); err == nil {
		t.Fatal("accepted a control-plane origin inside the wildcard domain")
	}
}
