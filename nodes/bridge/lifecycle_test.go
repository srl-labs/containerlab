package bridge

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/containernetworking/plugins/pkg/ns"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"go.uber.org/mock/gomock"
	"golang.org/x/sys/unix"
)

// enterTestNetNS moves the test to a new network namespace for its duration and records the
// bridges whose forwarding rules get deleted.
func enterTestNetNS(t *testing.T) *[]string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("requires root to create network namespaces")
	}

	runtime.LockOSThread()
	origin, err := netns.Get()
	if err != nil {
		t.Fatal(err)
	}
	target, err := netns.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = netns.Set(origin)
		origin.Close()
		target.Close()
		runtime.UnlockOSThread()
	})

	lockPath, deleteRules := bridgesLockPath, deleteBridgeFwdRules
	bridgesLockPath = filepath.Join(t.TempDir(), "bridges.lock")
	var deletedRules []string
	deleteBridgeFwdRules = func(_ context.Context, name string) error {
		deletedRules = append(deletedRules, name)
		return nil
	}
	t.Cleanup(func() { bridgesLockPath, deleteBridgeFwdRules = lockPath, deleteRules })

	return &deletedRules
}

func mustLink(t *testing.T, name string) netlink.Link {
	t.Helper()
	link, err := netlink.LinkByName(name)
	if err != nil {
		t.Fatalf("link %q: %v", name, err)
	}
	return link
}

func addPort(t *testing.T, name, bridgeName string) {
	t.Helper()
	if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{
		Name:        name,
		MasterIndex: mustLink(t, bridgeName).Attrs().Index,
	}}); err != nil {
		t.Fatal(err)
	}
}

func usersOf(link netlink.Link) []string {
	var users []string
	for _, alt := range link.Attrs().AltNames {
		if strings.HasPrefix(alt, userAltNamePrefix) {
			users = append(users, alt)
		}
	}
	slices.Sort(users)
	return users
}

func TestHostBridgeIsDeletedAfterTheLastLab(t *testing.T) {
	deletedRules := enterTestNetNS(t)
	ctx := context.Background()

	if err := ensureHostBridge(ctx, "br-test", "lab1"); err != nil {
		t.Fatal(err)
	}
	br := mustLink(t, "br-test")
	if br.Attrs().Alias != createdAlias || br.Attrs().OperState == netlink.OperDown {
		t.Fatalf("created bridge has alias %q and state %s", br.Attrs().Alias, br.Attrs().OperState)
	}
	if err := ensureHostBridge(ctx, "br-test", "lab2"); err != nil {
		t.Fatal(err)
	}
	// a repeated deploy does not add the lab twice
	if err := ensureHostBridge(ctx, "br-test", "lab2"); err != nil {
		t.Fatal(err)
	}
	want := []string{userAltName("lab1", "br-test"), userAltName("lab2", "br-test")}
	slices.Sort(want)
	if got := usersOf(mustLink(t, "br-test")); !slices.Equal(got, want) {
		t.Fatalf("users = %v, want %v", got, want)
	}

	if err := ReleaseHostBridge(ctx, "br-test", "lab1", nil); err != nil {
		t.Fatal(err)
	}
	if got := usersOf(mustLink(t, "br-test")); !slices.Equal(
		got, []string{userAltName("lab2", "br-test")},
	) {
		t.Fatalf("users after lab1 left = %v, want lab2 only", got)
	}

	addPort(t, "foreign", "br-test")
	if err := ReleaseHostBridge(ctx, "br-test", "lab2", nil); err != nil {
		t.Fatal(err)
	}
	mustLink(t, "br-test")

	if err := netlink.LinkDel(mustLink(t, "foreign")); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseHostBridge(ctx, "br-test", "lab2", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := netlink.LinkByName("br-test"); err == nil {
		t.Fatal("expected the bridge to be deleted after the last lab released it")
	}
	if !slices.Equal(*deletedRules, []string{"br-test"}) {
		t.Fatalf("deleted forwarding rules of %v, want br-test once", *deletedRules)
	}

	// releasing a bridge that is gone is not an error
	if err := ReleaseHostBridge(ctx, "br-test", "lab2", nil); err != nil {
		t.Fatal(err)
	}
}

// ownershipMarker returns the ownership altname of the endpoint iface of the node owner.
func ownershipMarker(owner, iface string) string {
	sum := sha1.Sum([]byte(owner + "\x00" + iface))
	return "clab-o-" + hex.EncodeToString(sum[:8])
}

func addMarkedDummy(t *testing.T, name, bridgeName, owner string) {
	t.Helper()
	addPort(t, name, bridgeName)
	if owner == "" {
		return
	}
	if err := netlink.LinkAddAltName(mustLink(t, name), ownershipMarker(owner, name)); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseHostBridgeDeletesThePortsOfTheLab(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	for _, br := range []string{"br-a", "br-b"} {
		if err := ensureHostBridge(ctx, br, "lab1"); err != nil {
			t.Fatal(err)
		}
	}

	// a link between two host bridges: both ends stay in the host namespace
	if err := netlink.LinkAdd(&netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{
			Name:        "own",
			MasterIndex: mustLink(t, "br-a").Attrs().Index,
		},
		PeerName: "peer",
	}); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetMasterByIndex(
		mustLink(t, "peer"), mustLink(t, "br-b").Attrs().Index,
	); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkAddAltName(
		mustLink(t, "own"), ownershipMarker("lab1\x00br-a", "own"),
	); err != nil {
		t.Fatal(err)
	}

	// ports with the marker of earlier releases, which has no lab name: the one the lab
	// recorded is its own, the other one belongs to another lab with a bridge node br-a
	addMarkedDummy(t, "legacy", "br-a", "br-a")
	addMarkedDummy(t, "legacyother", "br-a", "br-a")
	addMarkedDummy(t, "otherlab", "br-a", "lab2\x00br-a")
	addMarkedDummy(t, "othernode", "br-a", "lab1\x00br-c")
	addMarkedDummy(t, "plain", "br-a", "")

	// a port whose topology name is not a valid interface name keeps a random kernel name,
	// while its marker hashes the topology name
	const longName = "br-a-eth1-with-a-long-name"
	addPort(t, "clab-rnd01", "br-a")
	if err := netlink.LinkAddAltName(
		mustLink(t, "clab-rnd01"), ownershipMarker("lab1\x00br-a", longName),
	); err != nil {
		t.Fatal(err)
	}

	if err := ReleaseHostBridge(
		ctx, "br-a", "lab1", map[string][]string{"br-a": {"legacy", "own", longName}},
	); err != nil {
		t.Fatal(err)
	}

	for _, gone := range []string{"own", "peer", "legacy", "clab-rnd01"} {
		if _, err := netlink.LinkByName(gone); err == nil {
			t.Errorf("port %q of the lab was kept", gone)
		}
	}
	for _, kept := range []string{
		"br-a", "br-b", "legacyother", "otherlab", "othernode", "plain",
	} {
		mustLink(t, kept)
	}

	// the bridge of the other end, which has no ports left, goes with its release
	if err := ReleaseHostBridge(ctx, "br-b", "lab1", map[string][]string{"br-b": nil}); err != nil {
		t.Fatal(err)
	}
	if _, err := netlink.LinkByName("br-b"); err == nil {
		t.Fatal("expected br-b to be deleted")
	}
}

// Two labs that an earlier release deployed share a bridge created outside of containerlab. The
// ports of both carry the marker without the lab name, for a bridge node of the same name. The
// destroy of one lab must not delete the port of the other one, which is the link of a running
// node of that lab.
func TestReleaseHostBridgeKeepsThePortsAnotherLabDeployedWithAnEarlierRelease(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	if err := netlink.LinkAdd(&netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{Name: "br-shared"},
	}); err != nil {
		t.Fatal(err)
	}

	// the port of lab2, with the other end of the veth pair standing for the node interface
	if err := netlink.LinkAdd(&netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{
			Name:        "p2",
			MasterIndex: mustLink(t, "br-shared").Attrs().Index,
		},
		PeerName: "n2-eth1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkAddAltName(
		mustLink(t, "p2"), ownershipMarker("br-shared", "p2"),
	); err != nil {
		t.Fatal(err)
	}

	// lab1 recorded its port p1, which is gone with its node
	if err := ReleaseHostBridge(
		ctx, "br-shared", "lab1", map[string][]string{"br-shared": {"p1"}},
	); err != nil {
		t.Fatal(err)
	}

	for _, kept := range []string{"br-shared", "p2", "n2-eth1"} {
		mustLink(t, kept)
	}
}

func TestBridgesLockTimesOut(t *testing.T) {
	lockPath, timeout, interval := bridgesLockPath, bridgesLockTimeout, bridgesLockRetryInterval
	bridgesLockPath = filepath.Join(t.TempDir(), "bridges.lock")
	bridgesLockTimeout, bridgesLockRetryInterval = 200*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		bridgesLockPath, bridgesLockTimeout, bridgesLockRetryInterval = lockPath, timeout, interval
	})

	// another process holds the lock
	holder, err := os.OpenFile(bridgesLockPath, os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	err = WithBridgesLock(func() error {
		t.Fatal("ran without the lock")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("got error %v, want a timeout", err)
	}

	if err := unix.Flock(int(holder.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := WithBridgesLock(func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("lock not acquired once released: ran=%v err=%v", ran, err)
	}
}

func TestHostBridgeCreatedOutsideContainerlabIsKept(t *testing.T) {
	deletedRules := enterTestNetNS(t)
	ctx := context.Background()

	if err := netlink.LinkAdd(
		&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br-user"}},
	); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetAlias(mustLink(t, "br-user"), "uplink"); err != nil {
		t.Fatal(err)
	}

	if err := ensureHostBridge(ctx, "br-user", "lab1"); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseHostBridge(ctx, "br-user", "lab1", nil); err != nil {
		t.Fatal(err)
	}

	br := mustLink(t, "br-user")
	if br.Attrs().Alias != "uplink" || len(br.Attrs().AltNames) != 0 {
		t.Fatalf("bridge changed: alias %q, altnames %v", br.Attrs().Alias, br.Attrs().AltNames)
	}
	if len(*deletedRules) != 0 {
		t.Fatalf("deleted forwarding rules of %v, want none", *deletedRules)
	}
}

func TestHostBridgeCreatedOutsideContainerlabIsBroughtUp(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	if err := netlink.LinkAdd(
		&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br-user"}},
	); err != nil {
		t.Fatal(err)
	}

	if err := ensureHostBridge(ctx, "br-user", "lab1"); err != nil {
		t.Fatal(err)
	}

	br := mustLink(t, "br-user")
	if br.Attrs().Flags&net.FlagUp == 0 {
		t.Fatal("expected the existing bridge to be brought up")
	}
	if br.Attrs().Alias != "" || len(br.Attrs().AltNames) != 0 {
		t.Fatalf("bridge changed: alias %q, altnames %v", br.Attrs().Alias, br.Attrs().AltNames)
	}
}

func TestHostBridgeNameTakenByAnotherInterface(t *testing.T) {
	enterTestNetNS(t)

	if err := netlink.LinkAdd(
		&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "br-taken"}},
	); err != nil {
		t.Fatal(err)
	}

	err := ensureHostBridge(context.Background(), "br-taken", "lab1")
	if err == nil || !strings.Contains(err.Error(), "is not a bridge") {
		t.Fatalf("got error %v, want an existing interface of another type", err)
	}
}

// A host bridge that does not exist is created on deploy, so a name the kernel does not accept
// has to fail the checks made before any node is deployed. An existing bridge is used by any of
// its names.
func TestHostBridgeThatCannotBeCreatedFailsTheDeploymentCheck(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	if err := netlink.LinkAdd(&netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{Name: "br-exists"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkAddAltName(
		mustLink(t, "br-exists"), "br-existing-long-altname",
	); err != nil {
		t.Fatal(err)
	}

	for name, wantErr := range map[string]bool{
		"br-missing":               false,
		"br-exists":                false,
		"br-existing-long-altname": false,
		"br-name-is-too-long":      true,
		"br/slash":                 true,
	} {
		b := new(bridge)
		if err := b.Init(&clabtypes.NodeConfig{ShortName: name, Kind: KindName}); err != nil {
			t.Fatal(err)
		}

		err := b.CheckDeploymentConditions(ctx)
		if wantErr {
			if err == nil || !strings.Contains(err.Error(), "can't be created") {
				t.Errorf("%s: got error %v, want a bridge that can't be created", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}

func TestNamespacedBridgeLifecycle(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	holder := clabmocksmocknodes.NewMockNode(gomock.NewController(t))
	holder.EXPECT().ExecFunction(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, f func(ns.NetNS) error) error { return f(nil) },
	).AnyTimes()

	if err := ensureNamespacedBridge(ctx, holder, "br-ns"); err != nil {
		t.Fatal(err)
	}
	// a repeated deploy, e.g. by apply, keeps the existing bridge
	if err := ensureNamespacedBridge(ctx, holder, "br-ns"); err != nil {
		t.Fatal(err)
	}
	if alias := mustLink(t, "br-ns").Attrs().Alias; alias != createdAlias {
		t.Fatalf("alias = %q, want %q", alias, createdAlias)
	}

	addPort(t, "port1", "br-ns")
	if err := DeleteNamespacedBridge(ctx, holder, "br-ns|holder"); err != nil {
		t.Fatal(err)
	}
	mustLink(t, "br-ns")

	if err := netlink.LinkDel(mustLink(t, "port1")); err != nil {
		t.Fatal(err)
	}
	if err := DeleteNamespacedBridge(ctx, holder, "br-ns|holder"); err != nil {
		t.Fatal(err)
	}
	if _, err := netlink.LinkByName("br-ns"); err == nil {
		t.Fatal("expected the bridge without ports to be deleted")
	}
}

func TestBridgeInContainerNamespaceFollowsTheContainer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	holder := clabmocksmocknodes.NewMockNode(gomock.NewController(t))
	holder.EXPECT().GetContainerStatus(ctx).Return(clabruntime.Stopped).AnyTimes()

	b := &bridge{containerNs: "holder"}
	b.SetTopologyNodes(map[string]clabnodes.Node{"holder": holder})

	if got := b.GetContainerStatus(ctx); got != clabruntime.Stopped {
		t.Fatalf("status = %s, want the status of the container", got)
	}
	exists, err := b.BridgeExists(ctx)
	if err != nil || exists {
		t.Fatalf("BridgeExists() = %t, %v, want false for a stopped container", exists, err)
	}
}

func TestContainerBridgeRequiresContainerNameSuffix(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for name, wantErr := range map[string]bool{
		"br0":        true,
		"br0|other":  true,
		"br0|holder": false,
	} {
		b := new(bridge)
		if err := b.Init(&clabtypes.NodeConfig{
			ShortName: name, Kind: KindName, NetworkMode: "container:holder",
		}); err != nil {
			t.Fatal(err)
		}

		err := b.CheckDeploymentConditions(ctx)
		if wantErr {
			if err == nil || !strings.Contains(err.Error(), "requires container name as suffix") {
				t.Fatalf("%s: got error %v, want the suffix requirement", name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
	}
}

// Host mode must not be mistaken for a container network namespace. Use a missing bridge so the
// successful host-mode dispatch is distinguishable from the container-reference parsing error
// without requiring permission to create network devices.
func TestHostModeBridgeAttachesInHostNamespace(t *testing.T) {
	t.Parallel()

	b := new(bridge)
	if err := b.Init(&clabtypes.NodeConfig{
		ShortName: "br-host-test", Kind: KindName, NetworkMode: "host",
	}); err != nil {
		t.Fatal(err)
	}

	err := b.AddLinkToContainer(context.Background(), &netlink.Dummy{}, nil)
	var notFound netlink.LinkNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf(
			"AddLinkToContainer() error = %v, want the host bridge lookup to report a missing bridge",
			err,
		)
	}
}

func TestBridgeName(t *testing.T) {
	t.Parallel()

	for node, want := range map[string]string{"br0": "br0", "br0|holder": "br0"} {
		if got := BridgeName(node); got != want {
			t.Fatalf("BridgeName(%q) = %q, want %q", node, got, want)
		}
	}
}

// portGroupFwdMask returns the group_fwd_mask of the bridge port name in the current namespace.
func portGroupFwdMask(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("ip", "-d", "link", "show", name).CombinedOutput()
	if err != nil {
		t.Fatalf("ip link show %s: %v: %s", name, err, out)
	}
	fields := strings.Fields(string(out))
	i := slices.Index(fields, "group_fwd_mask")
	if i < 0 || i+1 >= len(fields) {
		t.Fatalf("no group_fwd_mask in %s", out)
	}
	return fields[i+1]
}

func TestAttachPortSetsGroupFwdMask(t *testing.T) {
	enterTestNetNS(t)
	ctx := context.Background()

	// a bridge created outside of containerlab gets the mask on the attached ports only
	if err := netlink.LinkAdd(
		&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br-user"}},
	); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"p1", "p2"} {
		if err := netlink.LinkAdd(
			&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: name}},
		); err != nil {
			t.Fatal(err)
		}
	}

	if err := attachPort(ctx, mustLink(t, "p1"), mustLink(t, "br-user"), true); err != nil {
		t.Fatal(err)
	}
	if got := portGroupFwdMask(t, "p1"); got != "0x400d" {
		t.Fatalf("port group_fwd_mask %s, want 0x400d", got)
	}

	if err := attachPort(ctx, mustLink(t, "p2"), mustLink(t, "br-user"), false); err != nil {
		t.Fatal(err)
	}
	if got := portGroupFwdMask(t, "p2"); got != "0" {
		t.Fatalf("port group_fwd_mask %s with l2-transparency false, want 0", got)
	}
	if mask := mustLink(t, "br-user").(*netlink.Bridge).GroupFwdMask; mask != nil && *mask != 0 {
		t.Fatalf("bridge group_fwd_mask %#x, want it untouched", *mask)
	}
}

func TestL2TransparencyKindSpecificConfig(t *testing.T) {
	if !kindSpecificConfig.Of(&clabtypes.NodeConfig{}).L2Transparency {
		t.Fatal("l2-transparency is not on by default")
	}

	r := clabnodes.NewNodeRegistry()
	Register(r)
	if err := r.Register([]string{"other"}, func() clabnodes.Node { return nil }, nil); err != nil {
		t.Fatal(err)
	}

	// a key set under kinds.bridge turns the forwarding off for the bridge kind
	got, err := clabnodes.DecodeKindSpecificConfig(r.Kind(KindName), "br1", KindName,
		[]clabtypes.KindSpecificConfigEntry{
			{Key: "l2-transparency", Value: false, From: "kinds.bridge"},
		})
	if err != nil {
		t.Fatal(err)
	}
	if got.(*KindSpecificConfig).L2Transparency {
		t.Fatal("l2-transparency false was not applied")
	}

	// the same key from defaults is an error for a kind that does not support it
	_, err = clabnodes.DecodeKindSpecificConfig(
		r.Kind("other"),
		"n1",
		"other",
		[]clabtypes.KindSpecificConfigEntry{
			{Key: "l2-transparency", Value: false, From: "defaults"},
		},
	)
	if err == nil || !strings.Contains(err.Error(), "does not support key") {
		t.Fatalf("unexpected error for a defaults key on another kind: %v", err)
	}
}
