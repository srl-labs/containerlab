---
search:
  boost: 4
kind_code_name: mikrotik_chr
kind_display_name: MikroTik RouterOS CHR
---
# -{{ kind_display_name }}-

[MikroTik RouterOS](https://mikrotik.com/software) Cloud Hosted Router (CHR) from the **official [`mikrotik/chr`](https://hub.docker.com/r/mikrotik/chr) image** is identified with the `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md). The image is published by MikroTik for `amd64` and `arm64` and is used as is: no [vrnetlab](../vrnetlab.md) build is needed.

The image is a QEMU VM (Alpine, qemu and the CHR disk) in a container. Its own `/start.sh` is not made for orchestrated links ([#3116](https://github.com/srl-labs/containerlab/issues/3116)), so the kind writes a launcher script into the node's lab directory, mounts it read-only and runs it as the entrypoint instead. The launcher uses only the tools that ship in the image.

/// note
The [`mikrotik_ros`](vr-ros.md) kind runs CHR from an image you build with vrnetlab. Both kinds use the same interface naming and startup config format, so a lab moves from one to the other by changing `kind` and `image`.
///

## Getting -{{ kind_display_name }}- image

```bash
docker pull mikrotik/chr:7.24.5
```

Tags follow RouterOS versions, plus `stable`, `long-term`, `testing` and `development`. This kind has been tested with 7.24.5 (stable), 7.23.8 (long-term) and 7.25rc2 (testing).

## Managing -{{ kind_display_name }}- nodes

/// tab | CLI
```bash
ssh admin@<node-name>
```
///
/// tab | REST API
```bash
curl -u admin:admin http://<node-name>/rest/system/resource
```
///
/// tab | Winbox / API
Winbox (TCP 8291) and the RouterOS API (TCP 8728, 8729 for TLS) are reachable on the node's management address.
///
/// tab | Console
The serial console is on port 5000 inside the container:
```bash
docker exec -it <node-name> nc 127.0.0.1 5000
```
///
/// tab | bash
```bash
docker exec -it <node-name> sh
```
///

The node's management address is RouterOS's own `ether1` address in the `clab-mgmt` VRF ([transparent management](#management-connectivity)). Services bound to this VRF answer directly, with nothing forwarded.

/// note
Default credentials are `admin:admin`. With custom [`credentials`](../nodes.md#credentials) the kind creates that user in the `full` group and disables the factory `admin` account, which has a blank password on a fresh CHR disk.
///

## Interface naming

You can use [interface names](../topo-def-file.md#interface-naming) in the topology file like they appear in RouterOS: `etherX`, where `X` is the port number.

* `ether2` - first data port
* `ether3` - second data port, and so on

/// admonition
    type: warning
Data ports start at `ether2`: `ether1` is the management interface. Using `ether1` in a topology results in an error.
///

The container interface `ethN` is RouterOS `ether(N+1)`, also when links leave gaps: a link on `eth12` alone still lands on `ether13`, with `ether2` to `ether12` present and unlinked. Interface MTU follows the link MTU, and LLDP and LACP frames are forwarded, so `/ip neighbor` shows the peers and 802.3ad bonds can form. The bridge between a container interface and its RouterOS port forwards like a cable: it learns no MAC addresses (a MAC that moves between its two sides, as on an MLAG peer link, stays reachable), filters no multicast, passes STP, LACP, LLDP and 802.1X frames, disables bridge netfilter hooks during link setup and sends no IPv6 traffic of its own.

The kind sets `net.ipv6.conf.default.disable_ipv6=1` through the container runtime before the launcher runs, so data interfaces start with IPv6 disabled even when they arrive before the launcher. The launcher also disables IPv6 on existing data interfaces before setup. Guest IPv6 frames still cross the data bridges; the management bridge explicitly enables IPv6 for bootstrap.

Bridge netfilter settings are applied on every data-link attachment when `br_netfilter` is loaded. If the module is loaded after deployment, its hooks keep their initial settings until another data link attaches. Load it before deployment when the lab requires bridge netfilter hooks to remain disabled from startup.

On AMD64, data NICs are placed behind PCI bridges rather than sharing the default PC's root bus with all other devices. This removes the default layout's limit of 29 total Ethernet interfaces (management plus 28 data ports), so links can use `ether30` and higher without a custom launcher. ARM64 still uses a single PCI bus on the `virt` machine, shared with the disk and the management NIC; the PCI-bridge expansion applies only to AMD64.

/// admonition
    type: warning
Containerlab checks the highest interface index against these architecture limits:

* AMD64: `eth63` / `ether64`, the highest port tested. More interfaces exhaust the guest's interrupt vectors (with the default single vCPU) and, from about 200, the virtual PC firmware's PCI address space, which stops the VM before RouterOS boots.
* ARM64: `eth29` / `ether30`, the last data port that fits on the `virt` machine's PCI bus. RouterOS may stop earlier. With QEMU software emulation (TCG), RouterOS 7.25.1 and 7.26beta7 brought up only 22 data NICs, through `eth22` / `ether23`. A topology that links `ether24` or higher can pass validation but leave the node unhealthy. Keep links at or below `ether23` on these ARM64 setups.

The check uses the architecture of the containerlab binary, which matches the image's except in emulated setups.
///

With more than about 30 data ports, RouterOS can reject a NIC while it boots, and the interface does not appear. The launcher checks that RouterOS has an interface for every data NIC and re-plugs the missing ones before the node reports ready; RouterOS keeps their configuration. It checks again after RouterOS reboots itself (for example with `/system reboot`), when the container keeps running. If a NIC is still missing, the launcher logs `data NIC check FAILED` and the node is not healthy. The node is also not healthy while RouterOS does not answer within `CHR_BOOT_WAIT` after such a reboot.

Sparse interface numbering also consumes VM resources for the intervening ports; memory defaults scale with the highest index, not just the number of links.

### Link state

A RouterOS data interface has link only while its container interface is up and has carrier, as with a cable. The link goes down when the peer node stops ([`containerlab stop`](../../cmd/stop.md)), when either end of the link is set down (`ip link set ethN down` in the node or in its peer), and while the container interface is missing: an unlinked port in a gap, a node whose links containerlab has parked, or a node restarted through Docker. It comes back with the link.

In steady state, the launcher polls the container interfaces every 100 ms and sets the guest NIC link through QEMU's monitor (QMP, port 5001 inside the container). It also reapplies carrier after recreating a NIC. QEMU serves one client on that port at a time. A session that overlaps another client, including a NIC re-plug, can miss replies. The launcher retries pending carrier updates after a short delay, so changes can take longer while the monitor is busy or unavailable. RouterOS 7.26beta7 updates the interface's `running` flag once per second, and its addresses answer only once that flag is set.

### Port speed

Data interfaces report 10 Gbit/s and full duplex by default, matching a container veth. RouterOS needs full-duplex member links for an 802.3ad bond. Each data bridge must also forward LACP frames between the container veth and the QEMU tap so RouterOS and its peer can negotiate the bond.

To model the ports of a real device, set `port-speeds`, a [kind-specific config](../nodes.md#kind-specific-config) key. Each entry sets the speed in Mb/s for one data port or an inclusive range: `port` is the RouterOS port number (`2` for `ether2`) or a range such as `2..25`. Ports that are not listed keep 10 Gbit/s. The speed is what RouterOS shows; it does not limit traffic.

Set `port-speeds` in a [group](../topo-def-file.md#groups) to describe a device model once and reuse it. A device's own management port is `ether1`, the node's management interface. Assign data ports starting at `ether2`. The CRS518 example puts the 25G ports first. A QSFP cage counts as one port, as RouterOS runs the full 40G or 100G link on its first lane.

```yaml
name: chr-port-speeds
topology:
  groups:
    crs317-1g-16s: # 16 x 10G SFP+
      kind: mikrotik_chr
      image: mikrotik/chr:7.24.5
      port-speeds:
        - port: 2..17
          speed: 10000
    crs518-16xs-2xq: # 16 x 25G SFP28, 2 x 100G QSFP28
      kind: mikrotik_chr
      image: mikrotik/chr:7.24.5
      port-speeds:
        - port: 2..17
          speed: 25000
        - port: 18..19
          speed: 100000
  nodes:
    access1:
      group: crs317-1g-16s
    core1:
      group: crs518-16xs-2xq
  links:
    - endpoints: ["access1:ether16", "core1:ether2"]
    - endpoints: ["access1:ether17", "core1:ether19"]
```

A node that sets `port-speeds` itself replaces the group's list. Use `port-speeds: []` to restore the defaults. Containerlab rejects `ether1`, a port above the [architecture limit](#interface-naming), a duplicate port, or a speed outside 1 to 2147483647 Mb/s. A group may list ports without links. The container log lists the speed of each data NIC the node creates.

## Node configuration

-{{ kind_display_name }}- nodes boot with the default CHR configuration plus the credentials, the identity (set to the node name) and the management setup described below.

### Startup configuration

A RouterOS script (`.rsc`) set with [`startup-config`](../nodes.md#startup-config) is imported once the router is up:

```yaml
name: chr_lab
topology:
  nodes:
    r1:
      kind: mikrotik_chr
      image: mikrotik/chr:7.24.5
      startup-config: r1.rsc
```

The file is copied to the node's lab directory as `ftpboot/config.auto.rsc` and imported over the REST API. RouterOS imports line by line and stops at the first error: in that case the container log carries RouterOS's own reason with the line number, for example

```
chr-launch: startup config import FAILED: Script Error: bad parameter network-type (line 3 column 59); lines before the failing one were applied, the rest were not
```

and the node does not become ready.

### Saving configuration

[`containerlab save`](../../cmd/save.md) writes each node's `/export` to `ftpboot/config.auto.rsc` in its lab directory. The save filter omits `add` entries tagged `clab-mgmt`, plus IPv4/IPv6 address, DHCP-client and IPv6 neighbor-discovery `add` entries for `ether1`, even without that tag. These management settings belong to the deployment and are recreated by the launcher; custom entries in those `ether1` sections are also omitted. Other interfaces and untagged configuration in other sections are preserved.

Saving explicitly retains an intentional `discover-interface-list=static` choice, which RouterOS normally omits as its default, so it survives redeployment. The launcher-owned discovery lists are recreated before the saved configuration is imported.

Saving also retains service and SNMP VRF overrides back to `main`, which RouterOS normally omits as its default.

Repeated exports on RouterOS 7.24.5, 7.25, 7.25rc3 and 7.26beta4 can include an empty, disabled default `/system keymat-provider` entry that fails to import on a fresh router. Saving omits only that exact entry and leaves out the menu header if the section becomes empty, since RouterOS 7.23.8 does not recognize that menu. Configured default providers and custom providers are preserved. RouterOS 7.23.8 does not emit the entry.

### Node readiness

The node is ready once RouterOS accepted the credentials and the startup config, reaches its gateway from the management address and, unless the configuration disables SSH, its SSH server answers. An SSH server that does not answer within `CHR_BOOT_WAIT` is logged, and the node is still declared ready, since REST and the console work. The container log then shows

```
chr-launch: RouterOS ready
```

and the kind's default [healthcheck](../nodes.md#healthcheck) reports the container `healthy`, so [`stages`](../nodes.md#stages) with `wait-for` can depend on it. A node whose startup config was rejected never becomes healthy. The default healthcheck's start period follows the launcher's own deadlines (`CHR_INTF_WAIT` + 4 × `CHR_BOOT_WAIT` + 90 s, 1350 s with the defaults), so a slow boot never reports `unhealthy`. A `healthcheck` set in the topology replaces the default one.

### Resources

The kind reads the official image's own environment variables:

| Variable | Default | Purpose |
|----------|---------|---------|
| `MEM` | 256 MiB + 8 MiB per data interface and vCPU | VM memory (a QEMU `-m` value, e.g. `1024` or `1G`) |
| `CPUS` | `1` | VM vCPUs |
| `DISK` | `128M` | minimum disk size (the disk only grows) |
| `CHR_INTF_WAIT` | `60` | seconds to wait for the data interfaces containerlab attaches before the VM starts |
| `CHR_BOOT_WAIT` | `300` | seconds to wait for RouterOS to answer, for the VRF handoff, for the startup config import, and for SSH before the node is declared ready |

```yaml
r1:
  kind: mikrotik_chr
  image: mikrotik/chr:7.24.5
  env:
    MEM: 1024
    CPUS: 2
```

KVM is used when `/dev/kvm` is available. Without it the image's QEMU runs under TCG emulation: the node works, but boots several times slower.

## Management connectivity

Management is transparent: the IPv4 and IPv6 addresses and gateways containerlab gives the node's `eth0` are configured on RouterOS `ether1`, and the container's `eth0` is bridged to the VM's `ether1`. The address in the topology table is the one in the RouterOS configuration.

The image ships busybox only (no `tc`), so where vrnetlab's [transparent management](../vrnetlab.md#management-interface) redirects with tc-mirred, this kind uses a Linux bridge. The container itself has no address on the management network; it reaches RouterOS for bootstrap over IPv6 link-local on that bridge.

The launcher places `ether1` in a native `clab-mgmt` VRF before `main`. RouterOS creates its routing table and connected routes; the launcher adds IPv4 and IPv6 defaults that resolve their gateways in `clab-mgmt`. No source-policy rules or route leaks are added. Data interfaces remain in `main`, so a lab default route does not take management replies away from `ether1`. CHR's `ether1` DHCP client is disabled.

On first boot, one RouterOS background job creates the VRF and binds SSH, HTTP/HTTPS (including REST), API/API-SSL, Winbox, Telnet and SNMP to it. Their enabled/disabled state is preserved. The launcher waits for the native routing table and service bindings before configuring management addressing, joining the external management bridge and fetching the startup config through `clab-mgmt`. On restart, startup-config service overrides are preserved. The launcher uses HTTP/REST with the topology credentials during container startup. SSH in `clab-mgmt` provides user login access and is also used by `containerlab save`. Credential setup, service ports and access controls are unchanged.

A service's VRF binding also changes where it can be reached: these services no longer listen through data interfaces in `main` unless the startup config changes their binding. RouterOS FTP does not support VRF binding and is unavailable through the management VRF. Other router-originated services, such as DNS, NTP and logging, need their own VRF-aware configuration to use management egress. RouterOS applies its VRF interface matching to firewall rules; see the [RouterOS VRF documentation](https://manual.mikrotik.com/docs/user-guides/routing-and-networking-protocols/vrf/).

VRF membership does not disable Layer 2 neighbor discovery. The launcher sets an interface list that excludes `ether1` by default; see [Neighbor discovery](#neighbor-discovery) for overrides.

RouterOS's router advertisements on `ether1` carry a zero router lifetime, so no host on the management network takes the router as its IPv6 default gateway. The container joins the management network only once this is in place. Management objects carry the comment `clab-mgmt` and are re-applied at boot when the container's addressing changed.

/// warning
Do not remove or change the objects tagged `clab-mgmt`, including the `clab-mgmt` VRF: management of the node depends on them. Releases up to 0.83 named the management table `mgmt`. The launcher does not convert a running node created by such a release; export the user configuration and recreate the node container. A configuration saved by such a release binds services with `vrf=mgmt`: replace it with `vrf=clab-mgmt`, otherwise RouterOS stops the startup-config import at that line.
///

### Neighbor discovery

CHR routers sharing the management bridge can appear in each other's neighbor tables. LLDP, CDP and MNDP are disabled on management `ether1` by default; discovery stays enabled on the other static interfaces.

On first boot, before joining the management network, the launcher creates:

```routeros
/interface list
add name=clab-management comment=clab-mgmt
add name=clab-discovery include=static exclude=clab-management comment=clab-mgmt
/interface list member
add list=clab-management interface=ether1 comment=clab-mgmt
/ip neighbor discovery-settings
set discover-interface-list=clab-discovery
```

These reserved lists belong to the launcher. To change discovery, select another list in your startup configuration or on the running router. For example, to enable discovery on all static interfaces, including management:

```routeros
/ip neighbor discovery-settings set discover-interface-list=static
```

Use `discover-interface-list=none` to disable discovery everywhere, or select your own interface list. Startup configuration is imported after this default is applied. Restarts preserve the selected policy, including on nodes created before this default was introduced. SSH, REST and other management services remain available. This setting does not control IPv6 address resolution or router advertisements under `/ipv6 nd`.

As with RouterOS's normal discovery rules, including a bridge or bonding master enables discovery on its slave ports. If your configuration puts `ether1` into a bridge or bond, select a discovery list that excludes the master as well.

## Restarts

[`containerlab restart`](../../cmd/restart.md) and a `/system reboot` inside RouterOS keep the interface names, MAC addresses, configuration and links: the launcher persists the NIC identity in the container on first boot and does not re-run the bootstrap. A plain `docker restart` or `docker stop`/`docker start` keeps the router and its management, but Docker deletes the node's veth links, and RouterOS shows those interfaces as not running. A later `containerlab restart` does not restore them; they return only when the lab is redeployed. To restart a node and keep its links, use `containerlab restart`, or `containerlab stop` and `containerlab start`, instead of Docker.

## File mounts

For each node containerlab creates in its [lab directory](../conf-artifacts.md):

* `ftpboot/` - mounted to `/ftpboot`, holds `config.auto.rsc`
* `chr-launch.sh` - the launcher, mounted read-only to `/chr-launch.sh` and rewritten on every deploy
