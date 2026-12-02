/** Framework-independent documentation component. Each iframe isolates clab-ui's stores. */
const viewerUrl = new URL("viewer.html", import.meta.url);
const instances = new Set();
let sequence = 0;

const icons = {
  topology: '<path d="M8 5h8M6 7v10m12-10v10M8 19h8"/><rect x="3" y="2" width="6" height="6" rx="2"/><rect x="15" y="2" width="6" height="6" rx="2"/><rect x="3" y="16" width="6" height="6" rx="2"/><rect x="15" y="16" width="6" height="6" rx="2"/>',
  yaml: '<path d="m8 7-5 5 5 5m8-10 5 5-5 5m-3-13-2 16"/>',
  split: '<rect x="3" y="4" width="18" height="16" rx="3"/><path d="M12 4v16"/>',
  copy: '<rect x="8" y="8" width="12" height="13" rx="2"/><path d="M16 8V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h3"/>',
  download: '<path d="M12 3v12m-5-5 5 5 5-5M4 16v4h16v-4"/>',
  expand: '<path d="M8 3H3v5m13-5h5v5M3 16v5h5m13-5v5h-5"/>',
  fit: '<path d="M8 3H3v5m13-5h5v5M3 16v5h5m13-5v5h-5"/><rect x="8" y="8" width="8" height="8" rx="1"/>',
};
const icon = (name) => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icons[name]}</svg>`;
const button = (action, label) => `<button class="clab-icon-button" type="button" data-action="${action}" aria-label="${label}" title="${label}">${icon(action)}</button>`;
const systemTheme = matchMedia("(prefers-color-scheme: dark)");
const theme = (element) => {
  const explicit = element.getAttribute("theme");
  if (explicit === "light" || explicit === "dark") return explicit;
  const scheme = document.body?.dataset.mdColorScheme;
  return scheme ? (scheme === "slate" ? "dark" : "light") : (systemTheme.matches ? "dark" : "light");
};
const booleanOption = (element, name, fallback) => element.hasAttribute(name) ? element.getAttribute(name) !== "false" : fallback;
/** A state source that takes longer than this to answer counts as one that does not answer. */
const RUNTIME_TIMEOUT = 10000;

export class ClabTopology extends HTMLElement {
  connectedCallback() {
    if (this.abort) return;
    // An async head script can upgrade a generated element before the HTML parser has
    // finished its children. Wait for the source/end marker before replacing the markup.
    if (this.hasAttribute("data-clab-generated") && !this.built && !this.querySelector("[data-clab-end]")) {
      this.sourceObserver ??= new MutationObserver(() => {
        if (this.querySelector("[data-clab-end]")) {
          this.sourceObserver.disconnect();
          this.connectedCallback();
        }
      });
      this.sourceObserver.observe(this, { childList: true });
      return;
    }
    this.abort = new AbortController();
    instances.add(this);
    if (!this.built) this.build();
    const { signal } = this.abort;
    this.addEventListener("click", (event) => this.onClick(event), { signal });
    this.addEventListener("keydown", (event) => this.onKeydown(event), { signal });
    this.querySelector("select").addEventListener("change", (event) => {
      this.send({ type: "clab-viewer:focus", id: event.target.value });
    }, { signal });
    this.observer = new IntersectionObserver((entries) => {
      if (entries.some((entry) => entry.isIntersecting)) {
        this.nearViewport = true;
        this.ensureViewer();
        this.observer.disconnect();
      }
    }, { rootMargin: "240px" });
    this.observer.observe(this);
    if (this.getAttribute("loading") === "eager") {
      this.nearViewport = true;
      this.ensureViewer();
      this.observer.disconnect();
    }
  }

  disconnectedCallback() {
    this.abort?.abort();
    this.abort = null;
    this.observer?.disconnect();
    this.sourceObserver?.disconnect();
    clearTimeout(this.loadTimeout);
    clearTimeout(this.copyTimeout);
    clearTimeout(this.runtimeTimeout);
    this.following = false;
    instances.delete(this);
    // Instant navigation may restore the element. Start a fresh handshake on reconnect.
    this.frame?.remove();
    this.frame = null;
    this.ready = false;
    delete this.dataset.loaded;
  }

  build() {
    this.built = true;
    this.borderless = booleanOption(this, "borderless", false);
    this.dataset.theme = theme(this);
    this.dataset.borderless = String(this.borderless);
    this.classList.add("no-copy");
    const id = `clab-${++sequence}`;
    const source = this.querySelector("[data-clab-source]");
    const pre = this.querySelector(".clab-source") ?? this.querySelector("pre");
    this.yaml = source?.textContent ?? pre?.textContent ?? "";
    this.nodes = [];
    this.applyHeight();
    // All dynamic author content is assigned through textContent, never innerHTML.
    this.innerHTML = `
      <div class="clab-component-heading"><span class="clab-component-mark">${icon("topology")}</span><strong></strong></div>
      <div class="clab-toolbar">
        <div class="clab-tabs" role="tablist" aria-label="Topology presentation">
          ${["topology", "yaml", "split"].map((view) => `<button type="button" role="tab" id="${id}-${view}" aria-controls="${id}-panel" data-view="${view}">${icon(view)}<span>${view === "yaml" ? "YAML" : view === "split" ? "Split" : "Topology"}</span></button>`).join("")}
        </div>
        <div class="clab-actions">${button("fit", "Fit topology")}${button("copy", "Copy YAML")}${button("download", "Download YAML")}${button("expand", "Expand example")}</div>
      </div>
      <div class="clab-panels" id="${id}-panel" role="tabpanel" tabindex="0">
        <div class="clab-graph"><div class="clab-loading" role="status"><span class="clab-loader"></span><span data-clab-status>Preparing your topology…</span></div></div>
        <div class="clab-code"><div class="clab-file-label">${icon("yaml")}<span></span></div></div>
      </div>
      <div class="clab-inspector"><label><span class="clab-sr-only">Inspect a node</span><select aria-label="Inspect a node"><option value="">Inspect a node…</option></select></label><span class="clab-node-detail">Select a node to explore its configuration.</span><button type="button" data-action="source" hidden>Show in YAML ↗</button></div>
      <div class="clab-component-footer"><span class="clab-counts">YAML → topology</span><span class="clab-hint">Drag to pan · Scroll to zoom</span><span class="clab-feedback" role="status" aria-live="polite"></span></div>`;
    this.querySelector(".clab-component-heading strong").textContent = this.getAttribute("title") || "Network topology";
    this.querySelector(".clab-file-label span").textContent = this.getAttribute("filename") || "topology.clab.yml";
    this.pre = pre ?? document.createElement("pre");
    if (!pre) this.pre.textContent = this.yaml;
    if (!this.pre.querySelector("[data-line]")) {
      const code = document.createElement("code");
      this.yaml.replace(/\n$/, "").split("\n").forEach((text, index) => {
        if (index > 0) code.append("\n");
        const line = document.createElement("span");
        line.className = "clab-code-line";
        line.dataset.line = String(index + 1);
        line.textContent = text || " ";
        code.append(line);
      });
      this.pre.replaceChildren(code);
    }
    this.pre.className = "clab-source";
    this.pre.removeAttribute("hidden");
    this.pre.tabIndex = 0;
    this.pre.setAttribute("aria-label", "Topology YAML source");
    this.querySelector(".clab-code").append(this.pre);
    // The node inspector is opt-in; the other panels follow the borderless preset.
    for (const [option, selector] of Object.entries({ heading: ".clab-component-heading", toolbar: ".clab-toolbar", inspector: ".clab-inspector", footer: ".clab-component-footer" })) {
      this.querySelector(selector).hidden = !booleanOption(this, option, option !== "inspector" && !this.borderless);
    }
    this.querySelector(".clab-hint").textContent = [
      booleanOption(this, "node-drag", false) ? "Drag a node to move it" : "",
      booleanOption(this, "pan", true) ? "Drag to pan" : "",
      booleanOption(this, "zoom", true) ? "Scroll to zoom" : ""
    ].filter(Boolean).join(" · ");
    if (!this.requestFullscreen) this.querySelector('[data-action="expand"]').hidden = true;
    this.setView(this.getAttribute("view") || "topology");
    if (this.querySelector(".clab-toolbar").hidden) {
      const panel = this.querySelector(".clab-panels");
      panel.setAttribute("role", "region");
      panel.setAttribute("aria-label", this.getAttribute("title") || "Network topology");
    }
  }

  applyHeight() {
    if (this.hasAttribute("height")) this.style.setProperty("--clab-height", `${Math.min(1000, Math.max(240, Number(this.getAttribute("height")) || 460))}px`);
  }

  renderMessage() {
    return { type: "clab-viewer:render", yaml: this.yaml, annotations: this.getAttribute("annotations") ?? undefined, theme: theme(this), borderless: this.borderless, options: this.viewerOptions(), runtime: this.runtime };
  }

  /**
   * Show the state of the deployed lab: `{ nodes: [{ name, state, status, ipv4Address, ipv6Address,
   * interfaces: [{ name, state }] }] }`. Pass null for a lab that is not deployed: its nodes then
   * show as not deployed. Pass nothing when the state of the lab is not known.
   */
  setRuntime(runtime) {
    this.runtime = runtime;
    this.runtimeGiven = true;
    if (this.ready) this.send({ type: "clab-viewer:runtime", runtime: this.runtime });
  }

  /**
   * Keep the state current from the URL in `runtime-src`, asked every `runtime-interval` seconds.
   * The viewer draws the state and tells the panels what it shows, so nothing is asked before
   * there is one: not for an element still out of view, nor for one that only shows its YAML.
   */
  followRuntime() {
    const source = this.getAttribute("runtime-src");
    if (!source || !this.frame || this.following) return;
    this.following = true;
    const seconds = Number(this.getAttribute("runtime-interval"));
    const interval = Math.max(1, Number.isFinite(seconds) && seconds > 0 ? seconds : 5) * 1000;
    const { signal } = this.abort;
    const poll = async () => {
      // Nobody watches a hidden page; the next turn picks the state up again.
      if (!document.hidden) {
        // A source that hangs must not keep an old state on screen, nor hold up the next request.
        const request = new AbortController();
        const cancel = () => request.abort();
        signal.addEventListener("abort", cancel);
        const timeout = setTimeout(cancel, RUNTIME_TIMEOUT);
        try {
          const response = await fetch(new URL(source, document.baseURI), { cache: "no-store", signal: request.signal });
          // A source that answers null says the lab is not deployed; one that fails says nothing.
          this.setRuntime(response.ok ? await response.json() : undefined);
        } catch {
          // A source that stopped answering says nothing about the lab: show no state rather than an old one.
          if (!signal.aborted) this.setRuntime(undefined);
        } finally {
          clearTimeout(timeout);
          signal.removeEventListener("abort", cancel);
        }
      }
      if (!signal.aborted) this.runtimeTimeout = setTimeout(poll, interval);
    };
    void poll();
  }

  /**
   * Re-render with the element's current attributes and colors without reloading the viewer.
   * The YAML, presentation preset, and panel layout stay as built.
   */
  refresh() {
    if (!this.built) return;
    this.applyHeight();
    const nextTheme = theme(this);
    this.dataset.theme = nextTheme;
    if (this.frame) this.frame.style.colorScheme = nextTheme;
    // Before the first render, the handshake picks up the latest attributes on its own.
    if (!this.ready) return;
    delete this.dataset.loaded;
    this.loadStartedAt = performance.now();
    this.send(this.renderMessage());
  }

  setView(view) {
    if (!["topology", "yaml", "split"].includes(view)) view = "topology";
    this.dataset.view = view;
    for (const tab of this.querySelectorAll('[role="tab"]')) {
      const selected = tab.dataset.view === view;
      tab.setAttribute("aria-selected", String(selected));
      tab.tabIndex = selected ? 0 : -1;
      if (selected && !this.querySelector(".clab-toolbar").hidden) this.querySelector(".clab-panels").setAttribute("aria-labelledby", tab.id);
    }
    this.querySelector(".clab-graph").hidden = view === "yaml";
    this.querySelector(".clab-code").hidden = view === "topology";
    this.querySelector('[data-action="fit"]').disabled = view === "yaml";
    if (this.nearViewport) this.ensureViewer();
  }

  ensureViewer() {
    if (this.frame || this.dataset.view === "yaml") return;
    const url = new URL(this.getAttribute("viewer-src") || viewerUrl.href, document.baseURI);
    url.searchParams.set("parentOrigin", location.origin);
    this.frameOrigin = url.origin;
    this.frame = document.createElement("iframe");
    // Matching schemes prevents browsers from painting an opaque iframe backdrop.
    this.frame.style.colorScheme = theme(this);
    this.frame.title = `${this.getAttribute("title") || "Network"} — interactive topology`;
    this.frame.src = url.href;
    this.frame.setAttribute("allow", "fullscreen");
    this.loadStartedAt = performance.now();
    this.querySelector(".clab-graph").append(this.frame);
    this.loading("Preparing your topology…");
    this.loadTimeout = setTimeout(() => this.loading("The viewer could not load. Your YAML is still available.", true), 30000);
    this.followRuntime();
  }

  loading(message, error = false) {
    this.toggleAttribute("data-error", error);
    // Preserve readable YAML if a canvas-only embed fails to render.
    if (this.borderless && error) this.setView("split");
    const loader = this.querySelector(".clab-loading");
    loader.hidden = false;
    loader.classList.toggle("clab-load-error", error);
    loader.querySelector("[data-clab-status]").textContent = message;
    if (error && !loader.querySelector("button")) {
      const retry = document.createElement("button");
      retry.type = "button";
      retry.dataset.action = "retry";
      retry.textContent = "Retry viewer";
      loader.append(retry);
    }
  }

  send(message) {
    this.frame?.contentWindow?.postMessage(message, this.frameOrigin);
  }

  viewerOptions() {
    const styles = getComputedStyle(this);
    const options = { appearance: {} };
    for (const [attribute, key] of Object.entries({ controls: "controls", transparent: "transparent", "node-labels": "nodeLabels", "link-hover": "linkHover", "hover-cards": "hoverCards", "node-drag": "nodeDrag", zoom: "zoomOnScroll", pan: "panOnDrag" })) {
      if (this.hasAttribute(attribute)) options[key] = booleanOption(this, attribute, true);
    }
    if (["dots", "lines", "none"].includes(this.getAttribute("grid"))) options.background = this.getAttribute("grid");
    if (["show-all", "on-select", "hide"].includes(this.getAttribute("link-labels"))) options.linkLabels = this.getAttribute("link-labels");
    if (["straight", "elbow", "curve"].includes(this.getAttribute("link-style"))) options.linkStyle = this.getAttribute("link-style");
    if (["force", "auto"].includes(this.getAttribute("layout"))) options.layout = this.getAttribute("layout");
    if (this.hasAttribute("link-curvature") && Number.isFinite(Number(this.getAttribute("link-curvature")))) options.linkCurvature = Math.min(1, Math.max(0.2, Number(this.getAttribute("link-curvature"))));
    if (this.hasAttribute("fit-padding") && Number.isFinite(Number(this.getAttribute("fit-padding")))) options.fitPadding = Math.min(2, Math.max(0, Number(this.getAttribute("fit-padding"))));
    for (const [key, variable] of Object.entries({ background: "--clab-surface", foreground: "--clab-text", surface: "--clab-raised", border: "--clab-border", accent: "--clab-accent", edge: "--clab-edge", font: "--clab-font" })) {
      const value = styles.getPropertyValue(variable).trim();
      if (value) options.appearance[key] = value;
    }
    return options;
  }

  receive(message) {
    if (message.type === "clab-viewer:ready") {
      this.send(this.renderMessage());
    } else if (message.type === "clab-viewer:loaded") {
      clearTimeout(this.loadTimeout);
      this.ready = true;
      this.querySelector(".clab-loading").hidden = true;
      this.nodes = message.nodes;
      const select = this.querySelector("select");
      select.length = 1;
      for (const node of this.nodes) select.add(new Option(node.id, node.id));
      this.links = message.links;
      this.renderCounts();
      this.dataset.loaded = "true";
      // The state may have changed while the topology was being drawn.
      if (this.runtimeGiven) this.send({ type: "clab-viewer:runtime", runtime: this.runtime });
      this.dispatchEvent(new CustomEvent("clab:loaded", { bubbles: true, detail: { duration: performance.now() - this.loadStartedAt, nodes: this.nodes.length, links: message.links } }));
    } else if (message.type === "clab-viewer:state") {
      this.states = message.deployed === true && Array.isArray(message.nodes) ? new Map(message.nodes.map((node) => [node.id, node])) : null;
      this.undeployed = message.deployment === "undeployed";
      this.toggleAttribute("data-live", this.states !== null);
      this.renderCounts();
      this.renderDetail();
    } else if (message.type === "clab-viewer:select") {
      this.inspect(message.id);
    } else if (message.type === "clab-viewer:error") {
      clearTimeout(this.loadTimeout);
      this.loading(message.message, true);
    }
  }

  inspect(id) {
    this.selected = this.nodes.find((node) => node.id === id);
    this.querySelector("select").value = this.selected?.id ?? "";
    this.renderDetail();
    this.querySelector('[data-action="source"]').hidden = !this.selected;
    for (const line of this.pre.querySelectorAll("[data-line]")) {
      const n = Number(line.dataset.line);
      line.classList.toggle("clab-line-selected", Boolean(this.selected && n >= this.selected.startLine && n <= this.selected.endLine));
    }
    if (this.dataset.view !== "topology") this.revealSource();
  }

  /**
   * The selected node's kind and image, for a deployed lab its state and management address, and
   * for a lab known not to be deployed that it is not.
   */
  renderDetail() {
    const detail = this.querySelector(".clab-node-detail");
    if (!this.selected) {
      detail.textContent = "Select a node to explore its configuration.";
      detail.title = detail.textContent;
      return;
    }
    const parts = [this.selected.kind, this.selected.image];
    // The viewer lists the nodes that run as containers; a bridge is not one and has no state.
    const state = this.states?.get(this.selected.id);
    if (state) parts.push(state.state || "not running", state.ipv4Address || state.ipv6Address);
    else if (this.undeployed) parts.push("not deployed");
    detail.textContent = parts.filter(Boolean).join(" · ");
    detail.title = [detail.textContent, state?.status].filter(Boolean).join(" · ");
  }

  renderCounts() {
    const counts = [`${this.nodes.length} nodes`, `${this.links ?? 0} links`];
    if (this.states) {
      // Count the nodes the viewer gives a state, so one that is no container is not counted as stopped.
      const states = [...this.states.values()];
      counts.push(`${states.filter((node) => /run/i.test(node.state ?? "")).length} of ${states.length} running`);
    } else if (this.undeployed) {
      counts.push("not deployed");
    }
    this.querySelector(".clab-counts").textContent = counts.join(" · ");
  }

  revealSource() {
    const line = this.pre.querySelector(".clab-line-selected");
    // Scroll only the code pane, never the surrounding documentation page.
    if (line) this.pre.scrollTop += line.getBoundingClientRect().top - this.pre.getBoundingClientRect().top - 48;
  }

  async onClick(event) {
    const target = event.target.closest("button");
    if (!target || !this.contains(target)) return;
    if (target.dataset.view) { this.setView(target.dataset.view); return; }
    const action = target.dataset.action;
    const feedback = this.querySelector(".clab-feedback");
    if (action === "fit") this.send({ type: "clab-viewer:fit" });
    if (action === "source") { this.setView("split"); this.revealSource(); }
    if (action === "copy") {
      try {
        await navigator.clipboard.writeText(this.yaml);
        feedback.textContent = "YAML copied";
      } catch { feedback.textContent = "Select the YAML and copy it manually."; this.setView("yaml"); }
      clearTimeout(this.copyTimeout);
      this.copyTimeout = setTimeout(() => { feedback.textContent = ""; }, 3000);
    }
    if (action === "download") {
      const url = URL.createObjectURL(new Blob([this.yaml], { type: "application/yaml" }));
      const link = document.createElement("a");
      link.href = url;
      link.download = this.getAttribute("filename") || "topology.clab.yml";
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    }
    if (action === "expand") {
      try {
        if (document.fullscreenElement === this) await document.exitFullscreen();
        else await this.requestFullscreen();
      } catch { feedback.textContent = "Full screen is unavailable in this browser."; }
    }
    if (action === "retry") {
      clearTimeout(this.loadTimeout);
      this.frame?.remove();
      this.frame = null;
      this.querySelector('.clab-loading button')?.remove();
      this.ensureViewer();
    }
  }

  onKeydown(event) {
    if (event.target.getAttribute("role") !== "tab") return;
    const tabs = [...this.querySelectorAll('[role="tab"]')];
    const index = tabs.indexOf(event.target);
    const next = event.key === "ArrowRight" ? (index + 1) % tabs.length
      : event.key === "ArrowLeft" ? (index + tabs.length - 1) % tabs.length
      : event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1 : -1;
    if (next < 0) return;
    event.preventDefault();
    this.setView(tabs[next].dataset.view);
    tabs[next].focus();
  }
}

window.addEventListener("message", (event) => {
  if (!event.data || typeof event.data !== "object") return;
  for (const instance of instances) {
    if (event.source === instance.frame?.contentWindow && event.origin === instance.frameOrigin) {
      instance.receive(event.data);
      break;
    }
  }
});
document.addEventListener("fullscreenchange", () => {
  for (const instance of instances) {
    const button = instance.querySelector('[data-action="expand"]');
    const label = document.fullscreenElement === instance ? "Exit full screen" : "Expand example";
    button.setAttribute("aria-label", label);
    button.title = label;
  }
});
function syncThemes() {
  for (const instance of instances) {
    const nextTheme = theme(instance);
    instance.dataset.theme = nextTheme;
    if (instance.frame) instance.frame.style.colorScheme = nextTheme;
    instance.send({ type: "clab-viewer:theme", theme: nextTheme, appearance: instance.viewerOptions().appearance });
  }
}
function observeTheme() {
  new MutationObserver(syncThemes).observe(document.body, { attributes: true, attributeFilter: ["data-md-color-scheme"] });
  syncThemes();
}
if (document.body) observeTheme();
else document.addEventListener("DOMContentLoaded", observeTheme, { once: true });
systemTheme.addEventListener("change", syncThemes);

if (!customElements.get("clab-topology")) customElements.define("clab-topology", ClabTopology);
