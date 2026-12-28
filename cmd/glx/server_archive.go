package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

//go:embed remote/recovery.py
var recoveryScript string

type recoverySpec struct {
	Proxy, IncludeJob bool
	IP, Sum           string
	Size              int64
}
type recoveryHeader struct {
	Format, Ubuntu, Platform string
	Workspace                []byte
	Packages                 []bundleFile
	Hub                      []hubRequest
}

const recoveryVersion = "golivex-server-v1"

func serverArchive(ctx context.Context, file *string, verb string) *cobra.Command {
	var archive, packages, ip string
	var dst destinationFlags
	var dry, all bool
	var names []string
	short := map[string]string{"backup": "Save managed stacks and offline packages in one encrypted file", "restore": "Recover selected stacks on a clean server without registry access", "verify": "Authenticate a server archive and check its packages locally"}
	cmd := command(verb+" [PROJECT...]", short[verb], "server "+verb+" --file server.glx", nil)
	f := cmd.Flags()
	f.StringVar(&archive, "file", "", "Encrypted server archive")
	if verb != "verify" {
		f.BoolVar(&all, "all", false, "Select every managed deployment (default)")
		f.BoolVar(&dry, "dry-run", false, "Inspect without changing services")
		f.StringSliceVar(&names, "projects", nil, "Select projects with their dependencies")
	} else {
		cmd.Use = verb
		cmd.Args = cobra.NoArgs
	}
	if verb == "backup" {
		f.StringVar(&packages, "packages", "", "Prepared Ubuntu .deb directory instead of downloading on the client")
	} else if verb == "restore" {
		cmd.Example = "  glx server restore --file server.glx --host 192.0.2.10 --profile recovered --dry-run"
		dst.flags(cmd)
		f.StringVar(&ip, "advertise-ip", "", "Jitsi public media IP (defaults to the new IP address)")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if archive == "" {
			return errors.New("provide --file")
		}
		names = append(names, args...)
		if all && len(names) > 0 {
			return errors.New("choose --all or specific projects")
		}
		pass := os.Getenv("GLX_BACKUP_PASSWORD")
		if !(dry && verb == "backup") && len(pass) < 16 {
			return errors.New("set GLX_BACKUP_PASSWORD to a strong passphrase of at least 16 characters")
		}
		d := prompts(cmd)
		if verb == "backup" {
			return backupServer(ctx, d, *file, names, archive, packages, pass, dry)
		}
		if verb == "restore" && (dst.host == "" || dst.profile == "") {
			return errors.New("specify --host and a new --profile for recovery")
		}
		if ip != "" && net.ParseIP(ip) == nil {
			return errors.New("invalid media IP")
		}
		tmp, e := os.MkdirTemp("", "glx-recover-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		fmt.Fprintln(d.out, "Authenticating recovery archive")
		header, c, payload, e := openRecovery(archive, pass, tmp)
		if e != nil {
			return e
		}
		c, order, e := projectSubset(c, names)
		if e != nil {
			return e
		}
		fmt.Fprintf(d.out, "Verified · Ubuntu %s · %s · %v · %d runtime packages\n", header.Ubuntu, header.Platform, order, len(header.Packages))
		if verb == "verify" {
			return nil
		}
		target, e := newProfile(*file, dst.profile)
		if e != nil {
			return e
		}
		if e = rebaseConfig(&c, *file, target); e != nil {
			return e
		}
		c.Server.Identity = ""
		if e = dst.apply(&c); e != nil {
			return e
		}
		if ip == "" && net.ParseIP(dst.host) != nil {
			ip = dst.host
		}
		for _, h := range header.Hub {
			if _, ok := c.Projects[h.Name]; ok && h.App == "jitsi" && ip == "" {
				return errors.New("set --advertise-ip for Jitsi on a hostname destination")
			}
		}
		s, e := connect(c, target)
		if e != nil {
			return e
		}
		state, e := s.call(ctx, "bundle", rollout{Dry: true}, nil)
		if e != nil {
			return e
		}
		if state.Ubuntu != header.Ubuntu || state.Platform != header.Platform {
			return errors.New("destination Ubuntu release or CPU architecture differs")
		}
		req := rollout{Dry: true, Roots: remoteRoots(c, order), Domain: c.Proxy.Domain, Recovery: &recoverySpec{Size: payload.Size, Sum: payload.Sum, IP: ip, Proxy: c.Proxy.Type == "caddy"}}
		if _, e = s.call(ctx, "server-restore", req, nil); e != nil {
			return e
		}
		fmt.Fprintf(d.out, "Recover %v on %s@%s:%d · %s · %s\n", order, c.Server.User, c.Server.Host, c.Server.Port, transferSize(payload.Size), target)
		if dry {
			return nil
		}
		fmt.Fprintln(d.out, "Trusted archive packages and services will run as root. Keep the old server isolated to avoid duplicate writers.")
		if e = confirmSnapshot(d, dst.host); e != nil {
			return e
		}
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return e
		}
		if e = prepareRecoveredHub(&c, target, header.Hub, ip); e != nil {
			return e
		}
		if e = installRecoveryPackages(ctx, s, tmp, header.Packages); e != nil {
			return e
		}
		body, e := os.Open(filepath.Join(tmp, payload.Name))
		if e != nil {
			return e
		}
		defer body.Close()
		req.Dry = false
		st, e := s.call(ctx, "server-restore", req, body)
		if e != nil {
			return fmt.Errorf("recovery incomplete on %s; inspect destination before retry: %w", dst.host, e)
		}
		printSnapshot(d, st)
		if e = create(target, c); e != nil {
			return fmt.Errorf("restored on server but could not save %s: %w", target, e)
		}
		fmt.Fprintf(d.out, "Profile saved · glx server use %s · verify DNS and external clients before cutover\n", dst.profile)
		return nil
	}
	return cmd
}

func recoveryProjects(c config, rows []hubRequest, names []string) (config, []string, error) {
	byRoot := map[string]string{}
	for n, p := range c.Projects {
		byRoot[p.Remote] = n
	}
	var active []string
	for _, row := range rows {
		if row.Status == "pending" && (len(names) == 0 || slices.Contains(names, byRoot[row.Root])) {
			return c, nil, fmt.Errorf("resolve pending release for %s first", row.Root)
		}
		if row.Revision == "" {
			continue
		}
		n, ok := byRoot[row.Root]
		if !ok {
			if len(names) != 0 {
				continue
			}
			n = row.Name
			if _, exists := c.Projects[n]; exists || !label.MatchString(n) {
				return c, nil, fmt.Errorf("register %s in the workspace with a unique project name first", row.Root)
			}
			c.Projects[n] = project{Remote: row.Root, Path: n, Domain: row.Domain}
		}
		active = append(active, n)
	}
	if len(names) == 0 {
		names = active
	}
	if len(names) == 0 {
		return c, nil, errors.New("no active managed releases found")
	}
	cfg, order, e := projectSubset(c, names)
	if e != nil {
		return c, nil, e
	}
	for _, n := range order {
		if !slices.Contains(active, n) {
			return c, nil, fmt.Errorf("%s has no active release", n)
		}
	}
	return cfg, order, nil
}

func backupServer(ctx context.Context, d dialogue, file string, names []string, archive, packages, pass string, dry bool) error {
	if _, e := os.Lstat(archive); !dry && !os.IsNotExist(e) {
		return errors.New("choose a new archive path")
	}
	c, e := load(file)
	if e != nil {
		return e
	}
	s, e := connect(c, file)
	if e != nil {
		return e
	}
	rows, e := hubList(ctx, s)
	if e != nil {
		return e
	}
	c, order, e := recoveryProjects(c, rows, names)
	if e != nil {
		return e
	}
	state, e := s.call(ctx, "bundle", rollout{Dry: true}, nil)
	if e != nil {
		return e
	}
	req := rollout{Roots: remoteRoots(c, order), Domain: c.Proxy.Domain, Dry: true, Recovery: &recoverySpec{Proxy: c.Proxy.Type == "caddy"}}
	preview, e := s.call(ctx, "server-backup", req, nil)
	if e != nil {
		return e
	}
	printSnapshot(d, preview)
	var extra []string
	if preview.Missing["node:22-bookworm"] {
		extra = []string{"node:22-bookworm"}
		req.Recovery.IncludeJob = true
		fmt.Fprintln(d.out, "Include Forgejo job image from the client · node:22-bookworm")
	}
	fmt.Fprintf(d.out, "Cold backup · %s · %s · Ubuntu %s · %s\n", c.Server.Host, archive, state.Ubuntu, state.Platform)
	if dry {
		return nil
	}
	fmt.Fprintln(d.out, "Pause external writers. Selected services and managed Caddy will briefly stop. The archive includes secrets.")
	if e = confirmSnapshot(d, c.Server.Host); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp("", "glx-runtime-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	bundle := filepath.Join(tmp, "runtime")
	if packages == "" {
		e = downloadBundle(ctx, file, bundle, extra)
	} else {
		e = prepareBundle(ctx, bundle, packages, extra)
	}
	if e != nil {
		return e
	}
	header := recoveryHeader{Format: recoveryVersion, Ubuntu: state.Ubuntu, Platform: state.Platform}
	for _, row := range rows {
		if row.App != "" && slices.Contains(req.Roots, row.Root) {
			header.Hub = append(header.Hub, row)
		}
	}
	// Keep source paths relative to the workspace root even when the source
	// file was a nested server profile. The destination supplies its own key.
	c.Server.Identity = ""
	if e = rebaseConfig(&c, file, fleetFor(file).base); e != nil {
		return e
	}
	header.Workspace, e = encode(c)
	if e != nil {
		return e
	}
	b, e := os.ReadFile(filepath.Join(bundle, "manifest.json"))
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, &header.Packages); e != nil {
		return e
	}
	if e = checkPackages(header.Packages); e != nil {
		return e
	}
	req.Dry = false
	req.Expected = preview.Revision
	e = sealRecovery(archive, pass, header, bundle, func(w io.Writer) error {
		h := sha256.New()
		req.output = io.MultiWriter(w, h)
		st, err := s.call(ctx, "server-backup", req, nil)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != st.Checksum {
			return errors.New("server archive checksum mismatch")
		}
		return nil
	})
	if e == nil {
		fmt.Fprintln(d.out, "Encrypted recovery file saved ·", archive)
	}
	return e
}

func checkPackages(files []bundleFile) error {
	seen := map[string]bool{}
	for _, f := range files {
		if (f.Name != "images.tar" && !packageName.MatchString(f.Name)) || seen[f.Name] || f.Size <= 0 || !hashName.MatchString(f.Sum) {
			return errors.New("invalid recovery package list")
		}
		seen[f.Name] = true
	}
	for _, prefix := range []string{"docker.io_", "docker-compose-v2_", "containerd_", "runc_", "curl_", "ca-certificates_"} {
		if !slices.ContainsFunc(files, func(f bundleFile) bool { return strings.HasPrefix(f.Name, prefix) }) {
			return fmt.Errorf("missing %s package", strings.TrimSuffix(prefix, "_"))
		}
	}
	return nil
}

func sealRecovery(file, pass string, header recoveryHeader, dir string, stream func(io.Writer) error) error {
	key, e := age.NewScryptRecipient(pass)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(file), ".glx-encrypted-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	out, e := age.Encrypt(f, key)
	if e != nil {
		return e
	}
	if e = json.NewEncoder(out).Encode(header); e != nil {
		return e
	}
	for _, pkg := range header.Packages {
		in, err := os.Open(filepath.Join(dir, pkg.Name))
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.CopyN(io.MultiWriter(out, h), in, pkg.Size)
		in.Close()
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != pkg.Sum {
			return errors.New("package changed while archiving")
		}
	}
	if e = stream(out); e != nil {
		return e
	}
	if e = out.Close(); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	// Atomic no-clobber publication, even if another process claimed the path.
	return os.Link(f.Name(), file)
}

func openRecovery(file, pass, tmp string) (header recoveryHeader, c config, payload bundleFile, err error) {
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	key, err := age.NewScryptIdentity(pass)
	if err != nil {
		return
	}
	key.SetMaxWorkFactor(18)
	decrypted, err := age.Decrypt(f, key)
	if err != nil {
		return
	}
	input := bufio.NewReaderSize(decrypted, 4<<20)
	line, err := input.ReadSlice('\n')
	if err != nil {
		return
	}
	if err = json.Unmarshal(line, &header); err != nil {
		return
	}
	if header.Format != recoveryVersion {
		err = errors.New("unsupported server archive")
		return
	}
	if err = checkPackages(header.Packages); err != nil {
		return
	}
	if err = yaml.Unmarshal(header.Workspace, &c); err != nil {
		return
	}
	if err = c.validate(); err != nil {
		return
	}
	for _, pkg := range header.Packages {
		actual, e := saveRecoveryPart(tmp, pkg.Name, io.LimitReader(input, pkg.Size))
		if e != nil {
			err = e
			return
		}
		if actual != pkg {
			err = errors.New("invalid runtime package")
			return
		}
	}
	payload, err = saveRecoveryPart(tmp, "server.tar", input)
	if err == nil && payload.Size == 0 {
		err = errors.New("empty server archive")
	}
	return
}
func saveRecoveryPart(tmp, name string, in io.Reader) (bundleFile, error) {
	f, e := os.OpenFile(filepath.Join(tmp, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return bundleFile{}, e
	}
	hash := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hash), in)
	return bundleFile{name, fmt.Sprintf("%x", hash.Sum(nil)), n}, errors.Join(e, f.Close())
}
func installRecoveryPackages(ctx context.Context, s connection, tmp string, items []bundleFile) error {
	var sources []io.Reader
	for _, pkg := range items {
		f, err := os.Open(filepath.Join(tmp, pkg.Name))
		if err != nil {
			return err
		}
		defer f.Close()
		sources = append(sources, f)
	}
	_, e := s.call(ctx, "bundle", rollout{Bundle: items, Offline: true, Target: "server-recovery"}, io.MultiReader(sources...))
	return e
}

func prepareRecoveredHub(c *config, target string, rows []hubRequest, ip string) error {
	for _, h := range rows {
		p, ok := c.Projects[h.Name]
		if !ok || p.Remote != h.Root {
			continue
		}
		a, ok := catalog[h.App]
		if !ok || !instanceName.MatchString(h.Name) {
			return errors.New("unknown archived Hub app")
		}
		if h.App == "jitsi" && ip != "" {
			h.IP = ip
		}
		a = hubVariant(a, h)
		dir := hubDirectory(target, *c, a, h)
		if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return err
		}
		tmp, e := os.MkdirTemp(filepath.Dir(dir), ".restore-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		if e = hubProject(a, h, tmp); e != nil {
			return e
		}
		if _, e = os.Lstat(dir); os.IsNotExist(e) {
			e = os.Rename(tmp, dir)
		} else if e == nil {
			e = sameHubFiles(dir, tmp)
		}
		if e != nil {
			return e
		}
		p.Path, e = filepath.Rel(filepath.Dir(target), dir)
		if e != nil {
			return e
		}
		c.Projects[h.Name] = p
	}
	return c.validate()
}
