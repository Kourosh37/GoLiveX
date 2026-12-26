package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed remote/snapshot.py
var snapshotScript string

type snapshotRequest struct {
	Action, Password, ID, Only, Sum, Schedule, Timezone, Repository, Key, Secret, Region string
	Size                                                                                 int64
	Keep                                                                                 int
	Incremental, Replace, Offline                                                        bool
}
type snapshotOptions struct {
	snapshotRequest
	all, dry, download, abort, encrypted bool
	dir, file, to                        string
}

var snapshotID = regexp.MustCompile("^[0-9a-f]{8,64}$")

func addSnapshots(root *cobra.Command, ctx context.Context, file *string) {
	makeCmd := func(action, use, desc string, args cobra.PositionalArgs) *cobra.Command {
		o := &snapshotOptions{}
		o.Action = action
		example := "backup api --dry-run"
		switch action {
		case "restore":
			example = "restore api SNAPSHOT_ID --replace --dry-run"
		case "migrate":
			example = "migrate api --to destination.yaml --dry-run"
		case "init":
			example = "backup init api --repository s3:https://storage.example.com/bucket"
		case "list":
			example = "backup list"
		case "enable", "disable", "status":
			example = "backup schedule " + action + " api"
		}
		cmd := command(use, desc, example, nil)
		cmd.Args = args
		f := cmd.Flags()
		f.BoolVar(&o.dry, "dry-run", false, "Inspect prerequisites and show changes without applying")
		if action == "create" || action == "migrate" {
			f.BoolVar(&o.all, "all", false, "Process every project in dependency order")
			f.BoolVar(&o.Incremental, "incremental", false, "Use the latest parent and reuse unchanged content")
			f.BoolVar(&o.encrypted, "encrypt", true, "Encryption is mandatory")
		}
		if action == "create" || action == "download" {
			f.StringVar(&o.dir, "dir", "", "Private directory for standalone encrypted .glx files")
			if action == "create" {
				f.BoolVar(&o.download, "download", false, "Export the verified snapshot")
			}
		}
		if action == "migrate" {
			f.StringVar(&o.to, "to", "", "Destination workspace YAML or server name under .golivex/servers")
			_ = cmd.MarkFlagRequired("to")
		}
		if action == "restore" || action == "migrate" {
			f.BoolVar(&o.Replace, "replace", false, "Approve a plan targeting an existing managed release")
			f.BoolVar(&o.Offline, "offline", false, "Reject automatic HTTPS on an offline target")
		}
		if action == "restore" {
			f.StringVar(&o.file, "file", "", "Restore a trusted encrypted .glx file")
			f.StringVar(&o.Only, "only", "full", "full, data, env, images or databases")
			f.BoolVar(&o.abort, "abort", false, "Recover the retained state of an interrupted switch")
		}
		if action == "enable" {
			f.StringVar(&o.Schedule, "at", "03:00", "Daily local time HH:MM")
			f.StringVar(&o.Timezone, "timezone", "UTC", "IANA timezone")
			f.IntVar(&o.Keep, "keep", 7, "Number of scheduled snapshots to keep (0 disables expiry)")
		}
		if slices.Contains([]string{"create", "list", "verify", "restore", "enable", "init", "copy", "fetch"}, action) {
			f.StringVar(&o.Repository, "repository", "", "External Restic repository, e.g. s3:https://host/bucket/prefix")
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) > 0 {
				name = args[0]
			}
			if len(args) > 1 {
				o.ID = args[1]
			}
			if (action == "create" || action == "migrate") && (o.all == (name != "")) {
				return errors.New("choose PROJECT or --all")
			}
			if action == "restore" {
				count := 0
				for _, v := range []bool{o.abort, o.ID != "", o.file != ""} {
					if v {
						count++
					}
				}
				if count != 1 || !slices.Contains([]string{"full", "data", "images", "env", "databases"}, o.Only) {
					return errors.New("choose a snapshot ID, --file or --abort and a valid --only component")
				}
				if o.abort {
					if o.Replace || o.Only != "full" || o.Repository != "" {
						return errors.New("--abort cannot be combined with restore settings")
					}
					o.Action = "abort"
				}
				if o.file != "" && o.Repository != "" {
					return errors.New("choose --file or --repository")
				}
			}
			if action == "verify" && len(args) == 1 {
				o.ID = name
				name = ""
			}
			if o.ID != "" && !snapshotID.MatchString(o.ID) {
				return errors.New("use 8–64 hexadecimal digits from backup list")
			}
			if action == "enable" {
				if _, err := time.Parse("15:04", o.Schedule); err != nil || len(o.Schedule) != 5 || o.Keep < 0 {
					return errors.New("use --at HH:MM and nonnegative --keep")
				}
				if _, err := time.LoadLocation(o.Timezone); err != nil || o.Timezone == "Local" {
					return errors.New("use an IANA timezone")
				}
			}
			if (action == "create" || action == "migrate") && !o.encrypted {
				return errors.New("project backups always encrypt secrets")
			}
			if (action == "init" || action == "copy" || action == "fetch") && o.Repository == "" {
				return errors.New("supply --repository")
			}
			if o.Repository != "" {
				if !regexp.MustCompile(`^s3:https://[A-Za-z0-9.:-]+/[a-zA-Z0-9._/-]+$`).MatchString(o.Repository) || strings.Contains(o.Repository, "..") {
					return errors.New("use s3:https://endpoint/bucket/prefix without credentials")
				}
				o.Key = os.Getenv("AWS_ACCESS_KEY_ID")
				o.Secret = os.Getenv("AWS_SECRET_ACCESS_KEY")
				o.Region = os.Getenv("AWS_DEFAULT_REGION")
				if o.Key == "" || o.Secret == "" {
					return errors.New("set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
				}
			}
			if !slices.Contains([]string{"abort", "disable", "status"}, o.Action) {
				o.Password = os.Getenv("GLX_BACKUP_PASSWORD")
				if len(o.Password) < 16 || strings.ContainsAny(o.Password, "\r\n") {
					return errors.New("set GLX_BACKUP_PASSWORD to a strong passphrase of at least 16 characters, kept separately from backups")
				}
			}
			cfg, err := load(*file)
			if err != nil {
				return err
			}
			if action == "verify" && name == "" {
				if len(cfg.Projects) != 1 {
					return errors.New("select PROJECT and snapshot ID for a multi-project workspace")
				}
				for key := range cfg.Projects {
					name = key
				}
			}
			names, err := cfg.order(name, false)
			if err != nil {
				return err
			}
			src, err := connect(cfg, *file)
			if err != nil {
				return err
			}
			dest := cfg
			dst := src
			if action == "migrate" {
				target := o.to
				if !strings.HasSuffix(target, ".yaml") && !strings.HasSuffix(target, ".yml") && label.MatchString(target) {
					target = filepath.Join(filepath.Dir(*file), ".golivex", "servers", target+".yaml")
				}
				dest, err = load(target)
				if err != nil {
					return err
				}
				if dest.Server.Host == cfg.Server.Host && dest.Server.Port == cfg.Server.Port {
					return errors.New("destination must be a different host")
				}
				dst, err = connect(dest, target)
				if err != nil {
					return err
				}
				for _, n := range names {
					if dest.Projects[n].Remote != cfg.Projects[n].Remote {
						return fmt.Errorf("%s: destination must keep the same project alias and /opt path", n)
					}
				}
			}
			d := prompts(cmd)
			for _, n := range names {
				if err = o.run(ctx, *file, n, cfg, dest, src, dst, d); err != nil {
					return fmt.Errorf("%s: %w", n, err)
				}
			}
			return nil
		}
		return cmd
	}
	backup := makeCmd("create", "backup [PROJECT]", "Create an encrypted whole-project snapshot", cobra.MaximumNArgs(1))
	root.AddCommand(backup, makeCmd("restore", "restore PROJECT [ID]", "Restore an encrypted snapshot or recover an interrupted restore", cobra.RangeArgs(1, 2)), makeCmd("migrate", "migrate [PROJECT]", "Relay an encrypted snapshot to a second SSH server", cobra.MaximumNArgs(1)))
	backup.AddCommand(makeCmd("init", "init PROJECT", "Initialize a project repository in S3 or MinIO", cobra.ExactArgs(1)))
	backup.AddCommand(makeCmd("list", "list [PROJECT]", "List project snapshots", cobra.MaximumNArgs(1)))
	for _, a := range []string{"verify", "download", "delete", "copy", "fetch"} {
		args := cobra.ExactArgs(2)
		use := a + " PROJECT ID"
		if a == "verify" {
			args = cobra.RangeArgs(1, 2)
			use = "verify [PROJECT] ID"
		}
		c := makeCmd(a, use, a+" a project snapshot", args)
		c.Example = "  glx backup " + a + " api SNAPSHOT_ID"
		backup.AddCommand(c)
	}
	timer := command("schedule", "Schedule encrypted project backups", "backup schedule status api", nil)
	backup.AddCommand(timer)
	for _, a := range []string{"enable", "disable", "status"} {
		timer.AddCommand(makeCmd(a, a+" PROJECT", a+" daily project backup", cobra.ExactArgs(1)))
	}
}

func (o snapshotOptions) run(ctx context.Context, file, n string, c, dest config, src, dst connection, d dialogue) error {
	b := o.snapshotRequest
	r := rollout{ProjectName: n, Root: c.Projects[n].Remote, Domain: c.Proxy.Domain, Snapshot: &b, Dry: true}
	if b.Action == "create" || b.Action == "migrate" || b.Action == "enable" {
		dir := c.Projects[n].Path
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(file), dir)
		}
		spec, _, err := c.deployment(dir, n, map[string]bool{})
		if err != nil {
			return err
		}
		r.Databases = spec.Databases
	}
	var body io.Reader
	if o.file != "" {
		f, err := os.Open(o.file)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			return errors.New("expected a regular .glx file")
		}
		h := sha256.New()
		b.Size, err = io.Copy(h, f)
		if err != nil {
			return err
		}
		b.Sum = fmt.Sprintf("%x", h.Sum(nil))
		if _, err = f.Seek(0, 0); err != nil {
			return err
		}
		body = f
	}
	if b.Action == "migrate" {
		b.Action = "create"
		target := b
		target.Action = "destination"
		plan := r
		plan.Domain = dest.Proxy.Domain
		plan.Snapshot = &target
		if _, err := snapshotPlan(ctx, dst, dest, plan, d); err != nil {
			return err
		}
	}
	st, err := snapshotPlan(ctx, src, c, r, d)
	if err != nil || o.dry {
		return err
	}
	if o.Action == "migrate" {
		if err = d.approve(ctx, "Create the source backup and prepare an encrypted transfer?"); err != nil {
			return err
		}
		r.Expected = st.Revision
		r.Dry = false
		b.Action = "migrate"
		created, err := src.call(ctx, "snapshot", r, nil)
		if err != nil {
			return err
		}
		printSnapshot(d, created)
		b.ID = created.BackupID
		b.Action = "download"
		r.Dry = true
		preview, err := snapshotPlan(ctx, src, c, r, d)
		if err != nil {
			return err
		}
		target := b
		target.Action = "restore"
		target.Only = "full"
		target.ID = ""
		target.Size = preview.ArchiveBytes
		target.Sum = preview.Checksum
		targetReq := r
		targetReq.Domain = dest.Proxy.Domain
		targetReq.Snapshot = &target
		destPlan, err := snapshotPlan(ctx, dst, dest, targetReq, d)
		if err != nil {
			return err
		}
		if err = confirmSnapshot(d, destPlan.Active); err != nil {
			return err
		}
		targetReq.Dry = false
		targetReq.Expected = destPlan.Revision
		r.Dry = false
		r.Expected = preview.Revision
		reader, writer := io.Pipe()
		r.output = writer
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		sent := make(chan error, 1)
		go func() { _, e := src.call(child, "snapshot", r, nil); writer.CloseWithError(e); sent <- e }()
		result, e := dst.call(child, "snapshot", targetReq, reader)
		reader.Close()
		cancel()
		sendErr := <-sent
		if e != nil {
			return e
		}
		if sendErr != nil {
			return sendErr
		}
		printSnapshot(d, result)
		return nil
	}
	if b.Action == "download" {
		return o.save(ctx, src, r, d, st)
	}
	if st.Revision == "" {
		return nil
	}
	if st.Active != "" {
		err = confirmSnapshot(d, st.Active)
	} else if b.Action != "verify" {
		err = d.approve(ctx, "Apply the displayed project operation?")
	}
	if err != nil {
		return err
	}
	r.Dry = false
	r.Expected = st.Revision
	result, err := src.call(ctx, "snapshot", r, body)
	if err != nil {
		return err
	}
	printSnapshot(d, result)
	if o.download {
		b.Action = "download"
		b.ID = result.BackupID
		r.Dry = true
		preview, err := snapshotPlan(ctx, src, c, r, d)
		if err != nil {
			return err
		}
		return o.save(ctx, src, r, d, preview)
	}
	return nil
}
func confirmSnapshot(d dialogue, want string) error {
	if want == "" {
		return errors.New("missing confirmation target")
	}
	fmt.Fprintf(d.out, "Type %q to confirm: ", want)
	line, e := d.in.ReadString('\n')
	if e != nil || strings.TrimSpace(line) != want {
		return errDeclined
	}
	return nil
}
func printSnapshot(d dialogue, st remoteState) {
	for _, s := range st.Report {
		fmt.Fprintln(d.out, s)
	}
}
func snapshotPlan(ctx context.Context, s connection, c config, r rollout, d dialogue) (remoteState, error) {
	fmt.Fprintf(d.out, "%s · %s · %s\n", c.Server.Host, r.ProjectName, r.Snapshot.Action)
	st, err := s.call(ctx, "snapshot", r, nil)
	if err == nil {
		printSnapshot(d, st)
	}
	return st, err
}
func (o snapshotOptions) save(ctx context.Context, s connection, r rollout, d dialogue, st remoteState) error {
	dir := o.dir
	if dir == "" {
		dir = filepath.Join(".golivex", "snapshots")
	}
	if !snapshotID.MatchString(st.BackupID) {
		return errors.New("missing export ID")
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	name := filepath.Join(dir, r.ProjectName+"-"+st.BackupID+".glx")
	f, e := os.CreateTemp(dir, ".glx-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	r.output = io.MultiWriter(h, f)
	r.Expected = st.Revision
	r.Dry = false
	result, e := s.call(ctx, "snapshot", r, nil)
	if e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if result.Checksum != fmt.Sprintf("%x", h.Sum(nil)) || st.Checksum != "" && result.Checksum != st.Checksum {
		return errors.New("export checksum mismatch")
	}
	if e = os.Link(f.Name(), name); e != nil {
		return fmt.Errorf("publish download without overwriting existing files: %w", e)
	}
	fmt.Fprintln(d.out, "Verified encrypted archive ·", name)
	return nil
}
