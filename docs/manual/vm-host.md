# Hosts for VM-based kinds

Many kinds in containerlab run the network OS as a virtual machine inside a container. The container starts like any other, but the VM in it needs [KVM](https://www.linux-kvm.org/page/Main_Page) from the machine containerlab runs on. This page covers what that machine must offer, how to check it in a minute, and how to get a cloud VM that has it.

It applies to the kinds built with [vrnetlab](vrnetlab.md) and to other kinds that start QEMU in the container, such as [MikroTik CHR](kinds/mikrotik_chr.md). Kinds that are plain containers, such as [Nokia SR Linux](kinds/srl.md), run without any of this.

## What the host needs

* A CPU with hardware virtualization: Intel VT-x (the `vmx` flag) or AMD-V (the `svm` flag).
* The KVM device, `/dev/kvm`.

A bare metal server has both once virtualization is enabled in its firmware. When the host is itself a VM, the layer below has to pass the CPU feature through. This is called **nested virtualization**. It is set outside the VM, so nothing you install inside the VM can add it.

## Check the host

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

[MikroTik CHR](kinds/mikrotik_chr.md) does deploy on such a host, but in software emulation. A CHR node that comes up is therefore not proof that the host has KVM. Use the check above.

## Cloud VMs

Cloud providers offer nested virtualization on some machine types only, and it is usually off until you ask for it. The walkthrough below goes from no VM to a running lab with one VM-based node.

/// tab | Google Cloud

Last run on 16 December 2026 with containerlab 0.83.0 on Ubuntu 24.04. You need a project with billing enabled and the [`gcloud` CLI](https://cloud.google.com/sdk/docs/install), signed in with `gcloud auth login`.

The steps below are the manual commands. To run the same steps as one command, with Terraform for the VM and Ansible for the host, use [netpilot-labs/containerlab-cloud](https://github.com/netpilot-labs/containerlab-cloud).

**1. Pick a machine type**

| `/dev/kvm` present | `/dev/kvm` missing |
| ------------------ | ------------------ |
| N1, N2, N4, N4D, C2, C3, C4 | E2, N2D, T2D, T2A, C3D, C4A, C4D |

Each series was started once with nested virtualization requested. Compute Engine accepted the request on all of them, so a VM that starts without an error is not proof: run the check in step 3. Google keeps the current list in its [nested virtualization restrictions](https://cloud.google.com/compute/docs/instances/nested-virtualization/overview#restrictions).

**2. Create the VM**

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

**3. Connect and check for KVM**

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

**4. Install containerlab**

The [quick setup script](../install.md#quick-setup) installs Docker and containerlab. It also adds your user to the `docker` and `clab_admins` groups, so you can skip the `usermod` command it prints. Log out and back in for the groups to apply.

```bash
curl -sL https://containerlab.dev/setup | sudo -E bash -s "all"
exit
```

```bash
gcloud compute ssh clab-host
```

**5. Deploy a lab with a VM-based node**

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

**6. Verify**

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

**7. Stop or delete the VM**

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
