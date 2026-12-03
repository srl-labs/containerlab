package bridge

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/containernetworking/plugins/pkg/ns"
	clabmocksmocknodes "github.com/srl-labs/containerlab/mocks/mocknodes"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabruntime "github.com/srl-labs/containerlab/runtime"
	clabtypes "github.com/srl-labs/containerlab/types"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"go.uber.org/mock/gomock"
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

	if err := ReleaseHostBridge(ctx, "br-test", "lab1"); err != nil {
		t.Fatal(err)
	}
	if got := usersOf(mustLink(t, "br-test")); !slices.Equal(
		got, []string{userAltName("lab2", "br-test")},
	) {
		t.Fatalf("users after lab1 left = %v, want lab2 only", got)
	}

	addPort(t, "foreign", "br-test")
	if err := ReleaseHostBridge(ctx, "br-test", "lab2"); err != nil {
		t.Fatal(err)
	}
	mustLink(t, "br-test")

	if err := netlink.LinkDel(mustLink(t, "foreign")); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseHostBridge(ctx, "br-test", "lab2"); err != nil {
		t.Fatal(err)
	}
	if _, err := netlink.LinkByName("br-test"); err == nil {
		t.Fatal("expected the bridge to be deleted after the last lab released it")
	}
	if !slices.Equal(*deletedRules, []string{"br-test"}) {
		t.Fatalf("deleted forwarding rules of %v, want br-test once", *deletedRules)
	}

	// releasing a bridge that is gone is not an error
	if err := ReleaseHostBridge(ctx, "br-test", "lab2"); err != nil {
		t.Fatal(err)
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
	if err := ReleaseHostBridge(ctx, "br-user", "lab1"); err != nil {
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

func TestBridgeName(t *testing.T) {
	t.Parallel()

	for node, want := range map[string]string{"br0": "br0", "br0|holder": "br0"} {
		if got := BridgeName(node); got != want {
			t.Fatalf("BridgeName(%q) = %q, want %q", node, got, want)
		}
	}
}
