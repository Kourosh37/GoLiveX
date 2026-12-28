package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/spf13/cobra"
)

type bundleFile struct {
	Name, Sum string
	Size      int64
}

var packageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+%:~-]*\.deb$`)

func fileDigest(path string) (bundleFile, error) {
	f, e := os.Open(path)
	if e != nil {
		return bundleFile{}, e
	}
	defer f.Close()
	h := sha256.New()
	size, e := io.Copy(h, f)
	return bundleFile{filepath.Base(path), fmt.Sprintf("%x", h.Sum(nil)), size}, e
}
func prepareBundle(ctx context.Context, dir, packages string, images []string) error {
	if len(images) == 0 && packages == "" {
		return errors.New("select an image or a directory of trusted deb packages")
	}
	if _, e := os.Lstat(dir); !os.IsNotExist(e) {
		return errors.New("bundle directory exists. Choose a new --dir")
	}
	parent := filepath.Dir(dir)
	if e := os.MkdirAll(parent, 0700); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp(parent, ".glx-bundle-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	var items []bundleFile
	if packages != "" {
		entries, err := os.ReadDir(packages)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !packageName.MatchString(entry.Name()) {
				continue
			}
			dst := filepath.Join(tmp, entry.Name())
			in, e := os.Open(filepath.Join(packages, entry.Name()))
			if e != nil {
				return e
			}
			out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				in.Close()
				return e
			}
			_, e = io.Copy(out, in)
			if err := errors.Join(e, in.Close(), out.Close()); err != nil {
				return err
			}
			info, e := fileDigest(dst)
			if e != nil {
				return e
			}
			items = append(items, info)
		}
		if len(items) == 0 {
			return errors.New("no regular .deb files found")
		}
	}
	if len(images) > 0 {
		if e := localDocker(ctx); e != nil {
			return e
		}
		for _, ref := range images {
			if !imageRef.MatchString(ref) {
				return errors.New("invalid Docker image name")
			}
		}
		dst := filepath.Join(tmp, "images.tar")
		cmd := exec.CommandContext(ctx, "docker", append([]string{"image", "save", "--output", dst}, images...)...)
		if err := cmd.Run(); err != nil {
			return errors.New("cache all selected images for the target platform first")
		}
		info, e := fileDigest(dst)
		if e != nil {
			return e
		}
		items = append(items, info)
	}
	var total int64
	for _, item := range items {
		total += item.Size
	}
	fmt.Fprintf(os.Stderr, "Prepared %d files · %s\n", len(items), transferSize(total))
	b, e := json.MarshalIndent(items, "", "  ")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(tmp, "manifest.json"), b, 0600); e != nil {
		return e
	}
	return os.Rename(tmp, dir)
}
func offlineCommand(ctx context.Context, file *string) *cobra.Command {
	parent := command("offline", "Prepare and install trusted offline prerequisites", "offline prepare", nil)
	var dir, packages string
	var images []string
	var dry, yes, download bool
	parent.PersistentFlags().StringVar(&dir, "dir", filepath.Join(".golivex", "offline"), "Private bundle directory")
	prepare := command("prepare", "Bundle cached images and optional trusted Ubuntu packages", "offline prepare --packages ./debs", func() error {
		if download {
			return downloadBundle(ctx, *file, dir, images)
		}
		return prepareBundle(ctx, dir, packages, images)
	})
	prepare.Flags().StringSliceVar(&images, "images", []string{"caddy:2-alpine"}, "Cached Docker image references")
	prepare.Flags().BoolVar(&download, "download", false, "Inspect target over SSH and download Ubuntu packages and images locally")
	prepare.Flags().StringVar(&packages, "packages", "", "Directory of matching Ubuntu .deb files including dependencies")
	prepare.MarkFlagsMutuallyExclusive("download", "packages")
	install := command("install", "Transfer and install an inspected bundle without fetching packages", "offline install --dry-run", nil)
	install.Flags().BoolVar(&dry, "dry-run", false, "Verify local bundle and inspect target without uploading")
	install.Flags().BoolVar(&yes, "yes", false, "Approve package installation and Docker image import")
	install.RunE = func(cmd *cobra.Command, args []string) error {
		c, e := load(*file)
		if e != nil {
			return e
		}
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		b, e := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if e != nil {
			return e
		}
		var files []bundleFile
		if len(b) > 1<<20 || json.Unmarshal(b, &files) != nil || len(files) == 0 {
			return errors.New("invalid offline manifest")
		}
		var readers []io.Reader
		var total int64
		for _, item := range files {
			if item.Name != "images.tar" && !packageName.MatchString(item.Name) {
				return errors.New("invalid bundle filename")
			}
			path := filepath.Join(dir, item.Name)
			st, err := os.Lstat(path)
			if err != nil || !st.Mode().IsRegular() {
				return errors.New("expected regular bundle input")
			}
			actual, e := fileDigest(path)
			if e != nil || actual != item {
				return fmt.Errorf("checksum mismatch: %s", item.Name)
			}
			f, e := os.Open(path)
			if e != nil {
				return e
			}
			defer f.Close()
			readers = append(readers, f)
			total += item.Size
			fmt.Fprintln(cmd.OutOrStdout(), item.Name, item.Size, "bytes", item.Sum)
		}
		req := rollout{Bundle: files, Dry: true}
		state, e := s.call(ctx, "bundle", req, nil)
		if e != nil {
			return e
		}
		fmt.Fprintln(cmd.OutOrStdout(), c.Server.Host, strings.Join(state.Report, " · "), "·", total, "bytes to upload. Trusted packages run as root, may restart services and Docker. Existing image tags may change.")
		if dry {
			return nil
		}
		if !yes {
			if e = prompts(cmd).approve(ctx, "Install these trusted offline inputs?"); e != nil {
				return e
			}
		}
		req.Dry = false
		_, e = s.call(ctx, "bundle", req, io.MultiReader(readers...))
		if e == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "Bundle installed. Review glx setup --offline --dry-run.")
		}
		return e
	}
	parent.AddCommand(prepare, install)
	return parent
}

// Resolve packages in a disposable, target-matched Ubuntu userspace. No host
// package operations or Docker socket mounts are needed inside the container.
func downloadBundle(ctx context.Context, file, dir string, images []string) error {
	c, e := load(file)
	if e != nil {
		return e
	}
	s, e := connect(c, file)
	if e != nil {
		return e
	}
	state, e := s.call(ctx, "bundle", rollout{Dry: true, Bundle: []bundleFile{}}, nil)
	if e != nil {
		return e
	}
	if !slices.Contains([]string{"22.04", "24.04"}, state.Ubuntu) || !slices.Contains([]string{"linux/amd64", "linux/arm64"}, state.Platform) {
		return errors.New("need a supported Ubuntu target")
	}
	if e = localDocker(ctx); e != nil {
		return e
	}
	for idx, ref := range images {
		if !imageRef.MatchString(ref) {
			return errors.New("invalid image reference")
		}
		if strings.HasPrefix(ref, "sha256:") {
			if imageID(ctx, ref, state.Platform) != ref {
				return fmt.Errorf("missing %s image %s", state.Platform, ref)
			}
			continue
		}
		source := ref
		if ref == "caddy:2-alpine" && imageID(ctx, ref, state.Platform) == "" {
			source = caddyPinned
		}
		id, err := resolveImage(ctx, os.Stderr, "Downloading image", source, state.Platform, publicImage(source), false)
		if err != nil {
			return err
		}
		if source != ref {
			if _, err = dockerOutput(ctx, "image", "tag", id, ref); err != nil {
				return err
			}
		}
		if strings.Contains(ref, "@sha256:") {
			images[idx] = id
		}
	}
	tmp, e := os.MkdirTemp("", "glx-debs-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	name := "glx-debs-" + strings.ToLower(rand.Text())
	base := map[string]string{
		"22.04": "library/ubuntu@sha256:f8094bc50f643efc04935a4bc01e4050c7e117cfaefc6653c8215aa876f7762f",
		"24.04": "library/ubuntu@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09",
	}
	id, err := resolveImage(ctx, os.Stderr, "Downloading image", base[state.Ubuntu], state.Platform, true, false)
	if err != nil {
		return err
	}
	script := `set -eu
mkdir -p /tmp/bundle/partial
fetch() {
 set -- "$@" -o Acquire::http::Timeout=12 -o Acquire::https::Timeout=12 -o Acquire::Languages=none
 apt-get "$@" -o Acquire::Retries=1 -o APT::Update::Error-Mode=any update &&
 apt-get "$@" --download-only --reinstall --yes --no-install-recommends -o Dir::Cache::archives=/tmp/bundle install docker.io docker-compose-v2 curl ca-certificates systemd-timesyncd
}
fetch && exit 0
# Minimal Ubuntu images have no CA bundle. Bootstrap it through APT's
# signed package indexes before trying HTTPS mirrors.
. /etc/os-release
if ! test -s /etc/ssl/certs/ca-certificates.crt; then
 for base do
  echo "deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] http://${base#https://} $VERSION_CODENAME main" >/tmp/ubuntu.list
  apt-get -o Acquire::http::Timeout=8 -o Dir::Etc::sourcelist=/tmp/ubuntu.list -o Dir::Etc::sourceparts=- -o APT::Update::Error-Mode=any update &&
  apt-get -o Acquire::http::Timeout=8 -o Dir::Etc::sourcelist=/tmp/ubuntu.list -o Dir::Etc::sourceparts=- --no-install-recommends -y install ca-certificates && break
 done
fi
for base do
 for suffix in '' -updates -security; do
  echo "deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] $base $VERSION_CODENAME$suffix main restricted universe multiverse"
 done >/tmp/ubuntu.list
 fetch -o Dir::Etc::sourcelist=/tmp/ubuntu.list -o Dir::Etc::sourceparts=- && exit 0
done
exit 1
`
	args := []string{"run", "--name", name, "--platform", state.Platform, "--pull", "never", "--security-opt", "no-new-privileges", id, "sh", "-ec", script, "bundle"}
	if state.Platform == "linux/amd64" {
		args = append(args, acquire.Bases("ubuntu")...)
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	meter := console.Start(os.Stderr, "Preparing Ubuntu packages")
	defer meter.Close()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = exec.CommandContext(cleanup, "docker", "container", "rm", "--force", name).Run()
	}()
	if e = cmd.Run(); e != nil {
		return fmt.Errorf("download Ubuntu prerequisites: %w", e)
	}
	if _, e = dockerOutput(ctx, "cp", name+":/tmp/bundle/.", tmp); e != nil {
		return e
	}
	meter.Finish(true)
	return prepareBundle(ctx, dir, tmp, images)
}
