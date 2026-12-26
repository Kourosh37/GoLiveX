package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

type hostInventory struct {
	NoDocker                              bool
	Proxies                               []string
	Busy                                  float64
	RAM, Swap, SwapFree, Disk, DockerFree int64
	Ports                                 map[string]string
	Containers                            []struct{ Name, Project, Service, Owner, Status string }
	Networks, Volumes, Usage, DockerUsage []string
}
type estimate struct {
	MemoryMiB, DiskMiB int
	CPUs               float64
	Basis              string
}

func (p reviewProject) estimate() estimate {
	v := p.cfg.Projects[p.name]
	a := estimate{v.Memory, v.Disk, v.CPU, "workspace budgets"}
	var mem int
	for _, s := range p.stack.Services {
		switch strings.Split(s.Image, ":")[0] {
		case "postgres", "mysql", "mariadb", "mongo", "rabbitmq":
			mem += 512
		case "redis", "nginx", "caddy":
			mem += 128
		case "elasticsearch":
			mem += 2048
		default:
			mem += 256
		}
	}
	if a.MemoryMiB == 0 {
		a.MemoryMiB = mem
		a.Basis = "includes service defaults"
	}
	if a.DiskMiB == 0 {
		a.DiskMiB = len(p.stack.Services) * 512
		a.Basis = "includes service defaults"
	}
	if a.CPUs == 0 {
		a.CPUs = float64(len(p.stack.Services)) * .25
		a.Basis = "includes service defaults"
	}
	return a
}
func inventoryCommand(ctx context.Context, file *string, action string) *cobra.Command {
	var asJSON, plan bool
	cmd := command(action, "Inspect host resources and Docker inventory over SSH", "server "+action, nil)
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print a structured report")
	if action == "capacity" {
		cmd.Flags().BoolVar(&plan, "plan", false, "Compare full workspace estimates against current headroom")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		c, e := load(*file)
		if e != nil {
			return e
		}
		s, e := connect(c, *file)
		if e != nil {
			return e
		}
		st, e := s.call(ctx, "scan", rollout{Roots: makeRequest(c, "").Dirs}, nil)
		if e != nil {
			return e
		}
		type measured struct {
			hostInventory
			CPUs                   int
			AvailableRAM, FreeDisk int64
		}
		data := measured{st.hostInventory, st.CPUs, st.Memory, st.Free}
		estimates := map[string]estimate{}
		order, _ := c.order("", true)
		var total estimate
		if plan {
			for _, n := range order {
				p, e := loadReview(ctx, *file, n, true)
				if e != nil {
					return e
				}
				if p.specErr != nil {
					return fmt.Errorf("%s: %w", n, p.specErr)
				}
				a := p.estimate()
				estimates[n] = a
				total.MemoryMiB += a.MemoryMiB
				total.DiskMiB += a.DiskMiB
				total.CPUs += a.CPUs
			}
		}
		out := cmd.OutOrStdout()
		diskFree := st.Free
		if !st.NoDocker {
			diskFree = min(st.Free, st.DockerFree)
		}
		low := int64(total.MemoryMiB) > st.Memory>>20 || int64(total.DiskMiB) > diskFree>>20 || total.CPUs > float64(st.CPUs)*(1-st.Busy/100)
		if asJSON {
			return json.NewEncoder(out).Encode(map[string]any{"measured": data, "estimates": estimates, "exceeds_headroom": low})
		}
		if st.NoDocker {
			fmt.Fprintln(out, "Docker unavailable · run glx setup. Docker metrics unknown.")
		}
		fmt.Fprintf(out, "Measured · %d CPUs %.1f%% busy · RAM %d/%d MiB available · swap %d/%d MiB available · disk %d/%d MiB free\n", st.CPUs, st.Busy, st.Memory>>20, st.RAM>>20, st.SwapFree>>20, st.Swap>>20, st.Free>>20, st.Disk>>20)
		if !st.NoDocker {
			fmt.Fprintf(out, "Docker filesystem %d MiB free\n", st.DockerFree>>20)
		}
		for _, line := range append(slices.Clone(st.DockerUsage), st.Usage...) {
			fmt.Fprintln(out, " ", line)
		}
		if action == "scan" {
			for _, v := range st.Containers {
				owner := v.Owner
				if owner == "" {
					owner = "unmanaged"
				}
				fmt.Fprintln(out, owner, v.Name, v.Project, v.Service, v.Status)
			}
			fmt.Fprintln(out, "Networks", st.Networks, "Volumes", st.Volumes, "Possible reverse proxies", st.Proxies)
			for _, key := range slices.Sorted(maps.Keys(st.Ports)) {
				fmt.Fprintln(out, key, st.Ports[key])
			}
		}
		if plan {
			fmt.Fprintln(out, "Estimated full workspace demand · running projects may be counted twice")
			for _, name := range order {
				a := estimates[name]
				fmt.Fprintf(out, "%s · %.2f CPUs · %d MiB RAM · %d MiB disk · %s\n", name, a.CPUs, a.MemoryMiB, a.DiskMiB, a.Basis)
			}
			fmt.Fprintf(out, "Projected headroom · %.2f CPUs · %d MiB RAM · %d MiB disk\n", float64(st.CPUs)*(1-st.Busy/100)-total.CPUs, (st.Memory>>20)-int64(total.MemoryMiB), (diskFree>>20)-int64(total.DiskMiB))
			if low {
				fmt.Fprintln(out, "Warning · estimates exceed current headroom")
			}
		}
		return nil
	}
	return cmd
}
