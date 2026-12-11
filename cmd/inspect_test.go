package cmd

import (
	"slices"
	"strings"
	"testing"

	clabconstants "github.com/srl-labs/containerlab/constants"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
)

func TestLogicalNodeContainers(t *testing.T) {
	ctr := func(lab, name, root string, internal bool, ip string) clabruntime.GenericContainer {
		labels := map[string]string{
			clabconstants.Containerlab: lab,
			clabconstants.NodeName:     name,
		}
		if root != "" {
			labels[clabconstants.RootNodeName] = root
		}

		if internal {
			labels[clabconstants.InternalNode] = "true"
		}

		return clabruntime.GenericContainer{
			Names:           []string{"clab-" + lab + "-" + name},
			Labels:          labels,
			NetworkSettings: clabruntime.GenericMgmtIPs{IPv4addr: ip},
		}
	}

	tool := ctr("lab1", "", "", false, "10.0.0.9")
	tool.Labels[clabconstants.ToolType] = "sshx"

	got := logicalNodeContainers([]clabruntime.GenericContainer{
		tool,
		// internal node without a root node.
		ctr("lab1", "tailscale", "", true, "10.0.0.8"),
		ctr("lab1", "linux", "", false, "10.0.0.1"),
		// SR Linux node with a netns holder.
		ctr("lab1", "srl", "", false, ""),
		ctr("lab1", "srl-netns", "srl", true, "10.0.0.2"),
		// distributed SR-SIM node.
		ctr("lab1", "sr-1", "sr", false, ""),
		ctr("lab1", "sr-b", "sr", false, ""),
		ctr("lab1", "sr-a", "sr", false, ""),
		ctr("lab1", "sr-netns", "sr", true, "10.0.0.3"),
		// distributed SR-SIM node without CPM A, and a node name shared with lab1.
		ctr("lab2", "sr-1", "sr", false, ""),
		ctr("lab2", "sr-b", "sr", false, ""),
		ctr("lab2", "sr-netns", "sr", true, "10.0.0.4"),
		ctr("lab2", "linux", "", false, "10.0.0.5"),
	})

	want := []string{
		"clab-lab1-linux 10.0.0.1",
		"clab-lab1-srl 10.0.0.2",
		"clab-lab1-sr-a 10.0.0.3",
		"clab-lab2-sr-b 10.0.0.4",
		"clab-lab2-linux 10.0.0.5",
	}

	gotRows := make([]string, 0, len(got))
	for idx := range got {
		gotRows = append(gotRows, got[idx].Names[0]+" "+got[idx].NetworkSettings.IPv4addr)
	}

	if !slices.Equal(gotRows, want) {
		t.Fatalf("logical node containers mismatch\n got: %v\nwant: %v", gotRows, want)
	}
}

func TestNetns(t *testing.T) {
	ctr := func(id, name, mode string) clabruntime.GenericContainer {
		return clabruntime.GenericContainer{
			Names: []string{name}, ID: id, ShortID: id[:12], NetworkMode: mode,
		}
	}

	containers := []clabruntime.GenericContainer{
		// node joining the namespace of its holder, referenced by ID (docker).
		ctr("aaaaaaaaaaaa1111", "clab-lab1-srl", "container:bbbbbbbbbbbb2222"),
		ctr("bbbbbbbbbbbb2222", "clab-lab1-srl-netns", "clab"),
		// node joining a container by name (user-defined network-mode).
		ctr("cccccccccccc3333", "clab-lab1-sidecar", "container:clab-lab1-linux"),
		ctr("dddddddddddd4444", "clab-lab1-linux", "clab"),
		// node joining a container that is not listed, referenced by its full ID.
		ctr("eeeeeeeeeeee5555", "clab-lab1-ext", "container:"+strings.Repeat("f", 64)),
		// node joining the network namespace at a path (podman).
		ctr("555555555555eeee", "clab-lab1-ns", "ns:/run/netns/blue"),
		ctr("111111111111aaaa", "clab-lab1-host", "host"),
		ctr("222222222222bbbb", "clab-lab1-none", "none"),
		ctr("333333333333cccc", "clab-lab1-own", "clab"),
		// lab runtime containers have no network mode.
		ctr("444444444444dddd", "clab-lab1-c9s", ""),
	}

	resolveNetworkModes(containers)

	if got := containers[0].NetworkMode; got != "container:clab-lab1-srl-netns" {
		t.Fatalf("resolved network mode = %q", got)
	}

	owners := netnsOwnerNames(containers)

	want := []string{
		"clab-lab1-srl|clab-lab1-srl-netns|clab-lab1-srl-netns",
		"clab-lab1-srl-netns|clab-lab1-srl-netns|clab-lab1-srl-netns (holder)",
		"clab-lab1-sidecar|clab-lab1-linux|clab-lab1-linux",
		"clab-lab1-linux|clab-lab1-linux|clab-lab1-linux (holder)",
		"clab-lab1-ext|ffffffffffff|ffffffffffff",
		"clab-lab1-ns|/run/netns/blue|/run/netns/blue",
		"clab-lab1-host|host|host",
		"clab-lab1-none|none|none",
		"clab-lab1-own||-",
		"clab-lab1-c9s||-",
	}

	got := make([]string, 0, len(containers))
	for idx := range containers {
		d := clabtypes.ContainerDetails{
			Name:  containers[idx].Names[0],
			Netns: netnsOf(&containers[idx], owners),
		}
		got = append(got, d.Name+"|"+d.Netns+"|"+netnsCell(&d))
	}

	if !slices.Equal(got, want) {
		t.Fatalf("netns mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestResolveNetworkModesWithKnownContainers(t *testing.T) {
	holderID := strings.Repeat("b", 64)
	node := clabruntime.GenericContainer{
		Names:       []string{"clab-lab1-srl"},
		NetworkMode: "container:" + holderID,
	}
	holder := clabruntime.GenericContainer{
		Names: []string{"clab-lab1-srl-netns"}, ID: holderID, ShortID: holderID[:12],
	}

	// the deploy summary drops the holder, it is only among the known containers.
	containers := []clabruntime.GenericContainer{node}
	resolveNetworkModes(containers, holder)

	if got, want := containers[0].NetworkMode, "container:clab-lab1-srl-netns"; got != want {
		t.Fatalf("network mode = %q, want %q", got, want)
	}
}
