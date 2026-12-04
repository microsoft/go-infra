"use strict";

// The server renders workflow pages and live progress. This script swaps the
// returned HTML in place and handles interactions that need the current DOM.
(() => {
  const errorMessage = document.querySelector("#workflow-error");
  let page = document.querySelector("#workflow-page");
  let pageURL = currentPageURL();
  let navigation;
  let events;
  let stepLayout;

  function currentPageURL() {
    // Step links use fragments to reveal and scroll to rows without a page swap.
    return location.pathname + location.search;
  }

  function showError(element, message) {
    element.textContent = message;
    element.hidden = false;
  }

  // Wire the repair dialog on the current page; a page swap replaces its controls.
  function bindJSONRepair() {
    const dialog = page.querySelector("#json-dialog");
    if (!dialog) return;
    const record = dialog.dataset.recordId;
    const open = page.querySelector("#json-open");
    const loadError = page.querySelector("#json-load-error");
    const editor = dialog.querySelector("#json-editor");
    const error = dialog.querySelector("#json-error");
    const copy = dialog.querySelector("#json-copy");
    const save = dialog.querySelector("#json-save");

    async function request(action, options) {
      const response = await fetch(`/api/releases/${record}/${action}`, options);
      if (!response.ok) {
        const detail = response.headers.get("Content-Type")?.includes("application/json") && await response.json();
        throw new Error(detail?.error || `HTTP ${response.status}: ${response.statusText}`);
      }
      return response.json();
    }

    open.addEventListener("click", async () => {
      loadError.hidden = true;
      error.hidden = true;
      open.disabled = true;
      try {
        // Export the full revisioned record; the snapshot panel shows only inputs and state.
        const exported = await request("export");
        if (!dialog.isConnected) return;
        editor.value = JSON.stringify(exported, null, 2);
        open.disabled = false;
        dialog.showModal();
      } catch (failure) {
        showError(loadError, `Unable to load saved JSON: ${failure.message}`);
      } finally {
        open.disabled = false;
      }
    });
    dialog.querySelector("#json-close").addEventListener("click", () => dialog.close());
    copy.addEventListener("click", async () => {
      error.hidden = true;
      try {
        await navigator.clipboard.writeText(editor.value);
        copy.textContent = "Copied";
        setTimeout(() => { copy.textContent = "Copy JSON"; }, 900);
      } catch (failure) {
        showError(error, `Unable to copy JSON: ${failure.message}`);
      }
    });
    save.addEventListener("click", async () => {
      error.hidden = true;
      let value;
      try {
        value = JSON.parse(editor.value);
      } catch (failure) {
        showError(error, `Invalid JSON: ${failure.message}`);
        return;
      }
      if (!confirm(`Replace the stored state for release ${record}?`)) return;
      save.disabled = true;
      save.textContent = "Saving…";
      try {
        await request("import", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(value),
        });
        if (!dialog.isConnected) return;
        dialog.close();
        // Refresh the displayed revision, saved JSON, and resume form after repair.
        await navigate(currentPageURL());
      } catch (failure) {
        showError(error, `Unable to repair saved JSON: ${failure.message}`);
      } finally {
        save.disabled = false;
        save.textContent = "Save repaired state";
      }
    });
  }

  // Draw dependency arrows for the current step list, including after a page
  // swap or live progress update replaces the rows.
  function watchStepLayout() {
    stepLayout?.disconnect();
    const svg = page.querySelector(".step-arrows");
    if (!svg) return;
    const list = svg.nextElementSibling;
    const rows = [...list.children];
    stepLayout = new ResizeObserver(() => {
      // Use the links in the rendered list as the dependency graph. A row hidden
      // by the successful-step filter has no geometry to connect to.
      const { top, width } = svg.getBoundingClientRect();
      const visible = rows.filter((row) => row.getClientRects().length);
      const bounds = new Map(visible.map((row) => [`#${row.id}`, row.getBoundingClientRect()]));
      const edges = [];
      for (const row of visible) {
        const from = bounds.get(`#${row.id}`).top - top + 26;
        for (const link of row.querySelectorAll(".step-dependencies a")) {
          const target = bounds.get(link.hash);
          if (!target) continue;
          const to = target.bottom - top - 12;
          edges.push({ from, to, start: Math.min(from, to), end: Math.max(from, to) });
        }
      }

      // Reuse a gutter lane only once its previous connector has ended.
      const lanes = [];
      for (const edge of edges.sort((a, b) => a.start - b.start)) {
        const lane = lanes.findIndex((end) => end < edge.start - 6);
        edge.lane = lane < 0 ? lanes.length : lane;
        lanes[edge.lane] = edge.end;
      }
      // Route from near the top of the dependent row to near the bottom of its
      // prerequisite. Keep all lanes in the gutter, tightening them as needed.
      const paths = edges.map(({ from, to, lane }) => {
        const x = width - 12 - lane * Math.min(7, (width - 16) / lanes.length);
        const bend = 5 * Math.sign(to - from);
        const path = document.createElementNS(svg.namespaceURI, "path");
        path.setAttribute("d", `M ${width} ${from} H ${x + 5} Q ${x} ${from} ${x} ${from + bend} V ${to - bend} Q ${x} ${to} ${x + 5} ${to} H ${width} m -4 -3 l 4 3 -4 3`);
        return path;
      });
      svg.replaceChildren(...paths);
    });
    stepLayout.observe(list);
    // Row sizes can change even when the list's total height stays the same.
    rows.forEach((row) => stepLayout.observe(row));
  }

  // Switch the live stream to the release on the current page. Updates replace
  // only the progress fragment, leaving the step filter and JSON panel intact.
  function watchProgress() {
    events?.close();
    let progress = page.querySelector("#release-progress[data-events]");
    if (!progress) return;
    // Compare server markup, not the DOM after drawing dependency arrows.
    let markup = progress.innerHTML;
    const progressError = page.querySelector("#progress-error");
    const filter = page.querySelector(".step-filter input");
    const source = events = new EventSource(progress.dataset.events);
    const stop = (message) => {
      source.close();
      showError(progressError, message);
    };
    source.addEventListener("progress", (event) => {
      const next = new DOMParser().parseFromString(event.data, "text/html").querySelector("#release-progress");
      if (!next) return stop("The server sent an invalid progress update.");
      const finished = !next.dataset.events;
      if (finished) {
        source.close();
        // Updating the default only changes the checked state if it hasn't been toggled.
        if (filter) filter.defaultChecked = next.hasAttribute("data-show-successful-steps");
      }
      const form = progress.querySelector("form");
      // Don't replace a resume confirmation the operator is reviewing.
      // A final update takes precedence because it can invalidate the form.
      const reviewing = form && (form.contains(document.activeElement) || form.elements.confirmed.checked);
      if (finished || (!reviewing && next.innerHTML !== markup)) {
        markup = next.innerHTML;
        progress.replaceWith(next);
        progress = next;
        watchStepLayout();
      }
    });
    source.addEventListener("progress-error", (event) => stop(`Unable to load release progress: ${event.data}`));
    source.addEventListener("error", () => stop("Release progress updates stopped. Reload the page to continue."));
  }

  // Swap in a server-rendered workflow page and reconnect its controls.
  // Back/Forward already changed the URL, so restoring a page adds no history entry.
  async function navigate(url, { body, fromHistory = false } = {}) {
    navigation?.abort();
    const request = navigation = new AbortController();
    errorMessage.hidden = true;
    try {
      const response = await fetch(url, { method: body ? "POST" : "GET", body, signal: request.signal });
      const html = await response.text();
      if (request.signal.aborted) return;
      // Validation errors also return a renderable workflow page with field feedback.
      const documentView = new DOMParser().parseFromString(html, "text/html");
      const next = documentView.querySelector("#workflow-page");
      if (!next) throw new Error(response.ok ? "The server did not return a workflow page." : `HTTP ${response.status}: ${html.trim()}`);
      const destination = new URL(response.url);
      if (!fromHistory && destination.pathname + destination.search !== currentPageURL()) {
        history.pushState(null, "", destination);
      }
      pageURL = currentPageURL();
      document.title = documentView.title;
      page.replaceWith(next);
      page = next;
      bindJSONRepair();
      watchProgress();
      watchStepLayout();
      const error = page.querySelector("[autofocus], #plan-form .input-error[tabindex]");
      const review = body?.get("action") === "prepare" && response.ok && page.querySelector("#review-heading");
      const focus = error || review || page.querySelector("h1");
      if (!error && !review) {
        focus.tabIndex = -1;
        if (!body || response.redirected) scrollTo(0, 0);
      }
      focus.focus({ preventScroll: !error && !review });
    } catch (error) {
      if (!request.signal.aborted) showError(errorMessage, `Unable to open the workflow page: ${error.message}`);
    } finally {
      if (navigation === request) navigation = null;
    }
  }

  // Delegate workflow events to the document so they survive page swaps.
  document.addEventListener("click", (event) => {
    const cancel = event.target.closest("[data-cancel-confirmation]");
    if (cancel) {
      const confirmation = cancel.closest("details");
      confirmation.open = false;
      // Return focus to the control that opened the confirmation.
      confirmation.querySelector("summary").focus();
      return;
    }
    const link = event.target.closest("#workflow-page a[data-nav]");
    // Enhance ordinary clicks only; let the browser handle new-tab gestures.
    if (!link || event.defaultPrevented || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (!navigation) navigate(link.href);
  });
  function clearInputErrors(form) {
    for (const error of form.querySelectorAll(".input-error, .field-error")) error.hidden = true;
    for (const field of form.querySelectorAll("[aria-invalid]")) field.removeAttribute("aria-invalid");
  }

  document.addEventListener("input", (event) => {
    const form = event.target.closest("#plan-form");
    // Validation messages describe the last submission, not the edited inputs.
    if (form) clearInputErrors(form);
  });

  // Render the server's response in place, whether it contains a plan,
  // validation feedback, or the release page after a confirmed start or resume.
  document.addEventListener("submit", async (event) => {
    const form = event.target;
    if (!page.contains(form) || event.defaultPrevented) return;
    event.preventDefault();
    if (navigation) return;
    if (form.id === "plan-form") clearInputErrors(form);
    const body = new URLSearchParams(new FormData(form));
    const button = form.querySelector("button[data-pending]");
    const label = button?.firstElementChild;
    const original = label?.textContent;
    if (button) {
      button.disabled = true;
      label.textContent = button.dataset.pending;
    }
    try {
      // A form field named "action" shadows the form.action DOM property.
      await navigate(form.getAttribute("action"), { body });
    } finally {
      if (button) {
        button.disabled = false;
        label.textContent = original;
      }
    }
  });
  addEventListener("popstate", () => {
    // Restore pages on Back/Forward; let the browser restore step anchors within a page.
    if (pageURL !== currentPageURL()) navigate(location.href, { fromHistory: true });
  });
  watchProgress();
  watchStepLayout();
  bindJSONRepair();
})();
