package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const chunkSize = 4 << 20

type imageChunk struct {
	Sum         string
	Bytes, Size int64
}

var hashName = regexp.MustCompile("^[0-9a-f]{64}$")

func cacheDir() (string, error) {
	dir, e := os.UserCacheDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(dir, "golivex", "chunks-v1"), nil
}
func cachePut(dir, name string, b []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if old, e := os.ReadFile(path); e == nil && bytes.Equal(old, b) {
		return nil
	}
	f, e := os.CreateTemp(dir, ".partial-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

type chunkWriter struct {
	dir string
	raw bytes.Buffer
	art artifact
}

func (w *chunkWriter) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		take := min(chunkSize-w.raw.Len(), len(b))
		w.raw.Write(b[:take])
		b = b[take:]
		if w.raw.Len() == chunkSize {
			if e := w.flush(); e != nil {
				return n - len(b), e
			}
		}
	}
	return n, nil
}
func (w *chunkWriter) flush() error {
	if w.raw.Len() == 0 {
		return nil
	}
	var buf bytes.Buffer
	zip, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if _, err := zip.Write(w.raw.Bytes()); err != nil {
		return err
	}
	if err := zip.Close(); err != nil {
		return err
	}
	part := imageChunk{fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), int64(buf.Len()), int64(w.raw.Len())}
	if e := cachePut(w.dir, part.Sum, buf.Bytes()); e != nil {
		return e
	}
	w.art.Chunks = append(w.art.Chunks, part)
	w.art.Bytes += part.Bytes
	w.art.Size += part.Size
	w.raw.Reset()
	return nil
}

// Start large tar members at independent boundaries so changed headers and earlier
// layers don't shift chunks in a reusable layer. Preserve the exact save stream.
func splitArchive(src io.Reader, id, dir string) (artifact, error) {
	w := &chunkWriter{dir: dir, art: artifact{ID: id}}
	h := sha256.New()
	stream := io.TeeReader(src, io.MultiWriter(w, h))
	tr := tar.NewReader(stream)
	for {
		header, e := tr.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return artifact{}, e
		}
		if header.Size >= 256<<10 {
			if e = w.flush(); e != nil {
				return artifact{}, e
			}
		}
		if _, e = io.Copy(io.Discard, tr); e != nil {
			return artifact{}, e
		}
		if header.Size >= 256<<10 {
			if e = w.flush(); e != nil {
				return artifact{}, e
			}
		}
	}
	if _, e := io.Copy(io.Discard, stream); e != nil {
		return artifact{}, e
	}
	if e := w.flush(); e != nil {
		return artifact{}, e
	}
	if w.art.Size == 0 {
		return artifact{}, errors.New("empty Docker archive")
	}
	w.art.Sum = fmt.Sprintf("%x", h.Sum(nil))
	return w.art, nil
}
func packImage(ctx context.Context, id, dir string) (artifact, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "image", "save", id)
	stream, e := cmd.StdoutPipe()
	if e != nil {
		return artifact{}, e
	}
	if e = cmd.Start(); e != nil {
		return artifact{}, e
	}
	a, e := splitArchive(stream, id, dir)
	if e != nil {
		cancel()
	}
	if e = errors.Join(e, cmd.Wait()); e != nil {
		return artifact{}, fmt.Errorf("save %s: %w", id, e)
	}
	return a, nil
}

func (j *job) upload(ctx context.Context, s connection, a artifact) error {
	dir, e := cacheDir()
	if e != nil {
		return e
	}
	r := j.req
	r.Upload = a
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			fmt.Fprintf(os.Stderr, "%s · retry %d/2 · rechecking saved chunks\n", j.name, attempt)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second << attempt):
			}
		}
		state, err := s.call(ctx, "missing", r, nil)
		if err != nil {
			e = err
			continue
		}
		if state.Loaded {
			return nil
		}
		var missing []imageChunk
		var size int64
		seen := map[string]bool{}
		for _, p := range a.Chunks {
			if state.Missing[p.Sum] && !seen[p.Sum] {
				seen[p.Sum] = true
				missing = append(missing, p)
				size += p.Bytes
			}
		}
		fmt.Fprintf(os.Stderr, "%s · %d/%d chunks to upload · %d bytes remaining · %d bytes reused\n", j.name, len(missing), len(a.Chunks), size, a.Bytes-size)
		progress := &uploadProgress{name: j.name, start: time.Now(), total: size}
		e = nil
		for len(missing) > 0 {
			n := min(len(missing), 8)
			var body bytes.Buffer
			for _, p := range missing[:n] {
				b, err := os.ReadFile(filepath.Join(dir, p.Sum))
				if err != nil {
					return err
				}
				if fmt.Sprintf("%x", sha256.Sum256(b)) != p.Sum {
					return errors.New("local chunk corrupted. Re-run deploy --resume")
				}
				body.Write(b)
			}
			batch := r
			batch.Upload.Chunks = missing[:n]
			_, e = s.call(ctx, "chunks", batch, io.TeeReader(&body, progress))
			if e != nil {
				break
			}
			missing = missing[n:]
		}
		j.req.Transferred += progress.n
		if e == nil {
			_, e = s.call(ctx, "assemble", r, nil)
		}
		if e == nil {
			return nil
		}
	}
	return e
}

type cacheReport struct {
	Count int
	Bytes int64
}

func localCache(clean bool, days int) (cacheReport, error) {
	var result cacheReport
	dir, e := cacheDir()
	if e != nil {
		return result, e
	}
	entries, e := os.ReadDir(dir)
	if os.IsNotExist(e) {
		return result, nil
	}
	if e != nil {
		return result, e
	}
	for _, f := range entries {
		if !hashName.MatchString(strings.TrimPrefix(f.Name(), "image-")) {
			continue
		}
		st, e := f.Info()
		if e != nil {
			return result, e
		}
		if !st.Mode().IsRegular() || time.Since(st.ModTime()) < time.Duration(days)*24*time.Hour {
			continue
		}
		result.Count++
		result.Bytes += st.Size()
		if clean {
			if e = os.Remove(filepath.Join(dir, f.Name())); e != nil {
				return result, e
			}
		}
	}
	return result, nil
}

// A resume can skip docker save only when all cached members verify against the exact image ID.
func cachedArchive(ctx context.Context, id, dir string, resume bool) (artifact, error) {
	index := "image-" + fingerprint(id)
	if resume {
		if b, e := os.ReadFile(filepath.Join(dir, index)); e == nil {
			var a artifact
			if json.Unmarshal(b, &a) == nil && a.ID == id && len(a.Chunks) > 0 {
				valid := true
				for _, p := range a.Chunks {
					if ctx.Err() != nil {
						return artifact{}, ctx.Err()
					}
					if !hashName.MatchString(p.Sum) {
						valid = false
						break
					}
					data, err := os.ReadFile(filepath.Join(dir, p.Sum))
					if err != nil || p.Bytes != int64(len(data)) || fmt.Sprintf("%x", sha256.Sum256(data)) != p.Sum {
						valid = false
						break
					}
				}
				if valid {
					fmt.Fprintln(os.Stderr, "Reusing verified local archive", id)
					return a, nil
				}
			}
		}
	}
	a, e := packImage(ctx, id, dir)
	if e != nil {
		return a, e
	}
	b, e := json.Marshal(a)
	if e != nil {
		return a, e
	}
	return a, cachePut(dir, index, b)
}
