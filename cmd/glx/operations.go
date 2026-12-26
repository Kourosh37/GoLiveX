package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

type databaseSpec struct {
	Engine, Service, Name, Path, Environment string
	URL                                      string `yaml:"url_env"`
	Backup                                   struct {
		Enabled, Encryption             bool
		Compression, Schedule, Timezone string
		Password                        string `yaml:"password_env"`
		Retention                       struct{ Daily, Weekly, Monthly int }
		Before                          struct {
			Deploy, Migration, Restore bool
			SQL                        bool `yaml:"destructive_sql"`
		}
	}
	Seeds struct {
		Directory string
		Datasets  map[string]seedDataset
		Allow     bool `yaml:"allow_production"`
	}
	Reset     *resetSpec
	Anonymize map[string]string
}

var dbIdentifier = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]{0,62}$")
var engines = map[string]string{"postgres": "postgres", "postgresql": "postgres", "mysql": "mysql", "mariadb": "mariadb", "mongo": "mongodb", "mongodb": "mongodb", "redis": "redis", "sqlite": "sqlite", "mssql": "sqlserver", "sqlserver": "sqlserver", "server": "sqlserver"}

func discoverDatabases(d *deployment, p production) error {
	if d.Databases == nil {
		d.Databases = map[string]databaseSpec{}
	}
	known := map[string]bool{}
	for id, v := range d.Databases {
		if v.Service == "" {
			v.Service = id
		}
		if _, ok := p.Services[v.Service]; !ok || !dnsLabel.MatchString(id) {
			return fmt.Errorf("database %s needs a valid alias and Compose service", id)
		}
		v.Engine = engines[v.Engine]
		b := &v.Backup
		if v.Engine == "" || v.Name != "" && !dbIdentifier.MatchString(v.Name) || v.URL != "" && !envName.MatchString(v.URL) || b.Password != "" && !envName.MatchString(b.Password) {
			return fmt.Errorf("invalid database settings for %s", id)
		}
		if v.Engine == "sqlite" && (!strings.HasPrefix(v.Path, "/") || strings.Contains(v.Path, "..")) {
			return errors.New("sqlite requires an absolute container path")
		}
		if v.Environment == "" {
			v.Environment = "production"
		}
		if !slices.Contains([]string{"production", "development", "staging", "test"}, v.Environment) {
			return errors.New("invalid database environment")
		}
		if v.Seeds.Directory == "" {
			v.Seeds.Directory = "database/seeds"
		}
		if !filepath.IsLocal(v.Seeds.Directory) {
			return errors.New("seed directory must be project-relative")
		}
		if err := validateMaintenance(v, p); err != nil {
			return err
		}
		if b.Timezone == "" {
			b.Timezone = "UTC"
		}
		if _, err := time.LoadLocation(b.Timezone); err != nil {
			return err
		}
		if b.Compression != "" && b.Compression != "gzip" && b.Compression != "none" || min(b.Retention.Daily, b.Retention.Weekly, b.Retention.Monthly) < 0 {
			return errors.New("invalid backup compression or retention")
		}
		if b.Schedule != "" && !validSchedule(b.Schedule) {
			return errors.New("schedule requires a fixed minute and hour, for example 0 3 * * *")
		}
		for field, mode := range v.Anonymize {
			a, z, ok := strings.Cut(field, ".")
			if !ok || !dbIdentifier.MatchString(a) || !dbIdentifier.MatchString(z) || !slices.Contains([]string{"email", "hash", "null", "redact"}, mode) {
				return errors.New("anonymize expects table.column and email, hash, null or redact")
			}
		}
		known[v.Service] = true
		d.Databases[id] = v
	}
	for name, s := range p.Services {
		img := strings.Split(s.Image, "@")[0]
		base := strings.Split(filepath.Base(img), ":")[0]
		if base == "server" && !strings.Contains(img, "mssql/") {
			continue
		}
		if engine := engines[base]; engine != "" && !known[name] {
			if _, exists := d.Databases[name]; exists {
				return errors.New("ambiguous database alias")
			}
			v := databaseSpec{Engine: engine, Service: name, Environment: "production"}
			v.Seeds.Directory = "database/seeds"
			v.Backup.Timezone = "UTC"
			d.Databases[name] = v
		}
	}
	return nil
}
func validSchedule(s string) bool {
	f := strings.Fields(s)
	if len(f) != 5 || strings.Join(f[2:], " ") != "* * *" {
		return false
	}
	return regexp.MustCompile(`^([0-5]?[0-9]) ([01]?[0-9]|2[0-3])$`).MatchString(strings.Join(f[:2], " "))
}

type operation struct {
	ResetSQL, ClearSQL                                                                   string
	Factory                                                                              bool
	Action, Project, Alias, Service, ID, New, SQL, Seed, SHA, File, Format, LocalCompose string
	Version                                                                              string
	Size                                                                                 int64
	Tail                                                                                 int
	Local, Follow, Compress, Encrypt, Transaction, Replace, Schema, Mask, AsJSON         bool
	DB                                                                                   databaseSpec
}
type opOptions struct {
	operation
	dry, download, list bool
	dir                 string
}

func addOperations(root *cobra.Command, ctx context.Context, file *string) {
	db := command("db", "Manage project databases", "db list", nil)
	services := command("service", "Manage deployed Compose services", "service status api", nil)
	root.AddCommand(db, services)
	add := func(parent *cobra.Command, action, use, desc string, args cobra.PositionalArgs) *cobra.Command {
		o := &opOptions{}
		o.Action = action
		cmd := command(use, desc, strings.TrimPrefix(parent.CommandPath(), "glx ")+" "+strings.ReplaceAll(use, "PROJECT", "api"), nil)
		isService := parent == services || parent == root
		cmd.Args = args
		f := cmd.Flags()
		if !isService {
			f.StringVar(&o.Alias, "database", "", "Database alias (required when ambiguous)")
		}
		f.BoolVar(&o.dry, "dry-run", false, "Inspect and preview without changing data")
		if slices.Contains([]string{"backup", "download", "pull", "push"}, action) {
			f.StringVar(&o.dir, "dir", "", "Private download directory (default .golivex/backups)")
		}
		if action == "backup" {
			f.BoolVar(&o.download, "download", false, "Download and verify the completed backup")
			f.BoolVar(&o.Compress, "compress", false, "Use gzip")
			f.BoolVar(&o.Encrypt, "encrypt", false, "Encrypt with GnuPG and the configured server key")
		}
		if action == "restore" || action == "sql" {
			f.StringVar(&o.File, "file", "", "Local input file")
		}
		if action == "restore" || action == "pull" || action == "push" {
			f.BoolVar(&o.Replace, "replace", false, "Replace database after emergency backup and typed approval")
			f.StringVar(&o.New, "new-db", "", "Restore into a new database")
			cmd.MarkFlagsMutuallyExclusive("replace", "new-db")
		}
		if action == "pull" {
			f.BoolVar(&o.Schema, "schema-only", false, "Transfer only the schema")
			f.BoolVar(&o.Mask, "anonymize", false, "Mask configured columns on an isolated PostgreSQL copy")
			cmd.MarkFlagsMutuallyExclusive("schema-only", "anonymize")
		}
		if action == "sql" {
			f.StringVar(&o.SQL, "query", "", "Inline SQL (visible in shell history)")
			f.BoolVar(&o.Transaction, "transaction", false, "Use one PostgreSQL transaction")
			cmd.MarkFlagsMutuallyExclusive("query", "file")
		}
		if action == "reset" {
			f.BoolVar(&o.Factory, "factory", false, "Run the dedicated factory reset script")
			f.StringVar(&o.Seed, "seed", "", "Apply a managed dataset in the reset transaction")
			cmd.MarkFlagsMutuallyExclusive("factory", "seed")
		}
		if action == "seed" {
			f.BoolVar(&o.list, "list", false, "List local SQL seeds")
		}
		if action == "logs" {
			f.IntVar(&o.Tail, "tail", 100, "Recent lines per service")
			f.BoolVarP(&o.Follow, "follow", "f", false, "Stream new log lines")
		}
		if action == "monitor" {
			f.BoolVarP(&o.Follow, "follow", "f", false, "Repeat resource measurements")
		}
		if action == "monitor" || action == "status" || action == "list" || action == "backups" {
			f.BoolVar(&o.AsJSON, "json", false, "Print JSON records")
		}
		cmd.RunE = func(cmd *cobra.Command, a []string) error {
			if action == "reset" && f.Changed("seed") && o.Seed == "" {
				return errors.New("--seed requires a dataset name")
			}
			if len(a) > 0 {
				o.Project = a[0]
			}
			if len(a) > 1 {
				if isService {
					o.Service = a[1]
				} else {
					o.ID = a[1]
				}
			}
			return o.run(ctx, *file, cmd, isService)
		}
		parent.AddCommand(cmd)
		return cmd
	}
	one := cobra.ExactArgs(1)
	optional := cobra.RangeArgs(1, 2)
	add(db, "list", "list [project]", "Discover database services and inspect live versions", cobra.MaximumNArgs(1))
	backup := add(db, "backup", "backup PROJECT", "Create a timestamped backup", one)
	add(db, "backups", "backups PROJECT", "List retained backups", one)
	for _, a := range []string{"download", "verify", "delete", "info"} {
		add(backup, a, a+" PROJECT ID", a+" a stored backup", cobra.ExactArgs(2))
	}
	add(db, "restore", "restore PROJECT [ID]", "Restore a trusted backup file or server ID", optional)
	add(db, "sql", "sql PROJECT", "Review and execute trusted SQL", one)
	seed := add(db, "seed", "seed PROJECT [NAME]", "Apply a versioned SQL seed", optional)
	add(seed, "seed-status", "status PROJECT", "Show database seed history", one)
	add(seed, "seed-clear", "clear PROJECT NAME", "Run the dataset cleanup SQL", cobra.ExactArgs(2))
	add(seed, "seed-refresh", "refresh PROJECT NAME", "Clear and reapply a dataset atomically", cobra.ExactArgs(2))
	add(db, "reset", "reset PROJECT", "Run reviewed PostgreSQL reset SQL after a verified backup", one)
	add(db, "pull", "pull PROJECT", "Restore a server backup into local Compose", one)
	add(db, "push", "push PROJECT", "Restore a local Compose backup on the server", one)
	schedule := command("schedule", "Manage daily systemd backups", "db schedule status api", nil)
	db.AddCommand(schedule)
	for _, a := range []string{"enable", "disable", "status"} {
		add(schedule, "schedule-"+a, a+" PROJECT", a+" the database timer", one)
	}
	for _, a := range []string{"start", "stop", "restart", "status", "logs", "monitor"} {
		c := add(services, a, a+" PROJECT [SERVICE]", a+" project services", optional)
		c.Example = "  glx service " + a + " api"
		if a == "logs" || a == "monitor" {
			add(root, a, c.Use, c.Short, optional).Example = "  glx " + a + " api"
		}
	}
}

func (o *opOptions) run(ctx context.Context, file string, cmd *cobra.Command, service bool) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	dirs, e := ciTargets(file, o.Project, true, true)
	if e != nil {
		return e
	}
	for _, name := range slices.Sorted(maps.Keys(dirs)) {
		dir, e := filepath.Abs(dirs[name])
		if e != nil {
			return e
		}
		d, stack, e := c.deployment(dir, name, map[string]bool{})
		if e != nil {
			return e
		}
		op := o.operation
		op.Project = name
		op.LocalCompose = filepath.Join(dir, d.Compose)
		if service {
			if op.Service != "" {
				if _, ok := stack.Services[op.Service]; !ok {
					return errors.New("unknown service")
				}
			}
			if op.Tail < 0 || op.Tail > 10000 {
				return errors.New("tail must be between 0 and 10000")
			}
			if e = o.execute(ctx, file, c, cmd, op); e != nil {
				return e
			}
			continue
		}
		aliases := slices.Sorted(maps.Keys(d.Databases))
		if op.Alias != "" {
			if _, ok := d.Databases[op.Alias]; !ok {
				return errors.New("unknown database alias")
			}
			aliases = []string{op.Alias}
		}
		if op.Action != "list" && len(aliases) != 1 {
			return fmt.Errorf("select one database with --database from %v or configure database in glx-deploy.yaml", aliases)
		}
		if len(aliases) == 0 && !op.AsJSON {
			fmt.Fprintln(cmd.OutOrStdout(), name, "· no managed database found")
		}
		for _, alias := range aliases {
			op.Alias = alias
			op.DB = d.Databases[alias]
			if op.Action == "seed" || strings.HasPrefix(op.Action, "seed-") || op.Action == "reset" {
				if err := op.prepareMaintenance(dir, o.list, cmd.OutOrStdout()); err != nil {
					return err
				}
				if o.list {
					return nil
				}
			}
			if op.Action == "sql" && op.File != "" {
				data, err := os.ReadFile(op.File)
				if err != nil {
					return err
				}
				op.SQL = string(data)
				op.File = ""
			}
			if (op.Action == "seed" || op.Action == "sql") && (strings.TrimSpace(op.SQL) == "" || len(op.SQL) > 8<<20 || !utf8.ValidString(op.SQL) || strings.ContainsRune(op.SQL, 0)) {
				return errors.New("provide SQL up to 8 MiB")
			}
			if op.New != "" && !dbIdentifier.MatchString(op.New) {
				return errors.New("invalid new database name")
			}
			if op.Action == "restore" && (op.File == "") == (op.ID == "") {
				return errors.New("choose one backup ID or --file")
			}
			if op.Action == "pull" || op.Action == "push" || op.Action == "restore" {
				if op.Schema && op.New == "" {
					return errors.New("--schema-only requires --new-db")
				}
				if op.New == "" && !op.Replace {
					return errors.New("select --new-db or --replace for the destination")
				}
			}
			if e = o.execute(ctx, file, c, cmd, op); e != nil {
				return e
			}
		}
	}
	return nil
}

func (o *opOptions) execute(ctx context.Context, file string, c config, cmd *cobra.Command, op operation) error {
	s, err := connect(c, file)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	dialog := prompts(cmd)
	transfer := op.Action == "pull" || op.Action == "push"
	if (transfer || o.download || op.Action == "download") && !o.dry {
		dir := o.dir
		if dir == "" {
			dir = filepath.Join(".golivex", "backups")
		}
		abs, e := filepath.Abs(dir)
		if e != nil {
			return e
		}
		parent := abs
		for {
			if _, err := os.Stat(parent); err == nil {
				break
			}
			if filepath.Dir(parent) == parent {
				return errors.New("invalid download path")
			}
			parent = filepath.Dir(parent)
		}
		name, e := filepath.Rel(parent, filepath.Join(abs, "database.dump"))
		if e != nil {
			return e
		}
		if e = checkEnvIgnored(ctx, parent, name); e != nil {
			return fmt.Errorf("keep backup downloads outside Git or ignore %s", dir)
		}
	}
	if transfer {
		if !o.dry {
			if err := checkEnvIgnored(ctx, filepath.Dir(op.LocalCompose), ".golivex/backups/database.dump"); err != nil {
				return errors.New("ignore .golivex/backups in the local Compose project before transferring data")
			}
		}
		src := op
		src.Local = op.Action == "push"
		src.Action = "backup"
		src.New = ""
		src.Replace = false
		srcDB, err := o.perform(ctx, c, s, src, dialog, out)
		if err != nil {
			return err
		}
		op.Local = !src.Local
		op.Action = "restore"
		if !o.dry {
			op.File, err = o.fetch(ctx, c, s, src, srcDB.BackupID, out)
			if err != nil {
				return err
			}
		} else {
			op.Format = "planned"
		}
	}
	st, err := o.perform(ctx, c, s, op, dialog, out)
	if err != nil {
		return err
	}
	if !o.dry && (o.download || op.Action == "download") {
		id := op.ID
		if id == "" {
			id = st.BackupID
		}
		_, err = o.fetch(ctx, c, s, op, id, out)
	}
	return err
}
func (o *opOptions) perform(ctx context.Context, c config, s connection, op operation, d dialogue, out io.Writer) (remoteState, error) {
	r := rollout{Root: c.Projects[op.Project].Remote, Ops: &op, Dry: true, output: out}
	var body io.Reader
	if op.File != "" {
		f, err := os.Open(op.File)
		if err != nil {
			return remoteState{}, err
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || !stat.Mode().IsRegular() || stat.Size() == 0 {
			return remoteState{}, errors.New("expected non-empty backup file")
		}
		h := sha256.New()
		op.Size, err = io.Copy(h, f)
		if err != nil {
			return remoteState{}, err
		}
		if _, err = f.Seek(0, 0); err != nil {
			return remoteState{}, err
		}
		op.SHA = fmt.Sprintf("%x", h.Sum(nil))
		op.Format = filepath.Base(op.File)
		op.File = ""
		if op.Format == "database.dump" || strings.HasPrefix(op.Format, "database.dump.") {
			data, e := os.ReadFile(filepath.Join(filepath.Dir(f.Name()), "metadata.json"))
			if e == nil {
				var meta struct {
					Checksum, Engine, Version string
					SchemaOnly                bool
				}
				if json.Unmarshal(data, &meta) != nil || meta.Checksum != op.SHA || meta.Engine != op.DB.Engine {
					return remoteState{}, errors.New("backup metadata mismatch")
				}
				if meta.SchemaOnly && op.New == "" {
					return remoteState{}, errors.New("schema-only backup needs --new-db")
				}
				op.Version = meta.Version
			} else if !os.IsNotExist(e) {
				return remoteState{}, e
			}
		}
		body = f
	}
	st, e := s.call(ctx, "operations", r, nil)
	if e != nil {
		return st, e
	}
	show := func(x remoteState) {
		for _, line := range x.Report {
			fmt.Fprintln(out, line)
		}
	}
	if o.dry && st.Active != "" && !op.Local {
		fmt.Fprintln(out, "Target", c.Server.Host)
	}
	if o.dry || !op.AsJSON || st.Revision == "" {
		show(st)
	}
	if o.dry || st.Revision == "" || op.Action == "download" {
		return st, nil
	}
	if st.Active != "" {
		fmt.Fprintf(out, "Target %s · type %q to confirm: ", map[bool]string{true: "local Compose", false: c.Server.Host}[op.Local], st.Active)
		answer, err := d.in.ReadString('\n')
		if err != nil || strings.TrimSpace(answer) != st.Active {
			return st, errDeclined
		}
	} else if op.Action != "logs" && op.Action != "monitor" {
		if err := d.approve(ctx, "Apply this operation?"); err != nil {
			return st, err
		}
	}
	r.Expected = st.Revision
	r.Dry = false
	st, e = s.call(ctx, "operations", r, body)
	if e == nil {
		show(st)
	}
	return st, e
}
func (o *opOptions) fetch(ctx context.Context, c config, s connection, op operation, id string, out io.Writer) (string, error) {
	dir := o.dir
	if dir == "" {
		dir = filepath.Join(".golivex", "backups")
	}
	dir = filepath.Join(dir, op.Project, op.Alias)
	if !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
		return "", errors.New("invalid backup ID")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	f, err := os.OpenFile(filepath.Join(tmp, "payload"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	op.Action = "download"
	op.ID = id
	r := rollout{Root: c.Projects[op.Project].Remote, Ops: &op, output: io.MultiWriter(f, h)}
	st, e := s.call(ctx, "operations", r, nil)
	closeErr := f.Close()
	if e != nil {
		return "", e
	}
	if closeErr != nil {
		return "", closeErr
	}
	if st.Checksum != fmt.Sprintf("%x", h.Sum(nil)) || !strings.HasPrefix(st.Filename, "database.dump") || filepath.Base(st.Filename) != st.Filename || len(st.Metadata) == 0 {
		return "", errors.New("download verification failed")
	}
	if err = os.Rename(f.Name(), filepath.Join(tmp, st.Filename)); err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(tmp, "metadata.json"), st.Metadata, 0600); err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(tmp, "SHA256SUMS"), []byte(st.Checksum+"  "+st.Filename+"\n"), 0600); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, id)
	if _, err = os.Lstat(dest); !os.IsNotExist(err) {
		return "", errors.New("download directory exists, choose another --dir")
	}
	if err = os.Rename(tmp, dest); err != nil {
		return "", err
	}
	name := filepath.Join(dest, st.Filename)
	fmt.Fprintln(out, "Verified download ·", name)
	return name, nil
}
