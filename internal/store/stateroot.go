package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func StateRoot() (string, error) {
	return stateRoot(runtime.GOOS, os.Getenv, os.UserHomeDir, os.UserConfigDir)
}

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
