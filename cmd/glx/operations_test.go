package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDatabaseSchema(t *testing.T) {
	dir := t.TempDir()
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("compose.yaml", "services:\n  db: {image: postgres:18}\n  cache: {image: redis:8}\n")
	spec := `version: 1
deploy: {compose: compose.yaml}
database:
  main:
    engine: postgres
    service: db
    url_env: DATABASE_URL
    backup:
      enabled: true
      schedule: "0 3 * * *"
      timezone: Asia/Tehran
      before: {deploy: true, migration: true, destructive_sql: true}
      retention: {daily: 7, weekly: 4, monthly: 12}
    anonymize: {users.email: email}
    seeds: {allow_production: false}
`
	put("glx-deploy.yaml", spec)
	d, _, err := parseDeploy(dir, "", map[string]bool{})
	if err != nil || len(d.Databases) != 2 || d.Databases["cache"].Engine != "redis" || !d.Databases["main"].Backup.Before.SQL {
		t.Fatal(d, err)
	}
	for _, change := range [][2]string{{"0 3", "0 24"}, {"service: db", "service: missing"}, {"Asia/Tehran", "../var"}, {"users.email", "users;email"}, {"engine: postgres", "engine: bogus"}} {
		put("glx-deploy.yaml", strings.Replace(spec, change[0], change[1], 1))
		if _, _, err = parseDeploy(dir, "", map[string]bool{}); err == nil {
			t.Fatal(change)
		}
	}
}
func TestDatabaseDocker(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" || runtime.GOOS != "linux" {
		t.Skip("requires local Docker with cached postgres, redis, python and GPG")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	os.Mkdir("images", 0700)
	put := func(name, content string) {
		if err := os.WriteFile(name, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put("golivex.yaml", `version: 1
name: fixture
server: {host: fixture.invalid, user: root, port: 22}
proxy: {type: none}
projects:
  api: {path: ., remote: /opt/fixture}
`)
	put("glx-deploy.yaml", `version: 1
deploy: {compose: docker-compose.yaml}
database:
  main:
    engine: postgres
    service: db
    environment: test
    seeds:
      datasets:
        demo:
          apply: database/seeds/demo.sql
          clear: database/clear.sql
          parameters: {app.actor: ACTOR}
    reset:
      script: database/reset.sql
      factory: database/factory.sql
      parameters: {app.actor: ACTOR}
      stop_services: [lite]
      clear_redis: [cache]
    anonymize: {users.email: email}
  lite:
    engine: sqlite
    service: lite
    path: /tmp/store.db
    environment: test
`)
	put(".env", "ACTOR=user@example.org\nGLX_BACKUP_PASSWORD=secret-fixture-passphrase\n")
	put("docker-compose.yaml", `services:
  db:
    image: postgres:18.6
    environment:
      POSTGRES_PASSWORD: testing
      POSTGRES_DB: fixture
  cache:
    image: redis:8.0.5
  lite:
    image: python:3.12-slim-bookworm
    command: [python3, -c, "import sqlite3,time,signal; signal.signal(signal.SIGTERM,lambda *_:exit()); sqlite3.connect('/tmp/store.db').execute('create table if not exists t(id int)');time.sleep(600)"]
`)
	project := fmt.Sprintf("glx%.10x", sha256.Sum256([]byte(dir)))
	compose := func(args ...string) *exec.Cmd {
		return exec.Command("docker", append([]string{"compose", "-p", project}, args...)...)
	}
	if b, e := compose("up", "--pull", "never", "-d").CombinedOutput(); e != nil {
		t.Fatal(e, string(b))
	}
	defer func() {
		if b, e := compose("down", "-v", "-t", "1").CombinedOutput(); e != nil {
			t.Error(string(b), e)
		}
	}()
	for i := 0; i < 40; i++ {
		if compose("exec", "-T", "db", "pg_isready", "-h", "127.0.0.1").Run() == nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	// Exercise the real framed helper without root or a remote host.
	put("ssh", `#!/usr/bin/env python3
import sys,os,re,traceback
length=int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1))
helper=sys.stdin.buffer.read(length)
exec(helper.decode().rsplit("\nserve()",1)[0])
trusted=lambda *a,**kw:None
orig=dispatch
def dispatch(r,s):
 r["Root"]=os.getcwd()
 os.environ["HOME"]=os.getcwd()
 try:return orig(r,s)
 except Exception:traceback.print_exc();raise
serve()
`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	run := func(input string, expect bool, args ...string) string {
		t.Helper()
		cmd := root(t.Context())
		b := &bytes.Buffer{}
		cmd.SetOut(b)
		cmd.SetIn(strings.NewReader(input))
		cmd.SetArgs(args)
		err := cmd.Execute()
		if expect != (err == nil) {
			t.Fatalf("%v: %s %v", args, b, err)
		}
		return b.String()
	}
	for _, args := range [][]string{{"service", "status", "api"}, {"logs", "api", "--tail", "1"}, {"monitor", "api"}} {
		run("", true, args...)
	}
	if out := run("", true, "db", "list"); strings.Count(out, "connected") != 3 {
		t.Fatal(out)
	}
	run("SQL api/fixture\n", true, "db", "sql", "api", "--database", "main", "--transaction", "--query", "CREATE TABLE users(email text); INSERT INTO users VALUES ('user@example.org')")
	if err := os.MkdirAll("database/seeds", 0700); err != nil {
		t.Fatal(err)
	}
	put("database/seeds/demo.sql", "BEGIN; DO $test$ BEGIN INSERT INTO users VALUES ('another@example.org'); END $test$; COMMIT;")
	put("database/clear.sql", "DELETE FROM users WHERE email='another@example.org'")
	put("database/reset.sql", "-- maintenance\nBEGIN; DELETE FROM users WHERE email<>current_setting('app.actor'); COMMIT;")
	put("database/factory.sql", "TRUNCATE users")
	run("SEED api/fixture demo\n", true, "db", "seed", "api", "demo", "--database", "main")
	run("SEED api/fixture demo\n", false, "db", "seed", "api", "demo", "--database", "main")
	maintenance := func(confirm string, ok bool, a ...string) string {
		t.Helper()
		return run(confirm+"\n", ok, append(append([]string{"db"}, a...), "--database", "main")...)
	}
	if !strings.Contains(maintenance("", true, "seed", "status", "api"), "demo · applied") {
		t.Fatal("missing seed")
	}
	put("database/clear.sql", "TRUNCATE users")
	maintenance("", false, "seed", "clear", "api", "demo", "--dry-run")
	put("database/clear.sql", "DELETE FROM users WHERE email='another@example.org'")
	maintenance("SQL api/fixture", true, "sql", "api", "--query", "ALTER TABLE users ADD CONSTRAINT block_demo CHECK (email <> 'another@example.org') NOT VALID")
	maintenance("SEED-REFRESH api/fixture demo", false, "seed", "refresh", "api", "demo")
	if out := maintenance("y", true, "sql", "api", "--query", "SELECT * FROM users"); !strings.Contains(out, "another@example.org") {
		t.Fatal("failed refresh must roll back cleanup", out)
	}
	maintenance("SQL api/fixture", true, "sql", "api", "--query", "ALTER TABLE users DROP CONSTRAINT block_demo")
	maintenance("SEED-REFRESH api/fixture demo", true, "seed", "refresh", "api", "demo")
	maintenance("SEED-CLEAR api/fixture demo", true, "seed", "clear", "api", "demo")
	maintenance("", false, "seed", "clear", "api", "demo")
	maintenance("SEED api/fixture demo", true, "seed", "api", "demo")
	if err := compose("exec", "-T", "cache", "redis-cli", "set", "check", "before").Run(); err != nil {
		t.Fatal(err)
	}
	maintenance("", true, "reset", "api", "--dry-run")
	maintenance("wrong", false, "reset", "api", "--factory")
	checkCache := func(want string) {
		b, e := compose("exec", "-T", "cache", "redis-cli", "get", "check").Output()
		if e != nil || strings.TrimSpace(string(b)) != want {
			t.Fatal(e, string(b))
		}
	}
	checkCache("before")
	maintenance("FACTORY api/fixture", true, "reset", "api", "--factory")
	checkCache("")
	if !strings.Contains(maintenance("y", true, "sql", "api", "--query", "SELECT count(*) FROM users"), "\n0\n") {
		t.Fatal("factory reset")
	}
	maintenance("SQL api/fixture", true, "sql", "api", "--query", "INSERT INTO users VALUES ('user@example.org'), ('discard')")
	maintenance("RESET api/fixture demo", true, "reset", "api", "--seed", "demo")
	if out := maintenance("y", true, "sql", "api", "--query", "SELECT * FROM users"); strings.Contains(out, "discard") || !strings.Contains(out, "another@example.org") {
		t.Fatal(out)
	}
	t.Setenv("COMPOSE_PROJECT_NAME", project)
	run("y\nCREATE api/pushed\n", true, "db", "push", "api", "--database", "main", "--new-db", "pushed")
	run("y\nCREATE api/masked\n", true, "db", "pull", "api", "--database", "main", "--new-db", "masked", "--anonymize")
	if b, err := compose("exec", "-T", "db", "psql", "-U", "postgres", "-At", "-d", "masked", "-c", "select email from users").Output(); err != nil || !strings.Contains(string(b), "@example.invalid") {
		t.Fatal("masking", err, string(b))
	}
	run("y\n", true, "db", "backup", "api", "--database", "main", "--encrypt", "--compress", "--download")
	files, _ := filepath.Glob(".golivex/backups/api/main/*/database.dump.gz.gpg")
	if len(files) != 1 {
		t.Fatal(files)
	}
	id := filepath.Base(filepath.Dir(files[0]))
	run("", true, "db", "backup", "verify", "api", id, "--database", "main")
	run("wrong\n", false, "db", "restore", "api", id, "--replace", "--database", "main")
	run("CREATE api/copydb\n", true, "db", "restore", "api", "--database", "main", "--new-db", "copydb", "--file", files[0])
	maintenance("SEED-CLEAR api/fixture demo", true, "seed", "clear", "api", "demo")
	run("RESTORE api/fixture\n", true, "db", "restore", "api", id, "--replace", "--database", "main")
	if !strings.Contains(run("y\n", true, "db", "sql", "api", "--database", "main", "--query", "SELECT * FROM users"), "user@example.org") {
		t.Fatal("missing data")
	}
	if !strings.Contains(maintenance("", true, "seed", "status", "api"), "demo · applied") {
		t.Fatal("restore did not restore history")
	}
	run("y\n", true, "service", "stop", "api", "cache")
	run("y\n", true, "service", "start", "api", "cache")
	run("y\n", true, "service", "restart", "api", "cache")
	if e := compose("exec", "-T", "cache", "redis-cli", "set", "fixture", "before").Run(); e != nil {
		t.Fatal(e)
	}
	run("SQL api/sqlite\n", true, "db", "sql", "api", "--database", "lite", "--query", "INSERT INTO t VALUES (123)")
	for _, alias := range []string{"lite", "cache"} {
		run("y\n", true, "db", "backup", "api", "--database", alias, "--download")
		matches, _ := filepath.Glob(".golivex/backups/api/" + alias + "/*/database.dump")
		if len(matches) != 1 {
			t.Fatal(matches)
		}
		target := map[string]string{"lite": "sqlite", "cache": "redis"}[alias]
		if alias == "cache" {
			if e := compose("exec", "-T", "cache", "redis-cli", "set", "fixture", "after").Run(); e != nil {
				t.Fatal(e)
			}
		} else {
			run("SQL api/sqlite\n", true, "db", "sql", "api", "--database", "lite", "--query", "DELETE FROM t")
		}
		run("RESTORE api/"+target+"\n", true, "db", "restore", "api", "--database", alias, "--replace", "--file", matches[0])
		if alias == "cache" {
			b, e := compose("exec", "-T", "cache", "redis-cli", "get", "fixture").Output()
			if e != nil || strings.TrimSpace(string(b)) != "before" {
				t.Fatal("redis restore", string(b), e)
			}
		} else {
			if b := run("SQL api/sqlite\n", true, "db", "sql", "api", "--database", "lite", "--query", "SELECT * FROM t"); !strings.Contains(b, "(123,)") {
				t.Fatal(b)
			}
		}
	}
}

func TestMaintenanceFiles(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "demo.sql")
	if err := os.WriteFile(file, []byte("SELECT 1"), 0600); err != nil {
		t.Fatal(err)
	}
	op := operation{Action: "seed"}
	op.DB.Seeds.Directory = "."
	if err := op.prepareMaintenance(dir, false, &bytes.Buffer{}); err != nil || op.SQL != "SELECT 1" || op.Seed != "demo" {
		t.Fatal(op, err)
	}
	op.Action = "reset"
	op.Factory = true
	op.DB.Reset = &resetSpec{Script: "demo.sql"}
	if op.prepareMaintenance(dir, false, &bytes.Buffer{}) == nil {
		t.Fatal("missing factory script accepted")
	}
	op.Factory = false
	op.DB.Reset.Script = "../outside.sql"
	if op.prepareMaintenance(dir, false, &bytes.Buffer{}) == nil {
		t.Fatal("path escape")
	}
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.sql")
		if err := os.WriteFile(outside, []byte("SELECT 2"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "link.sql")); err != nil {
			t.Fatal(err)
		}
		op.DB.Reset.Script = "link.sql"
		if op.prepareMaintenance(dir, false, &bytes.Buffer{}) == nil {
			t.Fatal("symlink escape")
		}
	}
}

func TestMaintenanceConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  db: {image: postgres:18}\n  cache: {image: redis:8}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	spec := `version: 1
deploy: {compose: compose.yaml}
database:
  db:
    engine: postgres
    seeds:
      datasets:
        demo: {apply: a.sql, clear: c.sql}
    reset:
      script: reset.sql
      clear_redis: [cache]
      redis_password_file: /run/password
      parameters: {app.actor: USER}
`
	for _, change := range [][2]string{{"", ""}, {"a.sql", "../a.sql"}, {"c.sql", "a.sql"}, {"reset.sql", "reset.txt"}, {"[cache]", "[db]"}, {"[cache]", "[missing]"}, {"app.actor", "role"}, {"postgres", "mysql"}} {
		if err := os.WriteFile(filepath.Join(dir, "glx-deploy.yaml"), []byte(strings.Replace(spec, change[0], change[1], 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseDeploy(dir, "", map[string]bool{}); (err == nil) != (change[0] == "") {
			t.Fatal(change, err)
		}
	}
}
