"""
Mkdocs-macros module
"""

import json
from html import escape
from pathlib import Path

import yaml
from pygments import highlight
from pygments.formatters import HtmlFormatter
from pygments.lexers import YamlLexer

# the repository, which the paths given to the clab_topology macro are relative to
REPO_DIR = Path(__file__).resolve().parent.parent


def define_env(env):
    """
    Macroses used in SR Linux documentation
    """

    @env.macro
    def diagram(url, page, title, zoom=2):
        """
        Diagram macro
        """

        # to allow shorthand syntax for drawio URLs, like:
        # srl-labs/srlinux-getting-started/main/diagrams/topology.drawio
        # we will append the missing prefix to it if it doesn't start with http already
        if not url.startswith("http"):
            url = "https://raw.githubusercontent.com/" + url

        diagram_tmpl = f"""
<figure>
    <div class='mxgraph'
            style='max-width:100%;border:1px solid transparent;margin:0 auto; display:block; box-shadow: 0 20px 25px -5px rgb(0 0 0 / 0.1), 0 8px 10px -6px rgb(0 0 0 / 0.1); border-radius: 0.25rem;'
            data-mxgraph='{{"page":{page},"zoom":{zoom},"highlight":"#0000ff","nav":true,"resize":true,"edit":"_blank","url":"{url}"}}'>
    </div>
    {f"<figcaption>{title}</figcaption>" if title else ""}
</figure>
"""

        return diagram_tmpl

    @env.macro
    def video(url):
        """
        HTML5 video macro
        """

        video_tmpl = f"""
<video style="overflow: hidden; box-shadow: 0 20px 25px -5px rgb(0 0 0 / 0.1), 0 8px 10px -6px rgb(0 0 0 / 0.1); border-radius: 0.25rem;" width="100%" controls playsinline>
    <source src="{url}" type="video/mp4">
</video>
"""

        return video_tmpl

    @env.macro
    def youtube(url):
        """
        Youtube video macro
        """

        video_tmpl = f"""
<div class="iframe-container" >
<iframe style="box-shadow: 0 20px 25px -5px rgb(0 0 0 / 0.1), 0 8px 10px -6px rgb(0 0 0 / 0.1); border-radius: 0.25rem;" src="{url}" frameborder="0" allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture; web-share" allowfullscreen></iframe>
</div>
"""

        return video_tmpl

    @env.macro
    def clab_topology(file, annotations="", title="", view="topology", height=None, leading_comment=True, **options):
        """
        Topology macro: draws a topology file with the containerlab topology viewer, the
        `<clab-topology>` component of the @containerlab/clab-viewer package that
        mkdocs.yml loads. The markup is the one the docs of containerlab.app generate.

        `file` and `annotations` are paths in the repository. The annotations file is
        the `<topology file>.annotations.json` the Containerlab GUI saves a layout in;
        without it the viewer arranges the nodes itself. `height` is the height of the
        diagram in pixels; without it the `--clab-height` CSS property sets the height,
        460 pixels by default. Further options of the component are given with
        underscores, ie. `link_labels="hide"`, see https://containerlab.app/viewer/reference/

        A diagram comes without the title bar and the footer of the component, and the
        mouse wheel scrolls the page and not the diagram, unless `heading`, `footer` or
        `zoom` are given as True.

        `view="split"` shows the diagram next to the YAML. `leading_comment=False`
        leaves out the comment lines the file starts with, ie. the link to its page of
        the docs: that line is longer than the YAML pane of a split view is wide.
        """

        options = {"heading": False, "footer": False, "zoom": False, **options}

        source = (REPO_DIR / file).read_text(encoding="utf-8")

        if not leading_comment:
            lines = source.split("\n")
            while lines and (not lines[0].strip() or lines[0].lstrip().startswith("#")):
                del lines[0]
            source = "\n".join(lines)

        topology = yaml.safe_load(source)
        if not isinstance(topology, dict) or not isinstance(topology.get("topology"), dict):
            raise ValueError(f"{file} is not a containerlab topology")

        attrs = {
            "title": title or str(topology.get("name", "Network topology")),
            "view": view,
            "filename": Path(file).name,
        }

        if height:
            attrs["height"] = str(height)

        for name, value in sorted(options.items()):
            if isinstance(value, bool):
                value = "true" if value else "false"

            attrs[name.replace("_", "-")] = str(value)

        if annotations:
            layout = json.loads((REPO_DIR / annotations).read_text(encoding="utf-8"))
            attrs["annotations"] = json.dumps(layout, separators=(",", ":"))

        # Every line is highlighted on its own, so that selecting a node can reveal its
        # lines in the YAML. Line breaks are written as character references: the markup
        # stays on one line and passes through Markdown as it is.
        lexer, formatter = YamlLexer(), HtmlFormatter(nowrap=True)
        newline = "&#10;"
        code = newline.join(
            f'<span class="clab-code-line" data-line="{i}">'
            f'{highlight(line, lexer, formatter).rstrip(chr(10)) or " "}</span>'
            for i, line in enumerate(source.rstrip("\n").split("\n"), 1)
        )
        attributes = " ".join(f'{k}="{escape(v, quote=True)}"' for k, v in attrs.items())

        return (
            f'<div class="clab-example"><clab-topology class="no-copy" data-clab-generated {attributes}>'
            f'<pre data-clab-source hidden>{escape(source).replace(chr(10), newline)}</pre>'
            f'<pre class="clab-source"><code>{code}</code></pre>'
            "<span data-clab-end hidden></span>"
            "</clab-topology></div>"
        )
