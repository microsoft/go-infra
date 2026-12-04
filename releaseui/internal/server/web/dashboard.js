"use strict";

(() => {
  let lists = document.querySelector("#dashboard-lists");
  const refreshError = document.querySelector("#dashboard-refresh-error");
  let lastHTML;
  let loading = false;

  // Keep the last rendered lists on failure and leave unchanged cards alone.
  async function refreshDashboard() {
    if (loading) return;
    loading = true;
    try {
      const response = await fetch("/dashboard", { signal: AbortSignal.timeout(10000) });
      if (!response.ok) throw new Error(`HTTP ${response.status}: ${response.statusText}`);
      const html = await response.text();
      if (html !== lastHTML) {
        const next = new DOMParser().parseFromString(html, "text/html").querySelector("#dashboard-lists");
        if (!next) throw new Error("The server did not return dashboard lists.");
        // Display server-rendered UTC timestamps in the user's locale and time zone.
        for (const time of next.querySelectorAll("time")) {
          time.textContent = new Date(time.dateTime).toLocaleString();
        }
        // A refresh replaces the cards, so restore focus using the action's key.
        const focusKey = lists.contains(document.activeElement) && document.activeElement.dataset.focusKey;
        lists.replaceWith(next);
        lists = next;
        if (focusKey) lists.querySelector(`[data-focus-key="${CSS.escape(focusKey)}"]`)?.focus({ preventScroll: true });
        lastHTML = html;
      }
      refreshError.hidden = true;
    } catch (error) {
      lists.querySelectorAll(".loading-card").forEach((card) => card.remove());
      refreshError.textContent = `Unable to refresh published progress: ${error.message}`;
      refreshError.hidden = false;
    } finally {
      loading = false;
    }
  }

  refreshDashboard();
  const timer = setInterval(refreshDashboard, 15000);
  addEventListener("pagehide", () => clearInterval(timer), { once: true });
})();
