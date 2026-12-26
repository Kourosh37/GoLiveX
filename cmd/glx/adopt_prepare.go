package main

import (
	"bytes"
	"context"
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

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

type liveService struct {
	VolumeDestinations                             map[string]string
	Ephemeral                                      bool
	Directory, Project, Service, Image, ID, Status string
	Volumes, Mounts, Networks                      []string
}
type adoptionInventory struct {
	Containers map[string]liveService
	Internal   map[string]bool
	Sources    map[string]struct {
		Env  bool
		Data []string
	}
}
type preparedFile struct {
	path string
	data []byte
}

func prepareCommand(ctx context.Context, file *string) *cobra.Command {
	var deps, write bool
	var sources map[string]string
	cmd := command("prepare [project]", "Preview a conversion from local Compose and live Docker metadata", "adopt prepare --write", nil)
	cmd.Args = cobra.MaximumNArgs(1)
	cmd.Flags().BoolVar(&deps, "with-deps", false, "Include project dependencies")
	cmd.Flags().BoolVar(&write, "write", false, "Create missing definitions and save reviewed source mappings")
	cmd.Flags().StringToStringVar(&sources, "from", nil, "Select PROJECT=/opt/legacy when discovery is ambiguous")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		c, e := load(*file)
		if e != nil {
			return e
		}
		initial := fingerprint(c)
		order, dirs, e := c.selectedTargets(*file, name, deps)
		if e != nil {
			return e
		}
		for n, root := range sources {
			if dirs[n] == "" || !legacyRoot.MatchString(root) {
				return errors.New("--from needs a selected project and an absolute /opt/NAME or /srv/NAME")
			}
		}
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		state, e := s.call(ctx, "adopt", rollout{Root: c.Server.Host, Adopt: &adoptRequest{Mode: "prepare"}}, nil)
		if e != nil {
			return e
		}
		var inv adoptionInventory
		if e = json.Unmarshal(state.Metadata, &inv); e != nil {
			return e
		}
		out := cmd.OutOrStdout()
		for _, line := range state.Report {
			fmt.Fprintln(out, line)
		}
		var files []preparedFile
		claimed := map[string]bool{}
		for _, n := range order {
			p := c.Projects[n]
			a, services, err := inv.selectSource(p, dirs[n], n, sources[n])
			if err != nil {
				return fmt.Errorf("%s: %w", n, err)
			}
			if claimed[a.Root] {
				return fmt.Errorf("duplicate legacy source %s", a.Root)
			}
			claimed[a.Root] = true
			fmt.Fprintf(out, "%s · %s → %s · import .env=%t\n", n, a.Root, p.Remote, a.Env)
			if _, err = os.Lstat(filepath.Join(dirs[n], "glx-deploy.yaml")); os.IsNotExist(err) {
				generated, err := inv.convert(ctx, dirs[n], a, services, out)
				if err != nil {
					return fmt.Errorf("%s: %w", n, err)
				}
				files = append(files, generated...)
			} else {
				if _, _, err = c.deployment(dirs[n], n, map[string]bool{}); err != nil {
					return err
				}
				fmt.Fprintln(out, "Keep existing glx-deploy.yaml")
			}
			p.Adopt = a
			c.Projects[n] = p
			fmt.Fprintln(out, "Shutdown order", a.Containers, "· data", a.Data, "· leave behind", a.Exclude)
		}
		if e = c.validate(); e != nil {
			return e
		}
		for _, f := range files {
			fmt.Fprintln(out, "Create", f.path)
		}
		fmt.Fprintln(out, "Review image sources, backup scope, proxy routes and project depends_on before cutover. No remote changes.")
		if !write {
			fmt.Fprintln(out, "Preview only. Repeat with --write to save locally.")
			return nil
		}
		if e = savePrepared(ctx, *file, initial, c, files); e != nil {
			return e
		}
		fmt.Fprintln(out, "Saved locally. Review changes and run glx adopt plan with the same project selection.")
		return nil
	}
	return cmd
}

func (inv adoptionInventory) selectSource(p project, dir, name, source string) (*legacySource, map[string]liveService, error) {
	normalize := func(v string) string { return strings.ReplaceAll(strings.ToLower(v), "_", "-") }
	if p.Adopt != nil {
		if source != "" && p.Adopt.Root != source {
			return nil, nil, errors.New("--from conflicts with configured adopt.root")
		}
		source = p.Adopt.Root
	}
	if source == "" {
		matches := map[string]bool{}
		for _, row := range inv.Containers {
			if _, ok := inv.Sources[row.Directory]; ok && (normalize(filepath.Base(row.Directory)) == normalize(filepath.Base(dir)) || row.Project == name) {
				matches[row.Directory] = true
			}
		}
		if len(matches) != 1 {
			return nil, nil, fmt.Errorf("cannot infer a single source. Pass --from %s=/opt/NAME", name)
		}
		for k := range matches {
			source = k
		}
	}
	meta, ok := inv.Sources[source]
	if !ok {
		return nil, nil, errors.New("expected a trusted Compose directory from glx adopt scan")
	}
	a := p.Adopt
	if a == nil {
		a = &legacySource{Root: source, Env: meta.Env && p.EnvFile == "", Data: map[string]string{}}
	}
	services := map[string]liveService{}
	for _, id := range slices.Sorted(maps.Keys(inv.Containers)) {
		row := inv.Containers[id]
		if row.Directory != source {
			continue
		}
		if p.Adopt != nil && !slices.Contains(a.Containers, id) {
			return nil, nil, fmt.Errorf("review unselected container %s in %s", id, source)
		}
		if !dnsLabel.MatchString(row.Service) || services[row.Service].Directory != "" || !legacyName.MatchString(id) {
			return nil, nil, errors.New("need unique Compose service names and one container per service")
		}
		services[row.Service] = row
		if p.Adopt == nil {
			a.Containers = append(a.Containers, id)
		}
	}
	if len(services) == 0 || len(services) != len(a.Containers) {
		return nil, nil, errors.New("configured selection does not match live Compose services")
	}
	if p.Adopt == nil {
		for _, part := range meta.Data {
			if part == "backups" || part == "backup-work" {
				a.Exclude = append(a.Exclude, part)
			} else {
				a.Data[part] = part
			}
		}
		for _, service := range slices.Sorted(maps.Keys(services)) {
			row := services[service]
			for _, volume := range row.Volumes {
				if row.Ephemeral {
					a.Exclude = append(a.Exclude, "volume:"+volume)
				} else {
					dest, ok := strings.CutPrefix(volume, row.Project+"_")
					if !ok || !legacyName.MatchString(dest) || a.Data[dest] != "" && a.Data[dest] != "volume:"+volume {
						return nil, nil, fmt.Errorf("review and explicitly map volume:%s in projects.%s.adopt", volume, name)
					}
					a.Data[dest] = "volume:" + volume
				}
			}
		}
	}
	return a, services, a.validate(p)
}

var sensitiveSetting = regexp.MustCompile(`(?i)(PASSWORD|SECRET|TOKEN|PRIVATE_KEY|API_KEY)$`)
var requiredExpression = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?\?`)

func legacyDocument(dir string) (map[string]any, error) {
	for _, name := range []string{"deploy/offline/docker-compose.yaml", "compose.production.yaml", "docker-compose.yaml", "docker-compose.yml", "compose.yaml", "compose.yml"} {
		path := filepath.Join(dir, name)
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			continue
		}
		resolved, e := filepath.EvalSymlinks(path)
		if e != nil || resolved != path {
			return nil, errors.New("expected a regular Compose template in the project")
		}
		var raw map[string]any
		if e = readSpec(dir, name, &raw); e != nil {
			return nil, fmt.Errorf("cannot parse %s as a single Compose document", name)
		}
		for k := range raw {
			if strings.HasPrefix(k, "x-") || k == "version" || k == "name" {
				delete(raw, k)
			}
		}
		return raw, nil
	}
	return nil, errors.New("provide a local production Compose file or a reviewed glx-deploy.yaml")
}

func (inv adoptionInventory) convert(ctx context.Context, dir string, a *legacySource, live map[string]liveService, out io.Writer) ([]preparedFile, error) {
	raw, e := legacyDocument(dir)
	if e != nil {
		return nil, e
	}
	services, ok := raw["services"].(map[string]any)
	if !ok {
		return nil, errors.New("expected Compose services")
	}
	networks, _ := raw["networks"].(map[string]any)
	for key, value := range networks {
		n, _ := value.(map[string]any)
		if n["external"] == true && n["name"] == nil {
			n["name"] = key
		}
		if str, ok := n["internal"].(string); ok && strings.HasPrefix(str, "${") {
			found := false
			for _, row := range live {
				if internal, exists := inv.Internal[row.Project+"_"+key]; exists {
					n["internal"] = internal
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("cannot infer isolation for network %s", key)
			}
		}
	}
	volumes, _ := raw["volumes"].(map[string]any)
	for k, v := range volumes {
		if v != nil {
			if attrs, ok := v.(map[string]any); !ok || len(attrs) != 0 {
				return nil, fmt.Errorf("volume %s has custom settings. Provide a reviewed glx-deploy.yaml", k)
			}
		}
	}
	if volumes != nil {
		delete(raw, "volumes")
	}
	db := map[string]map[string]string{}
	builds := map[string]buildSpec{}
	required := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		svc, ok := services[name].(map[string]any)
		if !ok {
			return nil, errors.New("expected Compose service object")
		}
		row, present := live[name]
		if !present {
			if svc["profiles"] != nil {
				delete(services, name)
				fmt.Fprintln(out, "Skip inactive profile service", name)
				continue
			}
			return nil, fmt.Errorf("service %s missing from server inventory", name)
		}
		delete(svc, "profiles")
		if mounts, ok := svc["volumes"].([]any); ok {
			for i, v := range mounts {
				bind, _ := v.(string)
				fields := strings.Split(bind, ":")
				if len(fields) < 2 {
					continue
				}
				if _, ok := volumes[fields[0]]; !ok {
					continue
				}
				volume := row.VolumeDestinations[fields[1]]
				if volume == "" {
					return nil, fmt.Errorf("%s: cannot match volume at %s", name, fields[1])
				}
				if volume != row.Project+"_"+fields[0] {
					return nil, fmt.Errorf("%s: volume identity differs from local definition", name)
				}
				for dst, source := range a.Data {
					if source == "volume:"+volume {
						fields[0] = "./data/" + dst
						mounts[i] = strings.Join(fields, ":")
					}
				}
			}
		}
		if env, ok := svc["environment"].(map[string]any); ok {
			if env["POSTGRES_DB"] != nil && (env["POSTGRES_PASSWORD_FILE"] != nil || env["POSTGRES_USER"] != nil) {
				db[name] = map[string]string{"engine": "postgres", "service": name}
			}
			for k, value := range env {
				if sensitiveSetting.MatchString(k) && value != nil {
					text := fmt.Sprint(value)
					if text != "" && !strings.HasPrefix(text, "${") && !strings.HasSuffix(k, "_FILE") {
						return nil, fmt.Errorf("%s: replace literal %s with a server environment reference", name, k)
					}
				}
			}
		}
		if svc["pull_policy"] == "never" || svc["pull_policy"] == "missing" {
			delete(svc, "pull_policy")
		}
		if env, ok := svc["env_file"].(string); ok {
			svc["env_file"] = []string{env}
		}
		image, _ := svc["image"].(string)
		if b, has := svc["build"]; has {
			var spec buildSpec
			if v, ok := b.(string); ok {
				spec.Context = v
			} else {
				buf, _ := yaml.Marshal(b)
				dec := yaml.NewDecoder(bytes.NewReader(buf))
				dec.KnownFields(true)
				if dec.Decode(&spec) != nil {
					return nil, fmt.Errorf("%s: only context, dockerfile and target are supported", name)
				}
			}
			builds[name] = spec
			delete(svc, "build")
			delete(svc, "image")
		} else if strings.Contains(image, "@VERSION@") && !hasServiceDockerfile(dir, name) {
			builds[name] = buildSpec{Context: ".", Dockerfile: "Dockerfile"}
			delete(svc, "image")
		} else {
			if !strings.HasPrefix(row.ID, "sha256:") || !hashName.MatchString(strings.TrimPrefix(row.ID, "sha256:")) {
				return nil, fmt.Errorf("missing live image ID for %s", name)
			}
			svc["image"] = row.ID
		}
		if _, build := builds[name]; build {
			fmt.Fprintln(out, "Build", name, builds[name])
		} else {
			fmt.Fprintln(out, "Pin server image", name, row.ID)
		}
	}
	for name := range live {
		if services[name] == nil {
			return nil, fmt.Errorf("missing production definition for %s", name)
		}
	}
	compose, e := yaml.Marshal(raw)
	if e != nil {
		return nil, e
	}
	for _, match := range requiredExpression.FindAllSubmatch(compose, -1) {
		required[string(match[1])] = true
	}
	spec, e := yaml.Marshal(map[string]any{"version": 1, "database": db, "deploy": map[string]any{"compose": "glx-compose.yaml", "builds": builds, "required": slices.Sorted(maps.Keys(required))}})
	if e != nil {
		return nil, e
	}
	tmp, e := os.MkdirTemp("", "glx-prepare-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(tmp)
	files := []preparedFile{{filepath.Join(dir, "glx-compose.yaml"), compose}, {filepath.Join(dir, "glx-deploy.yaml"), spec}}
	for _, f := range files {
		if _, err := os.Lstat(f.path); !os.IsNotExist(err) {
			return nil, fmt.Errorf("refusing to overwrite %s", f.path)
		}
		if err := os.WriteFile(filepath.Join(tmp, filepath.Base(f.path)), f.data, 0600); err != nil {
			return nil, err
		}
	}
	for _, build := range builds {
		file := build.Dockerfile
		if file == "" {
			file = "Dockerfile"
		}
		if !filepath.IsLocal(file) || build.Context != "" && !filepath.IsLocal(build.Context) {
			return nil, errors.New("unsafe build path")
		}
		rel := filepath.Join(build.Context, file)
		if info, err := os.Lstat(filepath.Join(dir, rel)); err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("missing build input %s", rel)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tmp, rel)), 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(tmp, rel), nil, 0600); err != nil {
			return nil, err
		}
	}
	d, stack, e := parseDeploy(tmp, "", map[string]bool{})
	if e != nil {
		return nil, fmt.Errorf("unsupported production template: %w", e)
	}
	for service, svc := range stack.Services {
		for key := range svc.Networks {
			network := stack.Networks[key]
			if network.External && live[service].Status == "running" && !slices.Contains(live[service].Networks, network.Name) {
				return nil, fmt.Errorf("%s: expected live network %s", service, network.Name)
			}
		}
	}
	for dst := range a.Data {
		if !stack.mountsData(dst) {
			return nil, fmt.Errorf("no production mount for data/%s. Review adopt.data and exclude", dst)
		}
	}
	j := job{work: tmp, spec: d, stack: stack}
	if e = j.topology(config{}); e != nil {
		return nil, e
	}
	if e = j.validateCompose(ctx); e != nil {
		return nil, e
	}
	// Reverse topological order keeps providers alive until their clients stop.
	visited := map[string]bool{}
	var order []string
	var visit func(string)
	visit = func(n string) {
		if visited[n] {
			return
		}
		visited[n] = true
		for _, dep := range slices.Sorted(maps.Keys(stack.Services[n].Depends)) {
			visit(dep)
		}
		order = append(order, n)
	}
	for _, n := range slices.Sorted(maps.Keys(stack.Services)) {
		visit(n)
	}
	slices.Reverse(order)
	ids := map[string]string{}
	for _, id := range a.Containers {
		ids[inv.Containers[id].Service] = id
	}
	for i, n := range order {
		a.Containers[i] = ids[n]
	}
	return files, nil
}

func savePrepared(ctx context.Context, file, initial string, c config, files []preparedFile) (err error) {
	var created []string
	defer func() {
		if err != nil {
			for _, name := range created {
				os.Remove(name)
			}
		}
	}()
	for _, f := range files {
		w, e := os.OpenFile(f.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		created = append(created, f.path)
		_, e = w.Write(f.data)
		closeErr := w.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if fingerprint(c) == initial {
		return nil
	}
	return rewriteConfig(ctx, file, func(tmp string) error {
		current, e := load(tmp)
		if e != nil || fingerprint(current) != initial {
			return errors.New("workspace changed during preparation")
		}
		data, e := encode(c)
		if e != nil {
			return e
		}
		return os.WriteFile(tmp, data, 0600)
	})
}

func hasServiceDockerfile(dir, name string) bool {
	info, e := os.Lstat(filepath.Join(dir, "deploy", "offline", name+".Dockerfile"))
	return e == nil && info.Mode().IsRegular()
}

func (p production) mountsData(dst string) bool {
	for _, svc := range p.Services {
		for _, mount := range svc.Volumes {
			path, _, _ := strings.Cut(mount, ":")
			if path == "./data" || path == "./data/"+dst || strings.HasPrefix(path, "./data/"+dst+"/") {
				return true
			}
		}
	}
	return false
}
