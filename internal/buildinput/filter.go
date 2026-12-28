// Package buildinput keeps generated Docker contexts and local snapshots in sync.
package buildinput

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// These rules are also used before the Docker client sees the context.
// Keep Dockerfile and deployment metadata in the snapshot for GoLiveX.
const common = `**/.git
**/.glx-write-*
**/.golivex
**/*.glx
**/database.dump
**/database.dump.*
**/.env*
**/*.env
**/.npmrc
**/.netrc
**/.ssh
**/.docker
**/.aws
**/.kube
**/.gnupg
**/*.pem
**/*.key
**/*.p12
**/*.pfx
**/certs
**/certificates
**/id_rsa
**/id_ed25519
**/credentials.json
**/secrets
**/node_modules
**/.venv
**/venv
**/__pycache__
**/.next
**/.nuxt
**/.output
**/target
**/dist
**/coverage
**/*.log
**/*.sqlite*
**/*.db
**/data
**/uploads
**/backups
**/.hg
**/.svn
**/.idea
**/.vscode
**/.DS_Store
**/.cache
**/.terraform
**/.history
**/.nyc_output
**/.turbo
**/.parcel-cache
**/.pnpm-store
**/.npm
**/.yarn/unplugged
**/.yarn/install-state.gz
**/.svelte-kit
**/.angular/cache
**/.vite
**/.astro
**/.pytest_cache
**/.mypy_cache
**/.ruff_cache
**/.tox
**/.nox
**/*.pyc
**/*.pyo
**/.coverage
**/htmlcov
**/.gradle
**/.vs
**/TestResults
**/playwright-report
**/test-results
`

const metadata = `Dockerfile
compose*.y*ml
docker-compose*.y*ml
glx-*.yaml
golivex.yaml
`

const phpRules = "**/auth.json **/.phpunit.cache **/.phpunit.result.cache"

var extra = map[string]string{
	"node":     "build **/.vercel **/.netlify **/storybook-static **/*.tsbuildinfo",
	"deno":     "**/.deno",
	"java":     "build",
	"dotnet":   "**/bin **/obj",
	"rust":     "**/.cargo/registry **/.cargo/git",
	"ruby":     "vendor/bundle .bundle/config tmp/cache",
	"python":   "build **/*.egg-info",
	"php":      phpRules,
	"composer": phpRules + " vendor",
	"go":       "**/*.test",
	"static":   "",
}

func Ignore(runtime string, composer bool) string {
	if runtime == "php" && composer {
		runtime = "composer"
	}
	var b strings.Builder
	b.WriteString("# GoLiveX " + runtime + "\n" + common)
	for _, rule := range strings.Fields(extra[runtime]) {
		b.WriteString(rule + "\n")
	}
	return b.String() + metadata
}

// Recognize only exact generated files. Handwritten negations, per-Dockerfile
// overrides and custom build inputs must remain under Docker's control.
func Generated(dir string) string {
	file := filepath.Join(dir, ".dockerignore")
	st, e := os.Lstat(file)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 8192 {
		return ""
	}
	if _, e = os.Lstat(filepath.Join(dir, "Dockerfile.dockerignore")); !os.IsNotExist(e) {
		return ""
	}
	data, e := os.ReadFile(file)
	if e != nil {
		return ""
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

func Filter(ignore string) func(string) bool {
	header, _, _ := strings.Cut(ignore, "\n")
	runtime := strings.TrimPrefix(header, "# GoLiveX ")
	if _, ok := extra[runtime]; !ok || ignore != Ignore(runtime, false) {
		return func(string) bool { return false }
	}
	names := map[string]bool{}
	roots := map[string]bool{}
	var patterns []string
	for _, rule := range strings.Fields(strings.TrimSuffix(strings.TrimPrefix(ignore, header+"\n"), metadata)) {
		if name, ok := strings.CutPrefix(rule, "**/"); ok {
			if strings.ContainsAny(name, "*/") {
				patterns = append(patterns, name)
			} else {
				names[name] = true
			}
		} else {
			roots[rule] = true
		}
	}
	return func(rel string) bool {
		rel = filepath.ToSlash(rel)
		for parent := rel; parent != "." && parent != "/"; parent = path.Dir(parent) {
			if roots[parent] || names[path.Base(parent)] {
				return true
			}
			for _, pattern := range patterns {
				if strings.Contains(pattern, "/") {
					if parent == pattern || strings.HasSuffix(parent, "/"+pattern) {
						return true
					}
				} else if ok, _ := path.Match(pattern, path.Base(parent)); ok {
					return true
				}
			}
		}
		return false
	}
}
