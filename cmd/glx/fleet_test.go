package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kourosh37/GoLiveX/internal/ci"
)

func fleetCLI(t *testing.T, input, args string, ok bool) string {
	t.Helper()
	var output bytes.Buffer
	c := root(t.Context())
	c.SetArgs(strings.Fields(args))
	c.SetIn(strings.NewReader(input))
	c.SetOut(&output)
	c.SetErr(&output)
	err := c.Execute()
	if (err == nil) != ok {
		t.Fatalf("%s: %v\n%s", args, err, output.String())
	}
	return output.String()
}
func fleetFixture(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.Mkdir("api", 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{
		"golivex.yaml":        "version: 1\nname: shop\nserver: {host: base.example.org, user: deploy, port: 22}\nproxy: {type: none}\nprojects:\n  api: {path: ./api, remote: /opt/api}\n",
		"api/glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml}\n",
		"api/compose.yaml":    "services:\n  app: {image: python:3.12-slim-bookworm}\n",
		"api/.env.staging":    "STAGE_KEY=private-value\n",
		"api/.env.production": "PROD_KEY=private-value\n",
	} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"staging", "production"} {
		fleetCLI(t, "", "server add "+n+" --host "+n+".example.org", true)
	}
}
func TestFleetProfiles(t *testing.T) {
	fleetFixture(t)
	fleetCLI(t, "", "server use staging", true)
	for _, cmd := range []string{"config validate", "--server staging config validate", "--env staging config validate"} {
		if !strings.Contains(fleetCLI(t, "", cmd, true), "staging.example.org") {
			t.Fatal(cmd)
		}
	}
	if strings.Contains(fleetCLI(t, "", "config validate -c golivex.yaml", true), "staging.example.org") {
		t.Fatal("explicit file ignored")
	}
	out := fleetCLI(t, "", "server compare staging production api", true)
	if strings.Contains(out, "private-value") || !strings.Contains(out, "STAGE_KEY") || !strings.Contains(out, "PROD_KEY") {
		t.Fatal(out)
	}
	fleetCLI(t, "", "server add replica --host replica.example.org --environment production --env-file api=.env.replica", true)
	for _, cmd := range []string{"server remove staging", "server add staging", "server add ../escape", "server add bad --env-file api=../.env", "--env production config validate", "--server staging --env production config validate", "deploy api --targets production --server staging", "deploy api --targets @production,production", "deploy api --targets staging,production --env-file .env"} {
		fleetCLI(t, "", cmd, false)
	}
	fleetCLI(t, "", "server use default", true)
	g := fleetFor("golivex.yaml")
	c, path, err := g.profile("replica")
	if err != nil || c.envPath("api") != ".env.replica" || filepath.Clean(filepath.Join(filepath.Dir(path), c.Projects["api"].Path)) != "api" {
		t.Fatal(c, err)
	}
	fleetCLI(t, "", "server add duplicate --host staging.example.org", true)
	if _, _, err := batchGraph(g, []string{"duplicate", "staging"}, "api", false); err == nil {
		t.Fatal("same endpoint")
	}
	for _, pair := range [][2]string{{"staging", "production"}, {"production", "staging"}} {
		setFleetDependency(t, pair[0], pair[1])
	}
	if _, _, err = batchGraph(g, []string{"production", "staging"}, "api", false); err == nil {
		t.Fatal("cycle")
	}
}
func setFleetDependency(t *testing.T, consumer, provider string) {
	t.Helper()
	cfg, path, err := fleetFor("golivex.yaml").profile(consumer)
	if err != nil {
		t.Fatal(err)
	}
	api := cfg.Projects["api"]
	api.Requires = []string{provider + "/api"}
	cfg.Projects["api"] = api
	data, err := encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFleetDeployment(t *testing.T) {
	fleetFixture(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("CAPTURE", dir)
	source, _, err := ci.DeploymentSnapshot(t.Context(), "api", filepath.Join(dir, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOURCE", source)
	for name, script := range map[string]string{
		"docker": `#!/bin/sh
case "$1" in
context) echo unix:///var/run/docker.sock ;;
compose) cat >/dev/null ;;
image) echo "linux/amd64 sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ;;
*) exit 1 ;;
esac
`,
		"ssh": `#!/usr/bin/env python3
import sys, os, re, json, base64, io, tarfile
sys.stdin.buffer.read(int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1)))
r=json.loads(sys.stdin.buffer.readline())
host=sys.argv[-2].split('@')[-1].split('.')[0]
a=r['Action']
images={'app':'sha256:'+'a'*64}
state=dict(Platform='linux/amd64',Revision='same',Free=1<<34)
if os.getenv('FAIL_AT')==host+'/'+a:
    print(json.dumps(dict(Error="simulated failure")))
    sys.exit(0)
if a=='promotion':
    assert host=='staging'
    state.update(Active=os.environ['SOURCE'], ActiveRelease='good', Images=images,Commit='tested')
elif a=='promotion-export':
    assert r['Expected']=='good' and r['Target']==images['app']
    data=io.BytesIO()
    with tarfile.open(fileobj=data,mode='w') as archive:
        archive.addfile(tarfile.TarInfo('manifest.json'))
    print(json.dumps(dict(Data=base64.b64encode(data.getvalue()).decode())))
elif a=='dependency':
    assert host=='staging' and os.path.exists(os.path.join(os.environ['CAPTURE'],host))
elif a=='inventory':
    state['Images']={} if r['Images']==images and os.getenv('EXPORT') else images
elif a=='missing':
    state['Loaded']=True
elif a=='activate':
    assert r['Images']==images and not r['EnvPatch']
    with open(os.path.join(os.environ['CAPTURE'],host),'w') as f:
        f.write(r['Commit'])
elif a not in ('inspect','scan'):
    raise ValueError(a)
print(json.dumps(dict(State=state)))
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fleetCLI(t, "", "server status --all --json", true)
	cmd := "promote api staging production --json"
	fleetCLI(t, "", cmd+" --dry-run", true)
	fleetCLI(t, "no\n", cmd, false)
	dest := filepath.Join(dir, "production")
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("early activation")
	}
	t.Setenv("EXPORT", "yes")
	fleetCLI(t, "PROMOTE api staging production\n", cmd, true)
	if b, err := os.ReadFile(dest); err != nil || string(b) != "tested" {
		t.Fatal(string(b), err)
	}
	t.Setenv("SOURCE", "changed")
	fleetCLI(t, "", cmd+" --dry-run", false)
	t.Setenv("EXPORT", "")
	fleetCLI(t, "DEPLOY production,staging\n", "deploy api --targets staging,production --parallel-hosts 2 --json", true)
	if _, err := os.Stat(filepath.Join(dir, "staging")); err != nil {
		t.Fatal(err)
	}
	setFleetDependency(t, "production", "staging")
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	group := "deploy api --targets @production,staging --json"
	t.Setenv("FAIL_AT", "staging/activate")
	out := fleetCLI(t, "DEPLOY staging,production\n", group, false)
	if !strings.Contains(out, "skipped") {
		t.Fatal(out)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("activated consumer after failed provider")
	}
	t.Setenv("FAIL_AT", "")
	fleetCLI(t, "DEPLOY staging,production\n", group, true)
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}

}
func TestFleetPool(t *testing.T) {
	for _, addr := range []string{"host:0", "host:65536", "host:80\n}", "https://api:80", "user@host:80"} {
		if validatePool(endpoint{Upstreams: []string{addr}}, true) == nil {
			t.Fatal(addr)
		}
	}
	if err := validatePool(endpoint{Upstreams: []string{"10.1.1.2:8080"}, Balance: "first", HealthPath: "/ready"}, true); err != nil {
		t.Fatal(err)
	}
}
