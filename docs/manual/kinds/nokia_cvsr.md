---
search:
  boost: 4
kind_code_name: nokia_cvsr
kind_display_name: Nokia cVSR
---
# -{{ kind_display_name }}-

-{{ kind_display_name }}- is the Nokia Virtualized Service Router (VSR) running as a single container (VSR-I, integrated model). It is identified with the `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md).

!!!warning "Prototype"
    This kind is a prototype. It has been written against the *VSR CNF Installation and Setup Guide* (chapter "Podman or Docker for VSR RRs") and verified with unit tests only.

The kind runs the container image the way the guide describes for Docker: plain Linux (veth) interfaces, no DPDK and no hugepages. The guide documents this mode for route reflector use. It has a lower I/O performance than the DPDK mode used with Kubernetes.

## Getting the image

The cVSR container image is distributed by Nokia (`vsr.tar.xz`, see the VSR CNF guide). An image created from a root file system with `docker import` needs the original `CMD`/`ENTRYPOINT` (`/bin/tini -s /opt/nokia/entrypoint --`); `docker load` of the original archive keeps them.

## Managing -{{ kind_display_name }}- nodes

/// tab | CLI
```bash
ssh admin@<container-name>
```
///
/// tab | Console
```bash
docker attach <container-name>   # detach with Ctrl-p Ctrl-q
```
///

Default credentials: `admin:admin`.

The node boots with SSH disabled unless the configuration enables it. Provide a [startup-config](#startup-configuration) that does so (`/configure system security ssh server-admin-state enable`).

## Node configuration

The kind generates the following for every node, in the node's lab directory:

| Path in lab directory | In the container                | Purpose                                                              |
| --------------------- | ------------------------------- | -------------------------------------------------------------------- |
| `config/values.cfg`   | `/nokia/config/values.cfg`      | JSON file read by the entrypoint: hostname, mgmt address, MDAs, ...  |
| `cf1`, `cf2`, `cf3`   | `/home/sros/flash1`, `flash2`, `flash3` | Compact flash storage; `cf3` holds `license.txt`, `bof.cfg`, `config.cfg` |

### Management interface

The router takes its management address from `values.cfg` when it boots, so the node needs a static address:

```yaml
topology:
  nodes:
    cvsr1:
      kind: nokia_cvsr
      image: cvsr:26.10.R1
      license: license.txt
      mgmt-ipv4: 172.20.20.53
```

The management interface of the node is `eth0`. The default route in the management routing instance points to the gateway of the management network.

### Data interfaces

Endpoints can be given with the SR OS port name or with the Linux interface name:

```yaml
links:
  - endpoints: ["cvsr1:1/1/1", "cvsr2:1/1/1"]   # same as cvsr1:eth1 <-> cvsr2:eth1
```

A port name is `1/<mda>/<port>`: `<mda>` is the MDA slot (the position in `NOKIA_CVSR_MDA`) and `<port>` is 1..20. Only m20-v MDAs have ports; the ports of the m20-v MDAs are numbered consecutively, so with `NOKIA_CVSR_MDA=m20-v,m20-v` the port `1/2/1` is `eth21`. The interfaces of a node have to be contiguous (`eth1`, `eth2`, ...): the n-th interface is attached to the n-th port of the m20-v MDAs. Breakout port names (`c1/1`) are not supported.

### MDAs and other settings

These settings are read from the node's `env`:

| Variable                       | Default              | Description                                                                         |
| ------------------------------ | -------------------- | ----------------------------------------------------------------------------------- |
| `NOKIA_CVSR_MDA`               | `m20-v,isa-tunnel-v` | Comma separated MDAs in slots 1..4: `m20-v`, `isa-aa-v`, `isa-bb-v`, `isa-tunnel-v` |
| `NOKIA_CVSR_DEPLOYMENT_MODEL`  | not set              | `high-packet-touch`, `queue-scale` or `route-reflector`                             |
| `NOKIA_CVSR_SECRET`            | derived per node     | Emulated system secret, 12-128 characters of `a-zA-Z0-9!@#$%^&*`                    |
| `NOKIA_CVSR_BASE_MAC`          | derived per node     | System base MAC address, unique per node                                            |

At most four m20-v and one of each ISA MDA are supported. The MDAs also have to be configured on the node (see below).

### License

A cVSR license (not a VSR VM or vSIM license) is required. Containerlab copies the file given with the `license` knob to `cf3/license.txt`. Without a valid license the router reboots after 60 minutes.

### Startup configuration

The file given with `startup-config` is copied to `cf3/config.cfg` and loaded at boot with a *full replace*. It therefore has to contain everything the node needs, including the `admin` user. Start from a configuration saved on a running node (`admin save`) and add to it:

```
configure {
    card 1 {
        card-type iom-v
        mda 1 {
            mda-type m20-v
        }
        mda 2 {
            mda-type isa-tunnel-v
        }
    }
    system {
        security {
            ssh {
                server-admin-state enable
            }
        }
    }
}
```

An existing `cf3/config.cfg` (for example one saved on the node) is kept on redeploy unless `enforce-startup-config` is set.

## Management veth TX checksum offload

SR OS reads `eth0` through a raw packet socket and drops TCP segments that arrive with an offloaded (partial) checksum. Without a workaround, ICMP to the node works while SSH from the host times out. Containerlab disables TX checksum offload on the host end of the node's management veth after the node is deployed and after every start.

Like every containerlab node with links, a node can not be restarted with a plain `docker restart`: the data interfaces are created by containerlab at deploy time and are gone afterwards, and the router then crashes during its port initialisation and boots in a loop. Redeploy the lab instead.

## Limitations

- The node needs a static `mgmt-ipv4`.
- IPv6 management addressing is not supported yet.
- `containerlab save` is not implemented.
- CPU pinning is not configured; use `cpu-set` for dedicated cores.
- The default memory is `24gb`, as in all examples of the guide. It can be changed with `memory`.
