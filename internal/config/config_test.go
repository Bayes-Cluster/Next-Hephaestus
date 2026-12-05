package config

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestFinishedTTL(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(string(data), "workload:\n  finished_ttl_seconds: 86400\n\n", "", 1)
	for _, tt := range []struct {
		name, yaml string
		want       int32
	}{
		{"default", "", 86400},
		{"override", "\nworkload:\n  finished_ttl_seconds: 3600\n", 3600},
		{"negative", "\nworkload:\n  finished_ttl_seconds: -1\n", -1},
		{"zero", "\nworkload:\n  finished_ttl_seconds: 0\n", -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Decode(strings.NewReader(base + tt.yaml))
			if tt.want < 0 {
				if err == nil || !strings.Contains(err.Error(), "workload.finished_ttl_seconds") {
					t.Fatalf("expected TTL validation error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Workload.FinishedTTLSeconds; got != tt.want {
				t.Fatalf("TTL = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestWorkspaceSizeDefaultsAndCap(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defaults := bytes.Replace(data, []byte("    size: 50Gi\n"), nil, 1)
	cfg, err := Decode(bytes.NewReader(defaults))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tenant.Workspace.Size != "50Gi" {
		t.Fatalf("workspace size = %s, want 50Gi", cfg.Tenant.Workspace.Size)
	}
	overCap := bytes.Replace(data, []byte("    size: 50Gi\n"), []byte("    size: 51Gi\n"), 1)
	if _, err := Decode(bytes.NewReader(overCap)); err == nil || !strings.Contains(err.Error(), "must be at most 50Gi") {
		t.Fatalf("over-cap config error = %v", err)
	}
}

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
		bytes.Replace(data, []byte("  devpod_reaper_interval: 1m"), []byte("  devpod_reaper_interval: 1m\n  devpod_max_runtime_minutes: 2000"), 1),
		bytes.Replace(data, []byte("  devpod_reaper_interval: 1m"), []byte("  devpod_reaper_interval: 1m\n  devpod_max_runtime_limit_minutes: 0"), 1),
		append(bytes.Clone(data), []byte("\n---\n{}\n")...),
	} {
		if _, err := Decode(bytes.NewReader(invalid)); err == nil {
			t.Errorf("accepted invalid configuration")
		}
	}
}

func TestYAMLRateMicros(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, micros string
		valid        bool
	}{
		{"largest integer a browser keeps exact", "9007199254740991", true},
		{"largest int64", "9223372036854775807", true},
		{"negative", "-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit := bytes.Replace(data, []byte("    gpu_hour_micros: 0\n"), []byte("    gpu_hour_micros: "+tc.micros+"\n"), 1)
			unitConfig, err := Decode(bytes.NewReader(unit))
			if (err == nil) != tc.valid {
				t.Fatalf("unit rate %s, valid = %t, got %v", tc.micros, tc.valid, err)
			}
			if tc.valid && fmt.Sprint(unitConfig.Billing.RateCard.GPUHourMicros) != tc.micros {
				t.Fatalf("unit rate changed: got %d, want %s", unitConfig.Billing.RateCard.GPUHourMicros, tc.micros)
			}
			flavor := bytes.Replace(data, []byte("    cpu: \"2\"\n"), []byte("    cpu: \"2\"\n    hourly_rate_micros: "+tc.micros+"\n"), 1)
			flavorConfig, err := Decode(bytes.NewReader(flavor))
			if (err == nil) != tc.valid {
				t.Fatalf("flavor rate %s, valid = %t, got %v", tc.micros, tc.valid, err)
			}
			if tc.valid {
				rate := flavorConfig.Flavors[0].HourlyRateMicros
				if rate == nil || fmt.Sprint(*rate) != tc.micros {
					t.Fatalf("flavor rate changed: want %s", tc.micros)
				}
			}
		})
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

func TestWorkspaceStorageClassEmptyIsDefaultClass(t *testing.T) {
	data, err := os.ReadFile("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	empty := bytes.Replace(data, []byte(`storage_class: "local-path"`), []byte(`storage_class: ""`), 1)
	if _, err := Decode(bytes.NewReader(empty)); err != nil {
		t.Fatalf("empty workspace class must mean the cluster default StorageClass: %v", err)
	}
	bad := bytes.Replace(data, []byte(`storage_class: "local-path"`), []byte(`storage_class: "Default Class"`), 1)
	if _, err := Decode(bytes.NewReader(bad)); err == nil {
		t.Fatal("accepted an invalid StorageClass name")
	}
}
