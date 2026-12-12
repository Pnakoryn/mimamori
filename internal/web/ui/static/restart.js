// SPDX-License-Identifier: GPL-3.0-or-later
// Every restart form of the page (the pending-restart notice under the Settings tabs, Advanced's
// Server panel, the dashboard, the setup wizard): POST /api/restart, then poll GET /healthz every
// second for up to 60 s and reload (at the new listen address when it changed, keeping the
// scheme). An element with data-restarting (the wizard after "Finish setup", whose request
// already started the restart) only waits and then opens its data-next.
(function () {
  "use strict";
  function target(el) {
    var listen = el.dataset.listen, next = el.dataset.next;
    if (!listen) return next ? location.origin + next : location.href;
    var i = listen.lastIndexOf(":");
    var host = listen.slice(0, i), port = listen.slice(i + 1);
    if (host === "" || host === "0.0.0.0" || host === "[::]" || host === "::") host = location.hostname;
    return location.protocol + "//" + host + ":" + port + (next || location.pathname);
  }
  function poll(el, deadline, base) {
    if (Date.now() > deadline) { location.href = base + (el.dataset.next || location.pathname); return; }
    fetch(base + "/healthz", { cache: "no-store", mode: "no-cors" }).then(function () {
      location.href = target(el);
    }, function () {
      setTimeout(function () { poll(el, deadline, base); }, 1000);
    });
  }
  // Wait a moment so the old process is gone before the first poll.
  function wait(el) {
    var t = new URL(target(el));
    setTimeout(function () { poll(el, Date.now() + 60000, t.origin); }, 1000);
  }
  document.querySelectorAll("[data-restarting]").forEach(wait);
  document.querySelectorAll('form[action="/api/restart"]').forEach(function (form) {
    var status = form.querySelector('[role="status"]');
    var button = form.querySelector('button[type="submit"]');
    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      button.disabled = true;
      status.textContent = "Restarting...";
      fetch("/api/restart", { method: "POST", headers: { "X-CSRF-Token": form.dataset.csrf } }).then(function (r) {
        if (r.status !== 202) {
          return r.text().then(function (t) { status.textContent = "Restart failed: " + t; button.disabled = false; });
        }
        wait(form);
      }, function () { status.textContent = "Restart failed: no answer."; button.disabled = false; });
    });
  });
})();
