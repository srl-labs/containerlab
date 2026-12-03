---
search:
  boost: 4
kind_code_name: ovs-bridge
kind_display_name: Openvswitch bridge
---
# -{{ kind_display_name }}-

-{{ kind_display_name }}- is identified with `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md).

Similar to [linux bridge](bridge.md) capability, containerlab allows to connect nodes to an Openvswitch (Ovs) bridge. Ovs bridges offers even more connectivity options compared to classic Linux bridge, as well as it allows to create stretched L2 domain by means of tunneled interfaces (vxlan).

## Bridge lifecycle

When the Ovs bridge of a node does not exist, `deploy` creates it and records the lab as a user of it. A bridge that already exists is used as it is, and containerlab never deletes it.

Several labs can use the same bridge. Each lab adds an `external_ids` key `clab-u-<hash>` to the bridge, and `destroy` removes it. Containerlab deletes the bridge when it created the bridge, no other lab uses it and no port is attached to it. A bridge deleted this way takes its ports and its layer 2 setting with it. A destroy with `--node-filter` keeps the bridges.

## Layer 2 control frames

By default containerlab sets `other_config:forward-bpdu=true` on the Ovs bridge when it deploys a lab, so layer 2 control frames such as STP, LACP, LLDP and 802.1X pass between the nodes connected to the bridge. The setting is bridge-wide, so it also applies to ports not attached by containerlab.

Set `l2-transparency: false` for the node to leave the bridge untouched:

```yaml
topology:
  kinds:
    ovs-bridge:
      l2-transparency: false
```

### Differences from the Linux bridge

Both kinds forward layer 2 control frames when `l2-transparency` is on, but they differ in how they do it:

| | [Linux bridge](bridge.md#layer-2-control-frames) | Ovs bridge |
|---|---|---|
| Bridge creation | Created by containerlab when missing | Created by containerlab when missing |
| With `l2-transparency` on | Ports containerlab attaches get `group_fwd_mask 0x400d`, which forwards STP, 802.1X, LACP, EFM-OAM, ESMC and LLDP | Bridge gets `other_config:forward-bpdu=true`, which forwards every reserved address |
| With `l2-transparency` off | STP BPDUs pass while STP is off on the bridge, LACP, LLDP and 802.1X are dropped | Every reserved address is dropped |
| Pause frames (`01:80:c2:00:00:01`) | Never forwarded, the kernel refuses the mask bit | Forwarded |
| STP enabled on the bridge | Lab BPDUs still pass, because the port mask includes the STP bit | Per the Ovs man page the bridge processes BPDUs itself and does not forward them. Not tested here |
| Scope | Per port, only the ports containerlab attaches. Forwarding depends on the port a frame enters through | Whole bridge, including ports containerlab does not attach |
| On destroy | The mask goes with the port. The bridge is deleted when containerlab created it and nothing uses it | The bridge setting stays, and the bridge is deleted with it when containerlab created it and nothing uses it |
| Container namespaces | Supported | Not supported, the bridge is in the host namespace |

The checks behind this table ran on a Linux 7.0 kernel and Open vSwitch 3.7.1: the Linux rows used throwaway network namespaces, and the Ovs rows used the bridge's forwarding decision (`ofproto/trace`) on a private Ovs instance.

## Using ovs-bridge kind
When the Ovs bridge of a node does not exist, `deploy` creates it, see [bridge lifecycle](#bridge-lifecycle). A bridge that already exists is used as it is.

Once the bridge is created, it has to be referenced as a node inside the topology file:

```yaml
name: ovs

topology:
  nodes:
    myovs:
      kind: -{{ kind_code_name }}-
    ceos:
      kind: arista_ceos
      image: ceos:latest
  links:
    - endpoints: ["myovs:ovsp1", "srl:eth1"]

```

In the example above, node `myovs` of kind `-{{ kind_code_name }}-` tells containerlab to identify it as a Ovs bridge and look for a bridge named `myovs`.

When connecting other nodes to a bridge, the bridge endpoint must be present in the `links` section.

!!!note
    When choosing names of the interfaces that need to be connected to the bridge make sure that these names are not clashing with existing interfaces.  
    In the example above we attach a single interfaces named `ovsp1` to the Ovs bridge with a name `myovs`. Before that, we ensured that no other interfaces named `ovsp1` existed.

As a result of such topology definition, you will see the Ovs bridge `br-clab` with three interfaces attached to it:

```
❯ ovs-vsctl show
918a3466-4368-4167-9162-f2cf80a0c106
    Bridge myovs
        Port myovs
            Interface myovs
                type: internal
        Port eth1
            Interface ovsp1
    ovs_version: "2.13.1"
```
