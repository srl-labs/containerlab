# graph command

## Description

The `graph` command generates a graphical representations of a topology.

The following graphing options are available:

1. an interactive HTML page served by the `containerlab` web server, drawn by the built-in topology viewer or by a user-provided HTML template and static files.
2. Drawio (diagrams.net) diagram
3. Mermaid.js graph description file that can be rendered in Markdown
4. a [graph description file in dot format](https://en.wikipedia.org/wiki/DOT_(graph_description_language)) that can be rendered using [Graphviz](https://graphviz.org/) or viewed [online](https://dreampuf.github.io/GraphvizOnline/).[^1]

--8<-- "docs/cmd/deploy.md:env-vars-flags"

/// note | Lab runtimes
With a lab runtime such as `--runtime c9s`, `graph` renders from the topology file alone: `--mermaid`, `--dot`, `--drawio` and the HTML server with `--offline` work, and need no cluster access. The default HTML mode, which reads the running containers, and `--node-filter` are rejected. `--drawio` still runs the clab-io-draw container on the local host.
///

### HTML

The HTML-based graph representation is the default graphing option. The topology is drawn by the [containerlab topology viewer](https://github.com/srl-labs/containerlab-app/tree/main/packages/clab-viewer)[^2] and served by the embedded web server:

```
containerlab graph -t <path/to/topo.clab.yml>
```

![Deployed lab in the containerlab topology viewer, with a link that is down and the card of a stopped node](../images/cmd/graph.png)

The page shows the topology and its definition. You can pan and zoom the canvas, switch between the topology, the YAML and a split view, select a node to see its kind and image and to highlight its lines in the YAML, and copy or download the topology definition. Rest the pointer on a node or a link to get a card with its details. The page follows the light or dark color scheme of your system.

When the lab is deployed, the page also shows [its state](#online-vs-offline-graphing).

The viewer draws the topology definition as containerlab renders it, so [templated topologies](../manual/topo-def-file.md#generated-topologies) and environment variables are expanded.

#### Layout

The viewer uses the same layout as the [Containerlab GUI](../manual/gui/index.md). When you arrange a topology there, the positions, icons, groups and text notes are saved in a `<topology file>.annotations.json` file next to the topology file, and `graph` draws the topology exactly as you arranged it.

Without an annotations file the viewer arranges the nodes in layers, following the links of the topology.

You can drag the nodes on the page to arrange them differently; a node that is dropped snaps to a grid. The page does not save the positions: when it is loaded again, the nodes are back where they were. To keep an arrangement, make it in the Containerlab GUI.

### Drawio

When `graph` command is called with the `--drawio` flag, containerlab will leverage the [`clab-io-draw`](https://github.com/srl-labs/clab-io-draw) project to generate the drawio file that represents the topology in a graphical form and can be imported into [draw.io](https://draw.io).

You can pass additional arguments to the `clab-io-draw` tool using the `--drawio-args=` flag. For example:

```
containerlab graph --drawio --drawio-args="--theme nokia_dark --layout horizontal" -t topo.yaml
```

### Mermaid

When `graph` is called with the `--mermaid` flag containerlab generates a graph description file in [Mermaid graph format](https://mermaid.js.org/syntax/flowchart.html). Several [Markdown renders](https://mermaid.js.org/ecosystem/integrations-community.html) such as Github, Gitlab, and Notion support rendering embeded mermaid graphs in code blocks. If the results of the render are not satisfying the result can be imported into [draw.io](https://draw.io) and further edited.

### Graphviz

When `graph` command is called with the `--dot` flag, containerlab will generate a [graph description file in dot format](https://en.wikipedia.org/wiki/DOT_(graph_description_language)).

The dot file can be used to view the graphical representation of the topology either by rendering the dot file into a PNG file or using [online dot viewer](https://dreampuf.github.io/GraphvizOnline/).

## Online vs offline graphing

The built-in topology viewer draws the topology definition. If the lab is deployed, containerlab inspects the containers which are part of the lab and the viewer shows their state on top of it:

* a node that is stopped or paused is dimmed and gets a badge, a node that is starting pulses and an unhealthy one gets an orange outline;
* a link is green when the interfaces on both of its ends are up, and red when one of them is not;
* the footer counts the running nodes, and the node inspector shows the state and the management addresses of the selected node;
* the card of a node shows its state and its management addresses, and the card of a link the state of the interfaces on its ends.

The page reads the state anew every few seconds, so it follows a lab that is deployed, changed or destroyed while the page is open. As long as no containers are found matching the lab name, every node gets a grey badge and the footer says that the lab is not deployed.

The state of the links is read from the network namespaces of the nodes, which takes root privileges. For the built-in topology viewer `graph` obtains them the way the other commands do, see [sudo-less operation](../install.md#sudo-less-operation), and its web server then runs as root. When it cannot obtain them, the page shows the state of the nodes without the state of the links.

With a custom [template](#template) `graph` does not ask for root privileges, so that the template and the files of the [static directory](#static-dir) are read as the user who runs the command.

With the `--offline` flag containerlab does not look for the containers of the lab, and the page shows the topology definition only.

Custom [templates](#template) also get the nodes and links as data. If the lab is deployed when `graph` starts, that data has additional details of the running containers (like IP addresses), unless the `--offline` flag is set.

With `--offline` and a topology file, `graph` does not use the container runtime and does not need root privileges.

## Usage

`containerlab [global-flags] graph [local-flags]`

## Flags

### topology

With the global `--topo | -t` flag a user sets the path to the topology definition file that will be used to spin up a lab.

When the topology path refers to a directory, containerlab will look for a file with `.clab.yml` extension in that directory and use it as a topology definition file.

When the topology file flag is omitted, containerlab will try to find the matching file name by looking at the current working directory.

If more than one file is found for directory-based path or when the flag is omitted entirely, containerlab will fail with an error.

### srv

The `--srv` flag allows a user to customize the HTTP address and port for the web server. Default value is `:50080`.

The default address listens on all interfaces of the host, and the web server has no authentication: everyone who can reach the port can read the topology definition and the state of the lab. To serve the page to the local host only, use `--srv 127.0.0.1:50080`.

The server has the following paths:

| Path       | Content                                                                                                        |
| ---------- | -------------------------------------------------------------------------------------------------------------- |
| `/`        | the graph, generated based on either a default template or on the template supplied using `--template`         |
| `/static/` | static files of the built-in topology viewer, or the files of the directory set with `--static-dir`            |
| `/state`   | state of the deployed lab as JSON; `null` when no containers of the lab are found or with the `--offline` flag |

The state lists the nodes of the lab with their container state, their management addresses and, when `graph` runs as root, the state of the interfaces their links end on.

### template

The `--template` flag allows to customize the HTML-based graph by supplying a user-defined [Go HTML template](https://pkg.go.dev/html/template) that will be rendered and exposed on the address specified by the `--srv`.

The template is rendered with the following fields:

| Field          | Content                                                                                                 |
| -------------- | ------------------------------------------------------------------------------------------------------- |
| `.Name`        | lab name                                                                                                |
| `.Data`        | nodes and links as a JSON object, see [online vs offline graphing](#online-vs-offline-graphing)         |
| `.Topology`    | topology definition as containerlab renders it                                                          |
| `.Annotations` | content of the `<topology file>.annotations.json` file, empty when there is none                        |
| `.Filename`    | file name of the topology definition                                                                    |
| `.StateURL`    | URL the state of the deployed lab is served under, empty when the `--offline` flag is set               |

Without the `--static-dir` flag, the files of the built-in topology viewer stay available to a custom template under `/static/viewer/`.

### static-dir

The `--static-dir` flag enables the embedded HTML web-server to serve static files from the specified directory. Must be used together with the `--template` flag.

With this flag, it is possible to link to local files (JS, CSS, fonts, etc.) from the custom HTML template.

### drawio

With `--drawio` flag set, containerlab will generate the drawio file for the topology file found in the current working directory.

### drawio-version

To change the version of the clab-io-draw container used to generate the drawio file, use the `--drawio-version` flag. The default value is `latest`.

### dot

With `--dot` flag provided containerlab will generate the `dot` file instead of serving the topology with embedded HTTP server.

### mermaid

With `--mermaid` flag provided containerlab will generate the `mermaid` file instead of serving the topology with embedded HTTP server.

### mermaid-direction

With `--mermaid-direction` flag provided with `--mermaid` flag, containerlab adjusts [direction](https://mermaid.js.org/syntax/flowchart.html#direction) of the generated graph. Accepted values are TB, TD, BT, RL, and LR.

### node-filter

The local `--node-filter` flag allows users to specify a subset of topology nodes targeted by `graph` command. The value of this flag is a comma-separated list of node names as they appear in the topology.

When a subset of nodes is specified, containerlab will only graph selected nodes and their links.

The built-in topology viewer draws the whole topology definition and shows the state of the whole lab, the node filter does not apply to it.

## Examples

### Render graph of topology on HTML server

This will render the topology with the built-in topology viewer. Default options will be used (HTML server running on port `50080`).

```bash
containerlab graph -t /path/to/topo1.clab.yml
```

### Render graph on specified http server port

```bash
containerlab graph --topo /path/to/topo1.clab.yml --srv ":3002"
```

### Render graph using a custom html template

```bash
containerlab graph --topo /path/to/topo1.clab.yml --template my_template.html
```

### Render graph using a custom template that links to local files

The HTML server will use a custom template that links to local files located at /path/to/static_files directory

```bash
containerlab graph --topo /path/to/topo1.clab.yml --template my_template.html --static-dir /path/to/static_files
```

### Generate a drawio file

Execute the following command in the directory where a `*.clab.yml` file is located:

```bash
containerlab graph --drawio
```

[^1]: This method is prone to errors when node names contain dashes and special symbols. Use with caution, and prefer the HTML server alternative.
[^2]: The viewer is the `@containerlab/clab-viewer` package, its files are embedded in the `containerlab` binary. The page works without internet access.
