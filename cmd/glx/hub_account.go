package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/bcrypt"
)

// Only the final SSH activation request carries initial account data.
type hubAccount struct {
	App, Instance, Username, Email, DisplayName string
	Password                                    string `json:",omitempty"`
	Hash                                        string `json:",omitempty"`
}

var accountName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$")

func (a *hubAccount) validate() error {
	if !accountName.MatchString(a.Username) || strings.HasSuffix(a.Username, "-") || strings.HasSuffix(a.Username, "_") {
		return errors.New("use 1–32 letters or digits, with optional internal hyphens or underscores")
	}
	if a.App == "jitsi" && a.Username != strings.ToLower(a.Username) {
		return errors.New("use a lowercase Jitsi username")
	}
	if a.App == "forgejo" || a.App == "rocketchat" {
		addr, err := mail.ParseAddress(a.Email)
		if err != nil || addr.Address != a.Email || strings.HasPrefix(a.Email, "-") || len(a.Email) > 254 {
			return errors.New("enter a valid email address")
		}
	}
	if a.App == "rocketchat" && (a.DisplayName == "" || len(a.DisplayName) > 128 || strings.IndexFunc(a.DisplayName, unicode.IsControl) >= 0) {
		return errors.New("enter a display name of up to 128 bytes")
	}
	return nil
}

func (a *hubAccount) password(first, second []byte) error {
	defer clear(first)
	defer clear(second)
	if !utf8.Valid(first) || utf8.RuneCount(first) < 12 || len(first) > 72 || bytes.IndexFunc(first, unicode.IsControl) >= 0 || len(bytes.TrimSpace(first)) == 0 {
		return errors.New("use at least 12 characters and at most 72 bytes without control characters")
	}
	if !bytes.Equal(first, second) {
		return errors.New("passwords differ")
	}
	if a.App == "filebrowser" {
		hash, err := bcrypt.GenerateFromPassword(first, bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		a.Hash = string(hash)
	} else {
		a.Password = string(first)
	}
	return nil
}

func promptAccount(ctx context.Context, cmd *cobra.Command, h hubRequest) (*hubAccount, error) {
	terminal, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(terminal.Fd()) {
		return nil, errors.New("first installation requires an interactive terminal for password entry")
	}
	d := prompts(cmd)
	role := "administrator"
	if h.App == "jitsi" {
		role = "meeting moderator"
	}
	fmt.Fprintf(d.out, "\n%s · %s · first %s\n", h.App, h.Name, role)
	a := &hubAccount{App: h.App, Instance: h.Name}
	ask := func(field string) (string, error) {
		fmt.Fprint(d.out, field+" › ")
		line, err := d.in.ReadString('\n')
		if err != nil {
			return "", errDeclined
		}
		return strings.TrimSpace(line), ctx.Err()
	}
	var err error
	if a.Username, err = ask("Username"); err != nil {
		return nil, err
	}
	if h.App == "forgejo" || h.App == "rocketchat" {
		if a.Email, err = ask("Email"); err != nil {
			return nil, err
		}
	}
	if h.App == "rocketchat" {
		if a.DisplayName, err = ask("Display name"); err != nil {
			return nil, err
		}
	}
	if err = a.validate(); err != nil {
		return nil, err
	}
	read := func(label string) ([]byte, error) {
		if d.in.Buffered() > 0 {
			return nil, errors.New("enter passwords only at the hidden prompt")
		}
		fd := terminal.Fd()
		state, e := term.GetState(fd)
		if e != nil {
			return nil, e
		}
		fmt.Fprint(d.out, label+" › ")
		defer fmt.Fprintln(d.out)
		done := make(chan struct{})
		var password []byte
		go func() { password, e = term.ReadPassword(fd); close(done) }()
		select {
		case <-done:
			return password, e
		case <-ctx.Done():
			_ = term.Restore(fd, state)
			return nil, ctx.Err()
		}
	}
	for {
		first, e := read("Password (12+ characters)")
		if e != nil {
			return nil, e
		}
		second, e := read("Confirm password")
		if e != nil {
			clear(first)
			return nil, e
		}
		if err = a.password(first, second); err == nil {
			return a, nil
		}
		fmt.Fprintln(d.out, err)
	}
}
