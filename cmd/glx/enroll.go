package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed remote/enroll.py
var enrollScript string

func bootstrapIdentity(c config) string {
	id := fingerprint([]any{strings.ToLower(c.Server.Host), c.Server.Port, c.Server.User})
	return "~/.ssh/glx-" + id[:20] + "/id_ed25519"
}

// Publish the pair as one directory. A failed generation must never replace a user key.
func bootstrapKey(ctx context.Context, path string) (string, bool, error) {
	dir := filepath.Dir(path)
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", false, err
	}
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return "", false, errors.New("expected a local .ssh directory without symlinks or group/other write access")
	}
	_, err = os.Lstat(dir)
	fresh := os.IsNotExist(err)
	if fresh {
		staging, e := os.MkdirTemp(parent, ".glx-key-")
		if e != nil {
			return "", false, e
		}
		defer os.RemoveAll(staging)
		target := filepath.Join(staging, filepath.Base(path))
		generate := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "golivex", "-f", target)
		if e = generate.Run(); e != nil {
			return "", false, fmt.Errorf("OpenSSH could not generate the dedicated Ed25519 key: %w", e)
		}
		if e = os.Chmod(target, 0600); e != nil {
			return "", false, e
		}
		if e = os.Rename(staging, dir); e != nil {
			return "", false, fmt.Errorf("cannot publish key pair without replacing an existing directory: %w", e)
		}
	} else if err != nil {
		return "", false, err
	}
	for _, file := range []string{dir, path, path + ".pub"} {
		st, e := os.Lstat(file)
		if e != nil || file == dir && !st.IsDir() || file != dir && !st.Mode().IsRegular() || runtime.GOOS != "windows" && file != path+".pub" && st.Mode().Perm()&0077 != 0 {
			return "", false, fmt.Errorf("unsafe or incomplete dedicated key at %s. Inspect the files or select an existing identity. Nothing was overwritten", dir)
		}
	}
	// Derive the public key from the private file before trusting a cached .pub.
	derived, e := exec.CommandContext(ctx, "ssh-keygen", "-y", "-P", "", "-f", path).Output()
	if e != nil {
		return "", false, errors.New("cannot read dedicated SSH key. For encrypted keys, use the existing key or agent option")
	}
	public, e := os.ReadFile(path + ".pub")
	parts := bytes.Fields(derived)
	saved := bytes.Fields(public)
	if e != nil || len(parts) < 2 || len(saved) < 2 || string(parts[0]) != "ssh-ed25519" || !bytes.Equal(parts[0], saved[0]) || !bytes.Equal(parts[1], saved[1]) {
		return "", false, errors.New("dedicated SSH key pair does not match. Refusing to install a different public key")
	}
	return "ssh-ed25519 " + string(parts[1]) + " golivex\n", fresh, nil
}

func verifyBootstrap(ctx context.Context, c config, file string, out io.Writer) error {
	args, err := sshArgs(c, file, false)
	if err != nil {
		return err
	}
	args = append([]string{"-o", "PreferredAuthentications=publickey", "-o", "IdentityAgent=none", "-o", "ControlPath=none"}, args...)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(args, "printf 'GLX_KEY_OK\\n'")...)
	cmd.Stderr = out
	data, err := cmd.Output()
	if err != nil || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("GLX_KEY_OK")) {
		return errors.New("key-only login could not be verified. Check authorized_keys, public-key login and the trusted host fingerprint")
	}
	return nil
}

// OpenSSH owns the controlling terminal prompt. The data stream contains only the public key.
func installBootstrap(ctx context.Context, c config, key string, out io.Writer) error {
	args := sshBase(c, "ask")
	args = append(args, "-T", "-o", "BatchMode=no", "-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no", "-o", "NumberOfPasswordPrompts=1", "-o", "ControlPath=none", "--", c.Server.Host,
		"python3 -I -c '"+strings.ReplaceAll(enrollScript, "'", "'\\''")+"'")
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = strings.NewReader(key)
	cmd.Stderr = out
	cmd.Env = append(os.Environ(), "SSH_ASKPASS_REQUIRE=never")
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("SSH enrollment failed. Check the trusted fingerprint, password login, Python 3 and authorized_keys access. Local key retained for retry: %w", err)
	}
	switch string(bytes.TrimSpace(data)) {
	case "GLX_KEY_ADDED":
		fmt.Fprintln(out, "Public key installed for", c.Server.User)
	case "GLX_KEY_EXISTS":
		fmt.Fprintln(out, "Public key already present. Existing restrictions preserved.")
	default:
		return errors.New("unexpected SSH enrollment response. Inspect authorized_keys before retrying")
	}
	return nil
}

func bootstrapSSH(ctx context.Context, c config, file string, out io.Writer) error {
	if c.Server.Identity != bootstrapIdentity(c) {
		return errors.New("expected the dedicated SSH identity")
	}
	path, err := identityPath(c, file)
	if err != nil {
		return err
	}
	key, fresh, err := bootstrapKey(ctx, path)
	if err != nil {
		return err
	}
	if fresh {
		fmt.Fprintln(out, "Created", path)
	} else {
		fmt.Fprintln(out, "Reusing", path, "· testing key access first")
		if verifyBootstrap(ctx, c, file, io.Discard) == nil {
			fmt.Fprintln(out, "Verified existing key access")
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	fmt.Fprintf(out, "OpenSSH · %s@%s port %s · compare any new host fingerprint with your provider before accepting. Enter the account password only at the OpenSSH prompt.\n", c.Server.User, c.Server.Host, strconv.Itoa(c.Server.Port))
	if err = installBootstrap(ctx, c, key, out); err != nil {
		return err
	}
	fmt.Fprintln(out, "Testing a fresh connection with only the dedicated key…")
	if err = verifyBootstrap(ctx, c, file, out); err != nil {
		return err
	}
	fmt.Fprintln(out, "Verified key access. Check deployment privileges with glx doctor --remote.")
	return nil
}
