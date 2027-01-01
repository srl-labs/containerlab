---
search:
  boost: 4
kind_code_name: dell_ftosv
kind_display_name: Dell FTOSv (OS10)
---
# -{{ kind_display_name }}-
-{{ kind_display_name }}- virtualized router/switch is identified with `-{{ kind_code_name }}-` kind in the [topology file](../topo-def-file.md).
It is built using [vrnetlab](../vms.md) project and essentially is a Qemu VM packaged in a docker container format.


Dell FTOSv nodes launched with containerlab comes up pre-provisioned with SSH and SNMP services enabled.

## Resource requirements

With the default settings, a node is started with 4 vCPUs and 4 GiB of RAM. One node without a startup config used this much of the host:

|           | Assigned | Boot peak | Idle |
| --------- | -------- | --------- | ---- |
| vCPU      | 4        | 3.0       | 0.3 |
| RAM (GiB) | 4        | 3.3       | 3.4 |

Measured with OS10 10.6.1.1 on a host with 8 vCPUs. Boot peak is the highest use until the node reported healthy, idle is after 15 more minutes without traffic.

The CPU and memory can be changed with the environment variables from the [Tuning qemu parameters](../vms.md#tuning-qemu-parameters) section.

## Managing Dell FTOSv nodes

!!!note
    Containers with FTOS10v inside will take ~2-4min to fully boot.  
    You can monitor the progress with `docker logs -f <container-name>`.

Dell FTOS10v node launched with containerlab can be managed via the following interfaces:

=== "bash"
    to connect to a `bash` shell of a running Dell FTOSv container:
    ```bash
    docker exec -it <container-name/id> bash
    ```
=== "CLI"
    to connect to the Dell FTOSv CLI
    ```bash
    ssh admin@<container-name/id>
    ```

!!!info
    Default user credentials: `admin:admin`

## Interface naming

You can use [interface names](../topo-def-file.md#interface-naming) in the topology file like they appear in -{{ kind_display_name }}-.

The interface naming convention is: `ethernet1/1/X` (or `1/1/X`), where `X` is the port number.

With that naming convention in mind:

* `ethernet1/1/1` - first data port available
* `ethernet1/1/2` - second data port, and so on...

The example ports above would be mapped to the following Linux interfaces inside the container running the -{{ kind_display_name }}- VM:

* `eth0` - management interface connected to the containerlab management network
* `eth1` - first data interface, mapped to the first data port of the VM (rendered as `ethernet1/1/1`)
* `eth2+` - second and subsequent data interfaces, mapped to the second and subsequent data ports of the VM (rendered as `ethernet1/1/2` and so on)

The number of available data interfaces depends on the platform used under the FTOS10 virtualization .qcow2 disk and the container image built using the [vrnetlab](../vms.md) project.

When containerlab launches Dell FTOSv node, it will assign IPv4/6 address to the `eth0` interface. These addresses can be used to reach management plane of the router.

Data interfaces `eth1+` needs to be configured with IP addressing manually using CLI/management protocols.

## Features and options

### Node configuration

Dell FTOSv nodes come up with a basic configuration where only `admin` user and management interfaces such as SSH provisioned.

#### Startup configuration

It is possible to make vMX nodes boot up with a user-defined startup-config instead of a built-in one. With a [`startup-config`](../nodes.md#startup-config) property of the node/kind user sets the path to the config file that will be mounted to a container and used as a startup-config:

```yaml
topology:
  nodes:
    node:
      kind: -{{ kind_code_name }}-
      startup-config: myconfig.txt
```

With this knob containerlab is instructed to take a file `myconfig.txt` from the directory that hosts the topology file, and copy it to the lab directory for that specific node under the `/config/startup-config.cfg` name. Then the directory that hosts the startup-config dir is mounted to the container. This will result in this config being applied at startup by the node.

Configuration is applied after the node is started, thus it can contain partial configuration snippets that you desire to add on top of the default config that a node boots up with.
