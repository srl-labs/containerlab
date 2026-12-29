---
vr_rns:
  "0.20.1": >-
    New platforms: [Cisco IOL](kinds/cisco_iol.md), [Cisco vIOS](kinds/cisco_vios.md), [Huawei VRP](kinds/huawei_vrp.md)<br/>
    The vrnetlab version (commit) is now part of the image labels under the `vrnetlab-version` name. This should help you identify what version of vrnetlab is used to build the image.
---

# VM-based routers integration

Containerlab focuses on containers, but many routing products ship only in virtual machine packaging. Leaving containerlab users without the ability to create topologies with both containerized and VM-based routing systems would have been a shame.

Keeping this requirement in mind from the very beginning, we added [`bridge`](../lab-examples/ext-bridge.md)/[`ovs-bridge`](kinds/ovs-bridge.md) kind that allows bridging your containerized topology with other resources available via a bridged network. For example, a VM based router:

-{{diagram(url='srl-labs/containerlab/diagrams/vrnetlab.drawio', page='0', title='', zoom='1.5')}}-

With this approach, you could bridge VM-based routing systems by attaching interfaces to the bridge you define in your topology. However, it doesn't allow users to define the VM-based nodes in the same topology file. With [`vrnetlab`](https://github.com/srl-labs/vrnetlab) integration, containerlab is now capable of launching topologies with VM-based routers defined in the same topology file.

/// danger
Containerlab uses the forked version of vrnetlab hosted at https://github.com/srl-labs/vrnetlab. You will not be able to build a compatible container with the upstream vrnetlab project.
///

## Hosts for VM-based kinds

The containerlab kinds that run the network OS as a virtual machine inside a container requires [KVM](https://www.linux-kvm.org/page/Main_Page) support from the machine it runs on. This section covers what that machine must offer, and how to check it before opting in running containerlab topologies on it.

> It applies to all kinds that [run VMs inside the container](#supported-vm-products).

### What the host needs

* A CPU with hardware virtualization: Intel VT-x (the `vmx` flag) or AMD-V (the `svm` flag).
* The KVM device, `/dev/kvm`.

A bare metal server has both once virtualization is enabled in its firmware. When the host is itself a VM, the layer below has to pass the CPU feature through. This is called **nested virtualization**. It is set outside the VM, so nothing you install inside the VM can add it.

### Check the host

On the machine that runs containerlab, or is going to:

```bash
ls -l /dev/kvm
grep -m1 -oE "vmx|svm" /proc/cpuinfo | head -n 1
```

The host is ready when the first command lists the device and the second prints `vmx` or `svm`:

```
crw-rw---- 1 root kvm 10, 232 Dec 16 03:23 /dev/kvm
vmx
```

On a host without it, the device is missing and the second command prints nothing:

```
ls: cannot access '/dev/kvm': No such file or directory
```

Most VM-based kinds then stop at deploy:

```
Cpu virtualization support is required for node "vm1" (generic_vm).
```

> Some VM-based nodes, like [MikroTik CHR](kinds/mikrotik_chr.md) may deploy on a host without KVM support, but will run in software emulation, with certain performance hit.

### Cloud VMs

Some cloud providers offer nested virtualization on some machine types only, and it may be turned off until you ask for it. The walkthrough below goes from no VM to a running lab with one VM-based node.

/// details | Google Cloud instructions

Last run on 16 December 2026 with containerlab 0.83.0 on Ubuntu 24.04. You need a project with billing enabled and the [`gcloud` CLI](https://cloud.google.com/sdk/docs/install), signed in with `gcloud auth login`.

The steps below are the manual commands. To run the same steps as one command, with Terraform for the VM and Ansible for the host, use [netpilot-labs/containerlab-cloud](https://github.com/netpilot-labs/containerlab-cloud).

<h3> 1. Pick a machine type </h3>

| `/dev/kvm` present | `/dev/kvm` missing |
| ------------------ | ------------------ |
| N1, N2, N4, N4D, C2, C3, C4 | E2, N2D, T2D, T2A, C3D, C4A, C4D |

Each series was started once with nested virtualization requested. Compute Engine accepted the request on all of them, so a VM that starts without an error is not proof: run the check in step 3. Google keeps the current list in its [nested virtualization restrictions](https://cloud.google.com/compute/docs/instances/nested-virtualization/overview#restrictions).

<h3> 2. Create the VM </h3>

Select your project and turn on the Compute Engine API, which is off in a new project. This takes about a minute the first time:

```bash
gcloud config set project my-project
gcloud services enable compute.googleapis.com
gcloud config set compute/zone us-central1-a
```

The API can take a few minutes to count as enabled. If `gcloud` asks whether to enable it, answer `y`. If that command then ends with an error, run it again.

`--enable-nested-virtualization` is the flag that matters in the next command. The 50 GB disk leaves room for VM images, which are often several gigabytes each. `gcloud` warns about the size of the disk. Ubuntu grows its file system to the full 50 GB by itself.

```bash
gcloud compute instances create clab-host \
  --machine-type=n2-standard-4 \
  --enable-nested-virtualization \
  --image-family=ubuntu-2404-lts-amd64 \
  --image-project=ubuntu-os-cloud \
  --boot-disk-size=50GB
```

<h3> 3. Connect and check for KVM </h3>

The first connection creates an SSH key for `gcloud`, asks for a passphrase (it can be empty) and adds the public key to your project. If SSH is refused at first, the VM is still booting: try again after a minute.

```bash
gcloud compute ssh clab-host
```

This connects to the VM's public address on port 22, which the default network of a new project allows. Where a firewall closes that port, add `--tunnel-through-iap` to the command. It goes through Google's [Identity-Aware Proxy](https://cloud.google.com/iap/docs/using-tcp-forwarding), which needs a firewall rule that allows TCP port 22 from `35.235.240.0/20`.

```bash
ls -l /dev/kvm
grep -m1 -oE "vmx|svm" /proc/cpuinfo | head -n 1
```

```
crw-rw---- 1 root kvm 10, 232 Dec 16 03:23 /dev/kvm
vmx
```

<h3> 4. Install containerlab </h3>

The [quick setup script](../install.md#quick-setup) installs Docker and containerlab. It also adds your user to the `docker` and `clab_admins` groups, so you can skip the `usermod` command it prints. Log out and back in for the groups to apply.

```bash
curl -sL https://containerlab.dev/setup | sudo -E bash -s "all"
exit
```

```bash
gcloud compute ssh clab-host
```

<h3> 5. Deploy a lab with a VM-based node </h3>

The lab links a MikroTik CHR router, whose image is public, to a Linux container.

```bash
cat > vm-kind.clab.yml <<'EOF'
name: vm-kind
topology:
  nodes:
    r1:
      kind: mikrotik_chr
      image: mikrotik/chr:7.24.5
      startup-config: |
        /ip address add address=192.168.10.1/24 interface=ether2
    h1:
      kind: linux
      image: alpine:3.22
      exec:
        - ip address add 192.168.10.2/24 dev eth1
  links:
    - endpoints: ["r1:ether2", "h1:eth1"]
EOF

containerlab deploy -t vm-kind.clab.yml
```

<h3> 6. Verify </h3>

`r1` shows `healthy` once RouterOS has booted, about a minute after the deploy:

```bash
containerlab inspect -t vm-kind.clab.yml
```

```
╭─────────────────┬─────────────────────┬───────────┬───────────────────╮
│       Name      │      Kind/Image     │   State   │   IPv4/6 Address  │
├─────────────────┼─────────────────────┼───────────┼───────────────────┤
│ clab-vm-kind-h1 │ linux               │ running   │ 172.20.20.2       │
│                 │ alpine:3.22         │           │ 3fff:172:20:20::2 │
├─────────────────┼─────────────────────┼───────────┼───────────────────┤
│ clab-vm-kind-r1 │ mikrotik_chr        │ running   │ 172.20.20.3       │
│                 │ mikrotik/chr:7.24.5 │ (healthy) │ 3fff:172:20:20::3 │
╰─────────────────┴─────────────────────┴───────────┴───────────────────╯
```

The router's VM runs on KVM, and the Linux node reaches it over the link:

```bash
docker top clab-vm-kind-r1 | grep -oE "[-]accel [a-z]+"
docker exec clab-vm-kind-h1 ping -c 3 192.168.10.1
```

```
-accel kvm
PING 192.168.10.1 (192.168.10.1): 56 data bytes
64 bytes from 192.168.10.1: seq=0 ttl=64 time=0.563 ms
64 bytes from 192.168.10.1: seq=1 ttl=64 time=0.436 ms
64 bytes from 192.168.10.1: seq=2 ttl=64 time=0.455 ms

--- 192.168.10.1 ping statistics ---
3 packets transmitted, 3 packets received, 0% packet loss
round-trip min/avg/max = 0.436/0.484/0.563 ms
```

The full output of a tested run, from creating the VM to deleting it, is in the [runs folder](https://github.com/netpilot-labs/containerlab-cloud/tree/main/runs) of the same repository.

<h3> 7. Stop or delete the VM </h3>

Remove the lab and log out of the VM:

```bash
containerlab destroy -t vm-kind.clab.yml --cleanup
exit
```

To use the VM again later, stop it. A stopped VM keeps its disk and its nested virtualization setting, and `gcloud compute instances start clab-host` brings it back:

```bash
gcloud compute instances stop clab-host
```

To remove it for good, delete it. This also deletes its boot disk:

```bash
gcloud compute instances delete clab-host
```

///

## Vrnetlab

Vrnetlab packages a regular VM inside a container and makes it runnable as if it was a container image.

To make this work, vrnetlab provides a set of scripts that build the container image out of a user-provided VM disk. This integration enables containerlab to build topologies that consist both of native containerized NOSes and VMs:

-{{diagram(url='srl-labs/containerlab/diagrams/vrnetlab.drawio', page='1', title='', zoom='1.5')}}-

/// admonition
    type: warning
When containerlab runs in a VM, that VM needs nested virtualization to support vrnetlab-based containers. See [Hosts for VM-based kinds](#hosts-for-vm-based-kinds) for how to check and how to get it.
///

To make vrnetlab images to work with container-based networking in containerlab, we needed to [fork](https://github.com/srl-labs/vrnetlab) vrnetlab project and implement the necessary improvements. VM-based routers that you intend to run with containerlab should be built with [`srl-labs/vrnetlab`](https://github.com/srl-labs/vrnetlab) project, and **not** with the upstream `vrnetlab/vrnetlab`.

You should use the latest `srl-labs/vrnetlab` version and update it when you build new images, as fixes appear often.

### Building vrnetlab images

To build a vrnetlab image compatible with containerlab, users first need to ensure that the versions of both projects follow [compatibility matrix](#compatibility-matrix).

1. Clone [`srl-labs/vrnetlab`](https://github.com/srl-labs/vrnetlab) and checkout to a version compatible with containerlab release:

   ```bash
   git clone https://github.com/srl-labs/vrnetlab && cd vrnetlab
   ```

2. Enter the directory for the image of interest

   ```
   cd sros
   ```

3. Follow the build instructions from the README.md file in the image directory

### Supported VM products

The images that work with containerlab will appear in the supported list as we implement the necessary integration.

| Product               | Kind                                                    | Demo lab                                   | Notes                                                                                                                                                                                                        |
| --------------------- | ------------------------------------------------------- | ------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Nokia SR OS           | [nokia_sros](kinds/vr-sros.md)                          | [SRL & SR OS](../lab-examples/vr-sros.md)  | When building SR OS vrnetlab image for use with containerlab, **do not** provide the license during the image build process. The license shall be provided in the containerlab topology definition file[^3]. |
| Juniper vMX           | [juniper_vmx](kinds/vr-vmx.md)                          | [SRL & vMX](../lab-examples/vr-vmx.md)     |                                                                                                                                                                                                              |
| Juniper vQFX          | [juniper_vqfx](kinds/vr-vqfx.md)                        |                                            |                                                                                                                                                                                                              |
| Juniper vSRX          | [juniper_vsrx](kinds/vr-vsrx.md)                        |                                            |                                                                                                                                                                                                              |
| Juniper vJunos-Router | [juniper_vjunosrouter](kinds/vr-vjunosrouter.md)        |                                            |                                                                                                                                                                                                              |
| Juniper vJunos-Switch | [juniper_vjunosswitch](kinds/vr-vjunosswitch.md)        |                                            |                                                                                                                                                                                                              |
| Juniper vJunosEvolved | [juniper_vjunosevolved](kinds/vr-vjunosevolved.md)      |                                            |                                                                                                                                                                                                              |
| Cisco XRv             | [cisco_xrv](kinds/vr-xrv.md)                            | [SRL & XRv](../lab-examples/vr-xrv.md)     |                                                                                                                                                                                                              |
| Cisco XRv9k           | [cisco_xrv9k](kinds/vr-xrv9k.md)                        | [SRL & XRv9k](../lab-examples/vr-xrv9k.md) |                                                                                                                                                                                                              |
| Cisco XRd vRouter     | [cisco_xrd_vrouter](kinds/cisco_xrd_vrouter.md)        |                                            |                                                                                                                                                                                                              |
| Cisco CSR1000v        | [cisco_csr](kinds/vr-csr.md)                            |                                            |                                                                                                                                                                                                              |
| Cisco vIOS            | [cisco_vios](kinds/cisco_vios.md)                       |                                            |                                                                                                                                                                                                              |
| Cisco Nexus 9000v     | [cisco_nexus9kv](kinds/vr-n9kv.md)                      |                                            |                                                                                                                                                                                                              |
| Cisco ASAv            | [cisco_asav](kinds/cisco_asav.md)                          |                                            |                                                                                                                                                                                                              |
| Cisco FTDv            | [cisco_ftdv](kinds/vr-ftdv.md)                          |                                            |                                                                                                                                                                                                              |
| Arista vEOS           | [arista_veos](kinds/vr-veos.md)                         |                                            |                                                                                                                                                                                                              |
| MikroTik RouterOS     | [mikrotik_ros](kinds/vr-ros.md)                         |                                            |                                                                                                                                                                                                              |
| Palo Alto PAN         | [paloalto_pan](kinds/vr-pan.md)                         |                                            |                                                                                                                                                                                                              |
| Dell FTOS10v          | [dell_ftosv](kinds/vr-ftosv.md)                         |                                            |                                                                                                                                                                                                              |
| ALE OmniSwitch vAOS   | [ale_vaos](kinds/ale_vaos.md)                            |                                            |                                                                                                                                                                                                              |
| Aruba AOS-CX          | [aruba_aoscx](kinds/vr-aoscx.md)                        |                                            |                                                                                                                                                                                                              |
| IPInfusion OcNOS      | [ipinfusion_ocnos](kinds/ipinfusion-ocnos.md)           |                                            |                                                                                                                                                                                                              |
| Checkpoint Cloudguard | [checkpoint_cloudguard](kinds/checkpoint_cloudguard.md) |                                            |                                                                                                                                                                                                              |
| Fortinet Fortigate    | [fortinet_fortigate](kinds/fortinet_fortigate.md)       |                                            |                                                                                                                                                                                                              |
| OpenBSD               | [openbsd](kinds/openbsd.md)                             |                                            |                                                                                                                                                                                                              |
| FreeBSD               | [freebsd](kinds/freebsd.md)                             |                                            |                                                                                                                                                                                                              |
| SONiC (VM)            | [sonic-vm](kinds/sonic-vm.md)                           |                                            |                                                                                                                                                                                                              |
| F5 BIG IP VE            | [f5_bigip-ve](kinds/f5_bigipve.md)                           |                                            |                                                                                                                                                                                                              |

### Tuning qemu parameters

When vrnetlab starts a VM inside the container it uses `qemu` command to define the VM parameters such as disk drives, cpu type, memory, etc. Containerlab allows users to tune some of these parameters by setting the environment variables in the topology file. The values from these variables will override defaults set by vrnetlab for this particular VM image.

The following env vars are supported:

* `QEMU_SMP` - sets the number of vCPU cores and their configuration. Use this when the default number of vCPUs is not enough or excessive.
* `QEMU_MEMORY` - sets the amount of memory allocated to the VM in MB. Use this when you want to alter the amount of allocated memory for the VM.
* `QEMU_CPU` - sets the default CPU model/type for the node. Use this when the default cpu type is not suitable for your host or you want to experiment with others.
* `QEMU_ADDITIONAL_ARGS` - allows users to pass additional qemu arguments to the VM. These arguments will be appended to the list of the existing arguments. Use this when you need to pass some specific qemu arguments to the VM overriding the defaults set by vrnetlab.
* `UUID` - sets the UUID used for the VM. For the supported devices, it will keep a consistent serial number across multiple lab boots.

### Datapath connectivity

By hosting a VM inside a container, we made it easy to run VM-based routers in a containerized environment. However, how would you connect container's interfaces to the VM's tap interfaces in a transparent way?

/// note | exec targets the launcher container
Because the guest network OS runs in a VM inside the launcher container, the [`exec` node property](nodes.md#exec) and the [`exec` command](../cmd/exec.md) run inside the launcher container, not inside the guest VM. Guest network-OS commands are therefore not reachable via `exec`; connect to the node over SSH at its management address (or use the node's native CLI) instead.
///

To solve this challenge containerlab uses **tc** backend[^4], which mirrors the traffic to and from container interfaces to the appropriate VM interfaces. A huge bonus of `tc` is that there are not bridges in between, and we have a clear channel that supports transparent passage of any frames, like LACP, for example.

<div class="mxgraph" style="max-width:100%;border:1px solid transparent;margin:0 auto; display:block;" data-mxgraph="{&quot;page&quot;:6,&quot;zoom&quot;:1.5,&quot;highlight&quot;:&quot;#0000ff&quot;,&quot;nav&quot;:true,&quot;check-visible-state&quot;:true,&quot;resize&quot;:true,&quot;url&quot;:&quot;https://raw.githubusercontent.com/srl-labs/containerlab/diagrams/vrnetlab.drawio&quot;}"></div>

#### Management interface

By default, vrnetlab uses the [qemu user mode networking](https://wiki.qemu.org/Documentation/Networking#User_Networking_(SLIRP)) to connect the VM's (guest) management interface to the host. In this mode, the host can reach the guests management interface using a predefined IP address, which in vrnetlab's case is `10.0.0.15`.

In the VM's CLI you will note the management interface to be configured with the said address:

```
csr-r1#show ip int br
Interface              IP-Address      OK? Method Status                Protocol
GigabitEthernet1       10.0.0.15       YES manual up                    up
GigabitEthernet2       unassigned      YES unset  administratively down down
```

The downside of this method of exposing the management interface to the host is that ALL VM nodes will have the same IP address assigned to their management interface. This poses two problems:

1. What if you require the management address to have a specific IP that matches your production IP plan?
2. How to integrate the nodes with external management systems that often glean the management interface IP address to identify the node against the inventory?

Starting with srl-labs/vrnetlab v0.21.0 a new datapath mode has been added to the vrnetlab called **Transparent Management**. When this mode is enabled, the IP address that Containerlab assigns to the management interface will be configured in the Network OS configuration.

To enabled this mode, set the `CLAB_MGMT_PASSTHROUGH` to `true` in your topology file:

```yaml title="snippet from the clab file"
topology:
  defaults:
    env:
      CLAB_MGMT_PASSTHROUGH: "true"
```

This will result in all your VM-based nodes that have been adapted to use this mode (see [vrnetlab/#286](https://github.com/srl-labs/vrnetlab/issues/286) for the supported NOSes) to be configured with the IP addresses that you see in the containerlab table upon deploy.

### Networking

Vrnetlab-based container images expose their management interface on the `eth0` interface. Further `eth` interfaces, that is, `eth1` and up, are considered data interfaces and are connected to the VM using `tc` connection mode. Data plane interfaces are connected to the VM preserving both the order of and discontinuity between `eth` data-plane interfaces. Internally, the vrnetlab launch script achieves this by mapping the `eth` interfaces to virtualised NICs at the corresponding PCI bus addresses, filling out gaps with dummy network interfaces.

For example, a vrnetlab node with endpoints `eth2`, `eth3` and `eth5` would have these devices mapped to PCI bus addresses 2, 3 and 5 respectively, while addresses 1 and 4 would be allocated an unconnected (dummy) virtualised NIC.

For convenience and easier adaptation of configurations and lab diagrams to Containerlab topologies, vrnetlab-based nodes also support interface aliasing. Interface aliasing allows for the use of the same interface naming conventions in containerlab topologies as in the NOS, as long as interface aliasing is implemented for the NOS' kind. Note that not all NOS' implementations have support for interface aliases at the moment. For information about the supported interface naming conventions for each NOS, check out their specific [Kinds](../manual/kinds/index.md) page.

### Boot order

A simultaneous boot of many qemu nodes may stress the underlying system, which sometimes renders in a boot loop or system halt. If the container host doesn't have enough capacity to bear the simultaneous boot of many qemu nodes, it is still possible to successfully run them by scheduling their boot time.

Starting with v0.51.0 users may define a "staged" boot process by defining the [`stages`](nodes.md#stages) and `wait-for` dependencies between the VM-based nodes.

Consider the following example where the first SR OS nodes will boot immediately, whereas the second node will wait till the first node is reached the `healthy` stage:

```yaml
name: boot-order
topology:
  nodes:
    sr1:
      kind: nokia_sros
      image: nokia_sros:latest
    sr2:
      kind: nokia_sros
      image: nokia_sros:latest
      stages:
        create:
          wait-for:
            - node: sr1
              stage: healthy
```

### Boot delay

A predecessor of the Boot Order is the boot delay that can be set with `BOOT_DELAY` environment variable that the supported VM-based nodes will respect.

Consider the following example where the first SR OS nodes will boot immediately, whereas the second node will sleep for 30 seconds and then start the boot process:

```yaml
name: boot-delay
topology:
  nodes:
    sr1:
      kind: nokia_sros
      image: nokia_sros:21.2.R1
      license: license-sros21.txt
    sr2:
      kind: nokia_sros
      image: nokia_sros:21.2.R1
      license: license-sros21.txt
      env:
        # boot delay in seconds
        BOOT_DELAY: 30
```

This method is not as flexible as the Boot Order, since you rely on the fixed delay, and it doesn't allow for the dynamic boot order based on the node health.

### Memory optimization

Typically a lab consists of a few types of VMs which are spawned and interconnected with each other. Consider a lab consisting of 5 interconnected routers; one router uses VM image X, and four routers use VM image Y.

Effectively we run just two types of VMs in that lab, and thus we can implement a memory deduplication technique that drastically reduces the memory footprint of a lab. In Linux, this can be achieved with technologies like KSM (via `ksmtuned`). Install KSM package on your distribution and enable it to save memory.

Find some examples below (or contribute a new one)

/// tab | Debian/Ubuntu

```bash
sudo apt-get update -y
sudo apt-get install -y ksmtuned

sudo systemctl status ksm.service
sudo systemctl restart ksm.service
sudo echo 1 > /sys/kernel/mm/ksm/run

grep . /sys/kernel/mm/ksm/*
```

If you want KSM always active you could change `#KSM_THRES_COEF=20` in `/etc/ksmtuned.conf` to `KSM_THRES_COEF=99`. That way KSM will kick in as soon as free RAM drops below 99% instead of below the default 20% of free RAM.
///

[^1]: to install a certain version of containerlab, use the [instructions](../install.md) from installation doc.
[^2]: to have a guaranteed compatibility checkout to the mentioned tag and build the images.
[^3]: see [this example lab](../lab-examples/vr-sros.md) with a license path provided in the topology definition file
[^4]: pros and cons of different datapaths were examined [here](https://netdevops.me/2021/transparently-redirecting-packetsframes-between-interfaces/)
