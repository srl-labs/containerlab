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

The page shows the topology and its definition. You can pan and zoom the canvas, switch between the topology, the YAML and a split view, select a node to see its kind and image and to highlight its lines in the YAML, and copy or download the topology definition. The page follows the light or dark color scheme of your system.

The viewer draws the topology definition as containerlab renders it, so [templated topologies](../manual/topo-def-file.md#generated-topologies) and environment variables are expanded.

#### Layout

The viewer uses the same layout as the [Containerlab GUI](../manual/gui/index.md). When you arrange a topology there, the positions, icons, groups and text notes are saved in a `<topology file>.annotations.json` file next to the topology file, and `graph` draws the topology exactly as you arranged it.

Without an annotations file the viewer places the nodes automatically.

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

The built-in topology viewer draws the topology definition and does not show the state of a running lab, so its page looks the same with and without the `--offline` flag.

Custom [templates](#template) also get the nodes and links as data. If the lab is running containerlab builds that data by inspecting the running containers which are part of the lab. This method provides additional details (like IP addresses). It is possible to opt out of this behavior by using the `--offline` flag.

If `--offline` flag was not provided and no containers were found matching the lab name, containerlab will use the topo file only (as if offline mode was set).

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

A single path `/` is served, where the graph is generated based on either a default template or on the template supplied using `--template`.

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

The built-in topology viewer draws the whole topology definition, the node filter does not apply to it.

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
