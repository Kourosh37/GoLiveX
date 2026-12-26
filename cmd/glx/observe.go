package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

//go:embed remote/observe.py
var observationScript string

type monitorPolicy struct {
	Interval    int            `yaml:"interval_seconds,omitempty"`
	Retain      int            `yaml:"retention_days,omitempty"`
	CPU         int            `yaml:"cpu_percent,omitempty"`
	RAM         int            `yaml:"ram_percent,omitempty"`
	Disk        int            `yaml:"disk_percent,omitempty"`
	Certificate int            `yaml:"certificate_days,omitempty"`
	Failures    int            `yaml:"failures,omitempty"`
	Backups     map[string]int `yaml:"backup_hours,omitempty"`
}

func (p monitorPolicy) normalized(projects map[string]project) (monitorPolicy, error) {
	for _, v := range []struct {
		n           *int
		lo, hi, def int
	}{
		{&p.Interval, 30, 86400, 60},
		{&p.Retain, 1, 365, 30},
		{&p.CPU, 1, 100, 90},
		{&p.RAM, 1, 100, 90},
		{&p.Disk, 1, 100, 90},
		{&p.Certificate, 1, 365, 21},
		{&p.Failures, 1, 100, 2},
	} {
		if *v.n == 0 {
			*v.n = v.def
		}
		if *v.n < v.lo || *v.n > v.hi {
			return p, fmt.Errorf("monitoring value %d outside %d–%d", *v.n, v.lo, v.hi)
		}
	}
	for ref, hours := range p.Backups {
		name, db, hasDB := strings.Cut(ref, "/")
		if _, ok := projects[name]; !ok || hasDB && !label.MatchString(db) || hours < 1 || hours > 8760 {
			return p, fmt.Errorf("monitoring.backup_hours: use PROJECT or PROJECT/DATABASE and 1–8760 hours (%s)", ref)
		}
	}
	return p, nil
}

type observation struct {
	Action, ID, Name string
	Policy           monitorPolicy
	Projects         map[string]string
	Since, Limit     int
	Notify           bool
	Webhook          string `json:",omitempty"`
}
type observationResult struct {
	Server string
	Rows   []json.RawMessage `json:",omitempty"`
	Error  string            `json:",omitempty"`
	report []string
}

func observeCommand(ctx context.Context, file *string) *cobra.Command {
	group := command("observe", "Record health, inspect uptime and manage server-side alerts", "observe collect", nil)
	for _, spec := range []struct{ action, desc string }{
		{"collect", "Record one sample and evaluate alert rules"},
		{"watch", "Repeat collection over SSH until interrupted"},
		{"history", "Read recorded host and service measurements"},
		{"uptime", "Summarize successful health probes"},
		{"alerts", "List open incidents and recent transitions"},
		{"status", "Inspect collection, timer and delivery status"},
		{"enable", "Install or update the systemd monitoring timer"},
		{"disable", "Remove the timer and webhook, retaining history"},
	} {
		action := spec.action
		cmd := command(action, spec.desc, "observe "+action, nil)
		f := cmd.Flags()
		var all, asJSON, dry, notify bool
		since := 24 * time.Hour
		limit := 100
		manage := action == "enable" || action == "disable"
		if manage {
			f.BoolVar(&dry, "dry-run", false, "Preview the timer change without writing")
			if action == "enable" {
				f.BoolVar(&notify, "webhook", false, "Install HTTPS endpoint from local GLX_ALERT_WEBHOOK")
			}
		} else {
			f.BoolVar(&all, "all", false, "Query registered profiles concurrently")
			f.BoolVar(&asJSON, "json", false, "Print JSON records")
		}
		if slices.Contains([]string{"history", "uptime", "alerts"}, action) {
			f.DurationVar(&since, "since", since, "Look back from server time (up to 365 days)")
			if action != "uptime" {
				f.IntVar(&limit, "limit", limit, "Maximum recent records (1–1000)")
			}
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			if since < time.Second || since > 365*24*time.Hour || limit < 1 || limit > 1000 {
				return errors.New("use --since 1s–8760h and --limit 1–1000")
			}
			g := fleetFor(*file)
			names := []string{""}
			if all {
				var err error
				names, err = g.names()
				if err != nil {
					return err
				}
				if len(names) == 0 {
					return errors.New("register servers first")
				}
			}
			var webhook string
			if notify {
				webhook = os.Getenv("GLX_ALERT_WEBHOOK")
				u, e := url.Parse(webhook)
				if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(webhook) > 4096 {
					return errors.New("set GLX_ALERT_WEBHOOK to an HTTPS endpoint without user info or fragment")
				}
			}
			for {
				results := make([]observationResult, len(names))
				var wg sync.WaitGroup
				slots := make(chan struct{}, 6)
				for i, alias := range names {
					wg.Go(func() {
						slots <- struct{}{}
						defer func() { <-slots }()
						r := &results[i]
						r.Server = alias
						path := *file
						if all {
							var err error
							_, path, err = g.profile(alias)
							if err != nil {
								r.Error = err.Error()
								return
							}
						}
						cfg, err := load(path)
						if err != nil {
							r.Error = err.Error()
							return
						}
						if !all {
							r.Server = cfg.Server.Host
						}
						err = runObservation(ctx, cmd, cfg, path, observation{Action: action, Since: int(since.Seconds()), Limit: limit, Notify: notify}, webhook, dry, r)
						if err != nil {
							r.Error = err.Error()
						}
					})
				}
				wg.Wait()
				if err := showObservations(cmd.OutOrStdout(), results, asJSON); err != nil && action != "watch" {
					return err
				}
				if action != "watch" {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Minute):
				}
			}
		}
		group.AddCommand(cmd)
	}
	return group
}

func showObservations(w io.Writer, results []observationResult, asJSON bool) error {
	var failed []error
	for _, r := range results {
		if r.Error != "" {
			failed = append(failed, fmt.Errorf("%s: %s", r.Server, r.Error))
		}
		if !asJSON {
			for _, line := range r.report {
				fmt.Fprintln(w, r.Server, "·", line)
			}
			if r.Error != "" {
				fmt.Fprintln(w, r.Server, "·", r.Error)
			}
		}
	}
	if asJSON {
		if e := json.NewEncoder(w).Encode(results); e != nil {
			return e
		}
	}
	return errors.Join(failed...)
}

func runObservation(ctx context.Context, cmd *cobra.Command, c config, path string, o observation, hook string, dry bool, r *observationResult) error {
	s, e := connect(c, path)
	if e != nil {
		return e
	}
	o.Policy, e = c.Monitoring.normalized(c.Projects)
	if e != nil {
		return e
	}
	o.Name = c.Name + "@" + c.Server.Host
	if c.Environment != "" {
		o.Name += "/" + c.Environment
	}
	o.ID = fingerprint([]string{c.Name, c.Environment})[:20]
	o.Projects = map[string]string{}
	for name, p := range c.Projects {
		o.Projects[name] = p.Remote
	}
	if o.Action == "watch" {
		o.Action = "collect"
	}
	manage := o.Action == "enable" || o.Action == "disable"
	req := rollout{Observation: &o, Dry: manage}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, e := s.call(ctx, "observe", req, nil)
	if e != nil {
		return e
	}
	if manage && !dry {
		d := prompts(cmd)
		d.out = cmd.ErrOrStderr()
		for _, line := range st.Report {
			fmt.Fprintln(d.out, line)
		}
		if e = confirmSnapshot(d, strings.ToUpper(o.Action)+" "+c.Server.Host); e != nil {
			return e
		}
		req.Dry = false
		req.Expected = st.Revision
		o.Webhook = hook
		st, e = s.call(ctx, "observe", req, nil)
		if e != nil {
			return e
		}
	}
	r.Rows = st.Observations
	r.report = st.Report
	return nil
}
