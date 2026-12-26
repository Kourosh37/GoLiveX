package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Accept Compose short syntax and a strict subset of its long form.
type conditions map[string]struct{ Condition string }

func (d *conditions) UnmarshalYAML(n *yaml.Node) error {
	*d = conditions{}
	if n.Kind == yaml.SequenceNode {
		var names []string
		if e := n.Decode(&names); e != nil {
			return e
		}
		for _, name := range names {
			(*d)[name] = struct{ Condition string }{"service_started"}
		}
		return nil
	}
	var raw map[string]map[string]string
	if e := n.Decode(&raw); e != nil {
		return e
	}
	for name, v := range raw {
		if len(v) != 1 || !slices.Contains([]string{"service_healthy", "service_started", "service_completed_successfully"}, v["condition"]) {
			return errors.New("depends_on supports only a Compose condition")
		}
		(*d)[name] = struct{ Condition string }{v["condition"]}
	}
	return nil
}

type stackNetwork struct {
	External bool   `yaml:"external,omitempty"`
	Internal bool   `yaml:"internal,omitempty"`
	Name     string `yaml:"name,omitempty"`
}
type attachments map[string]any

func (a *attachments) UnmarshalYAML(n *yaml.Node) error {
	*a = attachments{}
	if n.Kind == yaml.SequenceNode {
		var names []string
		if e := n.Decode(&names); e != nil {
			return e
		}
		for _, name := range names {
			(*a)[name] = nil
		}
	} else {
		var m map[string]any
		if e := n.Decode(&m); e != nil {
			return e
		}
		for key, v := range m {
			if v != nil {
				return errors.New("only plain network attachments allowed")
			}
			(*a)[key] = nil
		}
	}
	return nil
}

var durationSetting = regexp.MustCompile(`^[1-9][0-9]*(ms|s|m|h)$`)

func (p production) validateGraph() error {
	for key, n := range p.Networks {
		if !legacyName.MatchString(key) || key == "edge" || key == "default" || strings.HasPrefix(key, "glx-") || n.External && (n.Internal || !legacyName.MatchString(n.Name) || strings.HasPrefix(n.Name, "glx-") || slices.Contains([]string{"host", "none", "bridge"}, n.Name)) || !n.External && n.Name != "" {
			return fmt.Errorf("unsafe or reserved network %q", key)
		}
	}
	visited := map[string]int{}
	var visit func(string) error
	visit = func(name string) error {
		if visited[name] == 1 {
			return fmt.Errorf("dependency cycle at %s", name)
		}
		if visited[name] == 2 {
			return nil
		}
		visited[name] = 1
		s := p.Services[name]
		for key := range s.Networks {
			if _, ok := p.Networks[key]; !ok {
				return fmt.Errorf("%s: undeclared network %s", name, key)
			}
		}
		if s.StopGrace != "" && !durationSetting.MatchString(s.StopGrace) {
			return fmt.Errorf("%s: invalid stop_grace_period", name)
		}
		for _, mount := range s.Tmpfs {
			if mount != "/tmp" && mount != "/run" {
				return fmt.Errorf("%s: tmpfs must be /tmp or /run", name)
			}
		}
		for dep, rule := range s.Depends {
			target, ok := p.Services[dep]
			if !ok {
				return fmt.Errorf("%s: missing dependency %s", name, dep)
			}
			if rule.Condition == "service_completed_successfully" {
				if target.Restart != "" && target.Restart != "no" {
					return fmt.Errorf("%s: completed jobs cannot restart", dep)
				}
				target.Labels = map[string]string{"io.golivex.job": "completion"}
				p.Services[dep] = target
			}
			if e := visit(dep); e != nil {
				return e
			}
		}
		visited[name] = 2
		return nil
	}
	for name, s := range p.Services {
		if len(s.Labels) > 0 {
			return fmt.Errorf("%s: reserved service labels", name)
		}
	}
	for name := range p.Services {
		if e := visit(name); e != nil {
			return e
		}
	}
	return nil
}
