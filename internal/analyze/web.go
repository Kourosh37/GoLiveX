package analyze

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// These are signals for review, not instructions to execute.
var (
	runtimePin     = regexp.MustCompile(`^v?([0-9]{1,3})(?:\.[0-9x*]+){0,2}$`)
	baseRuntime    = regexp.MustCompile(`(?i)^(node|python|golang|ruby|php|rust|openjdk|eclipse-temurin|denoland/deno|oven/bun):v?([0-9]+(?:\.[0-9]+){0,2})(?:-|$|@)`)
	frameworkRoute = regexp.MustCompile(`(?i)(?:@(?:Get|Controller|GetMapping|Route|HttpGet)|\.(?:get|route)|\bpath)\s*\(\s*["'](healthz?|readyz?|livez|readiness|healthcheck)["']`)
	middleware     = regexp.MustCompile(`(?i)\b(?:app|server|router|fastify|api)\.(?:listen|use|get|post|put|delete|patch|route)\s*\(`)
	publicPrefix   = regexp.MustCompile(`^(?:NEXT_PUBLIC_|VITE_|REACT_APP_|NUXT_PUBLIC_|PUBLIC_|EXPO_PUBLIC_)`)
)

func (d *detector) baseImage(file, image string) {
	m := baseRuntime.FindStringSubmatch(image)
	if m == nil {
		return
	}
	label := map[string]string{"node": "Node.js", "python": "Python", "golang": "Go", "ruby": "Ruby", "php": "PHP", "rust": "Rust", "openjdk": "Java", "eclipse-temurin": "Java", "denoland/deno": "Deno", "oven/bun": "Bun"}[strings.ToLower(m[1])]
	d.fact("container runtime", label+" "+m[2], file)
	if label == "Node.js" {
		d.nodePin(m[2], file)
	}
}
func (d *detector) nodePin(version, file string) {
	m := runtimePin.FindStringSubmatch(strings.TrimSpace(version))
	if m == nil {
		return
	}
	major, _ := strconv.Atoi(m[1])
	if d.nodeMajor != 0 && major != d.nodeMajor {
		d.issue("warning", "runtime-conflict", file, "Compare Node.js major versions with "+d.nodeFile+" before building.")
	}
	if d.nodeMajor == 0 {
		d.nodeMajor = major
		d.nodeFile = file
	}
}
func (d *detector) webSource(file, body string) {
	for _, m := range frameworkRoute.FindAllStringSubmatch(body, 10) {
		d.fact("health endpoint", "/"+m[1], file)
	}
	switch path.Ext(file) {
	case ".tsx", ".ts", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		if middleware.MatchString(body) {
			d.fact("entrypoint", "HTTP handler", file)
		}
		if strings.Contains(body, "Bun.serve(") {
			d.fact("framework", "Bun HTTP", file)
		}
		if strings.Contains(body, "Deno.serve(") {
			d.fact("framework", "Deno HTTP", file)
		}
		if strings.Contains(body, "createServer(") {
			d.fact("entrypoint", "JavaScript server", file)
		}
		if strings.Contains(body, "@Cron(") || strings.Contains(body, "cron.schedule(") {
			d.fact("schedule", "scheduled task", file)
		}
		if strings.Contains(body, "@Processor(") || strings.Contains(body, "new Worker(") {
			d.fact("worker", "worker declaration", file)
		}
		if strings.Contains(body, "NestFactory.create(") {
			d.fact("framework", "NestJS", file)
		}
	case ".php":
		if path.Base(file) == "index.php" {
			d.fact("entrypoint", "PHP front controller", file)
		}
	case ".py":
		if strings.Contains(body, "@shared_task") || strings.Contains(body, "@app.task") {
			d.fact("worker", "Python task", file)
		}
	case ".java", ".kt":
		if strings.Contains(body, "@Scheduled(") {
			d.fact("schedule", "JVM scheduled task", file)
		}
	case ".rb":
		if strings.Contains(body, "ApplicationJob") {
			d.fact("worker", "Active Job", file)
		}
	case ".html", ".htm":
		if strings.Contains(body, "hx-get=") || strings.Contains(body, "hx-post=") {
			d.fact("framework", "HTMX", file)
		}
	}
}

// PublicBuildKey identifies conventional browser-visible variable names.
func PublicBuildKey(key string) bool { return publicPrefix.MatchString(key) }

func (d *detector) publicKey(key, rel string) {
	if PublicBuildKey(key) {
		d.fact("public build key", key, rel)
		if sensitiveKey.MatchString(key) {
			d.issue("warning", "public-secret", rel, "Confirm that "+key+" may be exposed to browsers.")
		}
	}
}
