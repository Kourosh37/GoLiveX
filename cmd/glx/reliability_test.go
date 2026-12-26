package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func loadJobs(n int) (config, []*job) {
	c := config{Projects: map[string]project{}}
	jobs := make([]*job, n)
	for i := range jobs {
		name := fmt.Sprintf("app-%05d", i)
		p := project{}
		if i >= 32 {
			p.Depends = []string{jobs[i-32].name}
		}
		c.Projects[name] = p
		jobs[i] = &job{name: name}
	}
	return c, jobs
}
func TestBoundedDeploymentLoad(t *testing.T) {
	c, jobs := loadJobs(4096)
	var running, peak, count atomic.Int32
	status, err := runJobs(t.Context(), c, jobs, 8, func(j *job) error {
		n := running.Add(1)
		defer running.Add(-1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		count.Add(1)
		if j.name == jobs[0].name {
			return errors.New("unavailable")
		}
		return nil
	})
	if err == nil || peak.Load() > 8 || count.Load() != 4096-127 || len(status) != 4096 || !strings.HasPrefix(status[jobs[4064].name], "skipped") {
		t.Fatal(err, peak.Load(), count.Load(), len(status))
	}
	ctx, cancel := context.WithCancel(t.Context())
	count.Store(0)
	_, err = runJobs(ctx, c, jobs, 1, func(*job) error { count.Add(1); cancel(); return nil })
	if !errors.Is(err, context.Canceled) || count.Load() != 1 {
		t.Fatal(err, count.Load())
	}
}
func TestInterruptedChunkStream(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("payload"), 8192)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	part := imageChunk{sum, int64(len(data)), chunkSize}
	if e := cachePut(dir, sum, data); e != nil {
		t.Fatal(e)
	}
	parts := make([]imageChunk, 8)
	for i := range parts {
		parts[i] = part
	}
	art := artifact{Chunks: parts, Size: part.Size * 8, Bytes: part.Bytes * 8, Sum: sum}
	if !verifyCached(t.Context(), dir, art) {
		t.Fatal("valid manifest rejected")
	}
	art.Size++
	if verifyCached(t.Context(), dir, art) {
		t.Fatal("wrong total")
	}
	stream := chunkStream{dir: dir, parts: parts}
	if _, err := io.CopyN(io.Discard, &stream, part.Bytes); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sum), bytes.Repeat([]byte{1}, len(data)), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, &stream); n != 0 || err == nil {
		t.Fatal("corrupt bytes sent", n, err)
	}
	if err := cachePut(dir, sum, data); err != nil {
		t.Fatal(err)
	}
	retry := chunkStream{dir: dir, parts: parts[1:]}
	if n, err := io.Copy(io.Discard, &retry); err != nil || n != part.Bytes*7 || cap(retry.buf) != len(data) {
		t.Fatal(n, err, cap(retry.buf))
	}
}
func BenchmarkDeploymentQueue(b *testing.B) {
	c, jobs := loadJobs(4096)
	b.ReportAllocs()
	for b.Loop() {
		if _, e := runJobs(b.Context(), c, jobs, 8, func(*job) error { return nil }); e != nil {
			b.Fatal(e)
		}
	}
}
func BenchmarkChunkBatch(b *testing.B) {
	dir := b.TempDir()
	data := make([]byte, chunkSize)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if e := cachePut(dir, sum, data); e != nil {
		b.Fatal(e)
	}
	parts := make([]imageChunk, 8)
	for i := range parts {
		parts[i] = imageChunk{sum, chunkSize, chunkSize}
	}
	b.SetBytes(8 * chunkSize)
	b.ReportAllocs()
	for b.Loop() {
		s := chunkStream{dir: dir, parts: parts}
		if _, e := io.Copy(io.Discard, &s); e != nil {
			b.Fatal(e)
		}
	}
}
