package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type seedDataset struct {
	Apply, Clear string
	Parameters   map[string]string
}

type resetSpec struct {
	Script, Factory   string
	RedisPasswordFile string `yaml:"redis_password_file"`
	Parameters        map[string]string
	Stop              []string `yaml:"stop_services"`
	Redis             []string `yaml:"clear_redis"`
}

var datasetName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
var settingName = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

func validateMaintenance(v databaseSpec, p production) error {
	r := v.Reset
	if r == nil && len(v.Seeds.Datasets) == 0 {
		return nil
	}
	if v.Engine != "postgres" {
		return errors.New("managed datasets and reset require PostgreSQL")
	}
	paths := map[string]bool{}
	scripts := func(params map[string]string, files ...string) error {
		for key, val := range params {
			if !settingName.MatchString(key) || !envName.MatchString(val) {
				return errors.New("expected custom setting app.key mapped to an environment variable")
			}
		}
		for _, file := range files {
			path := filepath.Clean(file)
			if !filepath.IsLocal(file) || filepath.Ext(file) != ".sql" || paths[path] {
				return errors.New("use distinct project-relative .sql files for maintenance")
			}
			paths[path] = true
		}
		return nil
	}
	for name, set := range v.Seeds.Datasets {
		if !datasetName.MatchString(name) {
			return errors.New("invalid dataset name")
		}
		if err := scripts(set.Parameters, set.Apply, set.Clear); err != nil {
			return err
		}
	}
	if r == nil {
		return nil
	}
	if err := scripts(r.Parameters, r.Script); err != nil {
		return err
	}
	if r.Factory != "" {
		if err := scripts(nil, r.Factory); err != nil {
			return err
		}
	}
	if file := r.RedisPasswordFile; file != "" && (len(r.Redis) == 0 || !strings.HasPrefix(file, "/") || strings.Contains(file, "..") || strings.ContainsAny(file, "\n\r\x00")) {
		return errors.New("redis_password_file requires clear_redis and an absolute container path")
	}
	seen := map[string]bool{v.Service: true}
	for _, name := range slices.Concat(r.Stop, r.Redis) {
		if _, ok := p.Services[name]; !ok || seen[name] || strings.HasPrefix(name, "-") {
			return fmt.Errorf("invalid or duplicate maintenance service %q", name)
		}
		seen[name] = true
	}
	return nil
}

func maintenanceSQL(root *os.Root, path string) (string, error) {
	info, err := root.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected regular SQL file")
	}
	f, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil {
		return "", err
	}
	sql := string(data)
	if len(data) > 8<<20 || !utf8.Valid(data) || strings.ContainsRune(sql, 0) || strings.TrimSpace(sql) == "" {
		return "", errors.New("provide UTF-8 SQL up to 8 MiB")
	}
	return sql, nil
}

func (op *operation) prepareMaintenance(dir string, list bool, out io.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	sets := op.DB.Seeds.Datasets
	if op.Action == "reset" {
		r := op.DB.Reset
		if r == nil {
			return errors.New("configure reset.script in glx-deploy.yaml first")
		}
		file := r.Script
		if op.Factory {
			file = r.Factory
			if file == "" {
				return errors.New("configure a separate reset.factory SQL script first")
			}
		}
		op.ResetSQL, err = maintenanceSQL(root, file)
		if err != nil || op.Seed == "" {
			return err
		}
	} else {
		op.Seed = op.ID
		op.ID = ""
	}
	if op.Action == "seed-status" {
		return nil
	}
	names := slices.Sorted(maps.Keys(sets))
	if len(sets) == 0 {
		if op.Action != "seed" {
			return errors.New("configure seeds.datasets with apply and clear scripts first")
		}
		folder, e := root.OpenRoot(op.DB.Seeds.Directory)
		if e != nil {
			return e
		}
		defer folder.Close()
		entries, e := fs.ReadDir(folder.FS(), ".")
		if e != nil {
			return e
		}
		for _, f := range entries {
			if f.Type().IsRegular() && strings.HasSuffix(f.Name(), ".sql") {
				names = append(names, strings.TrimSuffix(f.Name(), ".sql"))
			}
		}
		root = folder
	}
	if list {
		for _, n := range names {
			fmt.Fprintln(out, n)
		}
		return nil
	}
	if op.Action == "seed" && op.Seed == "" && len(names) == 1 {
		op.Seed = names[0]
	}
	if !slices.Contains(names, op.Seed) {
		return fmt.Errorf("select one seed from %v", names)
	}
	set, ok := sets[op.Seed]
	if !ok {
		op.SQL, err = maintenanceSQL(root, op.Seed+".sql")
		return err
	}
	op.SQL, err = maintenanceSQL(root, set.Apply)
	if err == nil {
		op.ClearSQL, err = maintenanceSQL(root, set.Clear)
	}
	return err
}
