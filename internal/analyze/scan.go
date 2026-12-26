// Package analyze inspects a checkout without starting tools or executing project code.
package analyze

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Report struct {
	Version    int       `json:"version"`
	Projects   []Project `json:"projects"`
	Files      int       `json:"files_read"`
	Skipped    int       `json:"skipped"`
	Incomplete bool      `json:"incomplete"`
}
type Project struct {
	Root   string  `json:"root"`
	Facts  []Fact  `json:"facts"`
	Issues []Issue `json:"issues"`
}
type Fact struct {
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	Confidence string   `json:"confidence"`
	Evidence   []string `json:"evidence"`
}
type Issue struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	File     string `json:"file"`
	Advice   string `json:"advice"`
}

type detector struct {
	nodeMajor int
	nodeFile  string
	hasEnv    bool
	Project
	files            map[string]string
	facts            map[string]*Fact
	issues           map[Issue]bool
	env              map[string]*variable
	locks            map[string]string
	compose          string
	workspace        bool
	parent           *detector
	manager          string
	includes         map[string]bool
	requiredServices map[string]bool
	builds           map[string]bool
	partial          bool
}

func (d *detector) fact(kind, name, file string) {
	key := kind + "\x00" + name
	f := d.facts[key]
	if f == nil {
		if len(d.facts) >= 8192 {
			d.partial = true
			return
		}
		confidence := "inferred"
		switch kind {
		case "manifest", "lockfile", "environment file", "environment key", "reference", "runtime", "configuration", "script", "service", "language", "dependency":
			confidence = "observed"
		}
		f = &Fact{Kind: kind, Name: name, Confidence: confidence}
		d.facts[key] = f
	}
	if len(f.Evidence) < 6 && !slices.Contains(f.Evidence, file) {
		f.Evidence = append(f.Evidence, file)
	}
}
func (d *detector) has(kind string) bool {
	for _, f := range d.facts {
		if f.Kind == kind {
			return true
		}
	}
	return false
}
func (d *detector) issue(level, code, file, advice string) {
	if len(d.Issues) >= 4096 {
		d.partial = true
		return
	}
	v := Issue{level, code, file, advice}
	if !d.issues[v] {
		d.Issues = append(d.Issues, v)
		d.issues[v] = true
	}
}

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Fields(s) {
		m[v] = true
	}
	return m
}

var ignored = words(".git .github .hg .svn .aws .ssh .gnupg .kube .idea .vscode .terraform .cache .yarn .pnpm-store node_modules bower_components vendor .venv venv __pycache__ .pytest_cache .tox .mypy_cache .gradle .dart_tool .next .nuxt .output .svelte-kit .angular .turbo .vercel .serverless dist build coverage target obj out generated storybook-static test-results reports cache .parcel-cache _build deps")
var entryNames = words("server.js server.ts app.js app.py main.py index.php server.rb")
var extra = words("Dockerfile Containerfile compose.yaml compose.yml docker-compose.yml docker-compose.yaml index.html Procfile Makefile manage.py artisan config.ru")

func dockerfile(n string) bool {
	return n == "Dockerfile" || n == "Containerfile" || strings.HasPrefix(n, "Dockerfile.") || strings.HasSuffix(n, ".Dockerfile")
}
func composeFile(n string) bool {
	return (strings.HasPrefix(n, "compose.") || strings.HasPrefix(n, "docker-compose.")) && (strings.HasSuffix(n, ".yaml") || strings.HasSuffix(n, ".yml"))
}
func envFile(n string) bool {
	return n == ".env" || strings.HasPrefix(n, ".env.") || strings.HasSuffix(n, ".env")
}
func safeName(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

const (
	maxFile     = 1 << 20
	maxTotal    = 64 << 20
	maxEntries  = 100000
	maxProjects = 512
)

// Scan assigns each file to the nearest enclosing manifest, even in a workspace.
func Scan(ctx context.Context, dir string, recursive bool) (Report, error) {
	r := Report{Version: 1}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return r, errors.New("cannot open analysis directory")
	}
	defer root.Close()
	tree := root.FS()
	files := map[string]string{}
	roots := map[string]bool{}
	candidates := map[string]bool{}
	entries := 0
	e = fs.WalkDir(tree, ".", func(p string, f fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		entries++
		if entries > maxEntries {
			r.Incomplete = true
			return fs.SkipAll
		}
		if err != nil {
			r.Skipped++
			r.Incomplete = true
			return nil
		}
		n := f.Name()
		if !safeName(n) || len(p) > 2048 || strings.Count(p, "/") > 48 {
			r.Skipped++
			r.Incomplete = true
			if f.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if f.IsDir() {
			if ignored[n] {
				return fs.SkipDir
			}
			return nil
		}
		if !f.Type().IsRegular() {
			r.Skipped++
			return nil
		}
		folder := path.Dir(p)
		if manifest(n) != "" {
			roots[folder] = true
		}
		if extra[n] || dockerfile(n) || composeFile(n) || n == "glx-deploy.yaml" || recursive && entryNames[n] {
			candidates[folder] = true
		}
		files[p] = folder
		return nil
	})
	if e != nil {
		return r, e
	}
	if entries == 1 && r.Incomplete {
		return r, errors.New("cannot list analysis directory")
	}
	for _, folder := range slices.Sorted(maps.Keys(candidates)) {
		if recursive || folder == "." || owner(folder, roots) == "" {
			roots[folder] = true
		}
	}
	if !roots["."] {
		for p, dir := range files {
			if owner(dir, roots) == "" && (languages[path.Ext(p)] != "" || envFile(path.Base(p))) {
				roots["."] = true
				break
			}
		}
	}
	if len(roots) == 0 {
		roots["."] = true
	}
	if len(roots) > maxProjects {
		return r, errors.New("too many project roots, choose a smaller directory")
	}
	projects := map[string]*detector{}
	for folder := range roots {
		projects[folder] = &detector{
			Project: Project{Root: folder, Facts: []Fact{}, Issues: []Issue{}},
			files:   map[string]string{}, facts: map[string]*Fact{}, issues: map[Issue]bool{},
			env: map[string]*variable{}, locks: map[string]string{}, includes: map[string]bool{},
			requiredServices: map[string]bool{}, builds: map[string]bool{},
		}
	}
	for file, folder := range files {
		if d := projects[owner(folder, roots)]; d != nil {
			rel := file
			if d.Root != "." {
				rel = strings.TrimPrefix(file, d.Root+"/")
			}
			d.files[rel] = file
		}
	}
	budget := maxTotal
	for _, folder := range slices.Sorted(maps.Keys(projects)) {
		d := projects[folder]
		names := slices.Sorted(maps.Keys(d.files))
		d.discover(names)
		if folder != "." {
			for ancestor := projects[owner(path.Dir(folder), roots)]; ancestor != nil; {
				if ancestor.workspace {
					d.parent = ancestor
					break
				}
				if ancestor.Root == "." {
					break
				}
				ancestor = projects[owner(path.Dir(ancestor.Root), roots)]
			}
		}
		if _, ok := d.files["glx-deploy.yaml"]; ok {
			names = append([]string{"glx-deploy.yaml"}, slices.DeleteFunc(names, func(n string) bool { return n == "glx-deploy.yaml" })...)
		}
		seen := map[string]bool{}
		load := func(rel string, source bool) {
			seen[rel] = true
			data, ok := read(tree, d.files[rel], &budget)
			if !ok {
				r.Skipped++
				r.Incomplete = true
				return
			}
			r.Files++
			d.inspect(rel, data, source)
		}
		// Read metadata before sources so large trees cannot hide root configuration.
		for _, source := range []bool{false, true} {
			for _, rel := range names {
				if err := ctx.Err(); err != nil {
					return r, err
				}
				n := path.Base(rel)
				isSource := languages[path.Ext(n)] != "" && !metadata(n)
				if rel == d.compose {
					isSource = false
				}
				if isSource != source || !isSource && !metadata(n) && rel != d.compose {
					continue
				}
				if strings.HasSuffix(n, ".min.js") || strings.HasSuffix(n, ".min.css") {
					continue
				}
				load(rel, isSource)
			}
		}
		for depth := 0; depth < 8; depth++ {
			more := false
			for _, rel := range slices.Sorted(maps.Keys(d.includes)) {
				if seen[rel] {
					continue
				}
				if ctx.Err() != nil {
					return r, ctx.Err()
				}
				load(rel, false)
				more = true
			}
			if !more {
				break
			}
		}
		for rel := range d.includes {
			if !seen[rel] {
				d.partial = true
			}
		}
		d.finish()
		r.Incomplete = r.Incomplete || d.partial
		for _, key := range slices.Sorted(maps.Keys(d.facts)) {
			d.Facts = append(d.Facts, *d.facts[key])
		}
		slices.SortFunc(d.Issues, func(a, b Issue) int {
			return strings.Compare(a.Severity+"\x00"+a.Code+"\x00"+a.File+"\x00"+a.Advice, b.Severity+"\x00"+b.Code+"\x00"+b.File+"\x00"+b.Advice)
		})
		r.Projects = append(r.Projects, d.Project)
	}
	return r, ctx.Err()
}

func owner(dir string, roots map[string]bool) string {
	for {
		if roots[dir] {
			return dir
		}
		if dir == "." {
			return ""
		}
		dir = path.Dir(dir)
	}
}
func read(tree fs.FS, p string, budget *int) (string, bool) {
	if *budget <= 0 {
		return "", false
	}
	f, e := tree.Open(p)
	if e != nil {
		return "", false
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > int64(min(maxFile, *budget)) {
		return "", false
	}
	b, e := io.ReadAll(io.LimitReader(f, int64(min(maxFile, *budget)+1)))
	*budget -= len(b)
	if e != nil || len(b) > maxFile || *budget < 0 || !utf8.Valid(b) || slices.Contains(b, 0) {
		return "", false
	}
	return string(b), true
}
