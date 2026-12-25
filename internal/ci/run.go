package ci

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Options struct {
	Full, Offline, Verbose, Retry, NoCache, Parallel, Dry, Smart bool
	Stage, Step                                                  string
}

func selectStages(p Pipeline, o Options, prev Record) ([]Stage, error) {
	if o.Retry {
		if prev.Status != "failed" || prev.FailedStage == "" {
			return nil, errors.New("retry needs a failed step from the latest run")
		}
		for i, s := range p.Stages {
			if s.Name == prev.FailedStage {
				if s.Parallel {
					var steps []Step
					for _, st := range s.Steps {
						if contains(prev.Failed, st.Name) {
							steps = append(steps, st)
						}
					}
					if len(steps) == 0 {
						return nil, errors.New("failed steps changed; run full CI")
					}
					p.Stages[i].Steps = steps
				}
				return p.Stages, nil
			}
		}
		return nil, errors.New("failed stage is missing")
	}
	if o.Stage == "" && o.Step == "" {
		return p.Stages, nil
	}
	var result []Stage
	for i, s := range p.Stages {
		if o.Stage != "" && !strings.EqualFold(o.Stage, s.Name) {
			continue
		}
		if o.Step == "" {
			return p.Stages[:i+1], nil
		}
		for j, st := range s.Steps {
			if !strings.EqualFold(st.Name, o.Step) {
				continue
			}
			if result != nil {
				return nil, errors.New("ambiguous step; specify --stage")
			}
			result = append([]Stage(nil), p.Stages[:i+1]...)
			if s.Parallel {
				result[i].Steps = []Step{st}
			} else {
				result[i].Steps = s.Steps[:j+1]
			}
		}
	}
	if result == nil {
		return nil, errors.New("no matching stage or step")
	}
	return result, nil
}

func (d *engine) stage(ctx context.Context, s Stage) []string {
	ctx, abort := context.WithCancel(ctx)
	defer abort()
	var mu sync.Mutex
	var failures []string
	var wg sync.WaitGroup
	// Parallel steps are independent. Bound concurrency to protect small hosts.
	slots := make(chan struct{}, 4)
	run := func(st Step) {
		defer wg.Done()
		defer func() { <-slots }()
		timeout := st.Timeout
		if timeout == "" {
			timeout = d.p.Timeout
		}
		limit, _ := time.ParseDuration(timeout)
		stepCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		start := time.Now()
		name := s.Name + "/" + st.Name
		d.out.line("› " + name)
		_, err := d.docker(stepCtx, name, "exec", "-w", "/work", d.id, "/bin/sh", "-ec", st.Run)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				// Docker exec has no per-process stop API. Cancel sibling checks so cleanup
				// can stop the runner immediately and retry the whole interrupted stage.
				abort()
			}
			mu.Lock()
			failures = append(failures, st.Name)
			mu.Unlock()
			d.out.line(err.Error())
		}
		d.out.finish(name, start, err)
	}
	for _, st := range s.Steps {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		if s.Parallel {
			go run(st)
		} else {
			run(st)
			if len(failures) > 0 {
				break
			}
		}
	}
	wg.Wait()
	if ctx.Err() != nil {
		failures = nil
		for _, st := range s.Steps {
			failures = append(failures, st.Name)
		}
	}
	return failures
}

func Run(ctx context.Context, name, dir string, o Options) (err error) {
	start := time.Now()
	temp, e := os.MkdirTemp("", "glx-ci-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temp)
	work := filepath.Join(temp, "src")
	if e = os.Mkdir(work, 0700); e != nil {
		return e
	}
	files := map[string]string{}
	hash, e := capture(ctx, dir, work, files)
	if e != nil {
		return e
	}
	data, e := os.ReadFile(filepath.Join(work, File))
	if e != nil {
		return fmt.Errorf("%s: run glx ci init first: %w", name, e)
	}
	p, e := Parse(data)
	if e != nil {
		return e
	}
	s, e := storage(dir)
	if e != nil {
		return e
	}
	var prev Record
	if o.Smart || o.Retry {
		records, e := s.records()
		if e != nil {
			return e
		}
		if len(records) > 0 {
			prev = records[0]
		}
		if o.Retry && hash != prev.Source {
			return errors.New("source changed or no previous run; run full CI")
		}
	}
	stages, e := selectStages(p, o, prev)
	if e != nil {
		return e
	}
	out := &output{prefix: "[" + name + "] ", verbose: o.Verbose, start: start}
	d, e := newEngine(p, o, out, work, s.Key, hash)
	if e != nil {
		return e
	}
	r := Record{ID: newID(), files: files, Source: hash, Full: !o.Retry && o.Stage == "" && o.Step == "", Status: "failed"}
	r.Commit, _ = git(ctx, dir, "rev-parse", "HEAD")
	r.Branch, _ = git(ctx, dir, "branch", "--show-current")
	if r.Commit != "" {
		out.line(fmt.Sprintf("Local CI · %s %.12s · source %.12s", r.Branch, r.Commit, hash))
	} else {
		out.line(fmt.Sprintf("Local CI · source %.12s", hash))
	}
	for _, stage := range stages {
		out.total += len(stage.Steps)
		if o.Dry {
			for _, st := range stage.Steps {
				out.line("  " + stage.Name + "/" + st.Name)
			}
		}
	}
	if o.Dry {
		out.line("Dry run · " + d.runner.Image)
		return nil
	}
	if !o.Parallel {
		defer out.spinner()()
	}
	defer func() {
		if cleanup := d.close(); cleanup != nil {
			err = errors.Join(err, cleanup)
		}
		if ctx.Err() != nil {
			r.Status = "cancelled"
			err = ctx.Err()
		} else if err == nil && r.Status != "cached" {
			r.Status = "passed"
		}
		r.Elapsed = time.Since(start).Round(time.Millisecond).String()
		out.line(r.Status + " · " + r.Elapsed + " · " + r.ID)
		if r.Status != "cached" {
			err = errors.Join(err, s.save(r, out.log.Bytes()))
		}
	}()
	prep, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if p.Dockerfile != "" {
		out.line("Preparing " + p.Dockerfile)
	} else {
		out.line("Preparing " + d.runner.Image)
	}
	if r.Environment, err = d.prepare(prep); err != nil {
		return err
	}
	if o.Retry && r.Environment != prev.Environment {
		return errors.New("runner or network mode changed; run full CI")
	}
	if o.Smart && prev.Status == "passed" && prev.Full && hash == prev.Source && prev.Environment == r.Environment {
		out.line("Reusing successful full run " + prev.ID)
		r.ID = prev.ID
		r.Status = "cached"
		return nil
	}
	if err = d.start(prep); err != nil {
		return err
	}
	for _, stage := range stages {
		r.Failed = d.stage(ctx, stage)
		if len(r.Failed) > 0 {
			r.FailedStage = stage.Name
			return fmt.Errorf("%s failed: %s", stage.Name, strings.Join(r.Failed, ", "))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}
