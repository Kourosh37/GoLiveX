package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecurityAuditAndEnforcement(t *testing.T) {
	fleetFixture(t)
	if err := os.WriteFile("api/compose.yaml", []byte("services:\n  app:\n    image: python:3.12\n    environment: {API_TOKEN: secret-canary}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	report := fleetCLI(t, "", "security audit --local --json", false)
	if !strings.Contains(report, "inline-secret") || strings.Contains(report, "secret-canary") {
		t.Fatal(report)
	}
	policy := securityPolicy{ProtectSecrets: true, RequireIsolation: true}
	service := runtimeService{User: "1001:1001", ReadOnly: true, Pids: 80, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}}
	if err := validateIsolation(service); err != nil {
		t.Fatal(err)
	}
	stack := production{Services: map[string]runtimeService{"app": service}}
	if err := enforceSecurity(t.Context(), policy, "api", "api", stack); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"root", "0:1001", "000", ""} {
		service.User = user
		stack.Services["app"] = service
		if err := enforceSecurity(t.Context(), policy, "api", "api", stack); err == nil {
			t.Fatal(user)
		}
	}
	for _, bad := range []runtimeService{{SecurityOpt: []string{"seccomp:unconfined"}}, {User: "${UID}"}, {CapDrop: []string{"unknown"}}, {Pids: -1}} {
		if validateIsolation(bad) == nil {
			t.Fatal(bad)
		}
	}
	if err := os.Chmod("api/.env.staging", 0644); err != nil {
		t.Fatal(err)
	}
	if err := enforceSecurity(t.Context(), securityPolicy{ProtectSecrets: true}, "api", "api", production{}); err == nil {
		t.Fatal("public env")
	}
}

func TestSecurityVerifiedSession(t *testing.T) {
	fleetFixture(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TRACE", filepath.Join(dir, "trace"))
	script := `#!/usr/bin/env python3
import sys,os,re,json
length=int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1))
helper=sys.stdin.buffer.read(length)
compile(helper,"remote","exec")
req=json.loads(sys.stdin.buffer.readline())
op=req["Security"]
assert "PreferredAuthentications=publickey" in sys.argv and "ControlPath=none" in sys.argv
assert op["Port"]==22
with open(os.environ["TRACE"],"a") as f: f.write(op["Action"]+" ")
if req["Dry"]:
    assert op["Action"]=="ssh"
    state=dict(Report=["plan"],Revision="expected")
elif op["Action"]=="confirm":
    assert req["Expected"]=="fresh"
    state=dict(Report=["verified"])
else:
    assert req["Expected"]=="expected"
    state=dict(Revision="fresh")
print(json.dumps(dict(State=state)))
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"security firewall --allow-tcp 65536", "security firewall --ssh-from 0.0.0.0/0", "security rollback bad", "security ssh --all", "security audit --local --remote"} {
		fleetCLI(t, "", cmd, false)
	}
	fleetCLI(t, "", "security ssh --dry-run", true)
	fleetCLI(t, "no\n", "security ssh", false)
	out := fleetCLI(t, "SSH base.example.org\n", "security ssh", true)
	if !strings.Contains(out, "verified") {
		t.Fatal(out)
	}
	trace, err := os.ReadFile(os.Getenv("TRACE"))
	if err != nil || string(trace) != "ssh ssh ssh ssh confirm " {
		t.Fatal(string(trace), err)
	}
}
