# 3-nodes Clos fabric

|                               |                                                                      |
| ----------------------------- | -------------------------------------------------------------------- |
| **Description**               | A minimal CLOS topology with two leafs and a spine                   |
| **Components**                | [Nokia SR Linux][srl]                                                |
| **Resource requirements**[^1] | :fontawesome-solid-microchip: 2 <br/>:fontawesome-solid-memory: 3 GB |
| **Topology file**             | [clos01.clab.yml][topofile]                                          |
| **Name**                      | clos01                                                               |

## Description
This labs provides a lightweight folded CLOS fabric topology using a minimal set of nodes: two leaves and a single spine.

-{{ clab_topology(file="lab-examples/clos01/clos01.clab.yml", annotations="docs/diagrams/clos01/clos01.clab.yml.annotations.json", title="Minimal Clos fabric: a spine, two leaves and two clients", height=580, fit_padding=0.07) }}-

The topology is additionally equipped with the Linux containers connected to leaves to facilitate use cases which require access side emulation. Connections of the nodes to the containerlab [management network](../manual/network.md#management-network) are not shown in the diagram.

## Use cases
With this lightweight CLOS topology a user can exhibit the following scenarios:

* perform configuration tasks applied to the 3-stage CLOS fabric
* demonstrate fabric behavior leveraging the user-emulating linux containers attached to the leaves

[srl]: https://www.nokia.com/networks/products/service-router-linux-NOS/
[topofile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/clos01/clos01.clab.yml

[^1]: Resource requirements are provisional. Consult with SR Linux Software Installation guide for additional information.

