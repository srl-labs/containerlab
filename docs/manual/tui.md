# Containerlab TUI

Containerlab comes with a full-screen terminal UI, the TUI, to watch and operate labs without leaving the terminal. It lists the labs of the host with their nodes, interfaces and links, shows the traffic and the load live, and runs the usual operations from the keyboard: deploy and destroy a lab, open a shell on a node, follow its logs, impair a link or capture packets on it.

```bash
containerlab tui
```

A bare `containerlab` in a terminal opens the UI as well.

<figure markdown>
![The list of labs in the Containerlab TUI](../images/tui/labs.webp){ width="2024" height="1330" }
<figcaption>The list of labs: the deployed labs first, then the topology files that are not deployed.</figcaption>
</figure>

/// admonition | Try it without a lab
    type: tip
`containerlab tui --demo` shows simulated labs with made-up traffic. It needs neither a container runtime nor root privileges. The screenshots on this page show these demo labs.
///

This page is a tour of the UI. All keys and flags are listed in the [`tui` command reference](../cmd/tui.md).

## Finding your way

The first line holds the views: labs, nodes, interfaces, links, the topology map and jobs. The second line tells where you are, and the last lines list the keys that apply to the current selection.

Five keys are enough to get anywhere:

| Key | Action |
| --- | --- |
| `↑` `↓` | move to a lab, a node, an interface |
| `enter` | open it: a lab opens its nodes, a node its interfaces |
| `esc` | go back |
| `a` | list everything that can be done with the selection, and do it |
| `/` | find something by typing a part of its name |

Everything else is a shortcut. `1` to `6` switch between the views and `?` lists all keys. The mouse works too: click a row to select it, double-click to open it, right-click for the menu of its actions.

<figure markdown>
![The nodes of a lab in the Containerlab TUI](../images/tui/nodes.webp){ width="2024" height="1330" loading=lazy }
<figcaption>The nodes of a lab. The pane below the list shows the details, the load and the traffic of the selected node.</figcaption>
</figure>

## Operating labs

The list of labs shows the deployed labs first. The topology files that are not deployed follow: the ones in the current directory and in `~/.clab`, and in the directories given with [`--labs-dir`](../cmd/tui.md#labs-dir).

`D` deploys the selected lab, `X` destroys it, `R` redeploys it and `W` saves the configuration of its nodes. Keys that change something are upper case and ask for confirmation, showing the `containerlab` command that is about to run. The command runs as a job: its output is streamed into the UI, and the jobs view (`6`) leads back to it.

<figure markdown>
![A deploy job in the Containerlab TUI](../images/tui/deploy.webp){ width="2024" height="1330" loading=lazy }
<figcaption markdown>Deploying a lab: the output of `containerlab deploy` is streamed into the UI.</figcaption>
</figure>

## Working with nodes

`enter` on a lab opens its nodes. With a node selected:

* `s` opens a shell with the default of the node's kind, `S` an SSH session. The UI steps aside while the session runs and comes back when it ends.
* `l` follows the logs of the node, and `/` finds text in them.
* `x` runs a command in the node. Mark several nodes with `space` to run it in all of them.
* `U`, `O` and `R` start, stop and restart the node, `W` saves its configuration.
* `y` copies a value such as the name or an address of the node.

`a` lists all of this in a menu, which also tells why an action is unavailable.

<figure markdown>
![The menu of node actions in the Containerlab TUI](../images/tui/actions.webp){ width="2024" height="1330" loading=lazy }
<figcaption markdown>`a` lists what can be done with the selection, with the key of every action in front of it.</figcaption>
</figure>

## Traffic and link impairments

The interfaces view (`3`) and the links view (`4`) show the state and the traffic rate of every interface and link. `n` on an interface or a link sets [link impairments](impairments.md): delay, jitter, loss, rate and corruption. `N` removes them.

<figure markdown>
![The impairments dialog of the Containerlab TUI](../images/tui/impairments.webp){ width="2024" height="1330" loading=lazy }
<figcaption>Setting impairments on an interface. The dialog shows the command it is about to run.</figcaption>
</figure>

## Packet capture

`C` on an interface or a link starts a [packet capture](wireshark.md). The packets go to Wireshark, to a pcapng file, or to the live view, which decodes them in the UI, one line each, as they cross the link. In the live view `enter` shows the protocol headers and the bytes of a packet, and `/` filters the list, ie. by `bgp` or an address.

<figure markdown>
![The live view of a packet capture in the Containerlab TUI](../images/tui/capture.webp){ width="2024" height="1330" loading=lazy }
<figcaption>The live view of a capture on both ends of a link.</figcaption>
</figure>

The choices of where the packets go, including Wireshark on your own computer when the UI runs on a remote host, are described in the [command reference](../cmd/tui.md#packet-capture).

## Topology map

The map view (`5`, or `t` on a lab or a node) draws the topology of a lab: nodes colored by their state, links by theirs, with the traffic rate written next to them. The arrows move the focus from node to node, and the actions of nodes and links work from the map as well.

<figure markdown>
![The topology map of the Containerlab TUI](../images/tui/map.webp){ width="2024" height="1330" loading=lazy }
<figcaption>The topology map. A link that is down is drawn dashed.</figcaption>
</figure>

Where the UI draws pixels, the nodes of the map can be moved with the mouse or with `g`. The positions are saved in the `<topology file>.annotations.json` file that the [Containerlab GUI](gui.md) keeps its drawing in, so a lab arranged in one looks the same in the other. See [Topology map](../cmd/tui.md#topology-map) for the keys, the layouts and the way large labs are drawn.

## Graphics and the plain look

In a terminal that speaks the [kitty graphics protocol](https://sw.kovidgoyal.net/kitty/graphics-protocol/), such as kitty or Ghostty, the UI draws its surfaces as pixels, as the screenshots above show. In other terminals, and inside tmux, it keeps the plain look, which is drawn with the characters of the terminal. Every key does the same in both.

<figure markdown>
![The topology map of the Containerlab TUI in the plain look](../images/tui/map-plain.webp){ width="2024" height="1330" loading=lazy }
<figcaption>The same topology map in the plain look.</figcaption>
</figure>

`--graphics off` keeps the plain look in any terminal. The terminal of VS Code shows the pixels once a setting is changed; see [Graphics](../cmd/tui.md#graphics).

## Good to know

* **Root privileges.** Everything that changes a lab is done by running the corresponding `containerlab` command, which obtains its privileges the way it does when you run it yourself. Without them the UI still starts and can be used to watch labs, read logs, run commands in nodes and open sessions. See [Privileges](../cmd/tui.md#privileges).
* **Read-only.** `--read-only` disables every operation that changes a lab.
* **Kubernetes.** `containerlab -r c9s tui` shows the labs that run in a Kubernetes cluster with the [c9s runtime](clabernetes/runtime.md). See [Labs in a Kubernetes cluster](../cmd/tui.md#labs-in-a-kubernetes-cluster).
* **Remote hosts.** The UI works through SSH. Copying uses the clipboard of your terminal, provided the terminal supports it.
