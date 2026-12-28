package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/console"
)

// BuildKit emits raw command output and environment data as well as status.
// Forward only known operation types, counters and cache hits.
type buildProgress struct {
	meter   *console.Progress
	out     io.Writer
	pending []byte
	done    map[string]bool
}

var buildStep = regexp.MustCompile(`^\[(?:[a-zA-Z0-9_-]+ )?([0-9]+/[0-9]+)\] (RUN|COPY|WORKDIR|ADD)\b`)

func (p *buildProgress) Write(data []byte) (int, error) {
	n := len(data)
	for len(data) > 0 {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		if len(p.pending)+len(line) < 1<<20 {
			p.pending = append(p.pending, line...)
		}
		if !found {
			break
		}
		p.event(p.pending)
		p.pending = p.pending[:0]
		data = rest
	}
	return n, nil
}
func (p *buildProgress) event(data []byte) {
	var event struct {
		Vertexes []struct {
			Digest, Name, Started, Completed, Error string
			Cached                                  bool
		}
		Statuses []struct {
			ID, Completed  string
			Current, Total int64
		}
	}
	if json.Unmarshal(data, &event) != nil {
		return
	}
	for _, v := range event.Vertexes {
		if p.done[v.Digest] {
			continue
		}
		if v.Completed == "" {
			if p.meter != nil && v.Started != "" {
				if m := buildStep.FindStringSubmatch(v.Name); m != nil {
					p.meter.Set("Building · "+m[1]+" "+m[2], 0, 0)
				}
			}
			continue
		}
		p.done[v.Digest] = true
		if m := buildStep.FindStringSubmatch(v.Name); m != nil {
			state := "complete"
			if v.Cached {
				state = "cached"
			}
			if v.Error != "" {
				state = "failed"
			}
			if p.meter != nil {
				p.meter.Set("Build · "+m[1]+" "+m[2]+" · "+state, 0, 0)
				continue
			}
			fmt.Fprintf(p.out, "  BuildKit · %s %s · %s\n", m[1], m[2], state)
		}
	}
	for _, v := range event.Statuses {
		if p.meter != nil && v.Current > 0 && (strings.HasPrefix(v.ID, "transferring context") || digestID.MatchString(v.ID)) {
			label := "Downloading layer"
			if strings.HasPrefix(v.ID, "transferring context") {
				label = "Sending context"
			}
			total := v.Total
			if total <= 0 && v.Completed != "" {
				total = v.Current
			}
			m := downloadMeter{total: total, received: v.Current}
			p.meter.Bytes(label, m.sizes(), v.Current, total)
		}
		if p.meter == nil && strings.HasPrefix(v.ID, "transferring context") && v.Completed != "" && v.Current > 0 {
			fmt.Fprintf(p.out, "  Context transferred · %d bytes\n", v.Current)
		}
	}
}

// An image index has one manifest per platform. Count compressed blobs only
// once across images. Existing local layers can reduce the actual transfer.
type imageManifest struct {
	Manifests []struct {
		Digest   string
		Platform struct{ OS, Architecture string }
	}
	Layers []struct {
		Digest string
		Size   int64
	}
}

var digestID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func manifestBytes(ref, arch string, seen map[string]bool, load func(string) (string, error)) (int64, bool) {
	raw, e := load(ref)
	if e != nil {
		return 0, false
	}
	var m imageManifest
	if json.Unmarshal([]byte(raw), &m) != nil {
		return 0, false
	}
	if len(m.Manifests) > 0 {
		for _, item := range m.Manifests {
			if item.Platform.OS != "linux" || item.Platform.Architecture != arch || !digestID.MatchString(item.Digest) {
				continue
			}
			repo, _, _ := strings.Cut(ref, ":")
			raw, e = load(repo + "@" + item.Digest)
			if e != nil || json.Unmarshal([]byte(raw), &m) != nil {
				return 0, false
			}
			break
		}
	}
	if len(m.Layers) == 0 {
		return 0, false
	}
	var total int64
	for _, l := range m.Layers {
		if l.Size < 0 || !digestID.MatchString(l.Digest) {
			return 0, false
		}
		if !seen[l.Digest] {
			total += l.Size
			seen[l.Digest] = true
		}
	}
	return total, true
}

func (d dialogue) imageEstimate(ctx context.Context, images []string) error {
	fmt.Fprintln(d.out, "GoLiveX can query registry manifests for compressed layer estimates. This sends image references and may use your configured registry credentials.")
	if e := d.approve(ctx, "Check image download sizes before pulling?"); e != nil {
		if errors.Is(e, errDeclined) {
			fmt.Fprintln(d.out, "Estimate skipped. Download size unknown.")
			return nil
		}
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	arch, e := dockerOutput(ctx, "version", "--format", "{{.Server.Arch}}")
	if e != nil {
		return e
	}
	seen := map[string]bool{}
	var sum int64
	complete := true
	for _, image := range images {
		size, ok := manifestBytes(image, arch, seen, func(ref string) (string, error) {
			return dockerOutput(ctx, "buildx", "imagetools", "inspect", "--raw", ref)
		})
		if !ok {
			complete = false
			fmt.Fprintln(d.out, "  Size unavailable ·", image)
			continue
		}
		sum += size
		fmt.Fprintf(d.out, "  %s · %.2f MiB additional layers\n", image, float64(size)/(1<<20))
	}
	if complete {
		fmt.Fprintf(d.out, "Estimated compressed layers · %d bytes (%.2f MiB), before local cache reuse. Extraction needs additional disk space.\n", sum, float64(sum)/(1<<20))
	}
	return nil
}
