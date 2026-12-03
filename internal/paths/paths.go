// Package paths says where router-mux keeps its files (XDG on Linux/macOS, APPDATA on Windows).
// ROUTER_MUX_HOME overrides all of it.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return "."
	}
	return h
}

// Expand replaces a leading ~ with the home directory.
func Expand(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home(), p[2:])
	}
	return p
}

func base(envXDG, fallback string) string {
	if h := os.Getenv("ROUTER_MUX_HOME"); h != "" {
		return Expand(h)
	}
	if runtime.GOOS == "windows" {
		a := os.Getenv("APPDATA")
		if a == "" {
			a = filepath.Join(home(), "AppData", "Roaming")
		}
		return filepath.Join(a, "router-mux")
	}
	d := os.Getenv(envXDG)
	if d == "" {
		d = filepath.Join(home(), fallback)
	}
	return filepath.Join(d, "router-mux")
}

func ConfigDir() string { return base("XDG_CONFIG_HOME", ".config") }

func StateDir() string {
	d := base("XDG_STATE_HOME", ".local/state")
	if os.Getenv("ROUTER_MUX_HOME") != "" {
		return filepath.Join(d, "state")
	}
	return d
}

func ConfigFile() string { return filepath.Join(ConfigDir(), "config.toml") }
func TokenFile() string  { return filepath.Join(ConfigDir(), "token") }
func StateFile() string  { return filepath.Join(StateDir(), "state.json") }
func LedgerFile() string { return filepath.Join(StateDir(), "ledger.jsonl") }

// WritePrivate writes a file readable by the owner only (config, token). The mode is set at creation, never widened after.
func WritePrivate(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, 0o600)
	}
	return nil
}
