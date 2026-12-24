#!/bin/sh
# chr-launch.sh: run the OFFICIAL mikrotik/chr image (MikroTik RouterOS Cloud
# Hosted Router) as a containerlab node, image untouched.
#
# The image is MikroTik's own Docker Hub distribution (Alpine + qemu +
# /diskimage/chr-<ver>.img + /start.sh). This script is bind-mounted into the
# node and set as its entrypoint by the containerlab `mikrotik_chr` kind. It replaces
# the image's /start.sh, which is not orchestration-ready (containerlab#3116):
# it scans interfaces once before containerlab attaches the links, bridges the
# management NIC so the container IP never reaches the router, and imports no
# startup config.
#
# What it does (vrnetlab's mikrotik/routeros launch.py is the model, re-done
# with the image's own busybox + qemu: no python, no ftp client, no tc):
#   1. waits for the CLAB_INTFS data interfaces containerlab attaches (eth1..N)
#   2. management, transparent: the container's eth0 is bridged with the VM's
#      ether1 tap, and eth0's addresses and default gateways move into RouterOS
#      ether1. The router IS the node's management address: management services
#      reach it directly, nothing is port-forwarded. The image ships only
#      busybox (no tc), so this uses a bridge where vrnetlab uses tc-mirred
#   3. data: one tap per container interface, bridged pairwise (ethN <-> tapN,
#      forwarded like a cable: LLDP, LACP and 802.1X pass, no MAC learning,
#      no multicast snooping, no netfilter, no IPv6 of its own). NIC order
#      in the VM follows the eth index, so container ethN is always RouterOS
#      ether(N+1), even with gaps. The RouterOS link follows the container
#      interface: it is up only while ethN is bridged and has carrier, so a
#      stopped peer, a parked or missing ethN and an admin down at either end
#      of the cable take the RouterOS link down once QEMU confirms the change
#   4. after boot, over IPv6 link-local on the management bridge (no address is
#      added to the management network): sets the credentials and the identity,
#      configures ether1 with the management addresses and keeps their return
#      path in its own VRF (`clab-mgmt`, below), then fetches
#      /ftpboot/config.auto.rsc (the containerlab startup-config, when present)
#      from the launcher and `/import`s it
#   5. prints the ready marker on the container log and waits on qemu
#
# Restart (docker restart, containerlab restart --node): RouterOS keys an
# ethernet interface on its MAC. A NIC that comes back with a new MAC is a NEW
# device (ether1 becomes ether3) and the DHCP client bound to ether1 never
# binds. Docker re-rolls the container's eth0 MAC whenever the netns is
# recreated, so the node id that seeds every NIC MAC and the data NIC count are
# persisted in the container on the first boot and reused: the restarted qemu
# carries the same NICs in the same order and RouterOS keeps ether1..N and
# their config. The REST bootstrap is skipped on a restart; the management
# step re-runs and re-applies the container's current addressing.
#
# Architectures: the image's own qemu (qemu-system-x86_64 on amd64,
#   qemu-system-aarch64 + edk2 on arm64), KVM when /dev/kvm exists, else TCG.
# Args (the kind's Cmd): --hostname H [--username U --password P]
#   (unknown flags are ignored); credentials default to the USERNAME/PASSWORD env
# Env (all optional, set under the node's `env:`); MEM, CPUS and DISK are the
#   official image's own variables:
#   MEM (qemu -m value, default 256 MiB + 8 MiB per data NIC and vCPU), CPUS (default 1),
#   DISK (default 128M), CHR_INTF_WAIT (s, 60), CHR_BOOT_WAIT (s, 300)
# Serial console: port 5000 inside the container
#   (docker exec -it <node> nc 127.0.0.1 5000); the container itself has no
#   address on the management network.
# Ready: /.chr-launch-ready exists once RouterOS is ready (the kind's default
#   healthcheck); it is removed at every start.
# Log lines (docker logs clab-<lab>-<node>), all prefixed "chr-launch:":
#   "RouterOS ready"                   login + startup config done
#   "startup config import FAILED: …"  the router rejected the .rsc (RouterOS's
#                                      own reason, with the line number)
#   "credential bootstrap FAILED: …"   the user/password step failed
#   "management setup FAILED: …"       the ether1 address / mgmt VRF step failed
#   "data NIC check FAILED: …"         RouterOS lacks an interface for a data NIC
#                                      even after re-plugging it (also checked
#                                      after a reboot from inside RouterOS)
#   "RouterOS did not answer within …  after a reboot from inside RouterOS; the
#    after the reboot: not ready"      launcher keeps waiting and checks later
#
# Copyright 2026 NetPilot Labs
# Licensed under the BSD 3-Clause License.
# SPDX-License-Identifier: BSD-3-Clause

set -u

# Credentials come from the USERNAME/PASSWORD env the kind sets (no quoting
# limits on the password); --username/--password still override them.
USERNAME="${USERNAME:-admin}"
PASSWORD="${PASSWORD-admin}"
HOSTNAME_ARG=""
while [ $# -gt 0 ]; do
    case "$1" in
        --username) USERNAME="$2"; shift 2 ;;
        --password) PASSWORD="$2"; shift 2 ;;
        --hostname) HOSTNAME_ARG="$2"; shift 2 ;;
        --connection-mode) shift 2 ;;
        --trace) shift ;;
        *) shift ;;
    esac
done
[ -n "$HOSTNAME_ARG" ] || HOSTNAME_ARG="$(hostname)"

CPUS="${CPUS:-1}"
DISK="${DISK:-128M}"
INTF_WAIT="${CHR_INTF_WAIT:-60}"
BOOT_WAIT="${CHR_BOOT_WAIT:-300}"
INTFS="${CLAB_INTFS:-0}"
STARTUP_CFG=/ftpboot/config.auto.rsc
# Per-container state in the rw layer: survives every restart, gone with the
# container (destroy, redeploy --cleanup).
DONE_MARKER=/.chr-launch-bootstrapped
READY_FILE=/.chr-launch-ready
ID_FILE=/.chr-launch-node-id
NICS_FILE=/.chr-launch-nics
MGMT_TABLE=clab-mgmt
# every management object the launcher creates carries this comment, so each
# boot can find and re-apply them, and SaveConfig can leave them out
MGMT_COMMENT=clab-mgmt
MGMT_BR=br0
# eth0's addressing as last seen: a launcher re-run in the same network
# namespace finds eth0 already bridged and bare
MGMT_FILE=/.chr-launch-mgmt
SYSNET=/sys/class/net

log() { echo "chr-launch: $*"; }

# The kind sets this default before the entrypoint runs. Repeat it for direct
# launcher use, and disable IPv6 on data veths already here before any waits.
# This fallback cannot undo packets sent before the launcher started.
# Keep eth0's addresses until the management hand-over; br0 enables IPv6 itself.
sysctl -qw net.ipv6.conf.default.disable_ipv6=1 ||
    log "could not disable IPv6 for new interfaces"
for d in "$SYSNET"/eth[1-9]*; do
    [ -e "$d" ] || continue
    n="${d##*/eth}"
    case "$n" in *[!0-9]*) continue ;; esac
    sysctl -qw "net.ipv6.conf.eth$n.disable_ipv6=1" ||
        log "could not disable IPv6 on eth$n before setup"
done

rm -f "$READY_FILE"

FETCH_PORT=8080
# QEMU's QMP monitors, inside the container only: one sets the data NICs'
# links and re-plugs NICs RouterOS rejected at boot, the other reports guest
# reboots
QMP_PORT=5001
QMP_EVENT_PORT=5002
REPLUG_MARKER=/.chr-launch-replug

# ---- disk -----------------------------------------------------------------
IMG=""
for f in /diskimage/*.img; do [ -f "$f" ] && IMG="$f" && break; done
if [ -z "$IMG" ]; then
    log "no /diskimage/*.img in this image: not a RouterOS CHR image"
    exit 1
fi
# Only GROW the disk to the floor: an image already larger keeps its tail.
disk_bytes() {
    case "$1" in
        *G|*g) echo $(( ${1%[Gg]} * 1024 * 1024 * 1024 )) ;;
        *M|*m) echo $(( ${1%[Mm]} * 1024 * 1024 )) ;;
        *K|*k) echo $(( ${1%[Kk]} * 1024 )) ;;
        *) echo "$1" ;;
    esac
}
want_bytes="$(disk_bytes "$DISK")"
cur_bytes="$(stat -c %s "$IMG" 2>/dev/null || wc -c < "$IMG")"
if [ "$cur_bytes" -lt "$want_bytes" ] 2>/dev/null; then
    truncate -s "$DISK" "$IMG"
fi

# ---- wait for containerlab's data interfaces ------------------------------
# shellcheck disable=SC2012  # interface names are ethN, ls is safe here
count_intfs() { ls -d "$SYSNET"/eth[1-9]* 2>/dev/null | wc -l; }
waited=0
while [ "$(count_intfs)" -lt "$INTFS" ] && [ "$waited" -lt "$INTF_WAIT" ]; do
    sleep 1
    waited=$((waited + 1))
done
log "interfaces: $(count_intfs) of $INTFS expected after ${waited}s"

# ---- qemu command line ----------------------------------------------------
# The image's own qemu and firmware, as its /start.sh selects them.
case "$(uname -m)" in
    aarch64|arm64)
        QEMU="qemu-system-aarch64 -M virt -pflash /usr/share/qemu/edk2-aarch64-code.fd"
        PCI_BRIDGES=0
        TCG_CPU="-cpu cortex-a57" ;;
    *)
        QEMU="qemu-system-x86_64"
        PCI_BRIDGES=1
        TCG_CPU="" ;;
esac
if [ -e /dev/kvm ]; then
    ACCEL="-cpu host -accel kvm"
else
    ACCEL="$TCG_CPU -accel tcg,split-wx=on"
    log "no /dev/kvm: running under TCG emulation (slow boot)"
fi

# MACs: unique per node AND per NIC. The container's eth0 MAC is unique per
# node, so its LAST TWO octets identify the node; the NIC's last byte is the
# interface index (00 = mgmt, 01 = ether2, …). Two nodes sharing a NIC MAC on
# a link drop each other's frames as their own. The id is read on the FIRST
# boot only and persisted (see Restart in the header).
node_id="$(cat "$ID_FILE" 2>/dev/null)"
case "$node_id" in
    [0-9a-f][0-9a-f]:[0-9a-f][0-9a-f]) ;;
    *)
        e="$(cat "$SYSNET/eth0/address" 2>/dev/null)"
        if [ -n "$e" ]; then
            o2="${e##*:}"; rest_mac="${e%:*}"; o1="${rest_mac##*:}"
            node_id="$o1:$o2"
        else
            node_id="$(hexdump -n2 -e '2/1 "%02x:"' /dev/urandom | sed 's/:$//')"
        fi
        printf '%s\n' "$node_id" > "$ID_FILE" 2>/dev/null \
            || log "node id $node_id not persisted: a restart will renumber the NICs"
        ;;
esac
NET="-netdev tap,id=mgmt,ifname=tap0,script=no,downscript=no -device virtio-net,netdev=mgmt,mac=52:54:00:$node_id:00"
nic_mac() { # nic_mac <index>: the data NIC's MAC, its index in the last octet
    printf '52:54:00:%s:%02x' "$node_id" "$1"
}

check_nic_index() { # check_nic_index <max-index>: reject indices beyond the NIC layout
    # 63 NICs behind bridges are tested. More run into the guest's interrupt
    # vectors (about 100 NICs per vCPU) and SeaBIOS's PCI I/O space (8 bridges).
    if [ "$PCI_BRIDGES" = 1 ] && [ "$1" -gt 63 ]; then
        log "at most 63 data NICs are supported (eth63 / ether64); index $1 is beyond the tested limit"
        return 1
    fi
    # Without bridges (arm64 virt) one bus holds the disk, management and 29 data NICs.
    if [ "$PCI_BRIDGES" != 1 ] && [ "$1" -gt 29 ]; then
        log "at most 29 data NICs fit without PCI bridges (eth29 / ether30); index $1 leaves no PCI slot for the disk"
        return 1
    fi
}

data_nic_speed() { # data_nic_speed <index>: the data NIC's speed in Mb/s
    # The kind writes the validated port-speeds key to CHR_PORT_SPEEDS as
    # "<port>:<Mb/s>" pairs; data NIC <index> is ether<index+1>. Other ports
    # report 10G, the speed a container veth reports.
    for _pair in ${CHR_PORT_SPEEDS:-}; do
        [ "${_pair%%:*}" = "$(( $1 + 1 ))" ] && { printf '%s' "${_pair#*:}"; return; }
    done
    printf '%s' 10000
}

data_nic_device() { # data_nic_device <index> <mac>: the NIC's -device value (also used to re-plug it)
    # A virtio NIC reports no speed and half duplex unless told otherwise, and
    # RouterOS bonds in 802.3ad mode only with full-duplex ports.
    _link="speed=$(data_nic_speed "$1"),duplex=full"
    case "$PCI_BRIDGES" in
        1)
            # The default PC has only 29 free PCI slots, including management.
            # Keep management on the root bus and put data NICs behind bridges.
            # Follow vrnetlab's conservative allocation of 25 NICs per bridge.
            # Omit PXE ROMs to avoid exhausting SeaBIOS option-ROM space.
            # Keep MSI-X, but share one vector between RX/TX queues (plus one
            # for config) to reduce IRQ pressure.
            # Disabling MSI-X entirely can leave NICs missing in RouterOS.
            printf '%s' "virtio-net,id=nic$1,netdev=d$1,mac=$2,bus=chrpci$(( ($1 - 1) / 25 + 1 )),addr=$(printf '0x%x' $(( ($1 - 1) % 25 + 1 ))),romfile=,vectors=2,$_link"
            ;;
        *)
            # ARM64 uses the virt machine and keeps its existing NIC layout.
            printf '%s' "virtio-net,id=nic$1,netdev=d$1,mac=$2,$_link"
            ;;
    esac
}

qemu_data_nic() { # qemu_data_nic <index> <mac>: append-only QEMU arguments
    # Each bridge comes right before its first NIC.
    if [ "$PCI_BRIDGES" = 1 ] && [ $(( ($1 - 1) % 25 )) -eq 0 ]; then
        _bridge=$(( ($1 - 1) / 25 + 1 ))
        printf '%s ' "-device pci-bridge,id=chrpci$_bridge,chassis_nr=$_bridge,bus=pci.0"
    fi
    printf '%s' "-netdev tap,id=d$1,ifname=tap$1,script=no,downscript=no -device $(data_nic_device "$1" "$2")"
}

# ---- management: eth0 + tap0 on one bridge, eth0's addressing to the VM ----
ip_global() { # ip_global <4|6> <dev>: the first global address/prefix
    ip -"$1" addr show dev "$2" 2>/dev/null \
        | sed -n '/scope global/s/^ *inet6\{0,1\} \([^ ]*\) .*/\1/p' | head -n1
}
ip_gw() { # ip_gw <4|6>: the default gateway
    ip -"$1" route show default 2>/dev/null | sed -n 's/^default via \([^ ]*\) .*/\1/p' | head -n1
}
M4="$(ip_global 4 eth0)"; M6="$(ip_global 6 eth0)"
G4="$(ip_gw 4)"; G6="$(ip_gw 6)"
if [ -n "$M4$M6" ]; then
    printf 'M4=%s\nM6=%s\nG4=%s\nG6=%s\n' "$M4" "$M6" "$G4" "$G6" > "$MGMT_FILE" 2>/dev/null || true
elif [ -f "$MGMT_FILE" ]; then
    # shellcheck disable=SC1090  # written by this script, four plain assignments
    . "$MGMT_FILE"
fi
log "management: ${M4:-no IPv4}${M6:+, $M6} via ${G4:-no gateway}${G6:+, $G6}"

tunctl -t tap0 >/dev/null 2>&1 || ip tuntap add dev tap0 mode tap
if [ ! -e "$SYSNET/$MGMT_BR" ]; then
    _mtu="$(cat "$SYSNET/eth0/mtu" 2>/dev/null || echo 1500)"
    ip addr flush dev eth0
    # The launcher's side of the bootstrap channel: IPv6 link-local on the
    # bridge only. eth0 and tap0 are plain bridge ports.
    sysctl -qw net.ipv6.conf.default.accept_ra=0 2>/dev/null
    brctl addbr "$MGMT_BR"
    brctl setfd "$MGMT_BR" 0 2>/dev/null
    echo 16384 > "$SYSNET/$MGMT_BR/bridge/group_fwd_mask" 2>/dev/null
    ip link set "$MGMT_BR" address "52:54:01:$node_id:00"
    ip link set tap0 mtu "$_mtu"
    ip link set "$MGMT_BR" mtu "$_mtu"
    # eth0 joins the bridge only once ether1 is configured (mgmt_attach): until
    # then nothing the router sends (its boot-time router advertisements, CHR's
    # DHCP discovers) reaches the management network.
    brctl addif "$MGMT_BR" tap0
    sysctl -qw net.ipv6.conf.eth0.disable_ipv6=1 net.ipv6.conf.tap0.disable_ipv6=1 \
        "net.ipv6.conf.$MGMT_BR.disable_ipv6=0" "net.ipv6.conf.$MGMT_BR.accept_ra=0" \
        "net.ipv6.conf.$MGMT_BR.router_solicitations=0" ||
        log "could not set IPv6 on $MGMT_BR, eth0 and tap0"
fi
ip link set tap0 up
ip link set "$MGMT_BR" up
# RouterOS's ether1 link-local address, from the MAC this script gives it
VM_LL="fe80::5054:ff:fe${node_id%%:*}:${node_id##*:}00"
VM_EP="$VM_LL%$MGMT_BR"
# The bridge's own link-local address (the startup-config fetch source). Read
# once qemu runs: until then tap0, the bridge's only port, has no carrier and
# the address stays tentative.
LL=""
bridge_ll() {
    _w=0
    while [ -z "$LL" ] && [ "$_w" -lt 20 ]; do
        LL="$(ip -6 addr show dev "$MGMT_BR" 2>/dev/null | grep -v tentative \
            | sed -n 's/^ *inet6 \(fe80::[^/]*\)\/64 .*/\1/p' | head -n1)"
        [ -n "$LL" ] || { sleep 1; _w=$((_w + 1)); }
    done
    [ -n "$LL" ] || log "no IPv6 link-local on $MGMT_BR"
}

# NIC order = PCI order = the order of the -device args below. Walk
# eth1..ethMAX so a gap (links on ether2 and ether5 only) keeps RouterOS
# numbering aligned: a missing ethN still gets a tap, just no bridge. The count
# never shrinks across restarts: a `docker restart` recreates the netns and
# every lab veth of the node is gone, and a NIC absent for one boot loses the
# config bound to it. The tap keeps ether(N+1) a real interface, its link comes
# back when containerlab restores the veth or the lab is redeployed.
max=0
for d in "$SYSNET"/eth[1-9]*; do
    [ -e "$d" ] || continue
    n="${d##*/eth}"
    [ "$n" -gt "$max" ] && max="$n"
done
prev="$(cat "$NICS_FILE" 2>/dev/null)"
case "$prev" in *[!0-9]*|"") prev=0 ;; esac
[ "$prev" -gt "$max" ] && max="$prev"
# The wait above can end short of CLAB_INTFS on a large lab (links attach after
# every container started): the NIC set still spans the expected count, and
# the watcher bridges the late veths.
case "$INTFS" in *[!0-9]*|"") INTFS=0 ;; esac
[ "$INTFS" -gt "$max" ] && max="$INTFS"
check_nic_index "$max" || exit 1
[ "$max" -gt "$prev" ] && { printf '%s\n' "$max" > "$NICS_FILE" 2>/dev/null || true; }

# RouterOS v7 memory ≈ 256 + 8·CPUS·(ifaces) MiB (MikroTik CHR system
# requirements). Scale by the HIGHEST generated NIC, not CLAB_INTFS: a sparse
# link on ether64 means CLAB_INTFS=1 yet 63 data NICs are created below.
if [ -z "${MEM:-}" ]; then
    MEM=$((256 + 8 * CPUS * max))
fi

bridge_eth() { # bridge_eth <i>: container ethI joins brI beside tapI (brI made once)
    _mtu="$(cat "$SYSNET/eth$1/mtu" 2>/dev/null || echo 1500)"
    if [ ! -e "$SYSNET/br$1" ]; then
        brctl addbr "br$1"
        ip link set "br$1" mtu "$_mtu"
        ip link set "tap$1" mtu "$_mtu"
        # Forward the reserved 01:80:c2:00:00:0X groups, as tc mirred does:
        # 802.1X (bit 3), LLDP (bit 14) and every other bit the bridge
        # accepts (65528, the value netlab sets). STP BPDUs pass because STP
        # is off. The bridge refuses LACP (bit 2), so each port forwards it
        # (below); pause frames (bit 1) never cross a bridge.
        echo 65528 > "$SYSNET/br$1/bridge/group_fwd_mask" ||
            log "could not enable link-local forwarding on bridge br$1"
        # A cable does not filter multicast: without snooping the bridge
        # floods every group, also once a lab runs an IGMP or MLD querier.
        echo 0 > "$SYSNET/br$1/bridge/multicast_snooping" ||
            log "could not turn multicast snooping off on bridge br$1"
        brctl addif "br$1" "tap$1"
        echo 4 > "$SYSNET/tap$1/brport/group_fwd_mask" ||
            log "could not enable LACP forwarding on tap$1 (bridge br$1)"
        # The bridge stands in for a cable, so neither port learns MACs. A
        # learning bridge drops a frame whose destination it learned on the
        # port the frame came in on: after a MAC moves between the two sides
        # (an MLAG peer link, a bond failover), frames to it from that side
        # are dropped until the MAC is seen on the other port or ages out
        # (300 s). busybox brctl has no learning option.
        echo 0 > "$SYSNET/tap$1/brport/learning" ||
            log "could not turn MAC learning off on tap$1 (bridge br$1)"
        # A cable sends nothing of its own: no IPv6 on the bridge or its
        # ports, so they send no router solicitations, MLD reports or DAD
        # probes to RouterOS or the peer (vrnetlab flushes IPv6 on its taps).
        sysctl -qw "net.ipv6.conf.br$1.disable_ipv6=1" ||
            log "could not disable IPv6 on bridge br$1"
        sysctl -qw "net.ipv6.conf.tap$1.disable_ipv6=1" ||
            log "could not disable IPv6 on tap$1 (bridge br$1)"
    fi
    sysctl -qw "net.ipv6.conf.eth$1.disable_ipv6=1" ||
        log "could not disable IPv6 on eth$1 (bridge br$1)"
    # Bridged frames skip netfilter, as with vrnetlab's tc mirred: Docker's
    # DNS NAT rules in this namespace would otherwise track and defragment
    # them. Per network namespace (Linux 5.3 and later), present only while
    # br_netfilter is loaded (it can load later, so set on every join); the
    # per-bridge nf_call_* cannot turn it off.
    if [ -d /proc/sys/net/bridge ]; then
        sysctl -qw net.bridge.bridge-nf-call-iptables=0 \
            net.bridge.bridge-nf-call-ip6tables=0 \
            net.bridge.bridge-nf-call-arptables=0 ||
            log "could not keep bridged frames out of netfilter (bridge br$1)"
    fi
    brctl addif "br$1" "eth$1"
    echo 4 > "$SYSNET/eth$1/brport/group_fwd_mask" ||
        log "could not enable LACP forwarding on eth$1 (bridge br$1)"
    # A veth that rejoins a bridge already up forwards before learning is off:
    # drop what it learned in between.
    echo 0 > "$SYSNET/eth$1/brport/learning" ||
        log "could not turn MAC learning off on eth$1 (bridge br$1)"
    echo 1 > "$SYSNET/eth$1/brport/flush" 2>/dev/null
    ip link set "eth$1" up
    ip link set "br$1" up
}
nic_limit() { # nic_limit <sleep or timeout> <seconds> [command...]
    _wait="$1"; _limit="$2"; shift 2
    if [ -n "${nic_deadline:-}" ]; then
        _left=$((nic_deadline - $(date +%s)))
        [ "$_left" -gt 0 ] || return 1
        [ "$_left" -ge "$_limit" ] || _limit=$_left
    fi
    "$_wait" "$_limit" "$@"
}
qmp() { # qmp <command>...: run QMP commands (one JSON object each), print the replies
    # The session stays open QMP_HOLD seconds (default 1) for the replies.
    { printf '%s\n' '{"execute":"qmp_capabilities"}' "$@"; nic_limit sleep "${QMP_HOLD:-1}"; } \
        | nic_limit timeout "${QMP_TIMEOUT:-5}" nc 127.0.0.1 "$QMP_PORT" 2>/dev/null
}
# QEMU keeps tapN up whatever happens to ethN, so RouterOS would keep its link
# when the peer node stops, either end of the cable is set down, or ethN is
# parked or gone. The link of data NIC N (QMP set_link on its netdev dN, which
# also stops tapN passing frames) is therefore up only while ethN is in brN and
# up with carrier (operstate "up"). busybox has no netlink monitor, so this
# polls every 100 ms. Changes from one poll share a QMP session, and a
# session that does not return every reply is tried again.
follow_carrier() { # follow_carrier: track carrier until the next bridge scan
    _p=0
    while [ "$_p" -lt 20 ] && kill -0 "$QEMU_PID" 2>/dev/null; do
        set --
        _new=""; _retry=""; _msg=""; i=1
        for _was in $_set; do
            # A new guest NIC needs its carrier set even if the veth did not
            # change. Consume the marker before sampling so a later re-plug
            # can request another refresh while this one is in flight.
            if [ -f "$REPLUG_MARKER.$i" ]; then
                rm -f "$REPLUG_MARKER.$i"
                _was=unknown
            fi
            _os=missing
            [ -e "$SYSNET/eth$i" ] && _os=unbridged
            [ -e "$SYSNET/br$i/brif/eth$i" ] && read -r _os 2>/dev/null <"$SYSNET/eth$i/operstate"
            _st=down
            [ "$_os" = up ] && _st=up
            _new="$_new $_st"
            if [ "$_st" != "$_was" ]; then
                _up=false
                [ "$_st" = up ] && _up=true
                set -- "$@" "{\"execute\":\"set_link\",\"arguments\":{\"name\":\"d$i\",\"up\":$_up}}"
                _msg="$_msg, eth$i $_os: RouterOS ether$((i + 1)) link $_st"
                _was=unknown
            fi
            _retry="$_retry $_was"
            i=$((i + 1))
        done
        if [ $# -gt 0 ]; then
            if [ "$(qmp "$@" | grep -c '^{"return": *{}')" -eq $(($# + 1)) ]; then
                _set="$_new"
                _qmp_warned=false
                log "link${_msg#,}"
            else
                # Some commands may have run even if their replies were lost.
                _set="$_retry"
                [ "$_qmp_warned" = true ] || log "QMP set_link not confirmed, retrying carrier updates:${_msg#,}"
                _qmp_warned=true
                sleep 1
                return
            fi
        fi
        nap
        _p=$((_p + 1))
    done
}
# A veth that lands or returns while qemu runs (containerlab restores a link
# right after a restart --node, a large lab attaches late, a peer node's
# redeploy recreates the pair) joins its bridge as it appears, so the RouterOS
# interface behind tapN gets its link back without a restart here.
# Only an up veth is bridged: one that containerlab parks for a restart, or
# that leaves with a deleted pair, is set down before the kernel takes it out
# of its bridge, and bridging it then would only fail.
watch_links() {
    _warned=""
    # Use short sessions for carrier updates. QEMU starts with every NIC up.
    # A read with a timeout on a fifo that nobody writes to is a sleep without
    # a fork (the fifo is held open on an fd, as in rest_raw).
    QMP_HOLD=0.1
    QMP_TIMEOUT=1
    _qmp_warned=false
    _set=""
    i=1
    while [ "$i" -le "$max" ]; do _set="$_set up"; i=$((i + 1)); done
    rm -f "/tmp/chr-links.$$"
    if mkfifo "/tmp/chr-links.$$" 2>/dev/null; then
        exec 3<>"/tmp/chr-links.$$"
        rm -f "/tmp/chr-links.$$"
        # shellcheck disable=SC3045  # busybox ash: read -t takes fractions of a second
        nap() { read -r -t 0.1 _ <&3; }
    else
        nap() { sleep 0.1; }
    fi
    # QEMU opens its monitor a moment after it starts. Keep watching the
    # veths if the monitor takes longer, and try pending changes with backoff.
    _start=$(date +%s)
    until [ "$(qmp | grep -c '^{"return": *{}')" -eq 1 ]; do
        kill -0 "$QEMU_PID" 2>/dev/null || return
        if [ $(( $(date +%s) - _start )) -ge 10 ]; then
            log "QMP monitor did not answer within 10 s, will retry pending carrier updates"
            _qmp_warned=true
            break
        fi
        nap
    done
    while kill -0 "$QEMU_PID" 2>/dev/null; do
        i=1
        while [ "$i" -le "$max" ]; do
            if [ -e "$SYSNET/eth$i" ] && [ ! -e "$SYSNET/br$i/brif/eth$i" ] &&
                [ $(( $(cat "$SYSNET/eth$i/flags" 2>/dev/null || echo 0) & 1 )) -eq 1 ]; then
                bridge_eth "$i" && log "link eth$i attached: bridged to tap$i"
            fi
            i=$((i + 1))
        done
        for d in "$SYSNET"/eth[1-9]*; do
            [ -e "$d" ] || continue
            n="${d##*/eth}"
            [ "$n" -gt "$max" ] || continue
            case " $_warned " in *" $n "*) continue ;; esac
            _warned="$_warned $n"
            log "link eth$n attached after qemu started with $max data NICs: no RouterOS interface for it until the node is restarted"
        done
        follow_carrier
    done
}

i=1
speeds=""
while [ "$i" -le "$max" ]; do
    tap="tap$i"
    tunctl -t "$tap" >/dev/null 2>&1 || ip tuntap add dev "$tap" mode tap
    [ -e "$SYSNET/eth$i" ] && bridge_eth "$i"
    ip link set "$tap" up
    NET="$NET $(qemu_data_nic "$i" "$(nic_mac "$i")")"
    speeds="$speeds ether$((i + 1))=$(data_nic_speed "$i")"
    i=$((i + 1))
done
# One line with the speed of every data NIC, so a port-speeds entry for a
# port this node does not create is visible here.
[ "$max" -gt 0 ] && log "data NIC speeds (Mb/s):$speeds"

# shellcheck disable=SC2086
$QEMU $ACCEL -display none -monitor none \
    -qmp "tcp:127.0.0.1:$QMP_PORT,server,nowait" \
    -qmp "tcp:127.0.0.1:$QMP_EVENT_PORT,server,nowait" \
    -m "$MEM" -smp "cpus=$CPUS" \
    -drive "file=$IMG,format=raw" \
    -serial telnet:0.0.0.0:5000,server,nowait \
    $NET &
QEMU_PID=$!
trap 'kill "$QEMU_PID" 2>/dev/null; wait "$QEMU_PID" 2>/dev/null; exit 0' TERM INT
log "qemu started (pid $QEMU_PID, mem ${MEM}M, cpus $CPUS, data nics $max)"
rm -f "$REPLUG_MARKER".*
watch_links &

# ---- REST helpers ---------------------------------------------------------
json_str() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'; }
rest() { # rest <user:pass> <path> [json]
    # Basic auth in a header, never in the URL: a password containing a URI
    # delimiter (#, ?, /) would change where the authority ends. REST_T is the
    # read timeout (default 20s).
    _auth="Authorization: Basic $(printf '%s' "$1" | base64 | tr -d '\n')"
    if [ $# -ge 3 ]; then
        wget -q -O- -T "${REST_T:-20}" --header "Content-Type: application/json" \
            --header "$_auth" --post-data "$3" "http://[$VM_EP]/rest/$2" 2>/dev/null
    else
        set -- wget -q -O- -T "${REST_T:-20}" --header "$_auth" "http://[$VM_EP]/rest/$2"
        [ -z "${REST_LIMIT:-}" ] || set -- nic_limit timeout "$REST_LIMIT" "$@"
        "$@" 2>/dev/null
    fi
}
# busybox wget discards the body of an HTTP error response, and RouterOS puts
# its diagnosis ONLY there ({"detail":"Script Error: … (line N column M)"}; its
# /log stays silent). So the calls whose failure must be readable go over a raw
# HTTP POST through busybox nc. busybox nc exits the moment stdin hits EOF,
# reply or not, and RouterOS keeps the connection open despite
# `Connection: close`, so the request side is held open on a fifo and closed
# once Content-Length bytes of body have arrived.
resp_complete() { # resp_complete <file>: headers + Content-Length bytes of body arrived
    _cl="$(grep -i -m1 '^Content-Length:' "$1" 2>/dev/null | tr -dc '0-9')"
    [ -n "$_cl" ] || return 1
    grep -q -m1 '^\r*$' "$1" 2>/dev/null || return 1
    [ "$(sed '1,/^\r*$/d' "$1" | wc -c | tr -d ' ')" -ge "$_cl" ]
}
rest_raw() { # rest_raw <user:pass> <path> <json> <timeout-s>  -> "<status> <body>"
    _f="/tmp/chr-rest.$$"; rm -f "$_f" "$_f.out"; mkfifo "$_f" || return 1
    timeout "$(( $4 + 5 ))" nc "$VM_EP" 80 <"$_f" >"$_f.out" 2>/dev/null &
    _pid=$!
    exec 7>"$_f"
    printf 'POST /rest/%s HTTP/1.1\r\nHost: [%s]\r\nAuthorization: Basic %s\r\nContent-Type: application/json\r\nContent-Length: %s\r\nConnection: close\r\n\r\n%s' \
        "$2" "$VM_LL" "$(printf '%s' "$1" | base64 | tr -d '\n')" \
        "$(printf '%s' "$3" | wc -c | tr -d ' ')" "$3" >&7
    _left=$4
    while kill -0 "$_pid" 2>/dev/null && ! resp_complete "$_f.out" && [ "$_left" -gt 0 ]; do
        sleep 1; _left=$(( _left - 1 ))
    done
    exec 7>&-
    wait "$_pid" 2>/dev/null
    _st="$(head -n1 "$_f.out" 2>/dev/null | tr -d '\r' | cut -d' ' -f2)"
    _body="$(sed '1,/^\r*$/d' "$_f.out" 2>/dev/null | tr -d '\r')"
    rm -f "$_f" "$_f.out"
    printf '%s %s' "${_st:-000}" "$_body"
}
# RouterOS REST returns the object/array on success and an empty body for a
# bare `set`: only an explicit error object is a failure here. A silently
# failed call is caught by the read-back checks that follow each step.
is_err() { case "$1" in *'"error"'*) return 0 ;; *) return 1 ;; esac; }

# ---- wait for RouterOS ----------------------------------------------------
waited=0
AUTH=""
# A fresh official CHR disk has ONLY the factory `admin` account (blank
# password): the first boot authenticates as that account whatever --username
# asks for, and the requested user is created below. On a restart the pair that
# answers is the requested user.
while [ -z "$AUTH" ]; do
    for _cred in "admin:" "admin:$PASSWORD" "$USERNAME:$PASSWORD"; do
        rest "$_cred" system/resource >/dev/null 2>&1 && { AUTH="$_cred"; break; }
    done
    [ -n "$AUTH" ] && break
    if ! kill -0 "$QEMU_PID" 2>/dev/null; then
        log "qemu exited during boot"
        exit 1
    fi
    sleep 2
    waited=$((waited + 2))
    if [ "$waited" -ge "$BOOT_WAIT" ]; then
        log "RouterOS did not answer within ${BOOT_WAIT}s: leaving qemu running"
        wait "$QEMU_PID"
        exit 1
    fi
done
log "RouterOS answered after ${waited}s"

# ---- data NICs: every one must be a RouterOS interface ----------------------
# RouterOS's kernel can veto a virtio NIC that registers while RouterOS itself
# starts up: the driver's probe fails with -1 and the interface never appears.
# With more than about 33 NICs one or more are hit, and which one depends on
# timing. The NIC itself is fine: plugged in again after boot it registers
# normally, and RouterOS re-attaches the port's config, which it keys by MAC.
# So wait until the interface list stops growing, then re-plug every NIC
# RouterOS lacks, at the same PCI address. The same happens on every boot of
# RouterOS, so this runs again after a reboot from inside RouterOS (below).
ros_macs() { # the orig-mac-address of every RouterOS ethernet interface, lower case
    _ethernet="$(REST_LIMIT="${REST_T:-20}" rest "$AUTH" interface/ethernet)" || return 1
    printf '%s' "$_ethernet" | tr '{' '\n' \
        | sed -n 's/.*"orig-mac-address":"\([^"]*\)".*/\1/p' | tr 'A-F' 'a-f'
}
missing_nics() { # indices of the data NICs RouterOS has no interface for
    _have="$(ros_macs)" || return 1
    _i=1
    while [ "$_i" -le "$max" ]; do
        case "$_have" in *"$(nic_mac "$_i")"*) ;; *) printf '%s ' "$_i" ;; esac
        _i=$((_i + 1))
    done
}
ether_names() { # ether_names <index>...: the RouterOS names of data NICs
    for _i; do printf 'ether%s ' $((_i + 1)); done
}
qmp_nic_present() { # 0: present, 1: absent, 2: monitor did not confirm either
    # Only a successful list of the named devices can prove the ID is free.
    _devices="$(qmp '{"execute":"qom-list","arguments":{"path":"/machine/peripheral"}}')" || return 2
    _devices="$(printf '%s\n' "$_devices" | grep '^{"return": *\[.*\]}[[:space:]]*$')" || return 2
    printf '%s\n' "$_devices" | grep -q "\"name\": *\"nic$1\""
}
replug_nic() { # replug_nic <index>: unplug data NIC <index>, plug it back at the same address
    _delete="{\"execute\":\"device_del\",\"arguments\":{\"id\":\"nic$1\"}}"
    _add="{\"execute\":\"human-monitor-command\",\"arguments\":{\"command-line\":\"device_add $(data_nic_device "$1" "$(nic_mac "$1")")\"}}"
    _adding=false; _added=false
    while :; do
        if [ -n "$_delete" ] && _reply="$(qmp "$_delete")" &&
            [ "$(printf '%s\n' "$_reply" | grep -c '^{"return": *{}')" -eq 2 ]; then
            _delete=""
        fi
        # ACPI eject is asynchronous. Only a successful query showing absence
        # permits an add, including after a previous add whose reply was lost.
        qmp_nic_present "$1"
        case "$?:$_adding" in
            0:true) _added=true; break ;;
            1:*)
                _delete=""; _adding=true
                if _reply="$(qmp "$_add")" && printf '%s\n' "$_reply" | grep -q '^{"return": *""}'; then
                    _added=true
                    break
                fi
                ;;
        esac
        nic_limit sleep 1 || break
    done
    # A lost add reply can still leave a new NIC whose carrier needs refreshing.
    [ "$_adding" = true ] && touch "$REPLUG_MARKER.$1" && [ "$_added" = true ]
}
check_data_nics() { # re-plug the data NICs RouterOS lacks; fails with $miss still missing
    # Match the healthcheck's replugWait allowance for the entire check.
    nic_deadline=$(( $(date +%s) + 180 ))
    miss="$(seq 1 "$max")"
    _n=-1; _same=0; _t=0
    while [ "$_same" -lt 3 ] && [ "$_t" -lt 60 ]; do
        # grep -c, not wc -l: the REST reply ends without a newline
        _c=$(ros_macs | grep -c .)
        [ "$_c" -gt "$max" ] && break
        if [ "$_c" -eq "$_n" ]; then _same=$((_same + 1)); else _same=0; _n=$_c; fi
        nic_limit sleep 2 || return 1
        _t=$((_t + 2))
    done
    if _missing="$(missing_nics)"; then miss="$_missing"; fi
    _round=1
    while [ -n "$miss" ] && [ "$PCI_BRIDGES" = 1 ] && [ "$_round" -le 3 ]; do
        # shellcheck disable=SC2086  # a list of indices
        log "RouterOS has no interface for $(ether_names $miss)(attempt $_round): re-plugging"
        for _i in $miss; do
            [ "$(date +%s)" -lt "$nic_deadline" ] || return 1
            replug_nic "$_i" || log "re-plug of ether$((_i + 1)) did not complete"
        done
        _t=0
        while :; do
            if _missing="$(missing_nics)"; then miss="$_missing"; fi
            [ -n "$miss" ] && [ "$_t" -lt 20 ] || break
            nic_limit sleep 2 || return 1
            _t=$((_t + 2))
        done
        _round=$((_round + 1))
    done
    [ -z "$miss" ] || return 1
    [ "$_round" -gt 1 ] && log "all $max data NICs are RouterOS interfaces after re-plugging"
    return 0
}
if ! check_data_nics; then
    # shellcheck disable=SC2086  # a list of indices
    log "data NIC check FAILED: RouterOS has no interface for $(ether_names $miss)(of $max data NICs)"
    wait "$QEMU_PID"
    exit 0
fi

# Ready means a user can log in: RouterOS starts its SSH server well after REST
# answers on a slow boot (about 40 s later under TCG on arm64), so when the
# configuration keeps SSH enabled, its port must send the banner first.
# A config that disables SSH is not waited for; a banner that never comes is
# logged and the node is still declared ready (REST works).
ssh_banner() { (sleep 3) | nc "$VM_EP" 22 2>/dev/null | head -c 7; }
ready() {
    case "$(rest "$AUTH" "ip/service?name=ssh")" in
        *'"disabled":"false"'*)
            _t0=$(date +%s)
            until [ "$(ssh_banner)" = "SSH-2.0" ]; do
                if [ $(( $(date +%s) - _t0 )) -ge "$BOOT_WAIT" ]; then
                    log "SSH did not answer within $(( $(date +%s) - _t0 ))s (REST works)"
                    break
                fi
                sleep 2
            done
            ;;
    esac
    touch "$READY_FILE" 2>/dev/null || true
    log "RouterOS ready"
}

# A failed step WITHHOLDS the ready marker (qemu keeps running, so the node can
# still be inspected over the serial console, port 5000 in the container).
bootstrap_fail() {
    log "credential bootstrap FAILED: $1"
    wait "$QEMU_PID"
    exit 0
}

# ---- management: ether1 in its own VRF -------------------------------------
# The VRF owns its routing table and connected routes. Services must bind to
# it explicitly; source-policy rules are unnecessary. The link-local REST
# channel survives the handoff once www and ether1 belong to the same VRF.
mgmt_fail() {
    log "management setup FAILED: $1 (redeploy the node: containerlab deploy --reconfigure)"
    wait "$QEMU_PID"
    exit 0
}
rest_has() { # rest_has <path?query>: the GET answered a non-empty JSON array
    case "$(rest "$AUTH" "$1")" in '['*'{'*) return 0 ;; *) return 1 ;; esac
}
rest_add() { # rest_add <what> <path> <json>: a 2xx with no error object, else mgmt_fail with the router's detail
    _r="$(rest_raw "$AUTH" "$2" "$3" 20)"
    case "$_r" in
        2??\ *) is_err "$_r" && mgmt_fail "$1: ${_r#* }" ;;
        *) mgmt_fail "$1: ${_r:-no response}" ;;
    esac
}
rest_count() { # rest_count <path?query>: number of objects the GET answered
    rest "$AUTH" "$1" | tr '{' '\n' | grep -c '"\.id"'
}
rest_clear() { # rest_clear <menu>: remove its clab-mgmt objects
    _ids="$(rest "$AUTH" "$1?comment=$MGMT_COMMENT" | tr '{' '\n' \
        | sed -n 's/.*"\.id":"\([^"]*\)".*/\1/p' | paste -sd, -)"
    [ -z "$_ids" ] || rest_add "remove old $1" "$1/remove" "{\".id\":\"$_ids\"}"
}
# A native VRF creates its routing table asynchronously. Move the interface
# and services together in a router-local background job, then prove the
# handoff before configuring addresses/routes or attaching external eth0.
mgmt_vrf_ready() {
    rest_has "ip/vrf?name=$MGMT_TABLE&interfaces=ether1&comment=$MGMT_COMMENT&disabled=false" || return 1
    rest_has "routing/table?name=$MGMT_TABLE&dynamic=true&invalid=false" || return 1
    for _svc in ssh www www-ssl api api-ssl winbox telnet; do
        rest_has "ip/service?name=$_svc&vrf=$MGMT_TABLE&dynamic=false" || return 1
    done
    case "$(rest "$AUTH" snmp)" in
        *"\"vrf\":\"$MGMT_TABLE\""*) return 0 ;;
        *) return 1 ;;
    esac
}
mgmt_vrf() {
    if rest_has "ip/vrf?name=$MGMT_TABLE&interfaces=ether1&comment=$MGMT_COMMENT&disabled=false"; then
        # User service overrides are applied by startup-config, after the
        # first-boot defaults. Do not overwrite them on a restart.
        [ -f "$DONE_MARKER" ] && return 0
    else
        if rest_has "routing/table?name=$MGMT_TABLE"; then
            mgmt_fail "table $MGMT_TABLE already exists without the launcher's VRF; use a fresh container"
        fi
        _script=":delay 1s; /ip vrf add name=$MGMT_TABLE interfaces=ether1 place-before=0 comment=$MGMT_COMMENT; /ip service set ssh,www,www-ssl,api,api-ssl,winbox,telnet vrf=$MGMT_TABLE; /snmp set vrf=$MGMT_TABLE"
        rest_add "start management VRF handoff" execute "{\"script\":\"$(json_str "$_script")\"}"
    fi
    _start=$(date +%s)
    until mgmt_vrf_ready; do
        [ $(( $(date +%s) - _start )) -lt "$BOOT_WAIT" ] \
            || mgmt_fail "VRF handoff did not complete; inspect RouterOS script errors through the serial console"
        sleep 1
    done
    log "management VRF $MGMT_TABLE: ether1, routing table and service bindings verified"
}
# The tagged objects already match the container's addressing (a restart with
# the same IP): leave them alone, re-applying would only drop live sessions.
mgmt_in_place() {
    _want=0
    rest_has "ip/vrf?name=$MGMT_TABLE&interfaces=ether1&comment=$MGMT_COMMENT&disabled=false" || return 1
    if [ -n "$M4" ]; then
        rest_has "ip/address?interface=ether1&address=$M4&comment=$MGMT_COMMENT" || return 1
        [ -z "$G4" ] || rest_has "ip/route?routing-table=$MGMT_TABLE&dst-address=0.0.0.0/0&gateway=$G4@$MGMT_TABLE" || return 1
        _want=$((_want + 1))
    fi
    if [ -n "$M6" ]; then
        rest_has "ipv6/address?interface=ether1&address=$M6&comment=$MGMT_COMMENT" || return 1
        [ -z "$G6" ] || rest_has "ipv6/route?routing-table=$MGMT_TABLE&dst-address=::/0&gateway=$G6@$MGMT_TABLE" || return 1
        _want=$((_want + 1))
    fi
    [ "$(rest_count "ip/address?comment=$MGMT_COMMENT")$(rest_count "ipv6/address?comment=$MGMT_COMMENT")" \
        = "$([ -n "$M4" ] && echo 1 || echo 0)$([ -n "$M6" ] && echo 1 || echo 0)" ] || return 1
    rest_has "ipv6/nd?interface=ether1&ra-lifetime=none" || return 1
    [ "$_want" -gt 0 ]
}
mgmt_setup() {
    mgmt_vrf
    if mgmt_in_place; then
        log "management on ether1 unchanged: ${M4:-no IPv4}${M6:+, $M6}"
        return 0
    fi
    for _m in ip/route ipv6/route ip/address ipv6/address; do rest_clear "$_m"; done
    _c="\"comment\":\"$MGMT_COMMENT\""
    if [ -n "$M4" ]; then
        rest_add "ether1 address $M4" ip/address/add "{\"address\":\"$M4\",\"interface\":\"ether1\",$_c}"
        [ -z "$G4" ] || rest_add "default via $G4 in VRF $MGMT_TABLE" ip/route/add \
            "{\"dst-address\":\"0.0.0.0/0\",\"gateway\":\"$G4@$MGMT_TABLE\",\"routing-table\":\"$MGMT_TABLE\",$_c}"
    fi
    if [ -n "$M6" ]; then
        rest_add "ether1 address $M6" ipv6/address/add \
            "{\"address\":\"$M6\",\"interface\":\"ether1\",\"advertise\":\"no\",$_c}"
        [ -z "$G6" ] || rest_add "IPv6 default via $G6 in VRF $MGMT_TABLE" ipv6/route/add \
            "{\"dst-address\":\"::/0\",\"gateway\":\"$G6@$MGMT_TABLE\",\"routing-table\":\"$MGMT_TABLE\",$_c}"
    fi
    _id="$(rest "$AUTH" "ip/dhcp-client?interface=ether1" | sed -n 's/.*"\.id":"\([^"]*\)".*/\1/p' | head -n1)"
    [ -z "$_id" ] || rest_add "disable the ether1 DHCP client" ip/dhcp-client/set \
        "{\"numbers\":\"$_id\",\"disabled\":\"yes\"}"
    # RouterOS's default ND entry (interface=all, ra-lifetime=30m) sends router
    # advertisements on ether1 too, and every host on the management network
    # with accept_ra would install the router as its IPv6 default route. An
    # ether1 entry with ra-lifetime=none keeps the RAs harmless and withdraws a
    # route a host already learned (a disabled entry does not override "all").
    # /ipv6/nd keeps no comment, so its entry is found by interface.
    _nd="$(rest "$AUTH" "ipv6/nd?interface=ether1" | sed -n 's/.*"\.id":"\([^"]*\)".*/\1/p' | head -n1)"
    if [ -n "$_nd" ]; then
        rest_add "ether1 router advertisements off" ipv6/nd/set \
            "{\"numbers\":\"$_nd\",\"ra-lifetime\":\"none\",\"disabled\":\"no\"}"
    else
        rest_add "ether1 router advertisements off" ipv6/nd/add \
            "{\"interface\":\"ether1\",\"ra-lifetime\":\"none\"}"
    fi
    # Prove they took (a transport flake answers an empty body, which is not
    # an error by the set-contract).
    if [ -n "$M4" ]; then
        rest_has "ip/address?interface=ether1&address=$M4" || mgmt_fail "$M4 not on ether1"
    fi
    mgmt_in_place || mgmt_fail "management addressing or routes not applied"
    log "management on ether1: ${M4:-no IPv4}${M6:+, $M6}, return path in VRF $MGMT_TABLE"
}
# Keep discovery on static data interfaces, excluding management. Set this only
# on first boot, before attaching eth0: startup-config and subsequent user changes
# can select a different list, and restarts must preserve that choice.
discovery_setup() {
    rest_add "management interface list" interface/list/add \
        "{\"name\":\"clab-management\",\"comment\":\"$MGMT_COMMENT\"}"
    rest_add "management interface list member" interface/list/member/add \
        "{\"list\":\"clab-management\",\"interface\":\"ether1\",\"comment\":\"$MGMT_COMMENT\"}"
    rest_add "discovery interface list" interface/list/add \
        "{\"name\":\"clab-discovery\",\"include\":\"static\",\"exclude\":\"clab-management\",\"comment\":\"$MGMT_COMMENT\"}"
    rest_add "management discovery off" ip/neighbor/discovery-settings/set \
        '{"discover-interface-list":"clab-discovery"}'
    rest_has "interface/list?name=clab-management&comment=$MGMT_COMMENT" \
        || mgmt_fail "management interface list not applied"
    rest_has "interface/list/member?list=clab-management&interface=ether1&disabled=false&comment=$MGMT_COMMENT" \
        || mgmt_fail "management interface list member not applied"
    rest_has "interface/list?name=clab-discovery&include=static&exclude=clab-management&comment=$MGMT_COMMENT" \
        || mgmt_fail "discovery interface list not applied"
    case "$(rest "$AUTH" ip/neighbor/discovery-settings)" in
        *'"discover-interface-list":"clab-discovery"'*) : ;;
        *) mgmt_fail "management discovery policy not applied" ;;
    esac
    log "neighbor discovery: static interfaces except ether1 (clab-discovery)"
}
# Join the management network, then have the router reach its gateway from the
# management address: proves the return path both ways, and the ARP/ND request
# refreshes the gateway's neighbor entry when the IP was used by another MAC
# before (a redeployed lab hands out the same addresses).
mgmt_attach() {
    [ -e "$SYSNET/$MGMT_BR/brif/eth0" ] || brctl addif "$MGMT_BR" eth0
    ip link set eth0 up
    for _pair in "$G4 ${M4%/*}" "$G6 ${M6%/*}"; do
        # shellcheck disable=SC2086  # split "gateway source"; an empty half skips the pair
        set -- $_pair
        [ $# -eq 2 ] || continue
        _t0=$(date +%s)
        until case "$(rest "$AUTH" ping "{\"address\":\"$1\",\"src-address\":\"$2\",\"count\":\"2\",\"vrf\":\"$MGMT_TABLE\"}")" in
                *'"received":"'[1-9]*) true ;; *) false ;; esac; do
            if [ $(( $(date +%s) - _t0 )) -ge 30 ]; then
                log "gateway $1 does not answer from $2 after $(( $(date +%s) - _t0 ))s (continuing)"
                break
            fi
            sleep 1
        done
    done
}

# ---- reboots from inside RouterOS -----------------------------------------
# /system reboot restarts RouterOS but not qemu or this container, and RouterOS
# can reject a NIC again on its way up. QEMU reports the reset as a RESET event
# on its second QMP monitor: check the data NICs again once RouterOS answers.
# The node stays ready during the reboot, as before; it loses the ready marker
# when RouterOS does not answer within CHR_BOOT_WAIT or a NIC is still missing.
qmp_events() { # print QEMU's QMP events, one per line, while qemu runs
    # busybox nc exits when its stdin closes: hold it open for qemu's lifetime
    {
        printf '%s\n' '{"execute":"qmp_capabilities"}'
        while kill -0 "$QEMU_PID" 2>/dev/null; do sleep 5; done
    } | nc 127.0.0.1 "$QMP_EVENT_PORT" 2>/dev/null
}
after_reboot() { # wait for RouterOS to answer, then check the data NICs again
    log "RouterOS rebooted: checking the data NICs again"
    sleep 5
    _t0=$(date +%s)
    until rest "$AUTH" system/resource >/dev/null 2>&1; do
        kill -0 "$QEMU_PID" 2>/dev/null || return
        if [ -f "$READY_FILE" ] && [ $(( $(date +%s) - _t0 )) -ge "$BOOT_WAIT" ]; then
            # Not ready, but keep waiting: a late answer still gets the check.
            rm -f "$READY_FILE"
            log "RouterOS did not answer within ${BOOT_WAIT}s after the reboot: not ready"
        fi
        sleep 2
    done
    if check_data_nics; then
        touch "$READY_FILE" 2>/dev/null || true
        log "data NICs after the reboot: all $max are RouterOS interfaces"
    else
        rm -f "$READY_FILE"
        # shellcheck disable=SC2086  # a list of indices
        log "data NIC check FAILED after a reboot: RouterOS has no interface for $(ether_names $miss)(of $max data NICs)"
    fi
}
watch_reboots() { # in the background: check the data NICs after every reboot
    _last=0
    qmp_events | while read -r _ev; do
        case "$_ev" in *'"event": "RESET"'*) ;; *) continue ;; esac
        # One reboot resets the guest twice, milliseconds apart: handle it once.
        # The timestamps are whole seconds, so the two can differ by one;
        # RouterOS needs far longer than 3 s to boot before it can reboot again.
        _ts=$(printf '%s' "$_ev" | sed -n 's/.*"seconds": *\([0-9]*\).*/\1/p')
        [ "${_ts:-0}" -gt $((_last + 3)) ] || continue
        _last=$_ts
        after_reboot
    done &
}

# Bootstrap + startup-config import happen ONCE per container lifetime. On a
# restart the CHR disk keeps its config and the marker (in the container rw
# layer) survives, so the bootstrap (which could wait forever if the config
# disabled `www` or changed the account, or reject duplicate `add` lines) is
# skipped. A fresh deploy recreates the container and the disk, so the marker
# and the config are both gone and the bootstrap runs.
if [ -f "$DONE_MARKER" ]; then
    log "already bootstrapped (restart): skipping config"
    mgmt_setup
    mgmt_attach
    ready
    watch_reboots
    wait "$QEMU_PID"
    exit 0
fi

# ---- credentials + identity -----------------------------------------------
# Every credential-establishing call is CHECKED: the ready marker never
# advertises credentials that do not work.
FACTORY="admin:"
rest "$FACTORY" system/resource >/dev/null 2>&1 || FACTORY="admin:$PASSWORD"
if [ "$USERNAME" = "admin" ]; then
    if [ -n "$PASSWORD" ]; then
        out="$(rest "$FACTORY" user/set \
            "{\"numbers\":\"admin\",\"password\":\"$(json_str "$PASSWORD")\"}")"
        is_err "$out" && bootstrap_fail "set admin password: ${out:-no response}"
    fi
    AUTH="admin:$PASSWORD"
else
    out="$(rest "$FACTORY" user/add \
        "{\"name\":\"$(json_str "$USERNAME")\",\"password\":\"$(json_str "$PASSWORD")\",\"group\":\"full\"}")"
    is_err "$out" && bootstrap_fail "create user $USERNAME: ${out:-no response}"
    AUTH="$USERNAME:$PASSWORD"
    # The factory `admin` still has a BLANK password and is reachable over the
    # forwarded services: disable it so the node keeps no unauthenticated
    # full-access account.
    out="$(rest "$AUTH" user/set "{\"numbers\":\"admin\",\"disabled\":\"yes\"}")"
    is_err "$out" && bootstrap_fail "disable factory admin: ${out:-no response}"
    if rest "admin:" system/resource >/dev/null 2>&1; then
        bootstrap_fail "factory admin still authenticates after disable"
    fi
fi
rest "$AUTH" system/resource >/dev/null 2>&1 \
    || bootstrap_fail "the requested credentials do not authenticate"
out="$(rest "$AUTH" system/identity/set "{\"name\":\"$(json_str "$HOSTNAME_ARG")\"}")"
is_err "$out" && bootstrap_fail "set identity: ${out:-no response}"
got="$(rest "$AUTH" system/identity)"
case "$got" in
    *"\"name\":\"$HOSTNAME_ARG\""*) : ;;
    *) bootstrap_fail "identity not applied: ${got:-no response}" ;;
esac

mgmt_setup
discovery_setup
mgmt_attach

# ---- startup config -------------------------------------------------------
if [ -s "$STARTUP_CFG" ]; then
    bridge_ll
    # one-shot HTTP server on the bridge's link-local address; the router
    # fetches from it through ether1 (fetch takes a zoned link-local address
    # only as `address=`, not inside a URL)
    {
        printf 'HTTP/1.0 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %s\r\n\r\n' \
            "$(wc -c < "$STARTUP_CFG")"
        cat "$STARTUP_CFG"
    } | timeout 90 nc -l -s "$LL%$MGMT_BR" -p "$FETCH_PORT" >/dev/null 2>&1 &
    sleep 1
    fetch="$(rest "$AUTH" tool/fetch \
        "{\"address\":\"$LL%ether1@$MGMT_TABLE\",\"port\":\"$FETCH_PORT\",\"src-path\":\"/config.auto.rsc\",\"mode\":\"http\",\"dst-path\":\"config.auto.rsc\"}")"
    case "$fetch" in
        *'"status":"finished"'*)
            # /import answers only when it finishes: a large config gets
            # CHR_BOOT_WAIT seconds.
            result="$(rest_raw "$AUTH" import '{"file-name":"config.auto.rsc"}' "$BOOT_WAIT")"
            case "$result" in
                *'"ret":"true"'*)
                    log "startup config imported"
                    ;;
                *)
                    # RouterOS imports line by line and stops at the first
                    # error: the lines before it ARE applied.
                    detail="$(printf '%s' "$result" | sed -n 's/.*"detail":"\([^"]*\)".*/\1/p')"
                    log "startup config import FAILED: ${detail:-${result:-no response}}; lines before the failing one were applied, the rest were not"
                    wait "$QEMU_PID"
                    exit 0
                    ;;
            esac
            ;;
        *)
            log "startup config import FAILED: fetch did not finish: ${fetch:-no response}"
            wait "$QEMU_PID"
            exit 0
            ;;
    esac
fi

touch "$DONE_MARKER" 2>/dev/null || true
ready
watch_reboots
wait "$QEMU_PID"
