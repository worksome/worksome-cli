package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHosts(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hosts.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadHostsMissingFile(t *testing.T) {
	hosts, err := LoadHostsFrom(filepath.Join(t.TempDir(), "hosts.yaml"))
	if err != nil || len(hosts) != 0 {
		t.Errorf("LoadHostsFrom(missing) = %v, %v; want no hosts and no error", hosts, err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if hosts, err := LoadHosts(); err != nil || len(hosts) != 0 {
		t.Errorf("LoadHosts() = %v, %v; want no hosts and no error", hosts, err)
	}
}

func TestLoadHostsValid(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	content := "hosts:\n  - api: Gateway.Example.Test\n    app: App.Example.Test\n  - api: api.one.example.test\n    app: one.example.test\n"
	if err := os.MkdirAll(filepath.Join(home, ".worksome"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".worksome", "hosts.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	hosts, err := LoadHosts()
	if err != nil || len(hosts) != 2 {
		t.Fatalf("LoadHosts() = %v, %v; want two hosts", hosts, err)
	}
	tests := []struct {
		host, want string
		ok         bool
	}{
		{"gateway.example.test", "app.example.test", true},
		{"APP.example.test", "app.example.test", true},
		{"api.one.example.test", "one.example.test", true},
		{"other.example.test", "", false},
	}
	for _, tt := range tests {
		if got, ok := AppHostFor(hosts, tt.host); got != tt.want || ok != tt.ok {
			t.Errorf("AppHostFor(%q) = %q, %v; want %q, %v", tt.host, got, ok, tt.want, tt.ok)
		}
	}
}

func TestLoadHostsMalformed(t *testing.T) {
	for name, content := range map[string]string{
		"invalid yaml":                 "hosts: [",
		"wrong shape":                  "hosts: gateway.example.test\n",
		"missing app":                  "hosts:\n  - api: gateway.example.test\n",
		"url not a host":               "hosts:\n  - api: https://gateway.example.test\n    app: app.example.test\n",
		"host with a port":             "hosts:\n  - api: gateway.example.test\n    app: app.example.test:8443\n",
		"wildcard in api only":         "hosts:\n  - api: \"*-api.sandboxes.example.test\"\n    app: app.example.test\n",
		"wildcard in app only":         "hosts:\n  - api: gateway.example.test\n    app: \"*.sandboxes.example.test\"\n",
		"wildcard not leading":         "hosts:\n  - api: \"api-*.sandboxes.example.test\"\n    app: \"*.sandboxes.example.test\"\n",
		"wildcard outside first label": "hosts:\n  - api: \"api.*.example.test\"\n    app: \"*.sandboxes.example.test\"\n",
		"wildcard without a domain":    "hosts:\n  - api: \"*-api\"\n    app: \"*\"\n",
		"two wildcards":                "hosts:\n  - api: \"**-api.sandboxes.example.test\"\n    app: \"*.sandboxes.example.test\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeHosts(t, content)
			if _, err := LoadHostsFrom(path); err == nil || !strings.Contains(err.Error(), "hosts file") {
				t.Errorf("LoadHostsFrom() error = %v; want a hosts-file error", err)
			}
		})
	}
}

func TestAppHostForWildcard(t *testing.T) {
	path := writeHosts(t, `hosts:
  - api: "*-api.Sandboxes.example.test"
    app: "*.sandboxes.example.test"
  - api: special-api.sandboxes.example.test
    app: special-app.example.test
`)
	hosts, err := LoadHostsFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		host, want string
		ok         bool
	}{
		{"my-sandbox-api.sandboxes.example.test", "my-sandbox.sandboxes.example.test", true},
		{"My-Sandbox-API.SANDBOXES.example.test", "my-sandbox.sandboxes.example.test", true},
		{"my-sandbox.sandboxes.example.test", "my-sandbox.sandboxes.example.test", true},
		{"special-api.sandboxes.example.test", "special-app.example.test", true},
		{"-api.sandboxes.example.test", "", false},
		{"a.b-api.sandboxes.example.test", "", false},
		{"a.b.sandboxes.example.test", "", false},
		{"sandboxes.example.test", "", false},
		{"my-sandbox-api.other.example.test", "", false},
	}
	for _, tt := range tests {
		if got, ok := AppHostFor(hosts, tt.host); got != tt.want || ok != tt.ok {
			t.Errorf("AppHostFor(%q) = %q, %v; want %q, %v", tt.host, got, ok, tt.want, tt.ok)
		}
	}
}
