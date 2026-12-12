// SPDX-License-Identifier: GPL-3.0-or-later
// Unsaved input: a page with forms (the setup wizard, every Settings page, the rule editor)
// asks before it is left while a form's input has not been saved. A form's input is unsaved
// when a field differs from the value the page was loaded with. On the setup wizard a "Continue"
// (any element with data-continue) asks too, once: after "OK" the page is left without asking
// again. A submit of any form of the page leaves it on purpose (saving that form, or discarding
// another one, as "Delete rule" does), so it never asks; without a prompt after a submit, the
// busy submit button (submit.js) cannot be stranded on a cancelled navigation. Without
// JavaScript nothing asks, and the server behaves the same.
(function () {
  "use strict";
  // A single select starts on its first option marked selected, else on its first option
  // (index 0): that is what the browser shows for a page that marks none.
  function defaultIndex(sel) {
    for (var j = 0; j < sel.options.length; j++) {
      if (sel.options[j].defaultSelected) return j;
    }
    return sel.options.length ? 0 : -1;
  }
  function changed(form) {
    for (var i = 0; i < form.elements.length; i++) {
      var el = form.elements[i];
      if (el.type === "hidden" || el.type === "submit" || el.type === "button" || el.disabled) continue;
      if (el.type === "checkbox" || el.type === "radio") {
        if (el.checked !== el.defaultChecked) return true;
      } else if (el.tagName === "SELECT" && el.multiple) {
        for (var j = 0; j < el.options.length; j++) {
          if (el.options[j].selected !== el.options[j].defaultSelected) return true;
        }
      } else if (el.tagName === "SELECT") {
        if (el.selectedIndex !== defaultIndex(el)) return true;
      } else if (el.value !== el.defaultValue) {
        return true;
      }
    }
    return false;
  }
  // leaving: the page is being left on purpose (a form submit, or a confirmed Continue).
  var leaving = false;
  document.addEventListener("submit", function (ev) {
    // htmx and other scripts cancel the submit they handle themselves: no navigation follows.
    if (!ev.defaultPrevented) leaving = true;
  });
  window.addEventListener("pageshow", function () { leaving = false; });
  window.addEventListener("beforeunload", function (ev) {
    if (leaving) return;
    var forms = document.querySelectorAll("main form");
    for (var i = 0; i < forms.length; i++) {
      if (changed(forms[i])) {
        ev.preventDefault();
        ev.returnValue = "";
        return;
      }
    }
  });
  document.addEventListener("click", function (ev) {
    var t = ev.target.closest && ev.target.closest("[data-continue]");
    if (!t) return;
    var own = t.form || null;
    var forms = document.querySelectorAll("main form");
    for (var i = 0; i < forms.length; i++) {
      if (forms[i] !== own && changed(forms[i])) {
        if (window.confirm("This step has input you have not saved. Continue without saving it?")) leaving = true;
        else ev.preventDefault();
        return;
      }
    }
  });
})();
