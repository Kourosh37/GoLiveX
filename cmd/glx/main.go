package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime"

	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/spf13/cobra"
)

var version = "dev"

func command(use, short, example string, run func() error) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, Example: "  glx " + example, Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true}
	c.RunE = func(cmd *cobra.Command, args []string) error { return cmd.Help() }
	if run != nil {
		c.RunE = func(*cobra.Command, []string) error { return run() }
	}
	return c
}
func root(ctx context.Context) *cobra.Command {
	var file string
	var remote, install bool
	r := command("glx", "GoLiveX · Project and server tools", "init\n  glx doctor", nil)
	r.CompletionOptions.DisableDefaultCmd = true
	r.PersistentFlags().StringVarP(&file, "config", "c", "golivex.yaml", "Configuration file")
	cfg := command("config", "Manage project configuration", "config validate", nil)
	cfg.AddCommand(command("validate", "Check the YAML schema and project settings", "config validate", func() error {
		_, err := load(file)
		if err == nil {
			fmt.Println("✓ Valid configuration ·", file)
		}
		return err
	}), command("show", "Print validated YAML", "config show -c staging.yaml", func() error {
		c, err := load(file)
		if err != nil {
			return err
		}
		b, err := encode(c)
		if err == nil {
			_, err = os.Stdout.Write(b)
		}
		return err
	}), command("edit", "Edit a copy and save only valid changes", "config edit", func() error { return edit(ctx, file) }))
	var d *cobra.Command
	d = command("doctor", "Check local tools or inspect a trusted SSH server", "doctor\n  glx doctor --remote\n  glx doctor --install", func() error {
		if install {
			return prompts(d).requirements(ctx, true, true)
		}
		return doctor(ctx, file, remote)
	})
	d.Flags().BoolVar(&install, "install", false, "Check local deployment tools and offer installation")

	d.Flags().BoolVar(&remote, "remote", false, "Connect to the configured Linux server using SSH")
	d.MarkFlagsMutuallyExclusive("install", "remote")
	addRemoteCommands(r, ctx, &file)
	addWorkspaceCommands(r, ctx, &file)
	r.AddCommand(adoptCommand(ctx, &file), certCommand(ctx, &file), offlineCommand(ctx, &file))
	addReleaseCommands(r, ctx, &file)
	addOperations(r, ctx, &file)
	addSnapshots(r, ctx, &file)
	r.AddCommand(reviewCommand(ctx, &file, "fix"), checkCommand(ctx, &file), dockerizeCommand(ctx), analyzeCommand(ctx), envCommand(ctx, &file), deployCommand(ctx, &file), ciCommand(ctx, &file), cfg, d, uninstallCommand(ctx), command("init", "Create a workspace with an existing key or first-time SSH password login", "init -c golivex.yaml", func() error { return initialize(ctx, file) }),
		command("version", "Show the installed version offline", "version", func() error {
			fmt.Printf("GoLiveX %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
			return nil
		}))
	var source string
	u := command("update", "Install a newer stable release from Forgejo or GitHub", "update --source auto", func() error { return update(ctx, source) })
	u.Flags().StringVar(&source, "source", "auto", "Release source: auto (Forgejo first), forgejo, or github")
	r.AddCommand(u)
	r.AddCommand(dashboardCommand(ctx, &file), observeCommand(ctx, &file), securityCommand(ctx, &file))
	r.AddCommand(mirrorsCommand(ctx))
	addHub(r, ctx, &file)
	addFleet(r, ctx, &file)
	return r
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := root(ctx).ExecuteContext(ctx)
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "Cancelled")
		os.Exit(130)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, console.Color(os.Stderr, "1;91", "✗"), err)
		os.Exit(1)
	}
}
