package edc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func remoteConfigDirFixture(t *testing.T) (config, home string) {
	t.Helper()
	config, home = t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("HOME", home)
	return config, home
}

func writeRemoteInventory(t *testing.T, directory string) string {
	t.Helper()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "inventory.yaml")
	if err := os.WriteFile(path, []byte("hosts:\n  - name: a\n    target: a\ngroups:\n  lab: [a]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// config.toml과 top-serve.token이 있는 디렉터리의 inventory를 찾아야 한다. macOS에서 os.UserConfigDir을 쓰면 찾지 못했다.
func TestRemoteInventoryNextToConfig(t *testing.T) {
	config, _ := remoteConfigDirFixture(t)
	if got := filepath.Dir(filepath.Dir(configPath())); got != config {
		t.Fatalf("config path %s is not under %s", configPath(), config)
	}
	want := writeRemoteInventory(t, filepath.Join(config, "edc"))
	configDir := remoteConfigDir()
	if configDir != config {
		t.Fatalf("remoteConfigDir %q, want %q", configDir, config)
	}
	if got, found := discoverRemoteInventory(t.TempDir(), configDir); !found || got != want {
		t.Fatalf("found %q %v, want %q", got, found, want)
	}
}

func TestRemoteInventoryKeepsLegacyMacLocation(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the old location differs from the config only on macOS")
	}
	_, home := remoteConfigDirFixture(t)
	want := writeRemoteInventory(t, filepath.Join(home, "Library", "Application Support", "edc"))
	if got, found := discoverRemoteInventory(t.TempDir(), remoteConfigDir()); !found || got != want {
		t.Fatalf("found %q %v, want the old location %q", got, found, want)
	}
}

func TestRemoteInventoryNotFoundNamesEveryPath(t *testing.T) {
	config, _ := remoteConfigDirFixture(t)
	cwd := t.TempDir()
	configDir := remoteConfigDir()
	message := remoteInventoryNotFound(cwd, configDir).Error()
	for _, path := range []string{filepath.Join(cwd, ".edc", "inventory.yaml"), filepath.Join(cwd, "inventory.yaml"), filepath.Join(config, "edc", "inventory.yaml")} {
		if !strings.Contains(message, path) {
			t.Errorf("%q does not name %s", message, path)
		}
	}
}
