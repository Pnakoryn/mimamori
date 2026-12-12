// SPDX-License-Identifier: GPL-3.0-or-later
// A form that is being submitted cannot be submitted again: its submit button is disabled and
// says what it is doing: its data-busy text, else its own label with "…" ("Saving…" for a
// Save button; an icon-only button keeps its icon and aria-label). pageshow puts it back, so the back button
// shows a usable form. htmx buttons use hx-disabled-elt="this" instead; this script leaves
// the forms that htmx submits alone.
(function () {
  "use strict";
  var busy = [];
  // The working text of a button labelled label: "Save" and "Save …" say "Saving…", any
  // other label gets "…" ("Delete rule…"). "" (an icon-only button) keeps its content.
  function busyText(label) {
    if (!label) return "";
    if (label === "Save" || label.indexOf("Save ") === 0) return "Saving…";
    return /…$/.test(label) ? label : label + "…";
  }
  document.addEventListener("submit", function (ev) {
    var form = ev.target;
    if (!form || form.tagName !== "FORM" || ev.defaultPrevented) return;
    if (form.method.toLowerCase() !== "post" || form.hasAttribute("hx-post")) return;
    var b = ev.submitter || form.querySelector("button[type=submit], button:not([type]), input[type=submit]");
    if (!b || b.disabled || b.hasAttribute("hx-post")) return;
    // Disable after the browser has read the form: a disabled submitter is not sent.
    setTimeout(function () {
      var input = b.tagName === "INPUT";
      // A button may hold only an icon: keep its child nodes, not its text.
      busy.push({ el: b, label: input ? b.value : Array.from(b.childNodes) });
      var text = b.getAttribute("data-busy") || busyText((input ? b.value : b.textContent).trim());
      if (text) { if (input) b.value = text; else b.textContent = text; }
      b.disabled = true;
    }, 0);
  });
  window.addEventListener("pageshow", function () {
    busy.forEach(function (x) {
      if (x.el.tagName === "INPUT") x.el.value = x.label; else x.el.replaceChildren.apply(x.el, x.label);
      x.el.disabled = false;
    });
    busy = [];
  });
  // The flash lives in the address: drop it once shown, so a reload or a bookmark does not
  // show it again.
  var u = new URL(location.href);
  if (u.searchParams.has("msg") || u.searchParams.has("err")) {
    ["msg", "err", "at"].forEach(function (k) { u.searchParams.delete(k); });
    history.replaceState(null, "", u.pathname + u.search + u.hash);
  }
})();
