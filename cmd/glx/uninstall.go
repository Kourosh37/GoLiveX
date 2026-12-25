package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func uninstallCommand(ctx context.Context) *cobra.Command {
	var yes bool
	cmd := command("uninstall", "Remove the per-user installation and keep project files", "uninstall\n  glx uninstall --yes", func() error {
		path, err := os.Executable()
		if err != nil {
			return err
		}
		target, err := installedFile()
		if err != nil {
			return err
		}
		expected, err := filepath.EvalSymlinks(target)
		if err != nil {
			return fmt.Errorf("cannot locate managed installation at %s: %w", target, err)
		}
		actual, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if actual != expected || !info.Mode().IsRegular() {
			return fmt.Errorf("only the installation at %s can be removed", target)
		}
		if !yes {
			fmt.Printf("Remove %s? Project files will be kept. [y/N] ", target)
			answer := make(chan string, 1)
			go func() {
				s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				answer <- strings.ToLower(strings.TrimSpace(s))
			}()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case s := <-answer:
				if s != "y" && s != "yes" {
					fmt.Println("Cancelled")
					return nil
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return removeInstallation(target)
	})
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip the confirmation prompt")
	return cmd
}
