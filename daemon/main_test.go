package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/floatpane/matcha/internal/testhome"
)

// TestMain keeps the tests away from the developer's real matcha config and
// caches, and from their desktop: the daemon shows notifications through
// notify-send (osascript on macOS), so silent ones go first on PATH. A test that checks them
// puts its own in front.
func TestMain(m *testing.M) {
	cleanup, err := testhome.Isolate()
	if err == nil {
		bin := filepath.Join(os.Getenv("HOME"), "bin")
		if err = os.MkdirAll(bin, 0o700); err == nil {
			for _, name := range []string{"notify-send", "osascript"} {
				if err == nil {
					err = os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700)
				}
			}
		}
		_ = os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "isolate test home: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}
