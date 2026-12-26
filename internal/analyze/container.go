package analyze

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

var dockerCopy = regexp.MustCompile(`(?i)^\s*(?:COPY|ADD)\b.*[\s"/]\.env(?:$|[\s".])`)
var secretArg = regexp.MustCompile(`(?i)^\s*(?:ARG|ENV)\s+\w*(?:PASSWORD|TOKEN|SECRET|API_KEY|PRIVATE_KEY)\b`)

func (d *detector) docker(file, body string) {
	user := ""
	hasFrom := false
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "FROM":
			hasFrom = true
			for _, image := range fields[1:] {
				if !strings.HasPrefix(image, "--") {
					d.baseImage(file, image)
					break
				}
			}
			user = ""
		case "EXPOSE":
			for _, v := range fields[1:] {
				p, _, _ := strings.Cut(v, "/")
				d.port(p, file)
			}
		case "CMD", "ENTRYPOINT":
			d.fact("start", "container command", file)
		case "USER":
			user = fields[1]
		case "RUN":
			for _, field := range fields[1:] {
				if !strings.HasPrefix(field, "--mount=type=secret,") {
					continue
				}
				for _, part := range strings.Split(field, ",") {
					name, key, _ := strings.Cut(part, "=")
					if (name == "id" || name == "env") && keyName.MatchString(key) {
						d.fact("build secret", key, file)
					}
				}
			}
		case "HEALTHCHECK":
			if strings.ToUpper(fields[1]) != "NONE" {
				d.fact("health check", "Docker", file)
			}
		case "VOLUME":
			d.fact("storage", "declared container volume", file)
		case "ADD", "COPY":
			if dockerCopy.MatchString(line) {
				d.issue("blocker", "env-in-image", file, "Remove explicit environment file copies from the image.")
			}
		case "ARG", "ENV":
			key, _, _ := strings.Cut(fields[1], "=")
			if keyName.MatchString(key) && strings.EqualFold(fields[0], "ARG") {
				d.fact("build argument", key, file)
				d.publicKey(key, file)
			}
			if secretArg.MatchString(line) {
				d.issue("warning", "sensitive-build-input", file, "Use secret mounts or runtime injection for sensitive values.")
			}
		}
	}
	if !hasFrom {
		d.invalid(file)
	}
	if user == "root" || user == "0" || strings.HasPrefix(user, "0:") {
		d.issue("warning", "container-root", file, "Review the final stage user and drop unnecessary privileges.")
	}
	d.references(file, body)
}

type service struct {
	Image       string
	Build       any
	Ports       []any
	Volumes     []any
	Privileged  bool
	NetworkMode string `yaml:"network_mode"`
	Healthcheck *struct{ Disable bool }
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,100}$`)

func (d *detector) composeBody(file, body string) {
	var spec struct {
		Services map[string]service
		Include  []any
	}
	if yaml.Unmarshal([]byte(body), &spec) != nil || len(spec.Services) == 0 && len(spec.Include) == 0 {
		d.invalid(file)
		return
	}
	for _, item := range spec.Include {
		if obj, ok := item.(map[string]any); ok {
			item = obj["path"]
		}
		n, ok := item.(string)
		rel := path.Join(path.Dir(file), n)
		if !ok || path.IsAbs(n) || strings.ContainsAny(n, "$\\") || d.files[rel] == "" || (path.Ext(n) != ".yaml" && path.Ext(n) != ".yml") {
			d.issue("unknown", "compose-include", file, "Review an unresolved Compose include within this project.")
			continue
		}
		d.includes[rel] = true
	}
	if file == d.compose {
		if len(spec.Include) > 0 {
			d.issue("blocker", "deploy-include", file, "Flatten includes for the deployment Compose subset.")
		}
		for name := range d.requiredServices {
			if _, ok := spec.Services[name]; !ok {
				d.issue("blocker", "missing-service", file, "Check referenced deployment services against Compose.")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Services)) {
		s := spec.Services[name]
		if !serviceName.MatchString(name) {
			d.invalid(file)
			continue
		}
		d.fact("service", name, file)
		if file == d.compose && d.builds[name] == (s.Image != "") {
			d.issue("blocker", "image-mapping", file, "Choose exactly one literal image or local build for "+name+".")
		}

		if s.Build != nil {
			d.fact("build", "Compose build", file)
			if d.compose == file {
				d.issue("blocker", "compose-build", file, "Move build definitions into deploy.builds for production.")
			}
		}
		if s.Image != "" && !strings.Contains(s.Image, "$") {
			d.baseImage(file, s.Image)
			image, _, _ := strings.Cut(path.Base(s.Image), ":")
			image, _, _ = strings.Cut(image, "@")
			if label := services[image]; label != "" {
				d.fact("container service", label, file)
			}
			if !strings.Contains(path.Base(s.Image), ":") || strings.HasSuffix(s.Image, ":latest") {
				d.issue("warning", "floating-image", file, "Pin the image for "+name+" to a version or digest.")
			}
		}
		if s.Privileged || s.NetworkMode == "host" {
			d.issue("warning", "container-isolation", file, "Review host access for "+name+".")
		}
		if s.Healthcheck != nil && !s.Healthcheck.Disable {
			d.fact("health check", "Compose "+name, file)
		}
		if len(s.Volumes) > 0 {
			d.fact("volume", name, file)
		}
		for _, v := range s.Volumes {
			if mount, ok := v.(string); ok {
				if strings.HasPrefix(mount, ".:") || strings.HasPrefix(mount, "./:") {
					d.issue("warning", "source-mount", file, "Remove the source checkout mount from "+name+" in production.")
				}
				if strings.Contains(mount, "docker.sock") {
					d.issue("warning", "docker-socket", file, "Review Docker daemon access for "+name+".")
				}
			}
		}
		for _, p := range s.Ports {
			switch v := p.(type) {
			case string:
				parts := strings.Split(v, ":")
				target, _, _ := strings.Cut(parts[len(parts)-1], "/")
				d.port(target, file)
			case int:
				if v > 0 && v < 65536 {
					d.fact("port", strconv.Itoa(v), file)
				}
			case map[string]any:
				if target, ok := v["target"].(int); ok {
					d.port(strconv.Itoa(target), file)
				}
			}
		}
	}
	d.references(file, body)
}
func (d *detector) deploy(file, body string) {
	var spec struct {
		Version int
		Deploy  struct {
			Compose            string
			Builds             map[string]struct{ Context, Dockerfile string }
			Required, Generate []string
			Migrations         *struct{ Service string }
			Checks, Routes     []struct {
				Port    int
				Service string
			}
		}
	}
	if yaml.Unmarshal([]byte(body), &spec) != nil || spec.Version != 1 {
		d.invalid(file)
		return
	}
	p := spec.Deploy
	d.compose = p.Compose
	if d.compose == "" || d.files[p.Compose] == "" {
		d.issue("blocker", "deploy-compose", file, "Point deploy.compose at an existing project file.")
	}
	for name, build := range p.Builds {
		d.builds[name] = true
		d.requiredServices[name] = true
		n := build.Dockerfile
		if n == "" {
			n = "Dockerfile"
		}
		if d.files[path.Join(build.Context, n)] == "" {
			d.issue("blocker", "build-file", file, "Check build contexts and Dockerfile paths.")
		}
	}
	for _, key := range p.Required {
		if keyName.MatchString(key) {
			v := d.variable(key, file)
			v.required = true
			v.origin = file
			d.fact("reference", key, file)
		} else {
			d.invalid(file)
		}
	}
	for _, key := range p.Generate {
		if keyName.MatchString(key) {
			d.variable(key, file).generated = true
			d.fact("generated key", key, file)
		} else {
			d.invalid(file)
		}
	}
	if len(p.Checks) > 0 {
		d.fact("health check", "GoLiveX HTTP", file)
	}
	for _, ep := range append(p.Checks, p.Routes...) {
		d.requiredServices[ep.Service] = true
		d.port(strconv.Itoa(ep.Port), file)
	}
	if p.Migrations != nil {
		d.requiredServices[p.Migrations.Service] = true
		d.fact("migration", "GoLiveX migration", file)
	}
}
func (d *detector) finish() {
	if d.hasEnv && d.files[".gitignore"] == "" && d.parent == nil {
		d.issue("warning", "env-git", ".", "Verify environment files are kept out of version control.")
	}
	if !d.has("language") && !d.has("manifest") && !d.has("container") {
		d.issue("unknown", "stack", ".", "Identify the application root, runtime and entrypoint manually.")
	}
	if d.workspace && !d.has("start") && !d.has("container") {
		d.issue("unknown", "workspace", ".", "Choose deployable workspace members and verify shared dependencies.")
	}
	member := d.parent != nil && d.files["glx-deploy.yaml"] == "" && !d.has("container")
	if member {
		d.issue("unknown", "workspace-member", ".", "Check whether this member is deployed through the parent workspace.")
	}
	if !member && d.files["glx-deploy.yaml"] == "" {
		d.issue("blocker", "deploy-missing", ".", "Create glx-deploy.yaml before using glx deploy.")
	}
	if !member && d.facts["container\x00Compose"] == nil && d.files[d.compose] == "" {
		d.issue("blocker", "compose-missing", ".", "Define production services in a Compose file.")
	}
	if !member && d.facts["container\x00Dockerfile"] == nil && d.files["glx-deploy.yaml"] == "" {
		d.issue("warning", "dockerfile-missing", ".", "Add a Dockerfile for local builds or select a prebuilt image.")
	}
	if !member && d.facts["container\x00Dockerfile"] != nil && d.files[".dockerignore"] == "" {
		d.issue("warning", "ignore-missing", ".", "Exclude secrets, dependencies and generated files from the build context.")
	}
	if !d.has("start") && !d.has("entrypoint") && !d.has("service") && !d.workspace {
		d.issue("unknown", "start", ".", "Confirm a production entrypoint or static hosting strategy.")
	}
	if !member && !d.has("health check") {
		d.issue("warning", "health-missing", ".", "Configure readiness checks for long-running services.")
	}
	if d.has("storage") && !d.has("volume") {
		d.issue("warning", "persistence", ".", "Confirm durable paths and plan persistent mounts and backups.")
	}
	if d.has("external service") {
		d.issue("unknown", "service-ownership", ".", "Decide which dependencies run in Compose and which are external.")
	}
	if d.has("migration tooling") && !d.has("migration") {
		d.issue("unknown", "migration-plan", ".", "Check schema changes, migration commands and backup requirements.")
	}
	for _, key := range slices.Sorted(maps.Keys(d.env)) {
		v := d.env[key]
		if v.scopeCount > 1 {
			d.fact("multiple definitions", key, v.origin)
		}
		if v.generated || v.provided {
			continue
		}
		if d.parent != nil && d.parent.env[key] != nil && d.parent.env[key].provided {
			d.fact("workspace key", key, v.origin)
			if !v.required {
				continue
			}
		}
		if v.required {
			d.issue("blocker", "env-required", v.origin, "Supply "+key+" securely or confirm it is already provisioned remotely.")
		} else if !v.defaulted && (v.referenced || v.example) {
			d.issue("warning", "env-unresolved", v.origin, "Check "+key+" for a default or an external provider.")
		}
	}
}
