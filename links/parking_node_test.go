package links

import (
	"testing"

	"github.com/vishvananda/netlink"
)

func TestParkingSelectsLinksByLogicalOwner(t *testing.T) {
	tests := []struct {
		name, owner, logical, tracked string
		want                          bool
	}{
		{name: "own tagged link", owner: "vsr", logical: "eth1", want: true},
		{name: "sidecar tagged link", owner: "sidecar", logical: "eth1"},
		{
			name:    "sidecar tagged link with matching name",
			owner:   "sidecar",
			logical: "eth1",
			tracked: "eth1",
		},
		{
			name:    "own tagged link with alternate name",
			owner:   "vsr",
			logical: "long-interface-name",
			tracked: "long-interface-name",
			want:    true,
		},
		{name: "legacy untagged link", tracked: "eth1", want: true},
		{name: "untracked untagged link"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			link := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: "eth1"}}
			if tt.owner != "" {
				link.AltNames = []string{ownershipAltNameFor(tt.owner, tt.logical)}
			}
			tracked := map[string]struct{}{}
			if tt.tracked != "" {
				tracked[tt.tracked] = struct{}{}
			}
			if got := isParkableInterface(link, "vsr", tracked); got != tt.want {
				t.Fatalf("isParkableInterface = %t, want %t", got, tt.want)
			}
		})
	}
}
