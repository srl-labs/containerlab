---
search:
  boost: 4
kind_code_name: bridge
kind_display_name: Linux bridge
---

# -{{ kind_display_name }}-
-{{ kind_display_name }}- is identified with `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md).

Containerlab can connect its nodes to a -{{ kind_display_name }}- instead of interconnecting the nodes directly. This connectivity option is enabled with `-{{ kind_code_name }}-` kind and opens a variety of integrations that containerlab labs can have with workloads of other types.

For example, by connecting a lab node to a bridge we can:

1. allow a node to talk to any workload (VM, container, baremetal) which are connected to that bridge
2. let a node to reach networks which are available via that bridge
3. scale out containerlab labs by running separate labs in different hosts and get network reachability between them
4. wiring nodes' data interfaces via a broadcast domain (linux bridge) and use vlans to making dynamic connections

-{{diagram(url='srl-labs/containerlab/diagrams/containerlab.drawio', page='8', title='Using bridges')}}-

## Using bridge kind

To use a bridge, reference it as a node inside the [topology definition file](../topo-def-file.md). When the bridge does not exist, containerlab creates it on deploy, see [bridge lifecycle](#bridge-lifecycle):

```yaml
# topology documentation: http://containerlab.dev/lab-examples/ext-bridge/
name: br01

topology:
  kinds:
    nokia_srlinux:
      type: ixr-d2l
      image: ghcr.io/nokia/srlinux
  nodes:
    srl1:
      kind: nokia_srlinux
    srl2:
      kind: nokia_srlinux
    srl3:
      kind: nokia_srlinux
    # containerlab creates the bridge br-clab if it does not exist
    br-clab:
      kind: -{{ kind_code_name }}-

  links:
    - endpoints: ["srl1:e1-1", "br-clab:eth1"]
    - endpoints: ["srl2:e1-1", "br-clab:eth2"]
    - endpoints: ["srl3:e1-1", "br-clab:eth3"]
```

In the example above, node `br-clab` of kind `-{{ kind_code_name }}-` tells containerlab to identify it as a linux bridge and look for a bridge named `br-clab`.

When connecting other nodes to a bridge, the bridge endpoint must be present in the `links` section.

/// admonition
    type: subtle-note
When choosing names of the interfaces that need to be connected to the bridge make sure that these names are not clashing with existing interfaces.  
In the example above we named interfaces `eth1`, `eth2`, `eth3` accordingly and ensured that none of these interfaces existed before in the root netns.
///

As a result of such topology definition, you will see bridge `br-clab` with three interfaces attached to it:

```
bridge name     bridge id               STP enabled     interfaces
br-clab         8000.6281eb7133d2       no              eth1
                                                        eth2
                                                        eth3
```

Containerlab automatically adds iptables rules for the referenced bridges (v4 and v6) to allow traffic ingressing/egressing to/from the bridges. Namely, for a given bridge named `br-clab` containerlab will attempt to create the allowing rule in the filter table, FORWARD chain like this:

```
iptables -I FORWARD -i br-clab -j ACCEPT
iptables -I FORWARD -o br-clab -j ACCEPT
```

This will ensure that traffic is forwarded when passing this particular bridge.

/// warning
The rules of a bridge created outside of containerlab stay in the FORWARD chain once you destroy the lab, if you wish to remove them, you will have to do it manually. For example the with the following script (for v4 family):

```
sudo iptables -vL FORWARD --line-numbers -n | \
grep "set by containerlab" | awk '{print $1}' \
| sort -r | xargs -I {} sudo iptables -D FORWARD {}
```

Containerlab deletes the rules of the bridges it created together with the bridge.
///

Check out ["External bridge"](../../lab-examples/ext-bridge.md) lab for a ready-made example on how to use bridges.

## Layer 2 control frames

A Linux bridge consumes frames sent to the link-local multicast addresses `01:80:c2:00:00:0X` instead of forwarding them, unless the kernel is told otherwise with `group_fwd_mask`. Without it, protocols that run between the nodes of a lab would not cross the bridge.

Containerlab sets `group_fwd_mask 0x400d` on each port it attaches to a bridge, so these protocols pass between the nodes connected to the bridge:

| Protocol (destination MAC)                           | Mask bit | Forwarded                                                                                  |
| ---------------------------------------------------- | -------- | ------------------------------------------------------------------------------------------ |
| STP BPDU (`01:80:c2:00:00:00`)                       | `0x1`    | Yes. Bridges have STP disabled by default, in which case BPDUs pass regardless of the mask |
| Slow protocols (`01:80:c2:00:00:02`): LACP, EFM-OAM, ESMC | `0x4`    | Yes                                                                                        |
| LLDP (`01:80:c2:00:00:0e`)                           | `0x4000` | Yes                                                                                        |
| 802.1X PAE (`01:80:c2:00:00:03`)                     | `0x8`    | Yes                                                                                        |
| Pause (`01:80:c2:00:00:01`)                          | `0x2`    | Never, the kernel does not allow forwarding them                                           |

The mask is set on the ports and not on the bridge, because the kernel rejects the STP and LACP bits on the bridge, and because the bridge, which may have been created outside of containerlab, is left as it is. A frame is forwarded only when the port it enters the bridge through has the bit set, so a port that containerlab did not attach keeps the bridge's default behavior. The mask applies to the ports of the lab on bridges in the host namespace and on bridges in container namespaces alike.

/// warning
The mask is also set on the ports containerlab attaches to a bridge you created yourself. A frame that enters the bridge through such a port leaves through every other port, including an interface that leads out of the host, such as a physical interface. The LACP, LLDP and 802.1X frames of the lab nodes then reach the network behind that interface. Set `l2-transparency: false` for the bridge node to keep them on the host.
///

The forwarding is set with the `l2-transparency` key, which defaults to `true`. It is all or nothing, there is no per-protocol switch. To turn it off for all bridge nodes of a topology, set it under `kinds`:

```yaml
topology:
  kinds:
    bridge:
      l2-transparency: false
```

Set it under `nodes` to change one bridge node. The same key works for the [ovs-bridge](ovs-bridge.md#layer-2-control-frames) kind, and the [differences between the two kinds](ovs-bridge.md#differences-from-the-linux-bridge) are documented there. Setting it under `defaults` applies it to every node in the topology, which only works when all nodes are bridges, because a key the node's kind does not support is an error.

The mask is a property of the port, so it is gone with the port. Ports that are not attached by containerlab keep the mask you set on them.

The key is read when a port is attached to the bridge. A bridge node has no container to recreate, so `deploy` and `apply` reject a change of the key in a deployed lab. Run `containerlab deploy --reconfigure` to redeploy the lab with the new value.

## Bridge lifecycle

When the bridge of a bridge node does not exist, `deploy` creates it, brings it up and sets its alias to `containerlab:bridge`. A bridge that already exists, for example one you created to connect the lab to a physical interface, is brought up when it is down and otherwise used as it is.

/// note
A bridge node whose name matches no existing bridge gets a new, empty bridge, and `deploy` logs `Created bridge`. When the lab is meant to use a bridge you created, a misspelled node name no longer fails the deployment. The name of a bridge containerlab creates has to be a valid interface name: at most 15 characters, without spaces and slashes.
///

Several labs can use the same bridge. Each lab using a bridge containerlab created adds an altname starting with `clab-u-` to the bridge. With labs `br01` and `br02` deployed on bridge `br-clab`:

```
$ ip -d link show br-clab | grep -E 'alias|altname'
    alias containerlab:bridge
    altname clab-u-7cac0132465a64f2
    altname clab-u-2cb3e0c4585c577d
```

Once the nodes of a lab are deleted by `destroy`, the lab removes its altname. Containerlab deletes the bridge and its forwarding rules when no other lab uses it and no interfaces are attached to it, so the bridge stays as long as any lab or any interface you attached yourself needs it. A bridge without the `containerlab:bridge` alias is never deleted. A destroy with `--node-filter` keeps the bridges.

`deploy` on a running lab creates a bridge that was added to the topology or deleted outside of containerlab, and releases a bridge removed from the topology the same way `destroy` does.

/// note
Each port containerlab attaches to a bridge in the host namespace carries an ownership marker that includes the lab name. A lab reconciles and deletes only its own ports on a bridge it shares with other labs, and a lab can't use a port name that another lab already uses on the bridge.

The marker of the ports that earlier releases created has no lab name. Such a port counts as a port of the lab only when the lab recorded it: in the deployed topology of its state file, or in its topology file when the lab has no such state.
///

## Bridges in container namespace

It is possible to make Containerlab create bridges inside the container namespace and connect nodes to them. As opposed to the host-bound bridges, these bridges reside in a container namespace and therefore are isolated from the host.

A practical use case for this is to create backplane bridges that are used for internal connectivity between nodes in a lab and should not be part of the host namespace. To defined a namespaced bridge, you need to

1. use a namespace of another node using the `network-mode` field
2. use a special naming convention for the namespaced bridge, which includes the parent node name in the bridge after the `|` character. The bridge nodes name must be `<bridge-name>|<node-name>` whilst `<node-name>` must match the `network-mode: container:<node-name>`.

```yaml
name: "bridge-ns"
topology:
  nodes:
     br01|bp1:
       kind: -{{ kind_code_name }}-
       network-mode: container:bp1
     bp1:
       kind: linux
       image: alpine:latest
     c1:
       kind: linux
       image: alpine:latest
   links:
     - endpoints: ["c1:eth1", "br01|bp1:c1eth1"]
```

In the example above, the bridge `br01` is created inside the container namespace of the `bp1` node. The bridge will be named `br01` inside the `bp1` container and will have an interface `c1eth1` connected to it from the `c1` node.

The extra `|<parent node>` suffix is used to distinguish the bridges and make them unique for containerlab, but this suffix will be dropped when the bridge is created inside the container namespace, so the bridge will still be named `br01` inside the `bp1` and `bp2` containers.

A bridge in a container namespace exists as long as its parent container does. [Reconciling](../../cmd/deploy.md#reconciliation-behavior) a running lab handles it as follows:

- clients added to or removed from the bridge are attached and detached without restarting the bridge's parent container or the other clients
- when the parent container is recreated, the bridge is recreated in its namespace and the bridge ports are attached to it again; the client interfaces are kept, including the addresses configured on them
- moving the bridge to another parent container is a change of the clients' links, so the client interfaces are recreated
- a bridge removed from the topology is deleted from the parent container
