package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSnapshotValidation(t *testing.T) {
	for _, args := range [][]string{
		{"backup", "--all", "api"}, {"backup", "api", "--encrypt=false"}, {"backup", "verify", "api", "../../etc"},
		{"restore", "api"}, {"restore", "api", "abcdefab", "--file", "backup.glx"}, {"restore", "api", "--abort", "--replace"},
		{"backup", "schedule", "enable", "api", "--at", "25:10"}, {"migrate", "api"},
		{"backup", "api", "--repository", "s3:http://example.com/public"}} {
		c := root(t.Context())
		c.SetArgs(args)
		if err := c.Execute(); err == nil || os.IsNotExist(err) {
			t.Fatalf("expected early validation: %v: %v", args, err)
		}
	}
}

func TestMigrationRelay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	put := func(path, data string) {
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"source", "destination"} {
		put(name+".yaml", `version: 1
name: fixture
server: {host: `+name+`.invalid, user: root, port: 22}
proxy: {type: none}
projects:
  api: {path: ., remote: /opt/api}
`)
	}
	put("glx-deploy.yaml", "version: 1\ndeploy: {compose: compose.yaml}\n")
	put("compose.yaml", "services: {app: {image: python:3.12}}\n")
	put("ssh", `#!/usr/bin/env python3
import sys,os,re,json,hashlib,base64
size=int(re.search(r'read\((\d+)\)', sys.argv[-1]).group(1))
source=sys.stdin.buffer.read(size)
compile(source,"helper","exec")
req=json.loads(sys.stdin.buffer.readline())
op=req["Snapshot"]
assert op["Password"]=="test-passphrase-fixture" and op["Password"] not in str(sys.argv)
data=b"fixture"*65536
state=dict(Revision="stable",BackupID="a"*64)
if op["Action"]=="download":
 state.update(ArchiveBytes=len(data),Checksum=hashlib.sha256(data).hexdigest())
 if not req["Dry"]:
  for i in range(0,len(data),65536):
   print(json.dumps(dict(Data=base64.b64encode(data[i:i+65536]).decode())))
if op["Action"]=="restore":
 assert sys.argv[-2]=="destination.invalid"
 state.update(Active="RESTORE api/full")
 if not req["Dry"]:
  assert req["Expected"]=="stable" and sys.stdin.buffer.read()==data
  open("received","w").write("ok")
print(json.dumps(dict(State=state)))
`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("GLX_BACKUP_PASSWORD", "test-passphrase-fixture")
	run := func(input string, args ...string) error {
		c := root(t.Context())
		c.SetArgs(append([]string{"-c", "source.yaml"}, args...))
		c.SetIn(strings.NewReader(input))
		out := &bytes.Buffer{}
		c.SetOut(out)
		err := c.Execute()
		if strings.Contains(out.String(), os.Getenv("GLX_BACKUP_PASSWORD")) {
			t.Fatal("leaked credential")
		}
		return err
	}
	if e := run("", "migrate", "--all", "--to", "destination.yaml", "--dry-run"); e != nil {
		t.Fatal(e)
	}
	if e := run("y\nwrong\n", "migrate", "api", "--to", "destination.yaml"); e == nil {
		t.Fatal("confirmation bypassed")
	}
	if _, err := os.Stat("received"); !os.IsNotExist(err) {
		t.Fatal("destination changed")
	}
	if e := run("y\nRESTORE api/full\n", "migrate", "api", "--to", "destination.yaml"); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat("received"); err != nil {
		t.Fatal(err)
	}
	if e := run("", "backup", "download", "api", "aaaaaaaa", "--dir", "copies"); e != nil {
		t.Fatal(e)
	}
	st, err := os.Stat(filepath.Join("copies", "api-"+strings.Repeat("a", 64)+".glx"))
	if err != nil || st.Mode().Perm() != 0600 || st.Size() != 7*65536 {
		t.Fatal(st, err)
	}
}
