package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

type accessRequest struct {
	Consumer, Service, Account, Database, Credential, Hook string
	Generate                                               bool
}

func accessCommand(ctx context.Context, file *string, action string) *cobra.Command {
	var dry, yes bool
	cmd := command(action+" consumer alias", "Run the configured account "+action+" hook inside a deployed provider", "project "+action+" api shop-store --dry-run", nil)
	cmd.Args = cobra.ExactArgs(2)
	cmd.Flags().BoolVar(&dry, "dry-run", false, "Show access changes without contacting the server")
	cmd.Flags().BoolVar(&yes, "yes", false, "Approve the configured hook and its account changes")
	cmd.MarkFlagsMutuallyExclusive("yes", "dry-run")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		c, e := load(*file)
		if e != nil {
			return e
		}
		var provider string
		var match share
		for name, p := range c.Projects {
			for _, v := range p.Shares {
				if v.Consumer != args[0] || v.Alias != args[1] {
					continue
				}
				if provider != "" {
					return errors.New("ambiguous service alias")
				}
				provider = name
				match = v
			}
		}
		if provider == "" {
			return errors.New("unknown shared service")
		}
		hook := match.Grant
		if action == "revoke" {
			hook = match.Revoke
		}
		if hook == "" {
			return fmt.Errorf("configure the %s executable for this share first", action)
		}
		a := accessRequest{Consumer: c.Projects[match.Consumer].Remote, Service: match.Service, Account: match.Account, Database: match.Database, Credential: match.Credential, Hook: hook}
		if action == "grant" {
			p, e := loadReview(ctx, *file, match.Consumer, true)
			if e != nil {
				return e
			}
			if p.specErr != nil {
				return p.specErr
			}
			j := job{name: p.name, spec: p.spec, stack: p.stack}
			if e = j.topology(c); e != nil {
				return e
			}
			for _, k := range p.spec.Generate {
				if k == a.Credential {
					a.Generate = true
				}
			}
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "%s · %s/%s on %s · run %s for %s · account %s · database %s\n", action, provider, a.Service, c.Server.Host, hook, match.Consumer, a.Account, a.Database)
		if action == "grant" {
			fmt.Fprintln(out, "Send", a.Credential, "from the consumer environment to this trusted hook over stdin.")
			if a.Generate {
				fmt.Fprintln(out, "Generate and save the missing key before execution. It stays available for retries.")
			}
		}
		fmt.Fprintln(out, "This executable can change provider data and permissions. Review its implementation and backups first.")
		if dry {
			return nil
		}
		if !yes {
			if e = prompts(cmd).approve(ctx, "Run this access hook?"); e != nil {
				return e
			}
		}
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		_, e = s.call(ctx, action, rollout{Root: c.Projects[provider].Remote, Access: &a}, nil)
		if e == nil {
			fmt.Fprintln(out, "Access hook completed. Verify the account with the consumer.")
		}
		return e
	}
	return cmd
}
