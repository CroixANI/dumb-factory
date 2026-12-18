package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// StateRoot returns the persistent per-user state root that holds the
// dumb-factory directory: $XDG_STATE_HOME (when absolute) or ~/.local/state
// on Linux and other Unix systems, ~/Library/Application Support on macOS and
// %LocalAppData% (falling back to the roaming config directory) on Windows.
// It never depends on the checkout path, PID or slot.
func StateRoot() (string, error) {
	return stateRoot(runtime.GOOS, os.Getenv, os.UserHomeDir, os.UserConfigDir)
}

// stateRoot implements StateRoot with injectable environment lookups.
func stateRoot(goos string, getenv func(string) string, home, configDir func() (string, error)) (string, error) {
	switch goos {
	case "windows":
		if d := getenv("LocalAppData"); d != "" && filepath.IsAbs(d) {
			return d, nil
		}
		d, err := configDir()
		if err != nil {
			return "", fmt.Errorf("resolve user state directory: %w", err)
		}
		return d, nil
	case "darwin", "ios":
		h, err := home()
		if err != nil {
			return "", fmt.Errorf("resolve user state directory: %w", err)
		}
		if h == "" {
			return "", errors.New("resolve user state directory: home directory is empty")
		}
		return filepath.Join(h, "Library", "Application Support"), nil
	default:
		// The XDG Base Directory specification ignores relative paths.
		if d := getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
			return d, nil
		}
		h, err := home()
		if err != nil {
			return "", fmt.Errorf("resolve user state directory: %w", err)
		}
		if h == "" {
			return "", errors.New("resolve user state directory: home directory is empty")
		}
		return filepath.Join(h, ".local", "state"), nil
	}
}
