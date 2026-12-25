//go:build linux || darwin

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func installedFile() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "glx"), err
}
func removeInstallation(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Println("✓ Removed GoLiveX · Shared PATH and projects preserved")
	return nil
}
