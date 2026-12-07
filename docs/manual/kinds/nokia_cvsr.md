---
search:
  boost: 4
kind_code_name: nokia_cvsr
kind_display_name: Nokia cVSR
---
# Nokia cVSR

<small>**Native container**</small>

The Nokia containerized Virtualized Service Router (cVSR) is identified with the `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md). It runs the SR OS VSR-I (integrated) platform as a single container, with one card (`iom-v`) and up to four MDAs. The node runs the way the VSR CNF guide describes for Docker: plain Linux (veth) interfaces, without DPDK or hugepages. The guide documents this mode for route reflector use, and its I/O performance is lower than the DPDK mode used with Kubernetes.

The cVSR image and its license can be obtained from Nokia. Once loaded to the container runtime, the image is referenced in the topology like any other image. Load the archive from Nokia with `docker load -i vsr.tar.xz`; an image created with `docker import` has lost its metadata.

The `-{{ kind_code_name }}-` kind shares most of its behavior with the [`nokia_srsim`](sros.md) kind: credentials (`admin:NokiaSros1!`), the generated default configuration, [user-defined configuration](sros.md#user-defined-config), [configuration saving](sros.md#configuration-save) and TLS certificates work the same way. Even if both kinds share some characteristics, the SW images are different. So, an [SR-SIM](sros.md) image will not boot with the `-{{ kind_code_name }}-` kind and viceversa. The same restrictions apply for the VM based image like the [vSIM](vr-sros.md) 

## Minimal topology

```yaml
name: cvsr
topology:
  nodes:
    vsr1:
      kind: nokia_cvsr
      image: cvsr:26.10.R1
      license: cvsr-license.txt
      mgmt-ipv4: 172.20.20.11
      cpu-set: 2-3
    vsr2:
      kind: nokia_cvsr
      image: cvsr:26.10.R1
      license: cvsr-license.txt
      mgmt-ipv4: 172.20.20.12
      cpu-set: 4-5
  links:
    - endpoints: ["vsr1:1/1/1", "vsr2:1/1/1"]
```

## Resources

`cpu-set` is required. The cVSR datapath busy-polls every CPU it is allowed to run on, so a node without a cpu-set would occupy the whole host, and a CPU quota (`cpu`) is not enough for the card to come up. A cpu-set must contain at least 2 CPUs, and the cpu-sets of the `-{{ kind_code_name }}-` nodes of a lab must not overlap; nodes sharing CPUs fail to boot.

The node's management address and gateway are passed to its BOF at boot, so they have to be known before the container starts. When `mgmt-ipv4` is not set, the address is allocated by the [containerlab IPAM provider](../network.md#ipam), which is the default; with the `runtime` provider, or the Docker default `bridge` network, `mgmt-ipv4` is required. An IPv6 management address is passed too when the node has one. Containerlab connects to the node over IPv4.

A cpu-set can have at most 62 CPUs. At deploy, containerlab warns when the cpu-set names CPUs that are not online, spans more than one NUMA node, or splits the hyper-thread siblings of a core. Keep every cVSR on the CPUs of one NUMA node, and give it both threads of each core.

The memory limit defaults to 24 GB.

The node has a default [healthcheck](../nodes.md#healthcheck) that runs `/opt/nokia/liveness_probe` of the image, so `docker ps` shows whether the cVSR is alive. A healthcheck set for the node replaces it.

## Interface naming

Data interfaces are named after the SR OS port, `1/<mda>/<port>`, or with the Linux name `ethN`. The container interfaces are mapped to the ports positionally: `eth1`..`eth20` are the ports of the first `m20-v` MDA, `eth21`..`eth40` the ports of the second one, and so on. MDAs without ports (`none` and the ISA MDAs) take no interfaces.

| MDAs                              | `1/1/1` | `1/1/20` | `1/2/1` | `1/3/1` |
| --------------------------------- | ------- | -------- | ------- | ------- |
| `m20-v`, `isa-tunnel-v` (default) | `eth1`  | `eth20`  | -       | -       |
| `m20-v`, `m20-v`                  | `eth1`  | `eth20`  | `eth21` | -       |
| `isa-ms-v`, `m20-v`, `m20-v`      | -       | -        | `eth1`  | `eth21` |

The ports of a node must be contiguous from `1/1/1`: every port up to the highest one you link must be linked too, otherwise the deploy fails. For example, linking `1/1/1` and `1/1/3` without `1/1/2` is rejected.

Containerlab attaches the management interface and the local ends of the data links to a lightweight network namespace holder (`<node>-netns`, started from the cVSR image with `/bin/sh` and `sleep`). The cVSR container joins that same namespace and starts with its image's entrypoint; `entrypoint` overrides are not supported. The remote ends of links do not have to be up for the cVSR to start.

A cVSR needs its own management network namespace. Other nodes can share it with `network-mode: container:<cvsr-node>`.

`eth0` is the management interface, it can't be used in links.

## MDAs

The card of a cVSR is always `iom-v`. Its MDAs are set with the `mda` list of a single component; slots 1 to 4 accept `m20-v`, `isa-aa-v`, `isa-bb-v`, `isa-tunnel-v`, `isa-ms-v` and `none`. A list replaces the default MDAs (`m20-v` in slot 1, `isa-tunnel-v` in slot 2), and slots missing from the list up to the highest one are set to `none`.

```yaml
    vsr1:
      kind: nokia_cvsr
      components:
        - mda:
            - slot: 1
              type: m20-v
            - slot: 2
              type: m20-v
            - slot: 3
              type: isa-ms-v
```

An ISA MDA type can only be used once per node. The MDAs are provisioned with the listed types in the generated configuration, unless `gen-component-config: false` is set. Every ISA MDA is equipped as `isa-ms-v`, which can't be provisioned itself: an `isa-ms-v` MDA is left unprovisioned, for the ISA type of your choice to be configured on it.

The cVSR doesn't take a `type`, `sfm`, `xiom` or per-component `env`, nor the `NOKIA_SROS_*` variables of the SR-SIM. Only the model-driven configuration mode is supported.

## Environment variables

| Variable               | Description                                                                                          |
| ---------------------- | ---------------------------------------------------------------------------------------------------- |
| `VSR_DEPLOYMENT_MODEL` | `route-reflector` (default), `high-packet-touch` or `queue-scale`.                                   |
| `VSR_SECRET`           | Emulated system secret, 12 to 128 characters. Derived from the node's long name when unset.         |
| `VSR_BASE_MAC`         | System base MAC address. Derived from the node's long name when unset.                              |
| `VSR_CONTROL_CORES`    | Number of cores for the control plane, `system.cpus.controlCores` of the Helm chart.                |
| `VSR_DISPATCHER_CORES` | Number of dispatcher cores, 0 or 1, `system.cpus.dispatcherCores` of the Helm chart.                |

The derived secret and MAC are stable across redeploys of the same lab, they change when the lab or the node is renamed.

`VSR_CONTROL_CORES` must be lower than the number of cores of the `cpu-set`; on a host with hyper-threading the cVSR counts half the CPUs of the cpu-set, so a cpu-set of 4 CPUs allows 1. Containerlab rejects other values, the cVSR would ignore them. The size of the cpu-set is always passed to the cVSR as `worker.resources.cpu`.

The VSR CNF guide supports only the `route-reflector` deployment model with Docker and Podman; containerlab warns about the other two.

## Host requirements

The cVSR needs the `vrf` and `cpuid` kernel modules on the host. Containerlab warns at deploy when one is not loaded. On Ubuntu they are in the `linux-modules-extra` package of the running kernel:

```bash
sudo apt install linux-modules-extra-$(uname -r)
sudo modprobe vrf cpuid
```

The cVSR busy-polls its CPUs, so the host should not schedule other work on them. To keep the host's own processes off the CPUs of the cVSR nodes, restrict them with the systemd `CPUAffinity` setting in `/etc/systemd/system.conf`.

## Physical interfaces

A data port can be connected to a NIC of the host with a [macvlan link](../network.md#macvlan-links) in `passthru` mode. The MTU of the macvlan interface is inherited from the host NIC and the VSR CNF guide requires at least 9000, containerlab warns about a lower one.

```yaml
  links:
    - type: macvlan
      endpoint:
        node: vsr1
        interface: 1/1/1
      host-interface: enp3s0
      mode: passthru
```

```bash
sudo ip link set enp3s0 mtu 9000
```

The same applies to a [macvlan management network](../network.md#macvlan): the guide asks to turn GRO off on its parent interface, `sudo ethtool -K <parent> gro off`.

## Podman

The kind is not tested with Podman. With Podman, containerlab can't read the image labels, so the image check is skipped and the SR OS version is assumed to be 26.10.R1, and macvlan management networks aren't available.

## Lab directory

| Path                    | Description                                                                                      |
| ----------------------- | ------------------------------------------------------------------------------------------------ |
| `values.cfg`            | Boot parameters of the node, written on every deploy and mounted read-only.                     |
| `config/cf3/`           | Compact flash 3 with the configuration, `license.txt` and the boot logs.                         |
| `config/cf3/bof.cfg`    | Removed on every deploy, the node writes it from `values.cfg` at boot.                          |

The node's `bof.cfg` is generated from `values.cfg`, so changes made to the BOF of a running node are lost at the next deploy; the node's configuration in `config/cf3/` is kept, unless the lab is destroyed with `--cleanup`. An existing `config/cf3/config.cfg` is not replaced by the generated or user startup configuration on redeploy, unless `enforce-startup-config: true` is set for the node.

The license must match the release of the image. With a license for another release the node logs `Could not find a license matching version` in the boot log and starts with its default configuration.

A node that exits while booting makes the deploy fail; its container logs and `config/cf3/bootlog.txt` show the reason.

Link changes to a running `-{{ kind_code_name }}-` node recreate the node.

Do not restart a node with `docker restart`, or stop and start its container: the data interfaces are created by containerlab at deploy time and are gone afterwards. The node waits up to 5 minutes for them, during which SSH is refused and its healthcheck turns unhealthy, and then starts without them, which the cVSR can't do. Redeploy the lab instead.

## Upgrade

To upgrade a node, change the `image` in the topology and redeploy the lab. `config/cf3/` is kept (unless the lab is destroyed with `--cleanup`), `license.txt` and `bof.cfg` are written again, so the node boots the new release with its saved configuration.
