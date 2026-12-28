package ci

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/buildinput"
)

func sortedKeys[T any](m map[string]T) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
	cmd.Dir = dir
	b, e := cmd.Output()
	return strings.TrimSuffix(string(b), "\n"), e
}
func excluded(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		part = strings.ToLower(part)
		switch part {
		case ".git", ".golivex", "certs", "certificates", ".npmrc", ".netrc", ".docker", ".kube", ".gnupg", "node_modules", ".venv", "__pycache__", ".ssh", ".aws", "id_rsa", "id_ed25519":
			return true
		}
		if strings.HasSuffix(part, ".glx") || strings.HasPrefix(part, "database.dump.") || part == "database.dump" {
			return true
		}
		if strings.HasPrefix(part, ".env") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") {
			return true
		}
	}
	return false
}

// Materialize the exact bytes that are hashed. Ignore timestamps and include executable bits.
func snapshot(ctx context.Context, dir, dest string) (string, error) {
	return capture(ctx, dir, dest, nil)
}
func capture(ctx context.Context, dir, dest string, manifest map[string]string) (string, error) {
	return captureFiltered(ctx, dir, dest, manifest, buildinput.Generated(dir))
}

// Verification runs before the generated files have been written.
func VerificationSnapshot(ctx context.Context, dir, dest, ignore string) (string, error) {
	return captureFiltered(ctx, dir, dest, nil, ignore)
}
func captureFiltered(ctx context.Context, dir, dest string, manifest map[string]string, ignore string) (string, error) {
	skip := buildinput.Filter(ignore)
	var files []string
	if rel, err := filepath.Rel(dir, dest); dest != "" && err == nil && filepath.IsLocal(rel) {
		return "", fmt.Errorf("temporary directory must be outside the CI workspace")
	}

	if _, e := git(ctx, dir, "rev-parse", "--show-toplevel"); e == nil {
		list, e := git(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate", "--", ".")
		if e != nil {
			return "", e
		}
		for _, f := range strings.Split(list, "\x00") {
			if f != "" && !excluded(f) && !skip(f) {
				files = append(files, f)
			}
		}
	} else {
		if _, e := os.Lstat(filepath.Join(dir, ".git")); e == nil {
			return "", fmt.Errorf("cannot list Git files; check Git installation and repository ownership")
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			rel, _ := filepath.Rel(dir, path)
			if excluded(rel) || skip(rel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	// Embedded Hub inputs live under the ignored workspace state directory.
	if hub := filepath.Dir(filepath.Dir(filepath.Dir(dir))); manifest != nil && filepath.Base(hub) == "hub" && filepath.Base(filepath.Dir(hub)) == ".golivex" {
		for _, name := range []string{"compose.yaml", "glx-deploy.yaml"} {
			if !contains(files, name) {
				files = append(files, name)
			}
		}
	}
	if !contains(files, File) {
		files = append(files, File)
	}
	sort.Strings(files)
	h := sha256.New()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, rel := range files {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		info, err := root.Lstat(rel)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !filepath.IsLocal(rel) || !info.Mode().IsRegular() {
			return "", fmt.Errorf("CI requires regular files, check symlink or submodule %q", rel)
		}
		part := sha256.New()
		src, err := root.Open(rel)
		if err != nil {
			return "", err
		}
		err = copyInput(src, part, dest, rel, info.Mode().Perm())
		src.Close()
		if err != nil {
			return "", err
		}
		sum := fmt.Sprintf("%o:%x", info.Mode().Perm(), part.Sum(nil))
		if manifest != nil {
			manifest[rel] = sum
		}
		fmt.Fprintf(h, "%q:%s\n", rel, sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func copyInput(src io.Reader, hash io.Writer, dest, rel string, mode os.FileMode) error {
	if dest == "" {
		_, err := io.Copy(hash, src)
		return err
	}
	dst := filepath.Join(dest, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.MultiWriter(out, hash), src)
	// Docker hashes file modes. Restore the exact mode recorded in the manifest,
	// independent of the invoking process's umask.
	if err == nil {
		err = out.Chmod(mode)
	}
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func contains(a []string, s string) bool {
	for _, v := range a {
		if v == s {
			return true
		}
	}
	return false
}

type Record struct {
	files                                           map[string]string
	ID, Status, Source, Commit, Branch, Environment string
	Full                                            bool
	FailedStage                                     string
	Failed                                          []string
	Elapsed                                         string
}
type store struct{ Base, Key string }

func storage(dir string) (store, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return store{}, e
	}
	return store{filepath.Join(home, ".golivex"), fmt.Sprintf("%x", sha256.Sum256([]byte(dir)))[:20]}, nil
}
func (s store) path(folder string) string { return filepath.Join(s.Base, folder, s.Key) }
func (s store) save(r Record, log []byte) error {
	for _, folder := range []string{"history", "logs", "cache"} {
		if e := os.MkdirAll(s.path(folder), 0700); e != nil {
			return e
		}
	}
	data, e := json.Marshal(r)
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(s.path("logs"), r.ID+".log"), log, 0600); e != nil {
		return e
	}
	manifest, e := json.Marshal(r.files)
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(s.path("cache"), r.ID+".json"), manifest, 0600); e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(s.path("history"), r.ID+".json"), data, 0600); e != nil {
		return e
	}
	files, e := os.ReadDir(s.path("history"))
	if e != nil {
		return e
	}
	for _, old := range files[:max(0, len(files)-50)] {
		id := strings.TrimSuffix(old.Name(), ".json")
		if _, e := time.Parse("20060102T150405.000000000Z", id); e != nil {
			continue
		}
		for _, folder := range []string{"history", "cache", "logs"} {
			suffix := ".json"
			if folder == "logs" {
				suffix = ".log"
			}
			os.Remove(filepath.Join(s.path(folder), id+suffix))
		}
	}
	return nil
}
func (s store) records() ([]Record, error) {
	files, e := os.ReadDir(s.path("history"))
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var out []Record
	for i := len(files) - 1; i >= 0 && len(out) < 50; i-- {
		name := files[i].Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		data, e := os.ReadFile(filepath.Join(s.path("history"), name))
		if e != nil {
			return nil, e
		}
		var r Record
		if json.Unmarshal(data, &r) != nil || r.ID+".json" != name || !simple.MatchString(r.ID) {
			return nil, fmt.Errorf("invalid history entry %s", name)
		}
		out = append(out, r)
	}
	return out, nil
}
func Show(ctx context.Context, dir, action, id string) error {
	s, e := storage(dir)
	if e != nil {
		return e
	}
	records, e := s.records()
	if e != nil {
		return e
	}
	if len(records) == 0 {
		return fmt.Errorf("no CI history for %s", dir)
	}
	for _, r := range records {
		if id != "" && id != r.ID {
			continue
		}
		if action == "logs" {
			b, e := os.ReadFile(filepath.Join(s.path("logs"), r.ID+".log"))
			if e != nil {
				return e
			}
			fmt.Print(string(b))
			return nil
		}
		fmt.Printf("%s  %-9s  full=%t  %s  %.12s  %s\n", r.ID, r.Status, r.Full, r.Elapsed, r.Source, r.Commit)
		if action == "status" {
			current := map[string]string{}
			hash, e := capture(ctx, dir, "", current)
			if e != nil {
				return e
			}
			fmt.Println("Current source matches:", hash == r.Source)
			if hash != r.Source {
				b, err := os.ReadFile(filepath.Join(s.path("cache"), r.ID+".json"))
				var prior map[string]string
				if err == nil && json.Unmarshal(b, &prior) == nil {
					for _, file := range sortedKeys(current) {
						if current[file] != prior[file] {
							fmt.Printf("  +/M %q\n", file)
						}
						delete(prior, file)
					}
					for _, file := range sortedKeys(prior) {
						fmt.Printf("  -   %q\n", file)
					}
				}
			}
			return nil
		}
	}
	if id != "" {
		return fmt.Errorf("unknown run %s", id)
	}
	return nil
}
func newID() string { return time.Now().UTC().Format("20060102T150405.000000000Z") }

// Snapshot uses the exact CI file selection and fingerprint for deployment.
func Snapshot(ctx context.Context, dir, dest string) (string, error) { return snapshot(ctx, dir, dest) }

// RequireFull inspects local image IDs without building, pulling or starting a runner.
func RequireFull(ctx context.Context, dir, work, source string, offline bool) error {
	s, e := storage(dir)
	if e != nil {
		return e
	}
	records, e := s.records()
	if e != nil {
		return e
	}
	if len(records) == 0 || records[0].Source != source || records[0].Status != "passed" || !records[0].Full {
		return fmt.Errorf("need latest full successful CI on this snapshot")
	}
	data, e := os.ReadFile(filepath.Join(work, File))
	if e != nil {
		return e
	}
	p, e := Parse(data)
	if e != nil {
		return e
	}
	d, e := newEngine(p, Options{Offline: offline}, &output{}, work, s.Key, source)
	if e != nil {
		return e
	}
	identity, e := d.resolve(ctx, true)
	if e != nil {
		return e
	}
	if identity != records[0].Environment {
		return fmt.Errorf("CI images or execution mode changed")
	}
	return nil
}

// DeploymentSnapshot returns hashes of the same captured bytes used for the build.
func DeploymentSnapshot(ctx context.Context, dir, dest string) (string, map[string]string, error) {
	m := map[string]string{}
	hash, e := capture(ctx, dir, dest, m)
	return hash, m, e
}
