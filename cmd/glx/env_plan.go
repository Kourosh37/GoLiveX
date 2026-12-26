package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Kourosh37/GoLiveX/internal/analyze"
)

const reviewed = ".env.golivex"

var envFilename = regexp.MustCompile(`^\.env(\.[A-Za-z0-9_-]+)*$`)

func candidateEnv(name string) bool {
	return envFilename.MatchString(name) && !strings.HasPrefix(name, ".env.glx-") && !slices.Contains([]string{"example", "sample", "template", "dist"}, strings.TrimPrefix(filepath.Ext(name), "."))
}

func selectEnv(dir, name string, allowEmpty bool) (string, error) {
	if name != "" {
		if !candidateEnv(name) {
			return "", errors.New("choose a project-root .env or .env.NAME file, excluding templates")
		}
		return name, nil
	}
	entries, e := os.ReadDir(dir)
	if e != nil {
		return "", e
	}
	var choices []string
	for _, f := range entries {
		if candidateEnv(f.Name()) {
			choices = append(choices, f.Name())
		}
	}
	if len(choices) == 0 && allowEmpty {
		return "", nil
	}
	if len(choices) != 1 {
		return "", fmt.Errorf("select one environment file explicitly (found %d: %s)", len(choices), strings.Join(choices, ", "))
	}
	return choices[0], nil
}

type assignments map[string]string

func present(v string) bool { return v != "" && v != "''" && v != `""` }

// Preserve quoting for Compose. Reject expressions whose meaning can change on another host.
func parseAssignments(text string, importing bool) (assignments, error) {
	if !utf8.ValidString(text) || strings.ContainsAny(strings.ReplaceAll(text, "\r\n", "\n"), "\x00\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029") {
		return nil, errors.New("invalid environment file encoding or line break")
	}
	result := assignments{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		_, dup := result[k]
		if !ok || dup || !envName.MatchString(k) {
			return nil, fmt.Errorf("invalid or duplicate assignment on line %d", i+1)
		}
		if strings.HasPrefix(strings.TrimSpace(v), "#") && strings.HasPrefix(v, " ") {
			v = ""
		}
		v = strings.TrimSpace(v)
		if importing && (strings.HasPrefix(k, "COMPOSE_") || strings.HasPrefix(k, "DOCKER_") || strings.HasPrefix(k, "BUILDX_") || strings.HasPrefix(k, "BUILDKIT_")) {
			return nil, fmt.Errorf("remove tool control variable %s before import", k)
		}
		if len(v) > 0 && (v[0] == '\'' || v[0] == '"') {
			end := 1
			for ; end < len(v) && v[end] != v[0]; end++ {
				if v[end] == '\\' {
					end++
				}
			}
			if end >= len(v) {
				return nil, fmt.Errorf("unterminated quote for %s", k)
			}
			if tail := strings.TrimSpace(v[end+1:]); tail != "" && !strings.HasPrefix(tail, "#") {
				return nil, fmt.Errorf("unexpected text after %s", k)
			}
			v = v[:end+1]
		} else if j := strings.Index(v, " #"); j >= 0 {
			v = strings.TrimSpace(v[:j])
		}
		if importing && strings.Contains(v, "$") && !strings.HasPrefix(v, "'") {
			return nil, fmt.Errorf("use single quotes for literal dollar signs in %s", k)
		}
		result[k] = v
	}
	return result, nil
}

func readAssignments(dir, name string) (assignments, error) {
	if name == "" {
		return assignments{}, nil
	}
	text, e := privateEnv(filepath.Join(dir, name))
	if e != nil {
		return nil, e
	}
	return parseAssignments(text, true)
}

func buildInputs(r analyze.Report, src assignments) map[string]string {
	kinds := map[string]string{}
	for k := range src {
		if analyze.PublicBuildKey(k) {
			kinds[k] = "public build"
		}
	}
	for _, p := range r.Projects {
		for _, f := range p.Facts {
			switch f.Kind {
			case "public build key":
				kinds[f.Name] = "public build"
			case "build argument", "build secret":
				if kinds[f.Name] == "" {
					kinds[f.Name] = "private build"
				}
			}
		}
	}
	return kinds
}

func runtimeValues(src assignments, kinds map[string]string, d deployment) (assignments, error) {
	values := assignments{}
	for _, k := range append(slices.Clone(d.Required), d.Generate...) {
		if kinds[k] != "" || analyze.PublicBuildKey(k) {
			return nil, fmt.Errorf("%s is both a build input and a declared runtime key; separate these inputs", k)
		}
	}
	for k := range src {
		if kinds[k] == "" && present(src[k]) {
			values[k] = src[k]
		}
	}
	return values, nil
}

func productionValue(k, v string, d deployment, p production) (string, string) {
	raw := v
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') {
		raw = v[1 : len(v)-1]
	}
	replace := func(s, why string) (string, string) {
		if raw != v {
			s = v[:1] + s + v[:1]
		}
		return s, why
	}
	switch k {
	case "DEBUG", "APP_DEBUG", "DJANGO_DEBUG", "FLASK_DEBUG":
		if slices.Contains([]string{"true", "1", "yes", "on"}, strings.ToLower(raw)) {
			return replace("false", "disable debug output")
		}
	case "NODE_ENV", "APP_ENV", "RAILS_ENV", "RACK_ENV":
		if slices.Contains([]string{"development", "dev", "local"}, raw) {
			return replace("production", "use production mode")
		}
	}
	u, e := url.Parse(raw)
	if e != nil {
		return v, ""
	}
	host := u.Hostname()
	if host == "" {
		host = raw
	}
	if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return v, ""
	}
	if slices.Contains([]string{"APP_URL", "BASE_URL", "SITE_URL", "APP_ORIGIN", "ORIGIN"}, k) && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && len(d.Routes) == 1 && d.Routes[0].Path == "/" {
		u.Scheme = "https"
		u.Host = d.Routes[0].Domain
		return replace(u.String(), "use configured HTTPS route "+u.Host)
	}
	var image string
	switch k {
	case "PGHOST", "POSTGRES_HOST":
		image = "postgres"
	case "REDIS_HOST":
		image = "redis"
	case "MYSQL_HOST":
		image = "mysql"
	case "DATABASE_URL", "DB_URL", "REDIS_URL":
		switch u.Scheme {
		case "postgres", "postgresql":
			image = "postgres"
		case "redis":
			image = "redis"
		case "mysql":
			image = "mysql"
		}
	}
	if u.Host != "" && !strings.HasSuffix(k, "_URL") {
		return v, "loopback address needs manual review"
	}
	var matches []string
	for name, s := range p.Services {
		repo, _, _ := strings.Cut(s.Image, ":")
		if image != "" && (repo == image || repo == "docker.io/library/"+image) {
			matches = append(matches, name)
		}
	}
	if len(matches) != 1 {
		return v, "loopback address needs manual review"
	}
	next := matches[0]
	if u.Host != "" {
		port := u.Port()
		u.Host = next
		if port != "" {
			u.Host = net.JoinHostPort(next, port)
		}
		next = u.String()
	}
	return replace(next, "use Compose service "+matches[0]+" instead of loopback")
}

type envChange struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
}

func (c envChange) String() string {
	line := c.Action + " " + c.Key
	if c.Reason != "" {
		line += " · " + c.Reason
	}
	return line
}

type envPlan struct {
	changes []envChange
	patch   assignments
	missing []string
}

type planOptions struct{ fix, replace, generate bool }

func planEnvironment(src, old assignments, d deployment, p production, opts planOptions) envPlan {
	plan := envPlan{patch: assignments{}}
	keys := maps.Clone(src)
	for _, k := range d.Generate {
		if !present(keys[k]) && !present(old[k]) {
			keys[k] = ""
		}
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		v := keys[k]
		action, why := "add", ""
		if !present(v) {
			if !slices.Contains(d.Generate, k) {
				continue
			}
			if !opts.generate {
				plan.changes = append(plan.changes, envChange{k, "generate on server", "declared missing secret"})
				continue
			}
			action = "generate"
			v = rand.Text() + rand.Text()
		} else {
			next, reason := productionValue(k, v, d, p)
			why = reason
			if opts.fix {
				v = next
			}
			if present(old[k]) {
				switch {
				case v == old[k]:
					action = "unchanged"
				case opts.replace:
					action = "replace"
				default:
					action = "keep existing"
				}
			}
			if why != "" {
				if next == keys[k] {
					why = "review: " + why
				} else if !opts.fix || action == "keep existing" || action == "unchanged" {
					why = "suggestion only: " + why
				} else {
					why = "fix: " + why
				}
			}
		}
		if action != "unchanged" && action != "keep existing" {
			plan.patch[k] = v
		}
		plan.changes = append(plan.changes, envChange{k, action, why})
	}
	for _, k := range d.Required {
		if !present(old[k]) && !present(plan.patch[k]) {
			plan.missing = append(plan.missing, k)
		}
	}
	return plan
}

func (p envPlan) apply(original string) string {
	lines := strings.Split(original, "\n")
	rest := maps.Clone(p.patch)
	for i, line := range lines {
		k, _, _ := strings.Cut(strings.TrimSpace(line), "=")
		if val, ok := rest[k]; ok {
			lines[i] = k + "=" + val
			delete(rest, k)
		}
	}
	var result strings.Builder
	result.WriteString(strings.Join(lines, "\n"))
	for _, k := range slices.Sorted(maps.Keys(rest)) {
		if result.Len() > 0 && !strings.HasSuffix(result.String(), "\n") {
			result.WriteByte(10)
		}
		result.WriteString(k + "=" + rest[k] + "\n")
	}
	return result.String()
}

func deployEnvironment(ctx context.Context, j *job, s connection, o deployOptions) error {
	name, e := selectEnv(j.dir, o.envFile, false)
	if e != nil {
		return e
	}
	src, e := readAssignments(j.dir, name)
	if e != nil {
		return e
	}
	report, e := analyze.Scan(ctx, j.dir, false)
	if e != nil {
		return e
	}
	kinds := buildInputs(report, src)
	values, e := runtimeValues(src, kinds, j.spec)
	if e != nil {
		return e
	}
	current, e := s.call(ctx, "pull", j.req, nil)
	if e != nil {
		return e
	}
	old, e := parseAssignments(current.Env, false)
	if e != nil {
		return e
	}
	plan := planEnvironment(values, old, j.spec, j.stack, planOptions{replace: o.replaceEnv})
	for _, key := range slices.Sorted(maps.Keys(src)) {
		if kinds[key] != "" {
			fmt.Fprintln(os.Stderr, "  skip", key, kinds[key])
		}
	}
	for _, c := range plan.changes {
		fmt.Fprintln(os.Stderr, "  env", c)
	}
	if len(plan.missing) > 0 {
		return fmt.Errorf("missing runtime keys: %s", strings.Join(plan.missing, ", "))
	}
	j.req.EnvStamp = &current.EnvStamp
	j.req.EnvKeys = slices.Sorted(maps.Keys(plan.patch))
	j.req.ReplaceEnv = o.replaceEnv
	j.patch = plan.patch
	return nil
}
