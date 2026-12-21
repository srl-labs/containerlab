package ovs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	goOvs "github.com/digitalocean/go-openvswitch/ovs"
	clabconstants "github.com/srl-labs/containerlab/constants"
	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
)

func installFakeOVSVsctl(t *testing.T, script string) {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "ovs-vsctl")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

// Two labs may use the same long logical endpoint name on one bridge. Their generated port names
// differ, so endpoint cleanup must use the lab identity as well as the logical name.
func TestRemoveEndpointPortsKeepsOtherLabsGeneratedPorts(t *testing.T) {
	deletions := filepath.Join(t.TempDir(), "deletions")
	t.Setenv("OVS_TEST_DELETIONS", deletions)
	installFakeOVSVsctl(t, `#!/bin/sh
case " $* " in
*" find Interface "*)
    case " $* " in
    *lab-one*) printf 'clab-lab-one\n' ;;
    *) printf 'clab-lab-one\nclab-lab-two\n' ;;
    esac
    ;;
*" list-ports "*) printf 'clab-lab-one\nclab-lab-two\n' ;;
*" del-port "*)
    for port do :; done
    printf '%s\n' "$port" >> "$OVS_TEST_DELETIONS"
    ;;
*)
    printf 'unexpected ovs-vsctl call: %s\n' "$*" >&2
    exit 2
    ;;
esac
`)

	n := new(ovs)
	if err := n.Init(&clabtypes.NodeConfig{
		ShortName: "br-shared",
		Labels:    map[string]string{clabconstants.Containerlab: "lab-one"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := n.removeEndpointPorts("a-logical-name-over-fifteen-characters"); err != nil {
		t.Fatal(err)
	}

	out, err := os.ReadFile(deletions)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Fields(
		string(out),
	), []string{
		"clab-lab-one",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("deleted OVS ports = %v, want only this lab's port %v", got, want)
	}
}

// Inspecting a bridge must not start an ovs-vsctl process per port.
func TestOVSAttachedPortsBatchesInterfaceErrors(t *testing.T) {
	queries := filepath.Join(t.TempDir(), "queries")
	t.Setenv("OVS_TEST_QUERIES", queries)
	installFakeOVSVsctl(t, `#!/bin/sh
case " $* " in
*" list-ports "*) printf 'p1\np2\np3\n' ;;
*" get Interface "*)
    printf '%s\n' "$*" >> "$OVS_TEST_QUERIES"
    printf '[]\n'
    ;;
*" list Interface "*)
    printf '%s\n' "$*" >> "$OVS_TEST_QUERIES"
    printf 'p1,[],system\np2,[],system\np3,[],system\n'
    ;;
*)
    printf 'unexpected ovs-vsctl call: %s\n' "$*" >&2
    exit 2
    ;;
esac
`)

	attached, err := ovsAttachedPorts("br-perf")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"p1", "p2", "p3"}; !slices.Equal(attached, want) {
		t.Fatalf("attached ports = %v, want %v", attached, want)
	}

	out, err := os.ReadFile(queries)
	if err != nil {
		t.Fatal(err)
	}
	queryText := strings.TrimSpace(string(out))
	if queryText == "" {
		t.Fatal("no interface queries were recorded")
	}
	if lines := strings.Split(queryText, "\n"); len(lines) != 1 {
		t.Fatalf(
			"interface inspection made %d ovs-vsctl calls for 3 ports, want one batch call: %v",
			len(lines),
			lines,
		)
	}
}

func TestOVSDeviceMissing(t *testing.T) {
	t.Parallel()

	if !ovsDeviceMissing(
		`"could not open network device clab-deadbeef (No such device)"`,
	) {
		t.Fatal("expected a missing netdev to be detected")
	}
	if ovsDeviceMissing("[]") {
		t.Fatal("a live interface reports an empty error set")
	}
	if !clabAutoPort.MatchString("clab-1f57ad50") {
		t.Fatal("expected a containerlab auto port name to match")
	}
	if clabAutoPort.MatchString("ixr-dut-30-e1-1") {
		t.Fatal("topology interface names are not auto ports")
	}
	if got := ovsMapValue("ixr-dut-30-e1-1"); got != "ixr-dut-30-e1-1" {
		t.Fatalf("ovsMapValue() = %q", got)
	}
	if got := ovsMapValue("has space"); got != `"has space"` {
		t.Fatalf("ovsMapValue() = %q", got)
	}
	if !ovsRowMissing(`ovs-vsctl: no row "clab-deadbeef" in table Interface`) {
		t.Fatal("expected a missing OVS row to be detected")
	}
	if ovsRowMissing("database connection failed") {
		t.Fatal("a database failure is not a missing row")
	}
}

func TestOVSEndpointPortDoesNotAccumulate(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	if _, err := exec.LookPath("ovs-vsctl"); err != nil {
		t.Skip("ovs-vsctl not found")
	}

	// ixr-dut-30-e1-1 is 15 characters, so it is the OVS port name.
	// ixr-dut-30-e1-10 is 16 and is recorded as a clab-* port instead.
	for _, endpoint := range []string{"ixr-dut-30-e1-1", "ixr-dut-30-e1-10"} {
		t.Run(endpoint, func(t *testing.T) {
			assertReattachKeepsOnePort(t, endpoint)
		})
	}
}

func assertReattachKeepsOnePort(t *testing.T, endpoint string) {
	t.Helper()

	bridge := "br-ovs-leak"
	c := goOvs.New()
	_ = c.VSwitch.DeleteBridge(bridge)
	if err := c.VSwitch.AddBridge(bridge); err != nil {
		t.Skipf("ovsdb is not available: %v", err)
	}
	t.Cleanup(func() {
		_ = goOvs.New().VSwitch.DeleteBridge(bridge)
	})

	n := &ovs{}
	if err := n.Init(&clabtypes.NodeConfig{ShortName: bridge}); err != nil {
		t.Fatalf("init: %v", err)
	}
	ep := clablinks.NewEndpointBridge(
		clablinks.NewEndpointGeneric(n, endpoint, nil),
		false,
	)
	if err := n.AddEndpoint(ep); err != nil {
		t.Fatalf("add endpoint: %v", err)
	}

	first, peer := addVethPair(t)
	if err := n.AddLinkToContainer(
		context.Background(),
		first,
		clablinks.SetNameMACAndUpInterface(context.Background(), first, ep),
	); err != nil {
		t.Fatalf("add link: %v", err)
	}
	if err := netlink.LinkDel(peer); err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	if ports := dataPorts(t, bridge); len(ports) != 1 {
		t.Fatalf("peer delete left %v, want the stale port", ports)
	}

	// An untagged port may belong to the operator and is not removed for a topology interface.
	if out, err := ovsVsctl("--no-wait", "add-port", bridge, "operator-port"); err != nil {
		t.Fatalf("add operator port: %v (%s)", err, out)
	}
	if err := n.DeleteBridgePort("operator-port"); err != nil {
		t.Fatalf("delete bridge port: %v", err)
	}
	if ports := dataPorts(t, bridge); len(ports) != 2 {
		t.Fatalf("ports after untagged delete = %v, want the operator port kept", ports)
	}
	if err := c.VSwitch.DeletePort(bridge, "operator-port"); err != nil {
		t.Fatalf("delete operator port: %v", err)
	}

	// A port named after the interface keeps its config across a reattach.
	isNamedPort := dataPorts(t, bridge)[0] == endpoint
	if isNamedPort {
		if out, err := ovsVsctl("set", "Port", endpoint, "tag=100"); err != nil {
			t.Fatalf("set tag: %v (%s)", err, out)
		}
	}

	second, secondPeer := addVethPair(t)
	t.Cleanup(func() { _ = netlink.LinkDel(secondPeer) })
	if err := n.AddLinkToContainer(
		context.Background(),
		second,
		clablinks.SetNameMACAndUpInterface(context.Background(), second, ep),
	); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	if ports := dataPorts(t, bridge); len(ports) != 1 {
		t.Fatalf("ports after reattach = %v, want 1", ports)
	}
	if isNamedPort {
		out, err := ovsVsctl("get", "Port", endpoint, "tag")
		if err != nil || strings.TrimSpace(string(out)) != "100" {
			t.Fatalf("tag after reattach = %q, err = %v, want 100", out, err)
		}
	}

	if err := n.Delete(context.Background()); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	if ports := dataPorts(t, bridge); len(ports) != 0 {
		t.Fatalf("ports after node delete = %v", ports)
	}
}

func addVethPair(t *testing.T) (netlink.Link, netlink.Link) {
	t.Helper()

	name := clablinks.NewEndpointGeneric(nil, "x", nil).GetRandIfaceName()
	peerName := name + "p"
	veth := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{Name: name},
		PeerName:  peerName,
	}
	if err := netlink.LinkAdd(veth); err != nil {
		t.Fatalf("add veth: %v", err)
	}
	link, err := netlink.LinkByName(name)
	if err != nil {
		t.Fatalf("lookup veth: %v", err)
	}
	peer, err := netlink.LinkByName(peerName)
	if err != nil {
		t.Fatalf("lookup peer: %v", err)
	}

	return link, peer
}

func dataPorts(t *testing.T, bridge string) []string {
	t.Helper()

	ports, err := goOvs.New().VSwitch.ListPorts(bridge)
	if err != nil {
		t.Fatalf("list ports: %v", err)
	}
	var data []string
	for _, port := range ports {
		if port != bridge {
			data = append(data, port)
		}
	}

	return data
}

func TestL2TransparencyKindSpecificConfig(t *testing.T) {
	t.Parallel()

	// without the key, the bridges containerlab created get the setting and others do not
	if kindSpecificConfig.Of(&clabtypes.NodeConfig{}).L2Transparency != nil {
		t.Fatal("l2-transparency is set by default")
	}

	r := clabnodes.NewNodeRegistry()
	Register(r)

	got, err := clabnodes.DecodeKindSpecificConfig(r.Kind("ovs-bridge"), "myovs", "ovs-bridge",
		[]clabtypes.KindSpecificConfigEntry{
			{Key: "l2-transparency", Value: false, From: "kinds.ovs-bridge"},
		})
	if err != nil {
		t.Fatal(err)
	}
	if v := got.(*KindSpecificConfig).L2Transparency; v == nil || *v {
		t.Fatal("l2-transparency false was not applied")
	}
}

func TestOVSBridgeLifecycle(t *testing.T) {
	requireOVS(t)

	ctx := context.Background()
	const name = "br-ovs-life"
	_, _ = ovsVsctl("--if-exists", "del-br", name)
	t.Cleanup(func() { _, _ = ovsVsctl("--if-exists", "del-br", name) })

	requireExists := func(want bool) {
		t.Helper()
		got, err := ovsBridgeExists(name)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("bridge exists %v, want %v", got, want)
		}
	}
	externalIDs := func() string {
		t.Helper()
		ids, err := ovsBridgeExternalIDs(name)
		if err != nil {
			t.Fatal(err)
		}

		return ids
	}

	// two labs share a bridge containerlab creates; it is deleted once both released it
	if _, err := ensureBridge(ctx, name, "lab1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureBridge(ctx, name, "lab2"); err != nil {
		t.Fatal(err)
	}
	ids := externalIDs()
	if !strings.Contains(ids, createdBridgeKey+`="true"`) {
		t.Fatalf("bridge created by containerlab is not marked: %s", ids)
	}
	if n := len(ovsUserKeyRe.FindAllString(ids, -1)); n != 2 {
		t.Fatalf("got %d labs using the bridge, want 2: %s", n, ids)
	}
	if err := ReleaseBridge(ctx, name, "lab1", nil); err != nil {
		t.Fatal(err)
	}
	requireExists(true)
	if err := ReleaseBridge(ctx, name, "lab2", nil); err != nil {
		t.Fatal(err)
	}
	requireExists(false)

	// a bridge created outside of containerlab is used as it is and never deleted
	if out, err := ovsVsctl("add-br", name); err != nil {
		t.Fatalf("add-br: %v (%s)", err, out)
	}
	if _, err := ensureBridge(ctx, name, "lab1"); err != nil {
		t.Fatal(err)
	}
	if ids := strings.TrimSpace(externalIDs()); ids != "{}" {
		t.Fatalf("a bridge created outside of containerlab was changed: external_ids %s", ids)
	}
	if err := ReleaseBridge(ctx, name, "lab1", nil); err != nil {
		t.Fatal(err)
	}
	requireExists(true)

	// a bridge containerlab created is kept while a port is attached to it
	if out, err := ovsVsctl("--if-exists", "del-br", name); err != nil {
		t.Fatalf("del-br: %v (%s)", err, out)
	}
	if _, err := ensureBridge(ctx, name, "lab1"); err != nil {
		t.Fatal(err)
	}
	if out, err := ovsVsctl("add-port", name, "pint",
		"--", "set", "Interface", "pint", "type=internal"); err != nil {
		t.Fatalf("add-port: %v (%s)", err, out)
	}
	if err := ReleaseBridge(ctx, name, "lab1", nil); err != nil {
		t.Fatal(err)
	}
	requireExists(true)

	// the port is the port of the bridge it is attached to, and of no other bridge
	n := &ovs{}
	n.Cfg = &clabtypes.NodeConfig{ShortName: name}
	if got, err := n.BridgePorts(); err != nil || !slices.Equal(got, []string{"pint"}) {
		t.Fatalf("BridgePorts() = %v, %v, want [pint]", got, err)
	}
	n.Cfg.ShortName = "br-ovs-other"
	if got, err := n.BridgePorts(); err == nil || len(got) > 0 {
		t.Fatalf("BridgePorts() of a missing bridge = %v, %v, want an error", got, err)
	}

	// a port the lab deployed stays in the database once its network device is gone: the release
	// deletes it, and the bridge is still kept for the port that has its device
	if _, err := ensureBridge(ctx, name, "lab1"); err != nil {
		t.Fatal(err)
	}
	// add-port reports the missing device and still adds the port
	_, _ = ovsVsctl("add-port", name, "pgone")
	recorded := []string{"pgone", "pint", "not-a-port"}
	if err := ReleaseBridge(ctx, name, "lab1", recorded); err != nil {
		t.Fatal(err)
	}
	requireExists(true)
	ports, err := ovsVsctl("list-ports", name)
	if err != nil {
		t.Fatalf("list-ports: %v (%s)", err, ports)
	}
	if got := strings.Fields(string(ports)); !slices.Equal(got, []string{"pint"}) {
		t.Fatalf("ports after the release = %v, want [pint]", got)
	}

	// a port of a gone device that the lab did not deploy is not deleted, and does not keep the
	// bridge either
	if out, err := ovsVsctl("del-port", name, "pint"); err != nil {
		t.Fatalf("del-port: %v (%s)", err, out)
	}
	_, _ = ovsVsctl("add-port", name, "pother")
	if err := ReleaseBridge(ctx, name, "lab1", nil); err != nil {
		t.Fatal(err)
	}
	requireExists(false)
}

// requireOVS skips the test unless it can change the bridges of an Open vSwitch instance.
func requireOVS(t *testing.T) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("requires root")
	}
	if _, err := exec.LookPath("ovs-vsctl"); err != nil {
		t.Skip("ovs-vsctl not found")
	}
	if _, err := ovsBridgeNames(); err != nil {
		t.Skipf("ovsdb is not available: %v", err)
	}
}

func TestOVSL2Transparency(t *testing.T) {
	requireOVS(t)

	ctx := context.Background()
	const name = "br-ovs-l2"
	on, off := true, false

	for _, tc := range []struct {
		desc string
		// created tells whether containerlab created the bridge
		created bool
		key     *bool
		want    bool
	}{
		{"bridge of containerlab without the key", true, nil, true},
		{"bridge of containerlab with the key off", true, &off, false},
		{"existing bridge without the key", false, nil, false},
		{"existing bridge with the key on", false, &on, true},
		{"existing bridge with the key off", false, &off, false},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			_, _ = ovsVsctl("--if-exists", "del-br", name)
			t.Cleanup(func() { _, _ = ovsVsctl("--if-exists", "del-br", name) })

			if !tc.created {
				if out, err := ovsVsctl("add-br", name); err != nil {
					t.Fatalf("add-br: %v (%s)", err, out)
				}
			}
			created, err := ensureBridge(ctx, name, "lab1")
			if err != nil {
				t.Fatal(err)
			}
			if created != tc.created {
				t.Fatalf("ensureBridge() created = %v, want %v", created, tc.created)
			}

			n := &ovs{}
			n.Cfg = &clabtypes.NodeConfig{
				ShortName:          name,
				KindSpecificConfig: &KindSpecificConfig{L2Transparency: tc.key},
			}
			if err := n.setL2Transparency(ctx, created); err != nil {
				t.Fatal(err)
			}

			out, err := ovsVsctl("get", "Bridge", name, "other_config")
			if err != nil {
				t.Fatalf("get other_config: %v (%s)", err, out)
			}
			if got := strings.Contains(string(out), `forward-bpdu="true"`); got != tc.want {
				t.Fatalf("forward-bpdu set = %v, want %v: other_config %s", got, tc.want, out)
			}
		})
	}
}

// Without Open vSwitch the deploy has to fail before any node is created.
func TestCheckDeploymentConditionsNeedsOpenVSwitch(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	n := &ovs{}
	n.Cfg = &clabtypes.NodeConfig{ShortName: "br-ovs"}

	err := n.CheckDeploymentConditions(context.Background())
	if err == nil || !strings.Contains(err.Error(), "needs Open vSwitch") {
		t.Fatalf("CheckDeploymentConditions() error = %v, want one that names Open vSwitch", err)
	}
}

func TestOVSUserKey(t *testing.T) {
	t.Parallel()

	key := ovsUserKey("lab:with spaces", "br-clab")
	if !ovsUserKeyRe.MatchString(key + "=") {
		t.Fatalf("key %q is not a valid lab key", key)
	}
	if key == ovsUserKey("lab", "br-clab") {
		t.Fatal("different labs share a key")
	}
}
