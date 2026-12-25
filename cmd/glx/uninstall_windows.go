package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

func installedFile() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "", fmt.Errorf("LOCALAPPDATA is missing")
	}
	return filepath.Join(base, "GoLiveX", "bin", "glx.exe"), nil
}

// Windows locks running executables. Move this one out of PATH and let
// PowerShell remove only the renamed file after the current process exits.
func removeInstallation(path string) error {
	dir := filepath.Dir(path)
	tmp, err := os.MkdirTemp(dir, ".uninstall-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	moved := filepath.Join(tmp, "glx.exe")
	if err = os.Rename(path, moved); err != nil {
		return err
	}
	const cleanup = `
$ErrorActionPreference = 'Stop'
$bin = Split-Path -Parent (Split-Path -Parent $env:GLX_REMOVE)
$userPath = [Environment]::GetEnvironmentVariable('Path','User')
if (($userPath -split ';') -contains $bin) {
  $entries = ($userPath -split ';') | Where-Object { $_ -ne $bin }
  [Environment]::SetEnvironmentVariable('Path', ($entries -join ';'), 'User')
}
Wait-Process -Id $env:GLX_PARENT -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $env:GLX_REMOVE
[IO.Directory]::Delete((Split-Path -Parent $env:GLX_REMOVE))
`
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", cleanup)
	cmd.Env = append(os.Environ(), "GLX_REMOVE="+moved, "GLX_PARENT="+strconv.Itoa(os.Getpid()))
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		if rollback := os.Rename(moved, path); rollback != nil {
			return fmt.Errorf("%w; restore %s manually", err, moved)
		}
		return err
	}
	cmd.Process.Release()
	fmt.Println("✓ GoLiveX removed from bin · Cleanup scheduled on exit. Reopen your terminal.")
	return nil
}
