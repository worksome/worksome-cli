package config

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	original := &Config{
		CurrentProfile: "prod",
		Profiles: map[string]Profile{
			"prod": {
				Token:    "tok-prod-abc123",
				Endpoint: "https://prod.example.com/graphql",
			},
			"sandbox": {
				Token:    "tok-sandbox-xyz",
				Endpoint: "https://sandbox.example.com/graphql",
			},
		},
	}

	if err := original.SaveTo(path); err != nil {
		t.Fatalf("SaveTo failed: %v", err)
	}

	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom failed: %v", err)
	}

	if loaded.CurrentProfile != original.CurrentProfile {
		t.Errorf("CurrentProfile = %q, want %q", loaded.CurrentProfile, original.CurrentProfile)
	}

	if len(loaded.Profiles) != len(original.Profiles) {
		t.Fatalf("Profiles count = %d, want %d", len(loaded.Profiles), len(original.Profiles))
	}

	for name, want := range original.Profiles {
		got, ok := loaded.Profiles[name]
		if !ok {
			t.Errorf("profile %q not found after round-trip", name)
			continue
		}
		if got.Token != want.Token {
			t.Errorf("profile %q token = %q, want %q", name, got.Token, want.Token)
		}
		if got.Endpoint != want.Endpoint {
			t.Errorf("profile %q endpoint = %q, want %q", name, got.Endpoint, want.Endpoint)
		}
	}
}

func TestLoadNonExistentFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "does-not-exist.yaml")

	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom should not error for missing file: %v", err)
	}

	if cfg.Profiles == nil {
		t.Fatal("Profiles map should be initialized, got nil")
	}

	if len(cfg.Profiles) != 0 {
		t.Errorf("Profiles should be empty, got %d entries", len(cfg.Profiles))
	}
}

func TestActiveProfile(t *testing.T) {
	cfg := &Config{
		CurrentProfile: "dev",
		Profiles: map[string]Profile{
			"dev": {Token: "dev-token", Endpoint: "https://dev.example.com"},
		},
	}

	p, ok := cfg.ActiveProfile()
	if !ok {
		t.Fatal("ActiveProfile returned false, want true")
	}
	if p.Token != "dev-token" {
		t.Errorf("Token = %q, want %q", p.Token, "dev-token")
	}

	// No current profile set.
	cfg.CurrentProfile = ""
	_, ok = cfg.ActiveProfile()
	if ok {
		t.Error("ActiveProfile should return false when CurrentProfile is empty")
	}

	// Current profile references a non-existent name.
	cfg.CurrentProfile = "nonexistent"
	_, ok = cfg.ActiveProfile()
	if ok {
		t.Error("ActiveProfile should return false for missing profile")
	}
}

func TestResolveTokenPrecedence(t *testing.T) {
	cfg := &Config{
		CurrentProfile: "default",
		Profiles: map[string]Profile{
			"default": {Token: "config-token"},
		},
	}

	// 1. Flag takes highest precedence.
	got := cfg.ResolveToken("flag-token")
	if got != "flag-token" {
		t.Errorf("ResolveToken with flag = %q, want %q", got, "flag-token")
	}

	// 2. Env var beats config.
	t.Setenv("WORKSOME_API_TOKEN", "env-token")
	got = cfg.ResolveToken("")
	if got != "env-token" {
		t.Errorf("ResolveToken with env = %q, want %q", got, "env-token")
	}

	// 3. Config file is the fallback.
	t.Setenv("WORKSOME_API_TOKEN", "")
	got = cfg.ResolveToken("")
	if got != "config-token" {
		t.Errorf("ResolveToken from config = %q, want %q", got, "config-token")
	}

	// 4. Empty when nothing is set.
	cfg.CurrentProfile = ""
	got = cfg.ResolveToken("")
	if got != "" {
		t.Errorf("ResolveToken with nothing = %q, want empty", got)
	}
}

func TestResolveEndpointWithDefault(t *testing.T) {
	cfg := &Config{
		CurrentProfile: "custom",
		Profiles: map[string]Profile{
			"custom": {Endpoint: "https://custom.example.com/graphql"},
		},
	}

	// 1. Flag takes highest precedence.
	got := cfg.ResolveEndpoint("https://flag.example.com/graphql")
	if got != "https://flag.example.com/graphql" {
		t.Errorf("ResolveEndpoint with flag = %q, want flag value", got)
	}

	// 2. Env var beats config.
	t.Setenv("WORKSOME_ENDPOINT", "https://env.example.com/graphql")
	got = cfg.ResolveEndpoint("")
	if got != "https://env.example.com/graphql" {
		t.Errorf("ResolveEndpoint with env = %q, want env value", got)
	}

	// 3. Config file value.
	t.Setenv("WORKSOME_ENDPOINT", "")
	got = cfg.ResolveEndpoint("")
	if got != "https://custom.example.com/graphql" {
		t.Errorf("ResolveEndpoint from config = %q, want config value", got)
	}

	// 4. Default when nothing else is set.
	cfg.CurrentProfile = ""
	got = cfg.ResolveEndpoint("")
	if got != defaultEndpoint {
		t.Errorf("ResolveEndpoint default = %q, want %q", got, defaultEndpoint)
	}
}

func TestMaskToken(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", ""},
		{"ab", "**"},
		{"abcd", "****"},
		{"abcde", "****bcde"}, // fixed 4-star prefix + last 4
		{"super-secret-token-1234", "****1234"},
		{strings.Repeat("x", 900) + "QDR8", "****QDR8"}, // OAuth-sized token stays short
	}

	for _, tc := range tests {
		got := MaskToken(tc.input)
		if got != tc.want {
			t.Errorf("MaskToken(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestSaveToCreatesParentDirectory(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "deep", "nested", "dir", "config.yaml")

	cfg := &Config{
		CurrentProfile: "test",
		Profiles: map[string]Profile{
			"test": {Token: "tok", Endpoint: "https://example.com"},
		},
	}

	if err := cfg.SaveTo(nested); err != nil {
		t.Fatalf("SaveTo should create parent dirs: %v", err)
	}

	loaded, err := LoadFrom(nested)
	if err != nil {
		t.Fatalf("LoadFrom failed: %v", err)
	}
	if loaded.CurrentProfile != "test" {
		t.Errorf("CurrentProfile = %q, want %q", loaded.CurrentProfile, "test")
	}
}

func TestMaskTokenEdgeCases(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty string", "", ""},
		{"3 char fully masked", "abc", "***"},
		{"4 char fully masked", "abcd", "****"},
		{"5 char shows last 4", "abcde", "****bcde"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MaskToken(tc.input)
			if got != tc.want {
				t.Errorf("MaskToken(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestResolveEndpointEnvVarPrecedence(t *testing.T) {
	cfg := &Config{
		CurrentProfile: "prod",
		Profiles: map[string]Profile{
			"prod": {Endpoint: "https://config.example.com/graphql"},
		},
	}

	// Env var takes precedence over config
	t.Setenv("WORKSOME_ENDPOINT", "https://env.example.com/graphql")
	got := cfg.ResolveEndpoint("")
	if got != "https://env.example.com/graphql" {
		t.Errorf("ResolveEndpoint with env = %q, want env value", got)
	}

	// Flag takes precedence over env var
	got = cfg.ResolveEndpoint("https://flag.example.com/graphql")
	if got != "https://flag.example.com/graphql" {
		t.Errorf("ResolveEndpoint with flag = %q, want flag value", got)
	}
}

func TestLoadFromInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")

	if err := os.WriteFile(path, []byte(":\n\t: bad:\nyaml: [unclosed"), 0600); err != nil {
		t.Fatalf("writing test file: %v", err)
	}

	_, err := LoadFrom(path)
	if err == nil {
		t.Fatal("LoadFrom should return an error for invalid YAML")
	}
	if !strings.Contains(err.Error(), "parsing config file") {
		t.Errorf("error should mention parsing, got: %v", err)
	}
}

func TestResolveProfilePrecedence(t *testing.T) {
	cfg := &Config{
		CurrentProfile: "config-profile",
		Profiles:       map[string]Profile{},
	}

	// 1. Flag takes highest precedence.
	got := cfg.ResolveProfile("flag-profile")
	if got != "flag-profile" {
		t.Errorf("ResolveProfile with flag = %q, want %q", got, "flag-profile")
	}

	// 2. Env var beats config.
	t.Setenv("WORKSOME_PROFILE", "env-profile")
	got = cfg.ResolveProfile("")
	if got != "env-profile" {
		t.Errorf("ResolveProfile with env = %q, want %q", got, "env-profile")
	}

	// 3. Config file is the fallback.
	t.Setenv("WORKSOME_PROFILE", "")
	got = cfg.ResolveProfile("")
	if got != "config-profile" {
		t.Errorf("ResolveProfile from config = %q, want %q", got, "config-profile")
	}

	// 4. Empty when nothing is set.
	cfg.CurrentProfile = ""
	got = cfg.ResolveProfile("")
	if got != "" {
		t.Errorf("ResolveProfile with nothing = %q, want empty", got)
	}
}

func TestConfigPath(t *testing.T) {
	// configPath uses os.UserHomeDir which reads HOME on Unix.
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	path, err := configPath()
	if err != nil {
		t.Fatalf("configPath failed: %v", err)
	}

	expected := filepath.Join(dir, ".worksome", "config.yaml")
	if path != expected {
		t.Errorf("configPath() = %q, want %q", path, expected)
	}
}

func TestLoadReturnsEmptyConfigWhenNoneExists(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.Profiles == nil {
		t.Fatal("Profiles should be initialized")
	}
	if len(cfg.Profiles) != 0 {
		t.Errorf("expected empty Profiles, got %d", len(cfg.Profiles))
	}
}

func TestLoadSaveViaHomedir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	cfg := &Config{
		CurrentProfile: "test",
		Profiles: map[string]Profile{
			"test": {Token: "secret-token", Endpoint: "https://example.com/graphql"},
		},
	}

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// Verify file permissions
	path := filepath.Join(dir, ".worksome", "config.yaml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("config file not created: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("file permissions = %o, want 0600", perm)
	}

	// Load back and verify
	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.CurrentProfile != "test" {
		t.Errorf("CurrentProfile = %q, want %q", loaded.CurrentProfile, "test")
	}
	if p, ok := loaded.Profiles["test"]; !ok {
		t.Error("test profile not found")
	} else {
		if p.Token != "secret-token" {
			t.Errorf("Token = %q, want %q", p.Token, "secret-token")
		}
		if p.Endpoint != "https://example.com/graphql" {
			t.Errorf("Endpoint = %q, want %q", p.Endpoint, "https://example.com/graphql")
		}
	}
}

func TestFilePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	cfg := &Config{
		CurrentProfile: "test",
		Profiles: map[string]Profile{
			"test": {Token: "secret"},
		},
	}

	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}

	perm := info.Mode().Perm()
	if perm != 0600 {
		t.Errorf("file permissions = %o, want 0600", perm)
	}
}

// A container may have no HOME at all while still passing a token via
// --token or WORKSOME_API_TOKEN. Load must degrade to an empty config
// rather than failing the whole command.
func TestLoadWithoutHomeDirectory(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "") // windows

	// Guard the premise: os.UserHomeDir must actually fail here, otherwise
	// the assertions below would pass vacuously against a real ~/.worksome.
	if _, err := os.UserHomeDir(); err == nil {
		t.Skip("os.UserHomeDir resolves without HOME on this platform")
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load must not error when the home directory is unresolvable: %v", err)
	}
	if cfg == nil || cfg.Profiles == nil {
		t.Fatal("Load must return a usable zero-value config")
	}
	if len(cfg.Profiles) != 0 {
		t.Errorf("expected an empty config, got %d profiles — a real config file was read", len(cfg.Profiles))
	}
	if got := cfg.ResolveToken("flag-token"); got != "flag-token" {
		t.Errorf("token from flag should still resolve, got %q", got)
	}
}

// Reading config must never create directories: a hardened container can
// have a read-only filesystem, and a plain query has nothing to persist.
func TestLoadDoesNotCreateConfigDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if _, err := Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}

	if _, err := os.Stat(filepath.Join(home, configDir)); !os.IsNotExist(err) {
		t.Errorf("Load created %s; it must only be created when saving", configDir)
	}
}

func TestProfileSessionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	expires := time.Date(2026, 9, 26, 10, 30, 0, 0, time.FixedZone("CEST", 2*3600))
	var p Profile
	p.Endpoint = "https://api.example.test/graphql"
	p.SetSession("acc", "ref", expires)

	cfg := &Config{CurrentProfile: "default", Profiles: map[string]Profile{"default": p}}
	if err := cfg.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Profiles["default"]
	if !got.IsOAuth() || got.Token != "acc" || got.RefreshToken != "ref" {
		t.Errorf("loaded profile = %+v", got)
	}
	exp, ok := got.Expiry()
	if !ok || !exp.Equal(expires) {
		t.Errorf("Expiry() = %v, %v; want %v", exp, ok, expires)
	}
	if got.ExpiresAt != "2026-09-26T08:30:00Z" {
		t.Errorf("expiry should be stored in UTC RFC 3339, got %q", got.ExpiresAt)
	}

	// A personal access token profile has no session fields and is not OAuth.
	pat := Profile{Token: "pat"}
	if pat.IsOAuth() {
		t.Error("a PAT profile must not report as OAuth")
	}
	if _, ok := pat.Expiry(); ok {
		t.Error("a PAT profile has no expiry")
	}
}

// A config left with a wider mode must come out 0600 after a save.
func TestSaveTightensExistingFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("profiles: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{Profiles: map[string]Profile{"default": {Token: "secret"}}}
	if err := cfg.SaveTo(path); err != nil {
		t.Fatalf("SaveTo failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("file permissions = %o, want 0600", perm)
	}
}

// Renewal saves during ordinary commands, so a parallel command must never read half a file: a save replaces the file, never rewrites it in place.
func TestSaveReplacesTheFileInsteadOfRewritingIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not rename over a file another handle holds open")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := (&Config{Profiles: map[string]Profile{"old": {Token: "old-token"}}}).SaveTo(path); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	if err := (&Config{Profiles: map[string]Profile{"new": {Token: "new-token"}}}).SaveTo(path); err != nil {
		t.Fatal(err)
	}

	before, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(before), "old-token") || strings.Contains(string(before), "new-token") {
		t.Errorf("a reader that opened the file before the save read %q; the old file must stay whole", before)
	}
	after, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Profiles["new"].Token != "new-token" {
		t.Errorf("config after save = %+v", after)
	}
}

// A config symlinked from elsewhere, such as dotfiles, must stay a link and its target must get the new content.
func TestSaveFollowsASymlinkedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs extra privileges on Windows")
	}
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		// setup links a config path to target and returns the config path.
		setup func(t *testing.T, target string) string
	}{
		{"absolute link", func(t *testing.T, target string) string {
			link := filepath.Join(t.TempDir(), ".worksome", "config.yaml")
			symlink(t, target, link)
			return link
		}},
		{"relative link in a symlinked directory", func(t *testing.T, target string) string {
			// From the real directory "../" reaches target; from the link's directory it does not.
			realDir := filepath.Join(filepath.Dir(target), "conf")
			symlink(t, "../"+filepath.Base(target), filepath.Join(realDir, "config.yaml"))
			dir := filepath.Join(t.TempDir(), "links", ".worksome")
			symlink(t, realDir, dir)
			return filepath.Join(dir, "config.yaml")
		}},
		{"link through a symlinked component", func(t *testing.T, target string) string {
			// "hop/.." must leave the directory hop points to, not hop's own directory.
			nested := filepath.Join(filepath.Dir(target), "nested")
			if err := os.MkdirAll(nested, 0700); err != nil {
				t.Fatal(err)
			}
			settings := filepath.Join(t.TempDir(), "settings")
			symlink(t, nested, filepath.Join(settings, "hop"))
			link := filepath.Join(settings, "config.yaml")
			symlink(t, "hop/../"+filepath.Base(target), link)
			return link
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "dotfiles", "worksome.yaml")
			if err := (&Config{Profiles: map[string]Profile{"old": {Token: "old-token"}}}).SaveTo(target); err != nil {
				t.Fatal(err)
			}
			link := tt.setup(t, target)

			if err := (&Config{Profiles: map[string]Profile{"new": {Token: "new-token"}}}).SaveTo(link); err != nil {
				t.Fatal(err)
			}

			info, err := os.Lstat(link)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Error("the save replaced the symlink with a regular file")
			}
			got, err := LoadFrom(target)
			if err != nil {
				t.Fatal(err)
			}
			if got.Profiles["new"].Token != "new-token" {
				t.Errorf("link target after save = %+v, want the new config", got)
			}
		})
	}
}

// A link to a missing file is refused rather than guessed at, so the link survives and no other file is written.
func TestSaveRefusesADanglingConfigSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs extra privileges on Windows")
	}
	link := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.yaml"), link); err != nil {
		t.Fatal(err)
	}

	err := (&Config{Profiles: map[string]Profile{"new": {Token: "new-token"}}}).SaveTo(link)
	if err == nil || !strings.Contains(err.Error(), "symlink to a missing file") {
		t.Errorf("SaveTo() error = %v, want the dangling link named", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the dangling link must survive, Lstat = %v, %v", info, err)
	}
}

func TestSaveCreatesAPrivateDirectoryAndLeavesNoTempFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{Profiles: map[string]Profile{"default": {Token: "secret"}}}
	for range 3 {
		if err := cfg.SaveTo(path); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.yaml" {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("directory holds %v, want only config.yaml", names)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reports 0777 for any writable directory.
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0700 {
		t.Errorf("directory permissions = %o, want 0700", perm)
	}
}

func TestProfileStoresOAuthIssuer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := &Config{Profiles: map[string]Profile{
		"sandbox": {Token: "a", RefreshToken: "r", OAuthTokenURL: "https://sandbox.example.test/oauth/token", OAuthClientID: "cid"},
		"pat":     {Token: "p"},
	}}
	if err := cfg.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Profiles["sandbox"]; got.OAuthTokenURL != "https://sandbox.example.test/oauth/token" || got.OAuthClientID != "cid" {
		t.Errorf("OAuth issuer not round-tripped: %+v", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "oauth_token_url") != 1 {
		t.Errorf("a PAT profile must not carry empty OAuth fields:\n%s", data)
	}
}

func TestLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.lock")
	unlock, err := LockAt(path)
	if err != nil {
		t.Fatalf("LockAt: %v", err)
	}

	acquired := make(chan struct{})
	go func() {
		second, err := LockAt(path)
		if err != nil {
			t.Errorf("second LockAt: %v", err)
			close(acquired)
			return
		}
		close(acquired)
		second()
	}()

	select {
	case <-acquired:
		t.Fatal("a second lock was granted while the first was held")
	case <-time.After(100 * time.Millisecond):
	}

	unlock()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("the second lock was not granted after release")
	}
}

// A writer that loaded earlier must not restore a refresh token another process has since rotated.
func TestUpdateWorksOnTheCurrentFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	initial := &Config{Profiles: map[string]Profile{"sandbox": {Token: "a", RefreshToken: "ref-0"}}}
	if err := initial.Save(); err != nil {
		t.Fatal(err)
	}
	rotated := &Config{Profiles: map[string]Profile{"sandbox": {Token: "b", RefreshToken: "ref-1"}}}
	if err := rotated.Save(); err != nil {
		t.Fatal(err)
	}

	if err := Update(func(c *Config) error {
		c.Profiles["new"] = Profile{Token: "n"}
		c.CurrentProfile = "new"
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Profiles["sandbox"].RefreshToken != "ref-1" || got.Profiles["new"].Token != "n" || got.CurrentProfile != "new" {
		t.Errorf("config after Update = %+v", got)
	}

	if err := Update(func(c *Config) error { return os.ErrNotExist }); err != os.ErrNotExist {
		t.Errorf("Update must return fn's error as is, got %v", err)
	}
}
