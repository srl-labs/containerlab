# 5-stage Clos topology

|                            |                                                                 |
| -------------------------- | --------------------------------------------------------------- |
| **Description**            | A 5-stage Clos topology with **X** Pod(s), **Y** Super Spine(s) |
| **Components**             | [Nokia SR Linux][srl]                                           |
| **Topology template file** | [templated02.clab.gotmpl][topofile]                             |
| **Topology variable file** | [templated02.clab_vars.yaml][topovarfile]                       |
| **Name**                   | templated02                                                     |

## Description

This lab consists of a customizable 5 stage Clos topology.
Each pod in this lab consists of a configurable number of fully meshed spines and leaves.
The spines in each pod are connected to a configurable number of super spines.

The topology template is rendered using the variable file shown below:

```yaml
super_spines:
  # SRL super spine type
  type: ixrd3
  # number of super spines
  num: 2
  # prefix of super spines name: ${prefix}${index}
  prefix: super-spine

pods:
  # number of pods
  num: 2
  spines:
    # SRL spine type
    type: ixrd3
    # number of spines per pod
    num: 2
    # prefix of spines name: ${prefix}${index}
    prefix: spine
  leaves:
    # SRL leaf type
    type: ixrd2l
    # number of leaves per pod
    num: 4
    # prefix of leaf name: ${prefix}${index}
    prefix: leaf

```

With these variables the template renders two super spines and two pods of two spines and four leaves each:

-{{ clab_topology(file="docs/diagrams/templated02/templated02.clab.yml", annotations="docs/diagrams/templated02/templated02.clab.yml.annotations.json", title="5-stage Clos fabric of two super spines and two pods that the template renders", height=510, fit_padding=0.06) }}-

## Configuration

```bash
clab deploy -t templated02.clab.gotmpl
```

Run `configure.sh` script to configure the lab

```bash
bash configure.sh
```

The `configure.sh` script relies on [gomplate](https://docs.gomplate.ca) and [gnmic](https://gnmic.openconfig.net).

- [gomplate](https://docs.gomplate.ca) is used to generate the necessary configuration variables based on the number of spines and leaves, their type and prefix.
- [gnmic](https://gnmic.openconfig.net) is used to generate configuration payloads per node and push it using a gNMI Set RPC.

[srl]: https://www.nokia.com/networks/products/service-router-linux-NOS/
[topofile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/templated01/templated01.clab.gotmpl
[topovarfile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/templated01/templated01.clab_vars.yaml

