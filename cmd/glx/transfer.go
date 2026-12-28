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
	"sync"
	"time"

	"github.com/Kourosh37/GoLiveX/internal/console"
)

// SSH processes are ephemeral. Cache a compressed helper for chunk operations.
var transferHelper = sync.OnceValue(func() string {
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, _ = io.WriteString(writer, hostScript+"\n"+deployScript+"\nserve()\n")
	_ = writer.Close()
	return buf.String()
})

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
	dir             string
	raw, compressed bytes.Buffer
	zip             *gzip.Writer
	art             artifact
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
	buf := &w.compressed
	buf.Reset()
	if w.zip == nil {
		w.zip, _ = gzip.NewWriterLevel(buf, gzip.BestSpeed)
	} else {
		w.zip.Reset(buf)
	}
	zip := w.zip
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
		independent := header.Size >= 256<<10 || header.Size > 0 && (strings.HasPrefix(header.Name, "blobs/sha256/") || strings.HasSuffix(header.Name, "/layer.tar"))
		if independent {
			if e = w.flush(); e != nil {
				return artifact{}, e
			}
		}
		if _, e = io.Copy(io.Discard, tr); e != nil {
			return artifact{}, e
		}
		if independent {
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

// A batch uses one reusable compressed chunk buffer regardless of batch length.
type chunkStream struct {
	dir     string
	parts   []imageChunk
	buf     []byte
	current []byte
	err     error
}

func (s *chunkStream) load(part imageChunk) error {
	if !hashName.MatchString(part.Sum) || part.Bytes < 1 || part.Bytes > 5<<20 || part.Size < 1 || part.Size > chunkSize {
		return errors.New("invalid cached chunk metadata")
	}
	path := filepath.Join(s.dir, part.Sum)
	info, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() || info.Size() != part.Bytes {
		return errors.New("local chunk size changed. Re-run deploy --resume")
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	if int64(cap(s.buf)) < part.Bytes {
		s.buf = make([]byte, part.Bytes)
	}
	s.current = s.buf[:part.Bytes]
	if _, e = io.ReadFull(f, s.current); e != nil {
		return e
	}
	if fmt.Sprintf("%x", sha256.Sum256(s.current)) != part.Sum {
		return errors.New("local chunk corrupted. Re-run deploy --resume")
	}
	return nil
}
func (s *chunkStream) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if len(s.current) == 0 {
		if len(s.parts) == 0 {
			return 0, io.EOF
		}
		if s.err = s.load(s.parts[0]); s.err != nil {
			return 0, s.err
		}
		s.parts = s.parts[1:]
	}
	n := copy(p, s.current)
	s.current = s.current[n:]
	return n, nil
}

func (j *job) upload(ctx context.Context, s connection, a artifact) error {
	dir, e := cacheDir()
	if e != nil {
		return e
	}
	r := j.req
	r.Upload = a
	var buffer []byte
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
		meter := console.Start(os.Stderr, "Sending · "+j.name)
		if meter == nil {
			fmt.Fprintf(os.Stderr, "%s · %d/%d chunks to upload · %d bytes remaining · %d bytes reused\n", j.name, len(missing), len(a.Chunks), size, a.Bytes-size)
		}
		progress := &uploadProgress{meter: meter, name: j.name, start: time.Now(), total: size}
		e = nil
		for len(missing) > 0 {
			// Bound the batch by bytes so small OCI layers share one SSH request.
			n := 1
			for size := missing[0].Bytes; n < len(missing) && n < 128 && size+missing[n].Bytes <= 8*chunkSize; n++ {
				size += missing[n].Bytes
			}
			body := chunkStream{dir: dir, parts: missing[:n], buf: buffer}
			batch := r
			batch.Upload.Chunks = missing[:n]
			_, e = s.call(ctx, "chunks", batch, io.TeeReader(&body, progress))
			buffer = body.buf
			if body.err != nil {
				meter.Close()
				return body.err
			}
			if e != nil {
				break
			}
			missing = missing[n:]
		}
		meter.Finish(e == nil && size > 0)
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
			if json.Unmarshal(b, &a) == nil && a.ID == id && verifyCached(ctx, dir, a) {
				if !console.Interactive(os.Stderr) {
					fmt.Fprintln(os.Stderr, "Reusing verified local archive", id)
				}
				return a, nil
			}
			if ctx.Err() != nil {
				return artifact{}, ctx.Err()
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

func verifyCached(ctx context.Context, dir string, a artifact) bool {
	if !hashName.MatchString(a.Sum) || len(a.Chunks) == 0 || len(a.Chunks) > 100000 {
		return false
	}
	var size, compressed int64
	seen := map[string]imageChunk{}
	stream := chunkStream{dir: dir}
	for _, part := range a.Chunks {
		if ctx.Err() != nil {
			return false
		}
		if old, ok := seen[part.Sum]; ok {
			if old != part {
				return false
			}
		} else {
			if stream.load(part) != nil {
				return false
			}
			seen[part.Sum] = part
		}
		size += part.Size
		compressed += part.Bytes
	}
	return size == a.Size && compressed == a.Bytes
}
