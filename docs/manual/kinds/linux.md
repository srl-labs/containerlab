---
search:
  boost: 4
kind_code_name: linux
kind_display_name: Linux container
tags:
  - Kind
  - Container kind
---

# -{{ kind_display_name }}-
-{{ kind_display_name }}- is identified with `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md).

Labs deployed with containerlab are endlessly flexible, mostly because containerlab can spin up and wire regular containers as part of the lab topology.

Nowadays more and more workloads are packaged into containers, and containerlab users can nicely integrate them in their labs following a familiar docker' compose-like syntax. As long as the networking domain is considered, the most common use case for bare linux containers is to introduce "clients" or traffic generators which are connected to the network nodes or host telemetry/monitoring stacks.

<div class="mxgraph" style="max-width:100%;border:1px solid transparent;margin:0 auto; display:block;" data-mxgraph="{&quot;page&quot;:1,&quot;zoom&quot;:1.5,&quot;highlight&quot;:&quot;#0000ff&quot;,&quot;nav&quot;:true,&quot;check-visible-state&quot;:true,&quot;resize&quot;:true,&quot;url&quot;:&quot;https://raw.githubusercontent.com/srl-labs/containerlab/diagrams/index.md&quot;}"></div>

But, of course, you are free to choose which container to add into your lab, there is not restriction to that!

## Using linux containers

As with any other node, the linux container is a node of a specific kind, `-{{ kind_code_name }}-` in this case.

```yaml
# a simple topo of two alpine containers connected with each other
name: demo

topology:
  nodes:
    n1:
      kind: -{{ kind_code_name }}-
      image: alpine:latest
    n2:
      kind: -{{ kind_code_name }}-
      image: alpine:latest
  links:
    - endpoints: ["n1:eth1","n2:eth1"]
```

With a topology file like that, the nodes will start and both containers will have `eth1` link available.

You can also assign [link IP addresses](../topo-def-file.md#ip-addresses) directly in the `links` section without needing `exec` commands. Note that declarative link IP addressing only applies to certain node kinds (`linux`, `nokia_srlinux`, `ceos`, `vyosnetworks_vyos`, and `cisco_iol`):

```yaml
  links:
    - endpoints: ["n1:eth1", "n2:eth1"]
      ipv4: ["192.168.0.1/24", "192.168.0.2/24"]
      ipv6: ["2001:db8::1/64", "2001:db8::2/64"]
```

Containerlab tries to deliver the same level of flexibility in container configuration as docker-compose has. With linux containers it is possible to use the following node configuration parameters:

* [image](../nodes.md#image) - to set an image source for the container
* [binds](../nodes.md#binds) - to mount files from the host to a container
* [ports](../nodes.md#ports) - to expose services running in the container to a host
* [env](../nodes.md#env) - to set environment variables
* [user](../nodes.md#user) - to set a user that will be used inside the container system
* [cmd](../nodes.md#cmd) - to provide a command that will be executed when the container is started

!!!note
    Nodes of `-{{ kind_code_name }}-` kind will have a `on-failure` restart policy when run with docker runtime. This means that if container fails/exits with a non zero return code, docker will restart this container automatically.  
    When restarted, the container will loose all non-`eth0` interfaces. These can be re-added manually with [tools veth](../../cmd/tools/veth/create.md) command.

### Startup configuration

An application running in a `linux` node usually reads its settings from a config file. Alongside the `binds` option, the kind can render a [templated startup-config](../nodes.md#startup-config) and mount the result at a path inside the container. Set `startup-config` as for any other kind, and `startup-config-path` to the absolute path the application reads:

```yaml
topology:
  nodes:
    app1:
      kind: -{{ kind_code_name }}-
      image: example/app:latest
      startup-config: app.json.tmpl
      startup-config-path: /config/app.json
      config:
        vars:
          token: lab-token
```

with `app.json.tmpl`:

```json
{"name": "{{ .ShortName }}", "token": "{{ index .Config.Vars \"token\" }}"}
```

Containerlab renders the template into the node's lab directory and bind-mounts the rendered file read-only at `startup-config-path`. As with the other kinds, the template has access to the node's fields and to the `config: vars:` values inherited from `defaults`, `kinds`, `groups` and the node.

`startup-config-path` is a [kind-specific config](../nodes.md#kind-specific-config) key of the `linux` kind, so other kinds reject it, and it can be set on the node, its group, its kind block or `defaults`. Because it is a path inside the container and not on the host, [magic variables](../topo-def-file.md#magic-variables) are expanded in it as they are in `startup-config`.

The key is validated while the topology is parsed, and containerlab refuses a `startup-config-path` that is not absolute, that has no `startup-config` to render, that is combined with [`suppress-startup-config`](../nodes.md#suppress-startup-config), or that points at a path another bind already mounts.

!!!note
    An embedded (multiline) `startup-config` works too, so a small config can live directly in the topology. [`enforce-startup-config`](../nodes.md#enforce-startup-config) applies as for the other kinds: without it, a config already rendered in the node's lab directory is kept for the next deployment.
