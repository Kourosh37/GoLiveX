package main

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/spf13/cobra"
)

func hubAdmin(ctx context.Context, file *string) *cobra.Command {
	cmd := command("admin INSTANCE USER EMAIL", "Create an administrator on a managed Git instance", "app admin forgejo owner owner@example.org", nil)
	cmd.Args = cobra.ExactArgs(3)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		addr, e := mail.ParseAddress(args[2])
		if e != nil || addr.Address != args[2] || strings.HasPrefix(args[2], "-") || !label.MatchString(args[1]) {
			return errors.New("provide a simple username and email address")
		}
		c, e := load(*file)
		if e != nil {
			return e
		}
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		rows, e := hubList(ctx, s)
		if e != nil {
			return e
		}
		for _, row := range rows {
			if row.Name != args[0] || row.App != "forgejo" || row.Status != "running" {
				continue
			}
			if e = prompts(cmd).approve(ctx, fmt.Sprintf("Create admin %s on %s at %s and display a one-time password here?", args[1], row.Name, c.Server.Host)); e != nil {
				return e
			}
			row.Username, row.Email = args[1], args[2]
			st, e := s.call(ctx, "hub-admin", rollout{Hub: &row}, nil)
			if e != nil {
				return e
			}
			for _, line := range st.Report {
				fmt.Fprintln(cmd.OutOrStdout(), dashText(line))
			}
			return nil
		}
		return errors.New("select a running Forgejo instance")
	}
	return cmd
}
