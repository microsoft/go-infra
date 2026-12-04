"use strict";

// This is a simplified Sugiyama-style layout for directed acyclic graphs.
// See Sugiyama, Tagawa, and Toda, "Methods for Visual Understanding of
// Hierarchical System Structures" (1981), https://doi.org/10.1109/TSMC.1981.4308636.
//
// Lay out the workflow from left to right. Each step goes one column past its
// deepest prerequisite. Edges that skip columns get an invisible waypoint in
// each skipped column, so the layout can reserve space for them between cards.
//
// Sweep back and forth across the columns, sorting cards and waypoints by the
// average position of their neighbors in the preceding column of that sweep.
// Keep the ordering with the fewest crossings. The renderer gives each edge
// its own attachment point on the card and draws curves between columns.
//
// In compact view, scale the graph to the available width. If a column is
// still too tall, squeeze its row centers together, allowing cards to overlap.
// Expanded view keeps the natural scale and spacing and scrolls as needed.
//
// Order the columns when dependencies change. Progress updates refresh the
// cards in place without rearranging the graph or clearing the selection.

(() => {
  const nodeWidth = 184;
  const nodeHeight = 84;
  const columnGap = 72;
  const rowGap = 16;
  const margin = 12;
  const waypointHeight = 10;

  function orderColumns(columns) {
    const indexItems = () => {
      for (const column of columns) column.forEach((item, index) => { item.order = index; });
    };
    const crossings = () => {
      let count = 0;
      for (const column of columns) {
        const ends = column.flatMap((item) => item.next.map((other) => other.order).sort((a, b) => a - b));
        ends.forEach((end, i) => {
          for (let j = 0; j < i; j++) if (ends[j] > end) count++;
        });
      }
      return count;
    };
    indexItems();
    let best = columns.map((column) => [...column]);
    let fewest = crossings();
    // Alternate sweeps so both sides of each column influence its ordering.
    for (let pass = 0; pass < 8 && fewest > 0; pass++) {
      const forward = pass % 2 === 0;
      for (let i = 1; i < columns.length; i++) {
        const column = columns[forward ? i : columns.length - i - 1];
        for (const item of column) {
          const neighbors = forward ? item.previous : item.next;
          item.center = neighbors.length
            ? neighbors.reduce((sum, neighbor) => sum + neighbor.order, 0) / neighbors.length
            : item.order;
        }
        column.sort((a, b) => a.center - b.center);
        column.forEach((item, index) => { item.order = index; });
      }
      const count = crossings();
      if (count < fewest) {
        fewest = count;
        best = columns.map((column) => [...column]);
      }
    }
    return best;
  }

  class DependencyGraph extends HTMLElement {
    connectedCallback() {
      this.viewport = this.querySelector(".dependency-graph-viewport");
      this.stage = this.querySelector(".dependency-graph-stage");
      this.paths = this.querySelector("svg g");
      this.template = this.querySelector("template");
      this.nodes = new Map();
      this.edges = [];
      this.topology = null;
      this.pinned = null;
      this.listeners = new AbortController();
      const { signal } = this.listeners;

      const view = this.querySelector(".dependency-graph-view");
      const dialog = this.querySelector("dialog");
      const expand = this.querySelector("[aria-expanded]");
      const placeView = (expanded) => {
        expand.setAttribute("aria-expanded", expanded);
        expand.textContent = expanded ? "Collapse graph" : "Expand graph";
        // Move the existing canvas so the pinned step survives.
        if (expanded) {
          dialog.append(view);
          dialog.showModal();
        } else {
          dialog.before(view);
        }
        expand.focus({ preventScroll: true });
      };
      expand.addEventListener("click", () => {
        if (dialog.open) dialog.close();
        else placeView(true);
      }, { signal });
      dialog.addEventListener("close", () => placeView(false), { signal });
      this.stage.addEventListener("click", (event) => {
        if (event.target.closest("a")) return;
        const node = this.nodeAt(event.target);
        if (node) this.pin(node === this.pinned ? null : node);
      }, { signal });
      this.addEventListener("keydown", (event) => {
        if (event.key !== "Escape") return;
        if (dialog.open) {
          event.preventDefault();
          dialog.close();
          return;
        }
        if (!this.pinned) return;
        this.pinned.title.focus();
        this.pin(null);
      }, { signal });

      // Live updates replace the neighboring progress fragment, not this graph.
      this.progressObserver = new MutationObserver(() => this.readSteps());
      this.progressObserver.observe(this.parentElement, { childList: true });
      this.resizeObserver = new ResizeObserver(() => this.layout());
      this.resizeObserver.observe(this.viewport);
      this.readSteps();
    }

    disconnectedCallback() {
      this.listeners.abort();
      this.progressObserver.disconnect();
      this.resizeObserver.disconnect();
      this.progress = null;
      this.paths.replaceChildren();
      for (const node of this.nodes.values()) node.element.remove();
    }

    readSteps() {
      const progress = this.parentElement.querySelector("[data-graph-steps]");
      if (!progress || progress === this.progress) return;
      this.progress = progress;
      const rows = [...progress.querySelectorAll(".step-list > .step-card")];
      const steps = rows.map((row) => ({
        id: row.id,
        name: row.querySelector(".step-title").textContent,
        requires: [...row.querySelectorAll(".step-dependencies a")].map((link) => link.hash.slice(1)),
      }));
      const topology = JSON.stringify(steps);
      // Keep positions, selection, and focus when only progress changes.
      if (topology !== this.topology) {
        this.topology = topology;
        this.buildGraph(steps);
      }
      for (const row of rows) this.updateStatus(this.nodes.get(row.id), row);
    }

    buildGraph(steps) {
      this.pin(null);
      for (const node of this.nodes.values()) node.element.remove();
      this.nodes.clear();
      this.edges = [];
      this.paths.replaceChildren();
      for (const { id, name } of steps) {
        const element = this.template.content.firstElementChild.cloneNode(true);
        element.dataset.step = id;
        element.style.width = `${nodeWidth}px`;
        element.style.height = `${nodeHeight}px`;
        const title = element.querySelector("button");
        title.textContent = title.title = name;
        this.nodes.set(id, { element, title, incoming: [], outgoing: [] });
        this.stage.append(element);
      }
      for (const { id, requires } of steps) {
        const target = this.nodes.get(id);
        for (const dependency of requires) {
          const source = this.nodes.get(dependency);
          if (!source) continue;
          const path = document.createElementNS(this.paths.namespaceURI, "path");
          const edge = { source, target, path, waypoints: [] };
          source.outgoing.push(edge);
          target.incoming.push(edge);
          this.edges.push(edge);
          this.paths.append(path);
        }
      }
      const rank = (node) => node.rank ??= Math.max(0, ...node.incoming.map(({ source }) => rank(source) + 1));
      const columns = [];
      for (const node of this.nodes.values()) {
        node.previous = [];
        node.next = [];
        (columns[rank(node)] ??= []).push(node);
      }
      // Give long edges a slot in each skipped column so they can pass between cards.
      for (const edge of this.edges) {
        let previous = edge.source;
        for (let i = edge.source.rank + 1; i < edge.target.rank; i++) {
          const waypoint = { previous: [previous], next: [] };
          previous.next.push(waypoint);
          columns[i].push(waypoint);
          edge.waypoints.push(waypoint);
          previous = waypoint;
        }
        previous.next.push(edge.target);
        edge.target.previous.push(previous);
      }
      this.columns = orderColumns(columns);
      this.hidden = !this.nodes.size;
      this.layout();
    }

    updateStatus(node, row) {
      const status = node.element.querySelector(".dependency-node-status");
      const badge = row.querySelector(".status-badge");
      const summary = row.querySelector(".step-progress-summary")?.textContent || row.querySelector(".step-error")?.textContent || "";
      status.replaceChildren(badge.cloneNode(true), " " + summary);
      status.title = summary;

      const links = node.element.querySelector(".dependency-node-links");
      const reported = [...row.querySelectorAll(".step-live-progress a")];
      if (reported.length !== links.children.length ||
          reported.some((link, index) => !link.isEqualNode(links.children[index]))) {
        if (links.contains(document.activeElement)) node.title.focus();
        links.replaceChildren(...reported.map((link) => link.cloneNode(true)));
      }
    }

    layout() {
      if (this.hidden) return;
      const columnCount = this.columns.length;
      const { clientWidth, clientHeight } = this.viewport;
      if (!clientWidth || !clientHeight) return;

      const expanded = Boolean(this.viewport.closest("dialog"));
      const itemHeight = (item) => item.element ? nodeHeight : waypointHeight;
      const packedHeights = this.columns.map((column) =>
        column.reduce((sum, item) => sum + itemHeight(item), 0) + (column.length - 1) * rowGap);
      const naturalWidth = 2 * margin + columnCount * nodeWidth + (columnCount - 1) * columnGap;
      const naturalHeight = 2 * margin + Math.max(...packedHeights);
      const scale = expanded ? 1 : Math.min(1, clientWidth / naturalWidth, clientHeight / (nodeHeight + 2 * margin));
      this.stage.style.transform = `scale(${scale})`;
      let width, height;
      if (expanded) {
        // Let CSS fit the stage to the fractional scrollport size. Rounding
        // through clientWidth/clientHeight can introduce scrollbar feedback.
        this.stage.style.width = `max(100%, ${naturalWidth}px)`;
        this.stage.style.height = `max(100%, ${naturalHeight}px)`;
        const size = getComputedStyle(this.stage);
        width = parseFloat(size.width);
        height = parseFloat(size.height);
      } else {
        width = clientWidth / scale;
        height = clientHeight / scale;
        this.stage.style.width = `${width}px`;
        this.stage.style.height = `${height}px`;
      }

      const left = margin + (width - naturalWidth) / 2;
      const ySpace = height - 2 * margin;
      this.columns.forEach((column, rank) => {
        const x = left + rank * (nodeWidth + columnGap);
        const packedHeight = packedHeights[rank];
        const gap = Math.max(0, ySpace - packedHeight) / (column.length + 1);
        const compress = column.length > 1 && packedHeight > ySpace;
        const firstCenter = itemHeight(column[0]) / 2;
        const centerSpan = packedHeight - firstCenter - itemHeight(column.at(-1)) / 2;
        let y = gap;
        for (const item of column) {
          const center = y + itemHeight(item) / 2;
          // Leave half a card at either end so even a compressed column stays in view.
          const fittedCenter = compress
            ? nodeHeight / 2 + (center - firstCenter) / centerSpan * Math.max(0, ySpace - nodeHeight)
            : center;
          item.x = x;
          item.y = margin + fittedCenter - (item.element ? nodeHeight / 2 : 0);
          y += itemHeight(item) + rowGap + gap;
        }
      });
      this.paint();
    }

    paint() {
      for (const node of this.nodes.values()) {
        node.element.style.transform = `translate(${node.x}px, ${node.y}px)`;
        // Give each edge its own port, ordered by the height of its other end.
        node.outgoing.sort((a, b) => (a.waypoints[0]?.y ?? a.target.y) - (b.waypoints[0]?.y ?? b.target.y)).forEach((edge, i, edges) => {
          edge.start = nodeHeight * (i + 1) / (edges.length + 1);
        });
        node.incoming.sort((a, b) => (a.waypoints.at(-1)?.y ?? a.source.y) - (b.waypoints.at(-1)?.y ?? b.source.y)).forEach((edge, i, edges) => {
          edge.end = nodeHeight * (i + 1) / (edges.length + 1);
        });
      }
      for (const { source, target, path, start, end, waypoints } of this.edges) {
        let x = source.x + nodeWidth;
        let y = source.y + start;
        let route = `M ${x} ${y}`;
        for (const point of [...waypoints, { x: target.x, y: target.y + end }]) {
          const middle = (x + point.x) / 2;
          route += ` C ${middle} ${y}, ${middle} ${point.y}, ${point.x} ${point.y}`;
          if (point.next) route += ` H ${point.x + nodeWidth}`;
          x = point.x + (point.next ? nodeWidth : 0);
          y = point.y;
        }
        path.setAttribute("d", route);
      }
    }

    pin(node) {
      if (this.pinned === node) return;
      for (const item of [this.pinned, node]) {
        if (!item) continue;
        const pinned = item === node;
        item.element.toggleAttribute("data-pinned", pinned);
        item.title.setAttribute("aria-pressed", pinned);
        const links = item.element.querySelector(".dependency-node-links");
        links.hidden = links.inert = !pinned;
      }
      this.pinned = node;
      for (const { source, target, path } of this.edges) {
        if (node) path.dataset.related = source === node || target === node;
        else delete path.dataset.related;
      }
    }

    nodeAt(target) {
      return this.nodes.get(target.closest(".dependency-node")?.dataset.step);
    }
  }

  customElements.define("release-dependency-graph", DependencyGraph);
})();
