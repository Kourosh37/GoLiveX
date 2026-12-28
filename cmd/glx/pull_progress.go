package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/Kourosh37/GoLiveX/internal/acquire"
	"github.com/Kourosh37/GoLiveX/internal/console"
	"github.com/creack/pty"
)

// Docker only prints byte counters on a terminal. Preserve the CLI's context,
// credential helpers and registry selection. Never echo raw subprocess output.
func resolveImage(ctx context.Context, out io.Writer, label, ref, platform string, public, offline bool) (string, error) {
	meter := console.Start(out, label)
	defer meter.Close()
	run := func(ctx context.Context, args ...string) (string, error) {
		if meter == nil || len(args) == 0 || args[0] != "pull" {
			return acquire.Docker(ctx, args...)
		}
		master, slave, err := pty.Open()
		if err != nil {
			return acquire.Docker(ctx, args...)
		}

		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdout = slave
		err = cmd.Start()
		slave.Close()
		if err != nil {
			master.Close()
			return "", err
		}
		meter.Set(label, 0, 0)
		layers := layerProgress{}
		scan := bufio.NewScanner(master)
		scan.Split(pullFrame)
		for scan.Scan() {
			layers.display(meter, scan.Text())
		}
		master.Close()
		return "", cmd.Wait()
	}
	id, err := acquire.Resolve(ctx, run, ref, platform, public, offline)
	meter.Finish(err == nil)
	return id, err
}

func pullFrame(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		if b == '\r' || b == '\n' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

type layerProgress map[string][2]int64

func (layers layerProgress) display(meter *console.Progress, line string) {
	if n, total := layers.update(line); total > 0 {
		meter.Bytes("Downloading layers", transferSize(n)+" / "+transferSize(total), n, total)
	}
}

var pullLine = regexp.MustCompile(`^([a-f0-9]{12,64}): (?:Downloading +(?:\[[^]]*\] *)?([0-9.]+)([kKMGT]?B) */ *([0-9.]+)([kKMGT]?B)|(Download complete|Pull complete)) *$`)

func dockerBytes(number, unit string) int64 {
	n, e := strconv.ParseFloat(number, 64)
	if e != nil || n < 0 || n > 1e6 {
		return 0
	}
	return int64(n * map[string]float64{"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}[strings.ToUpper(unit)])
}

// Layer updates are cumulative and may be interleaved or repeated.
func (layers layerProgress) update(line string) (int64, int64) {
	match := pullLine.FindStringSubmatch(line)
	if match == nil {
		return 0, 0
	}
	id := match[1]
	previous := layers[id]
	next := previous
	if match[6] != "" {
		next[0] = next[1]
	} else {
		next[1] = dockerBytes(match[4], match[5])
		next[0] = min(next[1], max(previous[0], dockerBytes(match[2], match[3])))
	}
	if next[1] <= 0 || previous == next {
		return 0, 0
	}
	layers[id] = next
	var n, total int64
	for _, l := range layers {
		n += l[0]
		total += l[1]
	}
	return n, total
}

// Preload literal public bases into the default BuildKit driver's local store.
// Leave variables, platform overrides, stage names and private registries to BuildKit.
func prepareBaseImages(ctx context.Context, file, platform string) error {
	f, e := os.Open(file)
	if e != nil {
		return e
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	aliases := map[string]bool{}
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		ref := fields[1]
		if len(fields) >= 4 && strings.EqualFold(fields[2], "AS") {
			aliases[strings.ToLower(fields[3])] = true
		}
		if ref == "scratch" || aliases[strings.ToLower(ref)] || !acquire.Mirrorable(ref) {
			continue
		}
		if _, err := resolveImage(ctx, os.Stderr, "Base image · "+ref, ref, platform, false, false); err != nil {
			// BuildKit may have its own registry or content store.
			return ctx.Err()
		}
	}
	return ctx.Err()
}
