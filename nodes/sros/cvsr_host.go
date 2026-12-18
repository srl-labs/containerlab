// Copyright 2026 Nokia
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package sros

// Host checks of the nokia_cvsr kind: the cVSR busy-polls its CPUs and needs a few kernel modules
// of the host, none of which can be fixed from the container, so they are reported as warnings.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	clablinks "github.com/srl-labs/containerlab/links"
	clabutils "github.com/srl-labs/containerlab/utils"
)

// cvsrMinMacvlanMTU is the smallest MTU of the interface a macvlan link attaches to, set by the
// VSR CNF guide.
const cvsrMinMacvlanMTU = 9000

var (
	// cvsrSysDevices is the sysfs directory with the CPU and NUMA topology of the host.
	cvsrSysDevices = "/sys/devices/system"

	// cvsrKernelModules are the host kernel modules the cVSR needs. On Ubuntu they are in the
	// linux-modules-extra package.
	cvsrKernelModules = []string{"vrf", "cpuid"}
)

// checkCVSRHost checks the node against the host it deploys on: the control cores against the
// host's hyper-threading, and warns about its cpu-set, deployment model and macvlan links.
func (n *sros) checkCVSRHost(ctx context.Context) error {
	if _, _, err := n.cvsrCPUTuning(hostHyperthreading()); err != nil {
		return fmt.Errorf("node %q: %w", n.Cfg.ShortName, err)
	}

	logger := log.FromContext(ctx).With("node", n.Cfg.ShortName)

	if cpus, err := parseCPUSet(n.Cfg.CPUSet); err == nil {
		for _, w := range cvsrCPUSetWarnings(cpus) {
			logger.Warn(w, "cpu-set", n.Cfg.CPUSet)
		}
	}

	if m := n.Cfg.Env[envVSRDeploymentModel]; m != "" && m != vsrDefaultDeploymentModel {
		logger.Warn("the VSR CNF guide supports only the "+vsrDefaultDeploymentModel+
			" deployment model with Docker and Podman", "model", m)
	}

	for _, ep := range n.Endpoints {
		l, ok := ep.GetLink().(*clablinks.LinkMacVlan)
		if ok && l.MTU > 0 && l.MTU < cvsrMinMacvlanMTU {
			logger.Warn(fmt.Sprintf("the VSR CNF guide requires an MTU of at least %d on the "+
				"interface of a macvlan link, raise the MTU of the host interface",
				cvsrMinMacvlanMTU), "interface", ep.GetIfaceName(), "mtu", l.MTU)
		}
	}

	return nil
}

// warnCVSRKernelModules warns about the kernel modules of the host that the cVSR needs.
func warnCVSRKernelModules() {
	for _, m := range cvsrKernelModules {
		loaded, err := clabutils.IsKernelModuleLoaded(m)
		if err != nil {
			log.Debug("could not check the kernel module", "module", m, "error", err)
			continue
		}

		if !loaded {
			log.Warn("the cVSR needs a kernel module that is not loaded, run 'modprobe "+m+
				"'; on Ubuntu it is in the linux-modules-extra package of the running kernel",
				"module", m)
		}
	}
}

// cvsrCPUSetWarnings returns the problems of a cpu-set on this host: CPUs that are not online,
// CPUs of more than one NUMA node, and hyper-thread siblings left out of the set. Whatever sysfs
// does not tell is not checked.
func cvsrCPUSetWarnings(cpus map[int]struct{}) []string {
	var warnings []string

	ids := slices.Sorted(maps.Keys(cpus))

	if online, err := readCPUList(filepath.Join(cvsrSysDevices, "cpu", "online")); err == nil {
		offline := slices.DeleteFunc(slices.Clone(ids), func(c int) bool {
			_, ok := online[c]
			return ok
		})
		if len(offline) > 0 {
			warnings = append(warnings, fmt.Sprintf("the cpu-set names CPUs that are not "+
				"online on the host: %v", offline))
		}
	}

	nodeLists, _ := filepath.Glob(filepath.Join(cvsrSysDevices, "node", "node*", "cpulist"))

	var numaNodes []string

	for _, f := range nodeLists {
		if list, err := readCPUList(f); err == nil && intersects(list, cpus) {
			numaNodes = append(numaNodes, filepath.Base(filepath.Dir(f)))
		}
	}

	if len(numaNodes) > 1 {
		warnings = append(warnings, fmt.Sprintf("the cpu-set spans the NUMA nodes %v, "+
			"keep a cVSR on one NUMA node", numaNodes))
	}

	var split []int

	for _, c := range ids {
		siblings, err := readCPUList(filepath.Join(cvsrSysDevices, "cpu", fmt.Sprintf("cpu%d", c),
			"topology", "thread_siblings_list"))
		if err == nil && !subset(siblings, cpus) {
			split = append(split, c)
		}
	}

	if len(split) > 0 {
		warnings = append(warnings, fmt.Sprintf("the cpu-set splits hyper-thread siblings, "+
			"CPUs %v have a sibling outside of it; use both threads of every core", split))
	}

	return warnings
}

// hostHyperthreading returns true when the host CPUs have more than one thread per core, which
// makes the cVSR entrypoint count half the CPUs of the cpu-set.
func hostHyperthreading() bool {
	siblings, err := readCPUList(filepath.Join(cvsrSysDevices, "cpu", "cpu0", "topology",
		"thread_siblings_list"))

	return err == nil && len(siblings) > 1
}

// readCPUList reads a sysfs file that holds a cpuset list such as "0-3,8". The list may be empty.
func readCPUList(path string) (map[int]struct{}, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	list := strings.TrimSpace(string(b))
	if list == "" {
		return map[int]struct{}{}, nil
	}

	return parseCPUSet(list)
}

func intersects(a, b map[int]struct{}) bool {
	for c := range a {
		if _, ok := b[c]; ok {
			return true
		}
	}

	return false
}

func subset(a, b map[int]struct{}) bool {
	for c := range a {
		if _, ok := b[c]; !ok {
			return false
		}
	}

	return true
}
