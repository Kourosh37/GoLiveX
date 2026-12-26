package analyze

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

type variable struct {
	scopeCount                                                    int
	referenced, required, provided, example, generated, defaulted bool
	origin                                                        string
}

var keyName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func (d *detector) variable(key, file string) *variable {
	info := d.env[key]
	if info == nil {
		if len(d.env) >= 4096 {
			d.partial = true
			return &variable{}
		}
		info = &variable{origin: file}
		d.env[key] = info
	}
	return info
}

// Match function calls before dot access so ENV.fetch and Deno.env.get
// are interpreted as lookups, not keys called "fetch" or "get".
var envRef = regexp.MustCompile(`(?:` +
	`\b(?:os\.getenv|os\.environ\.get|environ\.get|env::var|System\.getenv|System\.get_env|System\.fetch_env!|System\.getProperty|Deno\.env\.get|Environment\.GetEnvironmentVariable|ENV\.fetch|getenv|env|config|configService\.get(?:OrThrow)?(?:<[a-zA-Z]+>)?)\s*\(\s*["']|` +
	`\b(?:process\.env|import\.meta\.env|Bun\.env|env)\??\.|` +
	`(?:\b(?:process\.env|import\.meta\.env|Bun\.env|os\.environ|ENV|env|System\.env)|\$_ENV|\$_SERVER)\s*\[\s*["']|\$\{)([A-Za-z_][A-Za-z0-9_]{0,127})\b`)
var destructure = regexp.MustCompile(`\b(?:const|let|var)\s*\{([^{}]{1,512})\}\s*=\s*(?:process|import\.meta|Bun)\.env\b`)
var assignment = regexp.MustCompile(`os\.environ\s*\[\s*["'][a-zA-Z0-9_]+["']\s*\]\s*=[^=]`)
var defaultRef = regexp.MustCompile(`^(?:["']?(?:\]|\))?\s*(?:\|\||\?\?|\bor\b)|:-|:?-|["']\s*,)`)
var hardRef = regexp.MustCompile(`(?:os\.environ\s*\[|ENV\s*\[|ENV\.fetch|System\.fetch_env!|getOrThrow)`)
var envTemplate = regexp.MustCompile(`(?i)(?:^|[.\-_])(example|sample|template|dist|defaults)(?:[.\-_]|$)`)

func (d *detector) references(rel, body string) {
	if !strings.ContainsAny(body, "eE$") {
		return
	}
	for _, line := range strings.Split(body, "\n") {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "//") || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "*") {
			continue
		}
		if !strings.Contains(s, "env") && !strings.Contains(s, "ENV") && !strings.Contains(s, "$_SERVER") && !strings.Contains(s, "Environment") && !strings.Contains(s, "config") && !strings.Contains(s, "System.") && !strings.Contains(s, "${") {
			continue
		}
		if assignment.MatchString(s) {
			continue
		}
		for _, m := range destructure.FindAllStringSubmatch(s, 8) {
			for _, part := range strings.Split(m[1], ",") {
				key, _, _ := strings.Cut(part, ":")
				key, _, _ = strings.Cut(key, "=")
				key = strings.TrimSpace(key)
				if keyName.MatchString(key) {
					d.publicKey(key, rel)
					d.variable(key, rel).referenced = true
					d.fact("reference", key, rel)
				}
			}
		}
		for _, pos := range envRef.FindAllStringSubmatchIndex(s, 64) {
			key := s[pos[2]:pos[3]]
			lookup := s[pos[0]:pos[1]]
			tail := s[pos[1]:]
			if strings.HasPrefix(lookup, "${") && (!strings.HasSuffix(rel, ".yaml") && !strings.HasSuffix(rel, ".yml") && !strings.HasSuffix(rel, ".properties") && !strings.HasSuffix(rel, ".sh") && !dockerfile(path.Base(rel))) {
				continue
			}
			if (strings.HasPrefix(lookup, "env.") || strings.HasPrefix(lookup, "config(")) && strings.ToUpper(key) != key {
				continue
			}
			d.publicKey(key, rel)
			v := d.variable(key, rel)
			v.referenced = true
			fallback := defaultRef.MatchString(tail)
			if fallback {
				v.defaulted = true
				d.fact("possible default", key, rel)
			}
			if hardRef.MatchString(lookup) && !fallback || strings.HasPrefix(tail, ":?") || strings.HasPrefix(tail, "?}") {
				v.required = true
				d.fact("required reference", key, rel)
				v.origin = rel
			}
			d.fact("reference", key, rel)
		}
	}
}

var sensitiveKey = regexp.MustCompile(`(?i)(?:SECRET|TOKEN|PASSWORD|PRIVATE_KEY)`)
var loopback = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.-])(?:localhost|127\.0\.0\.1|\[?::1\]?)(?:$|[^a-z0-9_.-])`)
var schemes = regexp.MustCompile(`(?i)\b(postgres(?:ql)?|mysql|mariadb|mongodb|redis|rediss|amqp|amqps|sqlite|nats|kafka|s3)(?:\+[a-z0-9_-]+)?://`)

func (d *detector) connections(rel, body string) {
	for _, m := range schemes.FindAllStringSubmatch(body, 32) {
		t := strings.ToLower(m[1])
		if t == "rediss" || t == "amqps" {
			t = strings.TrimSuffix(t, "s")
		}
		if t == "s3" {
			d.fact("external service", "S3", rel)
		} else if label := services[t]; label != "" {
			d.fact("external service", label, rel)
		}
	}
}
func (d *detector) environment(rel, body string) {
	sample := envTemplate.MatchString(path.Base(rel))
	label := "local"
	if sample {
		label = "example"
	}
	d.fact("environment file", label, rel)
	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		key = strings.TrimSpace(key)
		if !ok || !keyName.MatchString(key) {
			d.issue("warning", "env-syntax", rel, "Review unsupported environment assignments.")
			continue
		}
		if seen[key] {
			d.issue("warning", "env-duplicate", rel, "Resolve duplicate definitions of "+key+".")
		}
		seen[key] = true
		v := d.variable(key, rel)
		d.fact("environment key", key, rel)
		d.publicKey(key, rel)
		if sample {
			v.example = true
			continue
		}
		v.scopeCount++
		value = strings.TrimSpace(value)
		if before, _, ok := strings.Cut(value, " #"); ok && !strings.HasPrefix(value, "'") && !strings.HasPrefix(value, "\"") {
			value = strings.TrimSpace(before)
		}
		value = strings.Trim(value, "'\"")
		if value != "" && !strings.HasPrefix(value, "#") {
			v.provided = true
		}
		if loopback.MatchString(value) {
			d.issue("warning", "loopback-env", rel, "Review "+key+" for container networking. Confirm the intended host.")
		}
		if (key == "DEBUG" || key == "APP_DEBUG" || key == "FLASK_DEBUG") && (strings.EqualFold(value, "true") || value == "1") || (key == "NODE_ENV" || key == "APP_ENV" || key == "RAILS_ENV") && (value == "development" || value == "local") {
			d.issue("warning", "development-mode", rel, "Review "+key+" for production.")
		}
		if strings.HasSuffix(key, "_URL") || strings.HasSuffix(key, "_DSN") || strings.HasSuffix(key, "_URI") {
			d.connections(rel, value)
		}
	}
}

var portPattern = regexp.MustCompile(`(?i)(?:\b(?:listen|port|server\.port|ListenAndServe|Run|bind|expose|hostPort|containerPort|--port)\b["']?\s*(?:[:=(]|\s)\s*["']?(?:(?:0\.0\.0\.0|localhost|127\.0\.0\.1)?:)?|\bPORT\b.{0,12}?(?:\|\||\?\?|,|:-)\s*["']?)([0-9]{2,5})\b`)
var healthPath = regexp.MustCompile(`(?i)(?:["' /]|^)(/(?:[a-zA-Z0-9_-]+/){0,3}(?:health|healthz|healthcheck|ready|readyz|readiness|livez|liveness|status|ping))\b`)
var listenLocal = regexp.MustCompile(`(?i)(?:listen|bind|host|run\(|server\.address|--host)[^\n]{0,100}(?:127\.0\.0\.1|localhost|::1)`)
var dataPath = regexp.MustCompile(`(?i)["']((?:\./|/)?(?:[\w-]+/){0,3}(?:uploads|media|storage|data)(?:/[\w.-]+){0,2}/?)["']`)

func (d *detector) network(file, text string) {
	if strings.Contains(text, "0.0.0.0") {
		d.fact("binding", "all IPv4 interfaces", file)
	}
	if listenLocal.MatchString(text) {
		d.fact("binding", "loopback", file)
		d.issue("warning", "loopback-bind", file, "Check whether the server listens only on loopback. Bind to the container interface when needed.")
	}
	for _, m := range portPattern.FindAllStringSubmatch(text, 20) {
		d.port(m[1], file)
	}
	for _, m := range healthPath.FindAllStringSubmatch(text, 12) {
		d.fact("health endpoint", m[1], file)
	}
}
func (d *detector) port(value, file string) {
	if n, e := strconv.Atoi(value); e == nil && n > 0 && n <= 65535 {
		d.fact("port", strconv.Itoa(n), file)
	}
}

var fastAPIApp = regexp.MustCompile(`(?m)^app\s*=\s*FastAPI\(`)
var imports = regexp.MustCompile(`(?m)^\s*(?:from\s+|import\s+(?:[\w{}, *]+\s+from\s+)?|use\s+|(?:const|let|var)\s+\w+\s*=\s*require\(|require\s*\(?|gem\s+)["']?([a-zA-Z0-9_@/-]+)`)
var prismaProvider = regexp.MustCompile(`provider\s*=\s*["'](postgresql|mysql|mongodb|sqlite|cockroachdb|sqlserver)["']`)

func (d *detector) source(file, body string) {
	d.webSource(file, body)
	for _, m := range imports.FindAllStringSubmatch(body, 128) {
		d.dependency(m[1], file)
	}
	switch path.Ext(file) {
	case ".py":
		if strings.Contains(body, "FastAPI(") {
			d.fact("framework", "FastAPI", file)
			if fastAPIApp.MatchString(body) && path.Dir(file) == "." && simpleModule.MatchString(path.Base(file)) {
				d.fact("start", "uvicorn "+strings.TrimSuffix(file, ".py")+":app", file)
			}
		}
		if strings.Contains(body, "Flask(") {
			d.fact("framework", "Flask", file)
		}
		if strings.Contains(body, "DEBUG = True") {
			d.issue("warning", "development-mode", file, "Check Python debug settings before deployment.")
		}
	case ".rs":
		if strings.Contains(body, "fn main(") {
			d.fact("build", "cargo build --release", file)
		}
	case ".cs":
		if strings.Contains(body, "WebApplication.CreateBuilder") {
			d.fact("framework", "ASP.NET Core", file)
			d.fact("build", "dotnet publish -c Release", file)
		}
	case ".java", ".kt":
		if strings.Contains(body, "@SpringBootApplication") {
			d.fact("framework", "Spring Boot", file)
		}
	}
	for _, m := range dataPath.FindAllStringSubmatch(body, 12) {
		if strings.Contains(m[1], "/") || m[1] == "uploads" || m[1] == "media" {
			d.fact("storage", m[1], file)
		}
	}
	d.connections(file, body)
}

var simpleModule = regexp.MustCompile(`^[A-Za-z_][a-zA-Z_0-9]*\.py$`)
var simpleDir = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)
