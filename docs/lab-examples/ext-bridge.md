# External bridge capability

|                               |                                                                      |
| ----------------------------- | -------------------------------------------------------------------- |
| **Description**               | Connecting nodes via linux bridges                                   |
| **Components**                | [Nokia SR Linux][srl]                                                |
| **Resource requirements**[^1] | :fontawesome-solid-microchip: 2 <br/>:fontawesome-solid-memory: 2 GB |
| **Topology file**             | [br01.clab.yml][topofile]                                            |
| **Name**                      | br01                                                                 |

## Description
This lab consists of three Nokia SR Linux nodes connected to a linux bridge.

-{{ clab_topology(file="lab-examples/br01/br01.clab.yml", annotations="docs/diagrams/br01/br01.clab.yml.annotations.json", title="Three SR Linux nodes connected to the Linux bridge br-clab", height=400, fit_padding=0.07) }}-

!!!note
    `containerlab` creates the bridge when it does not exist, and deletes the bridges it created on destroy when no other lab uses them. See [bridge lifecycle](../manual/kinds/bridge.md#bridge-lifecycle).

    bridge element must be part of the lab nodes. Consult with the [topology file][topofile] to see how to reference a bridge.

## Use cases
By introducing a link of `bridge` type to the containerlab topology, we are opening ourselves to some additional scenarios:

* interconnect nodes via a broadcast domain
* connect multiple fabrics together
* connect containerlab nodes to the applications/nodes running outside of the lab host


[srl]: https://www.nokia.com/networks/products/service-router-linux-NOS/
[topofile]: https://github.com/srl-labs/containerlab/tree/main/lab-examples/br01/br01.clab.yml

[^1]: Resource requirements are provisional. Consult with SR Linux Software Installation guide for additional information.

