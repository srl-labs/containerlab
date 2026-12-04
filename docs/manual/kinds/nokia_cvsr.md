---
search:
  boost: 4
kind_code_name: nokia_cvsr
kind_display_name: Nokia cVSR
---
# Nokia cVSR

<small>**Native container**</small>

The Nokia containerized Virtualized Service Router (cVSR) is identified with the `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md). It runs the SR OS VSR-I (integrated) platform as a single container, with one card (`iom-v`) and up to four MDAs.

The cVSR image and its license can be obtained from Nokia. Once loaded to the container runtime, the image is referenced in the topology like any other image. The image carries the `org.opencontainers.image.title=vsr` label; containerlab refuses to start a `nokia_cvsr` node with an [SR-SIM](sros.md) image and vice versa.

The `-{{ kind_code_name }}-` kind shares most of its behavior with the [`nokia_srsim`](sros.md) kind: credentials (`admin:NokiaSros1!`), the generated default configuration, [user-defined configuration](sros.md#user-defined-config), [configuration saving](sros.md#configuration-save) and TLS certificates work the same way. This page describes the differences.

A license is required, it is copied to `config/cf3/license.txt` in the node's lab directory on every deploy.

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

`mgmt-ipv4` is required, the address is passed to the node's BOF at boot. An IPv6 management address is passed too when the node has one. Containerlab connects to the node over IPv4.

The memory limit defaults to 24 GB.

## Interface naming

Data interfaces are named after the SR OS port, `1/<mda>/<port>`, or with the Linux name `ethN`. The container interfaces are mapped to the ports positionally: `eth1`..`eth20` are the ports of the first `m20-v` MDA, `eth21`..`eth40` the ports of the second one, and so on. MDAs without ports (`none` and the ISA MDAs) take no interfaces.

| MDAs                              | `1/1/1` | `1/1/20` | `1/2/1` | `1/3/1` |
| --------------------------------- | ------- | -------- | ------- | ------- |
| `m20-v`, `isa-tunnel-v` (default) | `eth1`  | `eth20`  | -       | -       |
| `m20-v`, `m20-v`                  | `eth1`  | `eth20`  | `eth21` | -       |
| `isa-ms-v`, `m20-v`, `m20-v`      | -       | -        | `eth1`  | `eth21` |

The ports used in a topology don't need to be contiguous. Containerlab creates a placeholder interface for every unused port below the highest used one, so a node with only `1/1/5` connected gets `eth1`..`eth4` as placeholders. The node waits for all its links to be attached before SR OS starts.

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

The derived secret and MAC are stable across redeploys of the same lab, they change when the lab or the node is renamed.

## Lab directory

| Path                    | Description                                                                                      |
| ----------------------- | ------------------------------------------------------------------------------------------------ |
| `values.cfg`            | Boot parameters of the node, written on every deploy and mounted read-only.                     |
| `config/cf3/`           | Compact flash 3 with the configuration, `license.txt` and the boot logs.                         |
| `config/cf3/bof.cfg`    | Removed on every deploy, the node writes it from `values.cfg` at boot.                          |

A node that exits while booting makes the deploy fail; its container logs and `config/cf3/bootlog.txt` show the reason.

Link changes to a running `-{{ kind_code_name }}-` node recreate the node.
