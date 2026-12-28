package main

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/console"
	"golang.org/x/crypto/bcrypt"
)

func TestAccountFields(t *testing.T) {
	for _, app := range []string{"forgejo", "rocketchat", "filebrowser", "jitsi"} {
		a := hubAccount{App: app, Username: "owner"}
		if needs := app == "forgejo" || app == "rocketchat"; (a.validate() != nil) != needs {
			t.Fatal(app)
		}
		a.Email = "owner@example.com"
		if app == "rocketchat" && a.validate() == nil {
			t.Fatal("missing display name")
		}
		a.DisplayName = "Demo Owner"
		if err := a.validate(); err != nil {
			t.Fatal(app, err)
		}
		if a.password([]byte("An-example-1"), []byte("An-example-2")) == nil {
			t.Fatal("different passwords")
		}
		pwd := "example$pass123"
		if err := a.password([]byte(pwd), []byte(pwd)); err != nil {
			t.Fatal(err)
		}
		if app == "filebrowser" && (a.Password != "" || bcrypt.CompareHashAndPassword([]byte(a.Hash), []byte(pwd)) != nil) {
			t.Fatal("File Browser requires bcrypt")
		}
		a.Username = "../invalid"
		if a.validate() == nil {
			t.Fatal("unsafe name")
		}
	}
}

func TestAccountTTY(t *testing.T) {
	if os.Getenv("GLX_TEST_TTY") != "1" {
		t.Skip("requires interactive terminal")
	}
	cmd := root(t.Context())
	a, e := promptAccount(t.Context(), cmd, hubRequest{App: "rocketchat", Name: "chat"})
	if e != nil || a.Username != "demo" || a.DisplayName != "Demo Owner" || a.Password != "test-Password$123" {
		t.Fatal("account input failed", e)
	}
	meter := console.Start(os.Stderr, "Upload")
	p := uploadProgress{name: "demo", meter: meter, total: 2048, start: time.Now()}
	p.Write(make([]byte, 1024))
	time.Sleep(250 * time.Millisecond)
	p.Write(make([]byte, 1024))
	meter.Finish(true)
	failed := console.Start(os.Stderr, "Cancelled")
	failed.Set("Cancelled", 1, 5)
	time.Sleep(150 * time.Millisecond)
	failed.Finish(false)
	fmt.Println("DONE")
}
