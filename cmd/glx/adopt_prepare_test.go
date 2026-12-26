package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStrictComposeGraph(t *testing.T) {
	for _, test := range []struct {
		settings string
		valid    bool
	}{
		{"depends_on: [init]", true},
		{"depends_on: {init: {condition: service_completed_successfully}}", true},
		{"depends_on: {init: {condition: service_healthy}}", true},
		{"depends_on: {init: {condition: invalid}}", false},
		{"depends_on: {init: {condition: service_started, required: false}}", false},
		{"depends_on: [missing]", false},
		{"depends_on: [web]", false},
		{"networks: [edge]", false},
		{"networks: [link], tmpfs: [/tmp], init: true", true},
		{"networks: {link: {aliases: [db]}}", false},
		{"labels: {io.golivex.job: completion}", false},
	} {
		dir := t.TempDir()
		for file, text := range map[string]string{
			"glx-deploy.yaml": "version: 1\ndeploy: {compose: compose.yaml}",
			"compose.yaml":    "networks: {link: {external: true, name: existing}}\nservices:\n  init: {image: test}\n  web: {image: test, " + test.settings + "}",
		} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		_, _, err := parseDeploy(dir, "", map[string]bool{})
		if (err == nil) != test.valid {
			t.Errorf("%s: %v", test.settings, err)
		}
	}
}

func TestAdoptPrepare(t *testing.T) {
	if os.Getenv("GLX_TEST_DOCKER") != "1" {
		t.Skip("requires Compose v2")
	}
	dir := filepath.Join(t.TempDir(), "example_api")
	if err := os.MkdirAll(filepath.Join(dir, "deploy", "offline"), 0700); err != nil {
		t.Fatal(err)
	}
	put := func(path, text string) {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("Dockerfile", "FROM scratch")
	put("deploy/offline/docker-compose.yaml", `x-base: &base
  image: example:@VERSION@
  init: true
  networks: [core]
  environment: {PASSWORD: "${PASSWORD:?required}"}
services:
  job:
    <<: *base
    restart: "no"
    command: [migrate]
  api:
    <<: *base
    depends_on:
      job: {condition: service_completed_successfully}
      db: {condition: service_healthy}
    networks: [core, clients]
  db:
    image: postgres:18
    networks: [core]
    volumes: [store:/var/lib/postgresql]
    environment: {POSTGRES_DB: example, POSTGRES_USER: postgres}
    healthcheck: {test: [CMD, pg_isready], start_period: 2s}
  bot:
    <<: *base
    profiles: [bot]
volumes: {store: {}}
networks:
  core: {internal: "${INTERNAL:-true}"}
  clients: {external: true, name: existing}
`)
	inv := adoptionInventory{}
	if err := json.Unmarshal([]byte(`{"sources":{"/opt/example-api":{"env":true}},"internal":{"example_core":true},"containers":{}}`), &inv); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "job", "db"} {
		row := liveService{Directory: "/opt/example-api", Project: "example", Service: name, ID: "sha256:" + strings.Repeat("a", 64), Networks: []string{"existing"}, Status: "running"}
		if name == "db" {
			row.Volumes = []string{"example_store"}
			row.VolumeDestinations = map[string]string{"/var/lib/postgresql": "example_store"}
		}
		inv.Containers["example-"+name+"-1"] = row
	}
	a, live, err := inv.selectSource(project{Remote: "/opt/new"}, dir, "api", "")
	if err != nil {
		t.Fatal(err)
	}
	files, err := inv.convert(context.Background(), dir, a, live, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if a.Containers[0] != "example-api-1" || !a.Env || a.Data["store"] != "volume:example_store" {
		t.Fatal(a)
	}
	if _, err = os.Stat(files[0].path); !os.IsNotExist(err) {
		t.Fatal("preview wrote project files")
	}
	for _, f := range files {
		put(filepath.Base(f.path), string(f.data))
	}
	spec, stack, err := parseDeploy(dir, "", map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if len(stack.Services) != 3 || len(spec.Builds) != 2 || len(spec.Required) != 1 || spec.Required[0] != "PASSWORD" || !stack.Networks["core"].Internal || spec.Databases["db"].Engine != "postgres" || stack.Services["job"].Labels["io.golivex.job"] != "completion" {
		t.Fatal("incomplete conversion")
	}
	if _, err = inv.convert(context.Background(), dir, a, live, io.Discard); err == nil {
		t.Fatal("overwriting existing files")
	}
}
