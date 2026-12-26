package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
	"github.com/spf13/cobra"
)

func analyzeCommand(ctx context.Context) *cobra.Command {
	var recursive, verbose, asJSON bool
	cmd := command("analyze [directory]", "Inspect local projects and explain deployment gaps offline", "analyze\n  glx analyze ./backend --verbose\n  glx analyze --recursive --json", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.Flags().BoolVar(&recursive, "recursive", false, "Also split nested entrypoints, static sites and container directories")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show individual facts, confidence and source files")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit the full versioned report as JSON")
	cmd.RunE = func(c *cobra.Command, args []string) error {
		dir := "."
		if len(args) > 0 {
			dir = args[0]
		}
		report, e := analyze.Scan(ctx, dir, recursive)
		if e != nil {
			return e
		}
		out := c.OutOrStdout()
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(report)
		}
		return printAnalysis(out, report, verbose)
	}
	return cmd
}
func printAnalysis(w io.Writer, r analyze.Report, verbose bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "GoLiveX · Project analysis · Projects %d · Files read %d\n", len(r.Projects), r.Files)
	if r.Skipped > 0 {
		fmt.Fprintf(&b, "  %d files or entries skipped\n", r.Skipped)
	}
	if r.Incomplete {
		b.WriteString("  Partial scan · check file sizes, permissions or scan a smaller directory\n")
	}
	for _, p := range r.Projects {
		fmt.Fprintf(&b, "\nProject · %s\n", p.Root)
		counts := map[string]int{}
		groups := map[string][]string{}
		var order []string
		for _, f := range p.Facts {
			if verbose {
				fmt.Fprintf(&b, "  %-19s %s  [%s · %s]\n", f.Kind, f.Name, f.Confidence, strings.Join(f.Evidence, ", "))
				continue
			}
			if groups[f.Kind] == nil {
				order = append(order, f.Kind)
			}
			groups[f.Kind] = append(groups[f.Kind], f.Name)
		}
		for _, kind := range order {
			values := groups[kind]
			switch kind {
			case "reference", "environment key", "dependency", "generated key", "multiple definitions", "workspace key", "possible default":
				fmt.Fprintf(&b, "  %-19s %d\n", kind, len(values))
			default:
				extra := ""
				if len(values) > 8 {
					extra = fmt.Sprintf(" (+%d)", len(values)-8)
					values = values[:8]
				}
				fmt.Fprintf(&b, "  %-19s %s%s\n", kind, strings.Join(values, ", "), extra)
			}
		}
		for _, i := range p.Issues {
			counts[i.Severity]++
			if !verbose && counts[i.Severity] > 8 {
				continue
			}
			fmt.Fprintf(&b, "  %-8s %s  [%s]\n", i.Severity, i.Advice, i.File)
		}
		fmt.Fprintf(&b, "  %d blockers · %d warnings · %d unknowns\n", counts["blocker"], counts["warning"], counts["unknown"])
	}
	if !verbose {
		b.WriteString("\nUse --verbose for all findings and evidence.\n")
	}
	_, e := io.WriteString(w, b.String())
	return e
}
