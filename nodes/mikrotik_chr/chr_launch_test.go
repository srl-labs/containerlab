// Copyright 2026 narrowin
// Licensed under the BSD 3-Clause License.
// SPDX-License-Identifier: BSD-3-Clause

package mikrotik_chr

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// launcherFunction isolates a shell function without running the disk, network,
// QEMU or REST operations at the top level of the embedded launcher.
// It assumes nested closing braces are indented; a nested brace at column zero
// would be mistaken for the end of the function.
func launcherFunction(t *testing.T, name string) string {
	t.Helper()

	_, body, ok := strings.Cut(string(launcherScript), "\n"+name+"() {")
	if !ok {
		t.Fatalf("launcher function %q not found", name)
	}
	body, _, ok = strings.Cut(body, "\n}\n")
	if !ok {
		t.Fatalf("launcher function %q has no closing brace", name)
	}

	return name + "() {" + body + "\n}\n"
}

func TestLauncherShellSyntax(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-n")
	cmd.Stdin = strings.NewReader(string(launcherScript))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid launcher shell syntax: %v\n%s", err, out)
	}
}

func TestQEMUDataNIC(t *testing.T) {
	tests := map[string]struct {
		pciBridges int
		index      int
		bridge     string
		bus        string
		addr       string
	}{
		"first-data-port": {
			pciBridges: 1,
			index:      1,
			bridge:     "1",
			bus:        "1",
			addr:       "0x1",
		},
		"old-limit": {
			pciBridges: 1,
			index:      28,
			bus:        "2",
			addr:       "0x3",
		},
		"ether30": {
			pciBridges: 1,
			index:      29,
			bus:        "2",
			addr:       "0x4",
		},
		"last-slot": {
			pciBridges: 1,
			index:      25,
			bus:        "1",
			addr:       "0x19",
		},
		"second-bridge": {
			pciBridges: 1,
			index:      26,
			bridge:     "2",
			bus:        "2",
			addr:       "0x1",
		},
		"second-last-slot": {
			pciBridges: 1,
			index:      50,
			bus:        "2",
			addr:       "0x19",
		},
		"third-bridge": {
			pciBridges: 1,
			index:      51,
			bridge:     "3",
			bus:        "3",
			addr:       "0x1",
		},
		"highest-port": {
			pciBridges: 1,
			index:      63,
			bus:        "3",
			addr:       "0xd",
		},
		"arm64-first-port": {
			index: 1,
		},
		"arm64-high-port": {
			index: 32,
		},
	}

	// qemu_data_nic takes the -device value from data_nic_device, which also re-plugs NICs.
	fn := launcherFunction(t, "data_nic_speed") + launcherFunction(t, "data_nic_device") +
		launcherFunction(t, "qemu_data_nic")
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			mac := fmt.Sprintf("52:54:00:12:34:%02x", tc.index)
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
				fn+"PCI_BRIDGES=\"$1\"; qemu_data_nic \"$2\" \"$3\"",
				"chr-launch-test", fmt.Sprint(tc.pciBridges), fmt.Sprint(tc.index), mac)
			// A CHR_PORT_SPEEDS of the host must not change the expected default speed.
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("qemu_data_nic failed: %v\n%s", err, out)
			}

			want := fmt.Sprintf(
				"-netdev tap,id=d%d,ifname=tap%d,script=no,downscript=no ",
				tc.index,
				tc.index,
			)
			if tc.bus == "" {
				want += fmt.Sprintf(
					"-device virtio-net,id=nic%d,netdev=d%d,mac=%s,speed=10000,duplex=full",
					tc.index,
					tc.index,
					mac,
				)
			} else {
				want += fmt.Sprintf(
					"-device virtio-net,id=nic%d,netdev=d%d,mac=%s,bus=chrpci%s,addr=%s,romfile=,vectors=2,speed=10000,duplex=full",
					tc.index,
					tc.index,
					mac,
					tc.bus,
					tc.addr,
				)
			}
			if tc.bridge != "" {
				want = fmt.Sprintf("-device pci-bridge,id=chrpci%s,chassis_nr=%s,bus=pci.0 ",
					tc.bridge, tc.bridge) + want
			}
			if diff := cmp.Diff(strings.Fields(want), strings.Fields(string(out))); diff != "" {
				t.Errorf("QEMU arguments mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestDataNICSpeed(t *testing.T) {
	tests := map[string]struct {
		speeds string // CHR_PORT_SPEEDS as the kind writes it
		index  int    // data NIC index: ether<index+1>
		want   string
	}{
		"default":         {index: 1, want: "10000"},
		"empty":           {speeds: "", index: 1, want: "10000"},
		"listed-port":     {speeds: "2:1000 3:1000", index: 1, want: "1000"},
		"last-listed":     {speeds: "2:25000 18:100000 19:100000", index: 18, want: "100000"},
		"unlisted-port":   {speeds: "2:1000 26:10000", index: 2, want: "10000"},
		"no-prefix-match": {speeds: "12:1000", index: 1, want: "10000"},
		"highest-port":    {speeds: "64:100000", index: 63, want: "100000"},
	}

	fn := launcherFunction(t, "data_nic_speed")
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
				fn+"data_nic_speed \"$1\"", "chr-launch-test", fmt.Sprint(tc.index))
			// Only the test's variables: a CHR_PORT_SPEEDS of the host must not leak in.
			cmd.Env = []string{"PATH=/usr/bin:/bin", "CHR_PORT_SPEEDS=" + tc.speeds}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("data_nic_speed failed: %v\n%s", err, out)
			}
			if string(out) != tc.want {
				t.Errorf("data_nic_speed %d = %q, want %q", tc.index, out, tc.want)
			}
		})
	}
}

// The re-plug after boot rebuilds the NIC from data_nic_device, so the port speed must be in
// that device string, not only on the QEMU command line.
func TestDataNICDeviceSpeed(t *testing.T) {
	fn := launcherFunction(t, "data_nic_speed") + launcherFunction(t, "data_nic_device")
	for _, pciBridges := range []string{"0", "1"} {
		t.Run("pci-bridges-"+pciBridges, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
				fn+"PCI_BRIDGES=\"$1\"; data_nic_device 2 52:54:00:12:34:02",
				"chr-launch-test", pciBridges)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "CHR_PORT_SPEEDS=2:1000 3:25000"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("data_nic_device failed: %v\n%s", err, out)
			}
			if !strings.HasSuffix(string(out), ",speed=25000,duplex=full") {
				t.Errorf("data_nic_device 2 = %q, want it to end in ,speed=25000,duplex=full", out)
			}
		})
	}
}

func TestCheckNICIndex(t *testing.T) {
	tests := map[string]struct {
		pciBridges int
		index      int
		errText    string // empty when the index is accepted
	}{
		"bridges-zero":      {pciBridges: 1, index: 0},
		"bridges-old-limit": {pciBridges: 1, index: 28},
		"bridges-ether33":   {pciBridges: 1, index: 32},
		"bridges-max":       {pciBridges: 1, index: 63},
		"bridges-over":      {pciBridges: 1, index: 64, errText: "beyond the tested limit"},
		"bridges-mac-wrap":  {pciBridges: 1, index: 256, errText: "beyond the tested limit"},
		"no-bridges-max":    {pciBridges: 0, index: 29},
		"no-bridges-full":   {pciBridges: 0, index: 30, errText: "no PCI slot for the disk"},
		"no-bridges-high":   {pciBridges: 0, index: 256, errText: "no PCI slot for the disk"},
	}

	fn := launcherFunction(t, "check_nic_index")
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(
				t.Context(),
				"/bin/sh",
				"-c",
				"log() { printf '%s\\n' \"$*\" >&2; }\n"+fn+
					"PCI_BRIDGES=\"$1\"; check_nic_index \"$2\"",
				"chr-launch-test",
				fmt.Sprint(tc.pciBridges),
				fmt.Sprint(tc.index),
			)
			out, err := cmd.CombinedOutput()
			if tc.errText == "" {
				if err != nil {
					t.Fatalf("index %d rejected: %v\n%s", tc.index, err, out)
				}
				return
			}
			if err == nil || !strings.Contains(string(out), tc.errText) {
				t.Errorf(
					"index %d: want error containing %q, got %v: %s",
					tc.index,
					tc.errText,
					err,
					out,
				)
			}
		})
	}
}

// TestFollowCarrier runs follow_carrier against a fake /sys/class/net with qmp, nap
// and log stubbed. The fake ports are:
//   - eth1 missing
//   - eth2 present but not in br2
//   - eth3 bridged and down
//   - eth4 and eth5 bridged and up
func TestFollowCarrier(t *testing.T) {
	setLink := func(i int, up bool) string {
		return fmt.Sprintf(`{"execute":"set_link","arguments":{"name":"d%d","up":%t}}`, i, up)
	}
	changes := []string{setLink(1, false), setLink(2, false), setLink(3, false), setLink(5, true)}
	retried := []string{setLink(1, false), setLink(2, false), setLink(3, true), setLink(5, true)}
	changed := "eth1 missing: RouterOS ether2 link down, eth2 unbridged: RouterOS ether3 link down, " +
		"eth3 down: RouterOS ether4 link down, eth5 up: RouterOS ether6 link up"

	tests := map[string]struct {
		before   string // link state the launcher last set, per data NIC
		after    string
		failures int // QMP sessions that return one reply too few
		sessions [][]string
		logs     []string
	}{
		"changes-in-one-session": {
			before:   " up up up up down",
			after:    " down down down up up",
			sessions: [][]string{changes},
			logs:     []string{"link " + changed},
		},
		"unconfirmed-session-is-retried": {
			before:   " up up up up down",
			after:    " down down up up up",
			failures: 2,
			sessions: [][]string{changes, retried, retried},
			logs: []string{
				"QMP set_link not confirmed, retrying carrier updates: " + changed,
				"link " + strings.Replace(
					changed,
					"eth3 down: RouterOS ether4 link down",
					"eth3 up: RouterOS ether4 link up",
					1,
				),
			},
		},
		"no-change-no-session": {
			before: " down down down up up",
			after:  " down down down up up",
		},
	}

	sysnet := t.TempDir()
	for _, dir := range []string{
		"eth2", "eth3", "br3/brif/eth3", "eth4", "br4/brif/eth4", "eth5", "br5/brif/eth5",
	} {
		if err := os.MkdirAll(filepath.Join(sysnet, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for port, state := range map[string]string{"eth3": "down", "eth4": "up", "eth5": "up"} {
		if err := os.WriteFile(
			filepath.Join(sysnet, port, "operstate"),
			[]byte(state+"\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}

	// A lost reply may hide a successful set_link. Restore eth3 carrier after
	// the first failure so the watcher must reapply the previously cached up state.
	stubs := `
qmp() {
    printf '%s\n' "$@" --- >>"$WORK/sessions"
    _n=$(( $(cat "$WORK/count" 2>/dev/null || echo 0) + 1 ))
    echo "$_n" >"$WORK/count"
    _r=$(( $# + 1 )); [ "$_n" -le "$FAILURES" ] && _r=$#
    if [ "$_n" -eq 1 ] && [ "$FAILURES" -gt 0 ]; then echo up >"$SYSNET/eth3/operstate"; fi
    while [ "$_r" -gt 0 ]; do echo '{"return": {}}'; _r=$((_r - 1)); done
}
nap() { :; }
sleep() { :; }
log() { echo "$*" >>"$WORK/log"; }
SYSNET="$1"; WORK="$2"; FAILURES="$3"; _set="$4"; QEMU_PID=$$
REPLUG_MARKER="$WORK/replug"; _qmp_warned=false
[ "$FAILURES" -eq 0 ] || trap 'echo down >"$SYSNET/eth3/operstate"' EXIT
for pass in 1 2 3; do follow_carrier; done
echo "$_set"
`
	fn := launcherFunction(t, "follow_carrier")
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", fn+stubs,
				"chr-launch-test", sysnet, work, fmt.Sprint(tc.failures), tc.before)
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("follow_carrier failed: %v\n%s", err, out)
			}

			if diff := cmp.Diff(tc.after, strings.TrimRight(string(out), "\n")); diff != "" {
				t.Errorf("link state after follow_carrier (-want +got):\n%s", diff)
			}
			var sessions [][]string
			for _, s := range strings.Split(readFile(t, filepath.Join(work, "sessions")), "---\n") {
				if s != "" {
					sessions = append(sessions, strings.Fields(s))
				}
			}
			if diff := cmp.Diff(tc.sessions, sessions); diff != "" {
				t.Errorf("QMP sessions (-want +got):\n%s", diff)
			}
			var logs []string
			if l := readFile(t, filepath.Join(work, "log")); l != "" {
				logs = strings.Split(strings.TrimRight(l, "\n"), "\n")
			}
			if diff := cmp.Diff(tc.logs, logs); diff != "" {
				t.Errorf("launcher log (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReplugNIC(t *testing.T) {
	var functions strings.Builder
	for _, name := range []string{
		"qmp", "nic_limit", "ether_names",
		"qmp_nic_present", "replug_nic", "check_data_nics", "follow_carrier",
	} {
		functions.WriteString(launcherFunction(t, name))
	}
	const script = `
exec 3>&2 4<&0
timeout() {
    IFS= read -r _; IFS= read -r command
    IFS='|' read -r expected reply <&4 || expected=unexpected
    case "$command" in *"$expected"*) ;; *) echo "expected $expected, got $command" >&3; return 1 ;; esac
    [ -z "${nic_deadline:-}" ] || [ "$1" -le "$((nic_deadline - now))" ] || echo "timeout exceeds deadline" >&3
    printf '%b\n' "$reply"
}
date() { echo "$now"; }
sleep() { now=$((now + $1)); if [ "$now" -eq 9 ]; then now=179; fi; }
ros_macs() { :; }
missing_nics() { echo "1 2"; }
data_nic_device() { echo "virtio-net-pci,id=nic$1"; }
nic_mac() { :; }
nap() { :; }
log() { :; }
QMP_PORT=5001; max=2; PCI_BRIDGES=1; now=0; QEMU_PID=$$
REPLUG_MARKER="$1/replug"; SYSNET="$1"; _set=" down"; _qmp_warned=false
mkdir -p "$SYSNET/eth1" "$SYSNET/br1/brif/eth1"
echo down >"$SYSNET/eth1/operstate"
if check_data_nics || [ -e "$REPLUG_MARKER.1" ]; then exit 1; fi
nic_deadline=$((now + 10))
replug_nic 1 || exit 1
unset nic_deadline
follow_carrier
if IFS= read -r unused <&4; then exit 1; fi
`
	// The first sweep runs out of time on nic1. On the next attempt even a
	// lost add reply must lead to carrier down once the new NIC is observed.
	const replies = `device_del|{"return": {}}\n{"return": {}}
qom-list|
qom-list|{"return": {}}
device_del|
qom-list|{"return": {}}\n{"return": [{"name": "nic1"}]}
device_del|{"return": {}}\n{"return": {}}
qom-list|{"return": {}}\n{"return": [{"name": "nic11"}]}
device_add|
qom-list|{"return": {}}
qom-list|{"return": {}}\n{"return": [{"name": "nic1"}]}
"name":"d1","up":false|{"return": {}}\n{"return": {}}
`
	cmd := exec.CommandContext(
		t.Context(),
		"/bin/sh",
		"-uc",
		functions.String()+script,
		"chr-launch-test",
		t.TempDir(),
	)
	cmd.Stdin = strings.NewReader(replies)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("re-plug failed: %v\n%s", err, out)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
