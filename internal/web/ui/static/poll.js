// SPDX-License-Identifier: GPL-3.0-or-later
// Polls the dashboard's live block: sends the htmx event "poll" to the element with
// data-poll every data-poll seconds, and not at all while the tab is hidden. The answer
// replaces the element and carries the next interval. htmx's own "every 15s [filter]" needs
// eval, which the CSP forbids.
(function () {
  "use strict";
  var timer = 0;
  var last = Date.now();
  function target() { return document.querySelector("[data-poll]"); }
  function seconds(el) { return Math.max(5, Number(el.dataset.poll) || 60); }
  function fire() {
    var el = target();
    if (!el || document.hidden) return;
    last = Date.now();
    el.dispatchEvent(new Event("poll"));
  }
  // schedule waits out the rest of the current interval, counted from the last poll.
  function schedule() {
    clearTimeout(timer);
    var el = target();
    if (!el || document.hidden) return;
    timer = setTimeout(fire, Math.max(0, last + seconds(el) * 1000 - Date.now()));
  }
  document.addEventListener("visibilitychange", schedule);
  // Every answer, a failed one too, starts the next interval.
  document.addEventListener("htmx:afterSettle", schedule);
  document.addEventListener("htmx:afterRequest", schedule);
  schedule();
})();
