---
tags:
  - GUI
---

# Containerlab GUI

Containerlab labs can be built and operated from a GUI as well as from the CLI. Draw a topology on a canvas, deploy it, and open a shell, the logs or a packet capture on any node. The GUI works on the same `*.clab.yml` files as the CLI, so a lab can be used from both.

The GUI is developed in the [containerlab-app](https://github.com/srl-labs/containerlab-app) repository and is documented at **[containerlab.app](https://containerlab.app/)**.

<figure markdown>
![The SR Linux streaming telemetry lab running in the Containerlab GUI](../images/gui/home-gui-light.webp){ .only-light width="2400" height="1260" data-gallery="gui-light" }![The SR Linux streaming telemetry lab running in the Containerlab GUI](../images/gui/home-gui-dark.webp){ .only-dark width="2400" height="1260" data-gallery="gui-dark" }
<figcaption markdown>The [SR Linux streaming telemetry lab](https://github.com/srl-labs/srl-telemetry-lab) running in the GUI.</figcaption>
</figure>

## Choose an app

The topology editor, the lab explorer and the lab tools are the same in every app. What differs is where your files live and which machine runs the labs.

| App | What it is | Get started |
| --- | ---------- | ----------- |
| VS Code extension | Runs containerlab on the machine where VS Code runs: a Linux box, WSL, or a server over Remote SSH. | [Install the extension](https://containerlab.app/install/vscode/) |
| Desktop app | A standalone window for Linux, macOS and Windows. On Linux it runs labs on the computer itself. | [Install the desktop app](https://containerlab.app/install/desktop/) |
| Web app | One container that serves the GUI to every browser on your network. | [Run the web app](https://containerlab.app/install/web/) |
| Browser sandbox | Draw and edit topologies with nothing installed. It cannot deploy labs. | [Open the sandbox](https://containerlab.app/sandbox/) |

The apps can also work with the labs of another machine: a lab host that runs the [API server](api-server.md). See [Set up a lab host](https://containerlab.app/install/lab-host/).

## Documentation

* **Get started**: [choose an app](https://containerlab.app/getting-started/), [deploy a first lab](https://containerlab.app/getting-started/first-lab/) and see [how it works](https://containerlab.app/getting-started/how-it-works/).
* **Build**: [tour the workspace](https://containerlab.app/guides/workspace/), [build a topology](https://containerlab.app/guides/topologies/), use [node templates](https://containerlab.app/guides/templates/) and change the [layout and style](https://containerlab.app/guides/appearance/).
* **Run**: [run a lab](https://containerlab.app/guides/labs/), then [get into a node, capture packets and impair links](https://containerlab.app/guides/troubleshooting/).
* **Share**: [export](https://containerlab.app/guides/export/) a topology and work on [shared labs](https://containerlab.app/guides/shared-labs/).
* **Reference**: [keyboard shortcuts](https://containerlab.app/guides/shortcuts/), [VS Code settings](https://containerlab.app/reference/vscode-settings/) and [web and desktop settings](https://containerlab.app/reference/app-settings/).

## Topology files and annotations

The topology YAML stays the lab definition. What you arrange on the canvas, such as node positions, icons, groups and text notes, is saved in a `<topology file>.annotations.json` file next to the topology file. The [`graph`](../cmd/graph.md#layout) command draws a topology with the same layout.

/// admonition | Support
If you have any questions about the GUI, please join us in the [Containerlab Discord](https://discord.gg/vAyddtaEV9).
///
