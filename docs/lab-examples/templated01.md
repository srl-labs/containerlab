# Leaf-spine topology

|                            |                                                           |
| -------------------------- | --------------------------------------------------------- |
| **Description**            | A Full Meshed **X** Leaf(s), **Y** Spine(s) Clos topology |
| **Components**             | [Nokia SR Linux][srl]                                     |
| **Topology template file** | [templated01.clab.gotmpl][topofile]                       |
| **Topology variable file** | [templated01.clab_vars.yaml][topovarfile]                 |
| **Name**                   | templated01                                               |

## Description

This lab consists of a customizable Leaf and Spine Clos topology. The number and type of SR Linux Leaf and Spine nodes is configurable, it can be set using the topology variable file `templated01.clab_vars.yaml`.

The type of SR Linux used and the naming prefixes can be customized as well.

```yaml
spines:
  # SRL spine type
  type: ixrd3
  # number of spines
  num: 2
  # prefix of spines name: ${prefix}${index}
  prefix: spine
leaves:
  # SRL leaf type
  type: ixrd3
  # number of leaves
  num: 4
  # prefix of leaf name: ${prefix}${index}
  prefix: leaf
```

With these variables the template renders a fabric of two spines and four leaves:

-{{ clab_topology(file="docs/diagrams/templated01/templated01.clab.yml", annotations="docs/diagrams/templated01/templated01.clab.yml.annotations.json", title="Clos fabric of two spines and four leaves that the template renders", height=470, fit_padding=0.2) }}-

## Configuration

Deploy the lab

```bash
clab deploy -t templated01.clab.gotmpl
```

Run `configure.sh` script to configure the lab

```bash
bash configure.sh
```

The `configure.sh` script relies on [gomplate](https://docs.gomplate.ca) and [gnmic](https://gnmic.openconfig.net/).

- [gomplate](https://docs.gomplate.ca) is used to generate the necessary configuration variables based on the number of spines and leaves, their type and prefix.
- [gnmic](https://gnmic.openconfig.net/) is used to generate configuration payloads per node and push it using a gNMI Set RPC.

[srl]: https://www.nokia.com/networks/products/service-router-linux-NOS/
[topofile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/templated01/templated01.clab.gotmpl
[topovarfile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/templated01/templated01.clab_vars.yaml

