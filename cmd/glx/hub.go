package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

//go:embed hub/*.json
var manifests embed.FS

type hubImage struct{ Ref, Digest, Image, Amd64, Arm64 string }
type hubApp struct {
	HTTPS                                      bool
	Version, Port, CPU, Memory, Disk           int
	Name, Summary, License, Docs, Notes, Check string
	Private                                    bool
	Owners                                     map[string]int
	Generate                                   []string
	Images                                     map[string]hubImage
	Services                                   map[string]runtimeService
}
type hubRequest struct {
	AllowLowResources                   bool   `json:",omitempty"`
	Runner                              bool   `json:",omitempty"`
	Child                               string `json:",omitempty"`
	Username, Email                     string
	Revision                            string
	Name, App, Domain, IP, Root, Status string
	Memory, Disk, CPU                   int
	Owners                              map[string]int
	Sources                             []string
	Bindings                            map[string]string
}

var instanceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
var catalog = readCatalog()
var packs = map[string][]string{
	"developer":     {"forgejo"},
	"communication": {"rocketchat", "jitsi"},
	"office":        {"filebrowser", "rocketchat"},
	"emergency":     {"forgejo", "filebrowser", "rocketchat", "jitsi"},
}

func readCatalog() map[string]hubApp {
	out := map[string]hubApp{}
	entries, e := manifests.ReadDir("hub")
	if e != nil {
		panic(e)
	}
	for _, entry := range entries {
		b, e := manifests.ReadFile("hub/" + entry.Name())
		if e != nil {
			panic(e)
		}
		var a hubApp
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if e = dec.Decode(&a); e != nil {
			panic(e)
		}
		if a.Version != 1 || a.Name+".json" != entry.Name() || !instanceName.MatchString(a.Name) || a.License == "" || !strings.HasPrefix(a.Docs, "https://") || a.Port < 1 || a.Port > 65535 || min(a.CPU, a.Disk, a.Memory) < 1 || a.Services["web"].Image == "" {
			panic(entry.Name())
		}
		for key, s := range a.Services {
			if a.Images[key].Image != s.Image {
				panic(key)
			}
		}
		for _, i := range a.Images {
			if !strings.HasSuffix(i.Image, "@"+i.Digest) || !imageRef.MatchString(i.Image) || strings.HasSuffix(i.Ref, ":latest") {
				panic(i.Image)
			}
			for _, id := range []string{i.Amd64, i.Arm64, i.Digest} {
				if !strings.HasPrefix(id, "sha256:") || !hashName.MatchString(id[7:]) {
					panic(i.Ref)
				}
			}
		}
		out[a.Name] = a
	}
	return out
}
func publicImage(ref string) bool { return knownID(ref, "", "") }
func knownID(ref, platform, id string) bool {
	for _, a := range catalog {
		for _, i := range a.Images {
			if ref == i.Image {
				return platform == "" || id != "" && id == acquire.PlatformDigest(ref, platform) || id == i.Digest || platform == "linux/amd64" && id == i.Amd64 || platform == "linux/arm64" && id == i.Arm64
			}
		}
	}
	return false
}
func hubProject(a hubApp, h hubRequest, dir string) error {
	if a.HTTPS && h.Domain == "" {
		return errors.New("app requires Caddy HTTPS")
	}
	if h.Domain != "" && (!hostname(h.Domain) || !strings.Contains(h.Domain, ".") || a.Private) {
		return errors.New("invalid domain or tunnel-only app")
	}
	if a.Name == "jitsi" && (net.ParseIP(h.IP) == nil || h.Domain == "") {
		return errors.New("Jitsi requires HTTPS and --advertise-ip for a hostname target")
	}
	host, url := h.Domain, "https://"+h.Domain
	if host == "" {
		host = "localhost"
		url = "http://localhost:@WEB@"
	}
	stack := production{Services: maps.Clone(a.Services)}
	if h.Runner {
		if a.Name != "forgejo" {
			return errors.New("runner requires Forgejo")
		}
		stack.Services["runner"] = runtimeService{Image: a.Images["runner"].Image, Restart: "unless-stopped"}
	}
	for k, s := range stack.Services {
		s.Environment = maps.Clone(s.Environment)
		if h.Runner && k == "web" {
			s.Environment["FORGEJO__actions__ENABLED"] = "true"
		}
		for key, v := range s.Environment {
			s.Environment[key] = strings.NewReplacer("@IP@", h.IP, "@HOST@", host, "@URL@", url).Replace(v)
		}
		if k == "web" && h.Domain == "" {
			s.Ports = append(slices.Clone(s.Ports), fmt.Sprintf("127.0.0.1:auto:%d/tcp", a.Port))
		}
		stack.Services[k] = s
	}
	d := deployment{Compose: "compose.yaml", Generate: a.Generate}
	if a.Check != "" {
		d.Checks = []endpoint{{Service: "web", Port: a.Port, Path: a.Check}}
	}
	if a.Name == "jitsi" {
		d.Checks = append(d.Checks, endpoint{Service: "web", Port: 80, Path: "/xmpp-websocket", WebSocket: true})
	}
	if h.Domain != "" {
		d.Routes = []endpoint{{Service: "web", Port: a.Port, Path: "/", Domain: h.Domain}}
	}
	for name, v := range map[string]any{"compose.yaml": stack, "glx-deploy.yaml": map[string]any{"version": 1, "deploy": d}} {
		b, e := yaml.Marshal(v)
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(dir, name), b, 0600); e != nil {
			return e
		}
	}
	_, _, e := parseDeploy(dir, h.Domain, map[string]bool{})
	return e
}

func hubVariant(a hubApp, h hubRequest) hubApp {
	if h.Runner {
		a.Memory += 1024
		a.Disk += 4096
	} else if h.App == "forgejo" {
		a.Images = maps.Clone(a.Images)
		delete(a.Images, "runner")
	}
	return a
}

func hubDirectory(file string, c config, a hubApp, h hubRequest) string {
	base := filepath.Join(filepath.Dir(file), ".golivex", "hub", fingerprint([]string{filepath.Base(file), c.Server.Host})[:16], h.Name)
	return filepath.Join(base, fingerprint([]any{a, h.Domain, h.IP})[:20])
}

func registerHub(ctx context.Context, file string, c config, h hubRequest, update bool) error {
	a, ok := catalog[h.App]
	if !ok || !instanceName.MatchString(h.Name) {
		return errors.New("invalid instance")
	}
	a = hubVariant(a, h)
	root := "/opt/glx-" + h.Name
	dir := hubDirectory(file, c, a, h)
	base := filepath.Dir(dir)
	rel, e := filepath.Rel(filepath.Dir(file), dir)
	if e != nil {
		return e
	}
	p := project{Remote: root, Path: rel, Memory: a.Memory, CPU: float64(a.CPU), Disk: a.Disk, Domain: h.Domain}
	if prev, exists := c.Projects[h.Name]; exists {
		// A server address change or cloned profile can still refer to the
		// original generated directory. Keep using its immutable revisions.
		oldBase := filepath.Dir(filepath.Clean(prev.Path))
		oldGroup := filepath.Dir(oldBase)
		if prev.Remote == root && filepath.Base(oldBase) == h.Name && filepath.Base(filepath.Dir(oldGroup)) == "hub" &&
			filepath.Base(filepath.Dir(filepath.Dir(oldGroup))) == ".golivex" && regexp.MustCompile("^[a-f0-9]{16}$").MatchString(filepath.Base(oldGroup)) &&
			regexp.MustCompile("^[a-f0-9]{20}$").MatchString(filepath.Base(prev.Path)) {
			base = filepath.Join(filepath.Dir(file), oldBase)
			dir = filepath.Join(base, filepath.Base(dir))
			rel = filepath.Join(oldBase, filepath.Base(dir))
			p.Path = rel
		}
		if fingerprint(prev) == fingerprint(p) {
			tmp, e := os.MkdirTemp("", "hub-")
			if e != nil {
				return e
			}
			defer os.RemoveAll(tmp)
			if e = hubProject(a, h, tmp); e != nil {
				return e
			}
			return sameHubFiles(dir, tmp)
		}
		if !update || prev.Remote != root || filepath.Dir(prev.Path) != filepath.Dir(rel) || len(prev.Shares)+len(prev.Depends)+len(prev.Requires) > 0 || prev.Adopt != nil || prev.EnvFile != "" || prev.Routes != nil {
			return errors.New("project already exists or customized")
		}
	}
	before := fingerprint(c)
	c.Projects = maps.Clone(c.Projects)
	c.Projects[h.Name] = p
	if e = c.validate(); e != nil {
		return e
	}
	if e = os.MkdirAll(base, 0700); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp(base, ".stage-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	if e = hubProject(a, h, tmp); e != nil {
		return e
	}
	if _, _, e = c.deployment(tmp, h.Name, map[string]bool{}); e != nil {
		return e
	}
	if e = os.Rename(tmp, dir); e != nil {
		if sameHubFiles(dir, tmp) != nil {
			return e
		}
	}
	return rewriteConfig(ctx, file, func(path string) error {
		current, e := load(path)
		if e != nil {
			return e
		}
		if fingerprint(current) != before {
			return errors.New("profile changed during registration")
		}
		current.Projects[h.Name] = p
		b, e := encode(current)
		if e != nil {
			return e
		}
		return os.WriteFile(path, b, 0600)
	})
}
func sameHubFiles(dir, tmp string) error {
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() {
		return errors.New("invalid Hub directory")
	}
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) != 2 {
		return errors.New("unexpected Hub files")
	}
	for _, name := range []string{"compose.yaml", "glx-deploy.yaml"} {
		path := filepath.Join(dir, name)
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() {
			return errors.New("invalid Hub file")
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		want, e := os.ReadFile(filepath.Join(tmp, name))
		if e != nil || !bytes.Equal(b, want) {
			return errors.New("Hub project changed")
		}
	}
	return nil
}

func hubPorts(j *job) {
	// Only an opted-in, server-owned Forgejo instance can get this fixed service.
	// Never forward project-supplied command, environment or mounts to the socket.
	if j.state.Runner {
		pin := catalog["forgejo"].Images["runner"].Image
		if j.stack.Services["runner"].Image == pin {
			j.stack.Services["runner"] = runtimeService{Image: pin, User: "0:0", Restart: "unless-stopped",
				Volumes: []string{"/var/run/docker.sock:/var/run/docker.sock", "./.glx-runner:/etc/glx:ro"},
				Command: []string{"sh", "-ec", "until test -s /etc/glx/config.json; do sleep 1; done; exec forgejo-runner daemon --config /etc/glx/config.json"}}
		}
	}
	for name, s := range j.stack.Services {
		if !publicImage(s.Image) {
			continue
		}
		for idx, binding := range s.Ports {
			b, e := parseBinding(binding)
			if e != nil {
				continue
			}
			token := "@WEB@"
			if b.target == 22 {
				token = "@SSH@"
			}
			if b.protocol == "udp" {
				token = "@MEDIA@"
				b.target = b.host
				s.Ports[idx] = b.render()
			}
			for k, v := range s.Environment {
				s.Environment[k] = strings.ReplaceAll(v, token, fmt.Sprint(b.host))
			}
		}
		j.stack.Services[name] = s
	}
}

func hubList(ctx context.Context, s connection) ([]hubRequest, error) {
	st, e := s.call(ctx, "hub-list", rollout{}, nil)
	return st.Instances, e
}
func showInstance(cmd *cobra.Command, h hubRequest) {
	fmt.Fprintln(cmd.OutOrStdout(), h.Name, h.App, h.Status, h.Root)
	if h.Runner {
		fmt.Fprintln(cmd.OutOrStdout(), "Forgejo Actions · runner enabled · ubuntu-latest, docker, self-hosted, linux")
	}
	if h.Domain != "" {
		fmt.Fprintln(cmd.OutOrStdout(), "https://"+h.Domain)
	}
	for _, k := range slices.Sorted(maps.Keys(h.Bindings)) {
		fmt.Fprintln(cmd.OutOrStdout(), k, "→", h.Bindings[k])
	}
}

// Only CPU and available RAM are estimates. Approval belongs to this install,
// never to a stored workspace, a release or another member of the pack.
func checkHubResources(ctx context.Context, d dialogue, h *hubRequest, st remoteState) error {
	memory, disk := st.Memory>>20, st.Free>>20
	low := st.CPUs < h.CPU || memory < int64(h.Memory)
	if !low && disk >= int64(h.Disk) {
		return nil
	}
	fmt.Fprintf(d.out, "\n%s · server resources\n%-14s %12s %12s\n", h.Name, "Resource", "Required", "Available")
	fmt.Fprintf(d.out, "%-14s %12d %12d\n", "CPU cores", h.CPU, st.CPUs)
	fmt.Fprintf(d.out, "%-14s %12d %12d\n", "RAM (MiB)", h.Memory, memory)
	fmt.Fprintf(d.out, "%-14s %12d %12d\n", "Disk (MiB)", h.Disk, disk)
	if disk < int64(h.Disk) {
		return errors.New("insufficient free disk space for " + h.Name)
	}
	fmt.Fprintln(d.out, "Warning: low CPU or RAM can slow services or cause out-of-memory kills.")
	if h.AllowLowResources {
		fmt.Fprintln(d.out, "Continuing with --allow-low-resources.")
		return nil
	}
	if err := d.approve(ctx, "Continue installation anyway?"); err != nil {
		return err
	}
	h.AllowLowResources = true
	return nil
}

func hubInstall(ctx context.Context, cmd *cobra.Command, file string, h hubRequest, offline, update bool) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	a, ok := catalog[h.App]
	if !ok || !instanceName.MatchString(h.Name) {
		return errors.New("unknown app or invalid instance name")
	}
	if h.Domain == "" && !a.Private && c.Proxy.Type == "caddy" {
		h.Domain = h.Name + "." + c.Proxy.Domain
	}
	if h.Domain != "" && c.Proxy.Type != "caddy" {
		return errors.New("configure Caddy in this profile first")
	}
	if a.HTTPS && (h.Domain == "" || c.Proxy.HTTPS == "off") {
		return errors.New("this app needs HTTPS")
	}
	if h.App == "jitsi" && h.IP == "" && net.ParseIP(c.Server.Host) != nil {
		h.IP = c.Server.Host
	}
	if h.App == "jitsi" && (h.Domain == "" || c.Proxy.HTTPS == "off" || net.ParseIP(h.IP) == nil) {
		return errors.New("Jitsi needs a Caddy domain and a reachable --advertise-ip")
	}
	if !offline {
		if e = prompts(cmd).requirements(ctx, false, true); e != nil {
			return e
		}
	}
	s, e := connect(c, file)
	if e != nil {
		return e
	}
	st, e := s.call(ctx, "hub-runtime", rollout{Domain: h.Domain, Hub: &hubRequest{Name: h.Name, App: h.App}}, nil)
	if e != nil {
		return e
	}
	h.Runner = st.Runner
	if h.App == "forgejo" && st.NeedsAccount && !st.HubReserved && !update {
		err := prompts(cmd).approve(ctx, "Install Forgejo Actions runner for all repositories? Runner has host Docker access. Only use with trusted workflows.")
		if err != nil && !errors.Is(err, errDeclined) {
			return err
		}
		h.Runner = err == nil
	}
	a = hubVariant(a, h)
	h.Memory, h.Disk, h.CPU, h.Owners = a.Memory, a.Disk, a.CPU, a.Owners
	if !st.HubReserved && !update {
		if err := checkHubResources(ctx, prompts(cmd), &h, st); err != nil {
			return err
		}
	}
	var account *hubAccount
	if st.NeedsAccount {
		if update {
			return errors.New("finish the first installation with glx app install")
		}
		account, e = promptAccount(ctx, cmd, h)
		if e != nil {
			return e
		}
	}
	if !st.Healthy {
		if e = runHostAction(ctx, file, "setup", false, false, offline, true); e != nil {
			return e
		}
	}
	if e = registerHub(ctx, file, c, h, update); e != nil {
		return e
	}
	if _, e = s.call(ctx, "hub-init", rollout{Hub: &h}, nil); e != nil {
		return e
	}
	if e = deploy(ctx, file, h.Name, deployOptions{parallel: 1, resume: true, offline: offline, account: account}, prompts(cmd)); e != nil {
		return e
	}
	rows, e := hubList(ctx, s)
	if e != nil {
		return e
	}
	for _, row := range rows {
		if row.App == h.App && row.Name == h.Name {
			showInstance(cmd, row)
			fmt.Fprintln(cmd.OutOrStdout(), a.Notes)
			return nil
		}
	}
	return errors.New("instance missing from host inventory")
}
func addHub(parentRoot *cobra.Command, ctx context.Context, file *string) {
	app := command("app", "Browse and deploy GoLiveX Hub apps", "app list", nil)
	pack := command("pack", "Prepare and install curated app groups", "pack list", nil)
	parentRoot.AddCommand(app, pack)
	app.AddCommand(hubBrowse(ctx, file), hubAdmin(ctx, file))
	for _, parent := range []*cobra.Command{app, pack} {
		group := parent == pack
		for _, action := range []string{"list", "info", "search", "prepare", "export", "install", "installed", "import", "update", "uninstall"} {
			if group && slices.Contains([]string{"installed", "import", "update", "uninstall"}, action) {
				continue
			}
			cmd := command(action, "Hub "+action, parent.Name()+" "+action, nil)
			cmd.Args = cobra.ExactArgs(1)
			if action == "list" || action == "installed" {
				cmd.Args = cobra.NoArgs
			} else {
				cmd.Use += " NAME"
			}
			var h hubRequest
			var dir, platform string
			var offline, include bool
			if action == "install" {
				cmd.Flags().BoolVar(&h.AllowLowResources, "allow-low-resources", false, "Accept low CPU or RAM for this install (disk and hardware checks still apply)")
				cmd.Flags().BoolVar(&offline, "offline", false, "Use only cached images")
				cmd.Flags().StringVar(&h.IP, "advertise-ip", "", "Reachable Jitsi media IP")
				if !group {
					cmd.Flags().StringVar(&h.Name, "name", "", "Instance name")
					cmd.Flags().StringVar(&h.Domain, "domain", "", "HTTPS hostname")
				}
			}
			if action == "prepare" || action == "export" {
				cmd.Flags().StringVar(&platform, "platform", "linux/"+runtime.GOARCH, "Target Linux platform")
				if action == "export" {
					cmd.Flags().StringVar(&dir, "dir", "", "New bundle directory")
					cmd.Flags().BoolVar(&include, "include-runtime", false, "Download Ubuntu packages for the selected server")
				}
			}
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				key := ""
				if len(args) > 0 {
					key = args[0]
					if !group && (action == "info" || action == "install" || action == "prepare" || action == "export") && (key == "rocket-chat" || key == "rocket.chat") {
						key = "rocketchat"
					}
				}
				out := cmd.OutOrStdout()
				if action == "list" || action == "search" || action == "info" {
					if group {
						for _, n := range slices.Sorted(maps.Keys(packs)) {
							if strings.Contains(n+" "+strings.Join(packs[n], " "), key) {
								fmt.Fprintln(out, n, packs[n])
							}
						}
						return nil
					}
					for _, n := range slices.Sorted(maps.Keys(catalog)) {
						a := catalog[n]
						if action == "info" {
							if n == key {
								fmt.Fprintln(out, n, a.Summary, a.License, a.Docs)
								fmt.Fprintln(out, a.Notes)
								fmt.Fprintf(out, "%d CPU · %d MiB RAM · %d MiB disk\n", a.CPU, a.Memory, a.Disk)
								for _, i := range a.Images {
									fmt.Fprintln(out, i.Ref, i.Digest)
								}
								return nil
							}
						} else if strings.Contains(strings.ToLower(n+" "+a.Summary), strings.ToLower(key)) {
							fmt.Fprintln(out, n, "·", a.Summary)
						}
					}
					if action == "info" {
						return errors.New("unknown app")
					}
					return nil
				}
				if slices.Contains([]string{"installed", "import", "update", "uninstall"}, action) {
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
						if action == "installed" {
							showInstance(cmd, row)
							continue
						}
						if row.Name != key || row.App == "" || row.Root != "/opt/glx-"+key {
							continue
						}
						switch action {
						case "import":
							return registerHub(ctx, *file, c, row, false)
						case "update":
							if e = prompts(cmd).approve(ctx, "Deploy embedded version to "+key+" after checking backups and migrations?"); e != nil {
								return e
							}
							return hubInstall(ctx, cmd, *file, row, false, true)
						case "uninstall":
							if e = prompts(cmd).approve(ctx, "Remove "+key+" containers and routes on "+c.Server.Host+" and retain data?"); e != nil {
								return e
							}
							return removeHub(ctx, s, *file, c, row)
						}
					}
					if action == "installed" {
						return nil
					}
					return errors.New("unknown host instance")
				}
				names := []string{key}
				if group {
					names = packs[key]
					if len(names) == 0 {
						return errors.New("unknown pack")
					}
				}
				var refs []string
				for _, name := range names {
					a, ok := catalog[name]
					if !ok {
						return errors.New("unknown app")
					}
					if action == "install" {
						instance := h
						instance.App = name
						if instance.Name == "" {
							instance.Name = name
						}
						if name != "jitsi" {
							instance.IP = ""
						}
						if e := hubInstall(ctx, cmd, *file, instance, offline, false); e != nil {
							return fmt.Errorf("%s: %w", name, e)
						}
						continue
					}
					if platform != "linux/amd64" && platform != "linux/arm64" {
						return errors.New("unsupported platform")
					}
					if e := localDocker(ctx); e != nil {
						return e
					}
					for _, i := range a.Images {
						fmt.Fprintln(out, "Preparing", i.Ref)
						id, e := resolveImage(ctx, out, "Preparing · "+i.Ref, i.Image, platform, true, false)
						if e != nil {
							return e
						}
						if !knownID(i.Image, platform, id) {
							return fmt.Errorf("unrecognized image ID for %s", i.Ref)
						}
						if !slices.Contains(refs, id) {
							refs = append(refs, id)
						}
					}
				}
				if action == "export" {
					if dir == "" {
						dir = key + "-bundle"
					}
					if include {
						c, e := load(*file)
						if e != nil {
							return e
						}
						if c.Proxy.Type == "caddy" {
							refs = append(refs, "caddy:2-alpine")
						}
						return downloadBundle(ctx, *file, dir, refs)
					}
					return prepareBundle(ctx, dir, "", refs)
				}
				return nil
			}
			parent.AddCommand(cmd)
		}
	}
	for _, action := range []string{"status", "logs", "start", "stop", "restart", "backup", "restore", "rollback", "config"} {
		cmd := command(action+" INSTANCE", "Run existing project "+action, "app "+action+" forgejo", nil)
		cmd.DisableFlagParsing = true
		cmd.Args = cobra.ArbitraryArgs
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			prefix := []string{action}
			if action == "config" {
				prefix = []string{"project", "info"}
			} else if slices.Contains([]string{"status", "logs", "start", "stop", "restart"}, action) {
				prefix = []string{"service", action}
			}
			next := root(ctx)
			next.SetIn(cmd.InOrStdin())
			next.SetOut(cmd.OutOrStdout())
			next.SetErr(cmd.ErrOrStderr())
			flags := []string{"-c", *file}
			for _, arg := range args {
				if arg == "--server" || arg == "--env" || arg == "--config" || arg == "-c" || strings.HasPrefix(arg, "--server=") || strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "--env=") {
					flags = nil
				}
			}
			next.SetArgs(append(append(flags, prefix...), args...))
			return next.ExecuteContext(ctx)
		}
		app.AddCommand(cmd)
	}
}

func hubBrowse(ctx context.Context, file *string) *cobra.Command {
	cmd := command("browse", "Search apps, inspect cache and choose an installation", "app browse", nil)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		d := prompts(cmd)
		ask := func(q string) string {
			fmt.Fprint(d.out, q+" ")
			v, _ := d.in.ReadString('\n')
			return strings.TrimSpace(v)
		}
		c, e := load(*file)
		if e != nil {
			return e
		}
		fmt.Fprintln(d.out, "GoLiveX Hub ·", c.Server.Host)
		for {
			filter := strings.ToLower(ask("Search (Enter for all):"))
			for _, n := range slices.Sorted(maps.Keys(catalog)) {
				a := catalog[n]
				if strings.Contains(strings.ToLower(n+" "+a.Summary), filter) {
					fmt.Fprintln(d.out, n, "·", a.Summary)
				}
			}
			for _, n := range slices.Sorted(maps.Keys(packs)) {
				fmt.Fprintln(d.out, "pack/"+n, packs[n])
			}
			choice := ask("App or pack/NAME · / to search · Enter to exit:")
			if choice == "" {
				return nil
			}
			if choice == "/" {
				continue
			}
			kind := "app"
			names := []string{choice}
			if strings.HasPrefix(choice, "pack/") {
				kind = "pack"
				choice = strings.TrimPrefix(choice, "pack/")
				names = packs[choice]
			}
			if len(names) == 0 || catalog[names[0]].Name == "" {
				continue
			}
			for _, n := range names {
				a := catalog[n]
				fmt.Fprintln(d.out, n, a.Notes)
				for _, i := range a.Images {
					_, err := acquire.Resolve(ctx, acquire.Docker, i.Image, "linux/"+runtime.GOARCH, true, true)
					fmt.Fprintln(d.out, i.Ref, "· local cache ready:", err == nil)
				}
			}
			op := ask("install / prepare / Enter to exit:")
			if op != "install" && op != "prepare" {
				return nil
			}
			args := []string{"-c", *file, kind, op, choice}
			if op == "install" && kind == "app" {
				if n := ask("Instance name (Enter for default):"); n != "" {
					args = append(args, "--name", n)
				}
			}
			if op == "install" && slices.Contains(names, "jitsi") {
				if ip := ask("Jitsi media IP (Enter for server IP):"); ip != "" {
					args = append(args, "--advertise-ip", ip)
				}
			}
			next := root(ctx)
			next.SetArgs(args)
			next.SetIn(cmd.InOrStdin())
			next.SetOut(d.out)
			return next.ExecuteContext(ctx)
		}
	}
	return cmd
}

func removeHub(ctx context.Context, s connection, file string, c config, row hubRequest) error {
	remove := func() error {
		_, e := s.call(ctx, "hub-remove", rollout{Hub: &row, Domain: c.Proxy.Domain}, nil)
		return e
	}
	p, exists := c.Projects[row.Name]
	if !exists || p.Remote != row.Root {
		return remove()
	}
	if len(c.Projects) == 1 {
		// A valid workspace needs one entry. Keep the final local registration.
		return remove()
	}
	return rewriteConfig(ctx, file, func(path string) error {
		current, e := load(path)
		if e != nil {
			return e
		}
		if fingerprint(current) != fingerprint(c) {
			return errors.New("workspace changed during approval")
		}
		delete(current.Projects, row.Name)
		if e = current.validate(); e != nil {
			return e
		}
		data, e := encode(current)
		if e != nil {
			return e
		}
		if e = os.WriteFile(path, data, 0600); e != nil {
			return e
		}
		return remove()
	})
}
