// SPDX-License-Identifier: GPL-3.0-or-later
// The dashboard's status block asks /ui/health every 60 s (htmx "every 60s"), but not while the
// tab is hidden: the request is cancelled then (a trigger filter would need eval, which the CSP
// forbids). When the tab becomes visible and the last answer is older than 60 s, it asks once
// through the "refresh" trigger.
(function () {
  "use strict";
  var last = 0;
  // A status block rendered fresh has no "load" trigger: its answer is as old as the page.
  document.addEventListener("DOMContentLoaded", function () {
    var el = document.getElementById("status");
    var t = el && el.getAttribute("hx-trigger");
    if (t && t.indexOf("load") < 0) last = Date.now();
  });
  function isHealth(e) {
    var p = e.detail && e.detail.pathInfo && e.detail.pathInfo.requestPath;
    return typeof p === "string" && p.indexOf("/ui/health") === 0;
  }
  document.addEventListener("htmx:beforeRequest", function (e) {
    if (isHealth(e) && document.hidden) e.preventDefault();
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    if (isHealth(e) && e.detail.successful) last = Date.now();
  });
  document.addEventListener("visibilitychange", function () {
    var el = document.getElementById("status");
    if (document.hidden || !el || Date.now() - last < 60000) return;
    htmx.trigger(el, "refresh");
  });
})();
