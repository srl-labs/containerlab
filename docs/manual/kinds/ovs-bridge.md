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

When the Ovs bridge of a node does not exist, `deploy` creates it and marks it with the `external_ids` key `containerlab-bridge`. A bridge that already exists is used as it is: containerlab does not change it and never deletes it.

Several labs can use the same bridge. Each lab using a bridge containerlab created adds an `external_ids` key `clab-u-<hash>` to the bridge, and `destroy` removes it. Containerlab deletes the bridge when it created the bridge, no other lab uses it and no port with a network device is attached to it. A port whose device is gone, such as the port a removed link leaves in the database, does not keep the bridge. A bridge deleted this way takes its ports and its layer 2 setting with it. `apply` releases the bridge of a node removed from the topology in the same way. A destroy with `--node-filter` keeps the bridges.

`deploy` needs a running Open vSwitch on the host, and fails before it creates any node when `ovs-vsctl` does not answer.

## Layer 2 control frames

Containerlab sets `other_config:forward-bpdu=true` on the Ovs bridges it creates, so layer 2 control frames such as STP, LACP, LLDP and 802.1X pass between the nodes connected to the bridge.

The setting is bridge-wide: it also applies to the ports containerlab does not attach, and it stays on the bridge after `destroy`. For this reason a bridge that already exists is left as it is, unless you ask for the setting with the `l2-transparency` key:

| `l2-transparency` | Bridge containerlab creates | Bridge that already exists |
|---|---|---|
| not set | `forward-bpdu` is set | Left as it is |
| `true` | `forward-bpdu` is set | `forward-bpdu` is set, and stays after `destroy` |
| `false` | Left as it is | Left as it is |

For example, to forward layer 2 control frames on a bridge you created:

```yaml
topology:
  nodes:
    myovs:
      kind: ovs-bridge
      l2-transparency: true
```

Containerlab never unsets `forward-bpdu`: `l2-transparency: false` leaves a bridge that has the setting as it is.

The key is read when the bridge node is deployed. `deploy` and `apply` reject a change of the key in a deployed lab, because a bridge node has no container to recreate. Run `containerlab deploy --reconfigure` to redeploy the lab with the new value.

### Differences from the Linux bridge

Both kinds forward layer 2 control frames when `l2-transparency` is on, but they differ in how they do it:

| | [Linux bridge](bridge.md#layer-2-control-frames) | Ovs bridge |
|---|---|---|
| Bridge creation | Created by containerlab when missing | Created by containerlab when missing |
| Without the `l2-transparency` key | On, for the ports containerlab attaches to any bridge | On for the bridges containerlab creates, a bridge that already exists is left as it is |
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
