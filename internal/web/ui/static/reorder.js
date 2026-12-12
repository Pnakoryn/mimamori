// SPDX-License-Identifier: GPL-3.0-or-later
// Drag-and-drop for the group priority list. Without this script the arrows of every row
// (plain form posts) do the same; with it, dropping a row posts the complete new order.
// The arrows replace the list with htmx, so the handlers listen on the document and
// look the list up at each event instead of binding to the rows of the first one.
(function () {
  "use strict";
  if (!document.getElementById("ranked")) return;
  document.documentElement.classList.add("js");
  Array.prototype.forEach.call(document.querySelectorAll(".js-only"), function (e) { e.hidden = false; });

  var dragged = null;
  // row is the list item of the ranked list that holds the event's target, or null.
  function row(ev) {
    return ev.target instanceof Element ? ev.target.closest("#ranked > li") : null;
  }
  // Only the handle starts a drag, so the buttons and text stay usable.
  function arm(ev) {
    var li = row(ev);
    if (li && ev.target.closest(".grip")) li.draggable = true;
  }
  document.addEventListener("mousedown", arm);
  document.addEventListener("touchstart", arm, { passive: true });
  document.addEventListener("dragstart", function (ev) {
    var li = row(ev);
    if (!li) return;
    dragged = li;
    li.classList.add("dragging");
    ev.dataTransfer.effectAllowed = "move";
    ev.dataTransfer.setData("text/plain", li.getAttribute("data-group"));
  });
  document.addEventListener("dragend", function (ev) {
    var li = row(ev);
    if (!li) return;
    li.classList.remove("dragging");
    li.draggable = false;
    dragged = null;
  });
  document.addEventListener("dragover", function (ev) {
    var li = row(ev);
    if (!dragged || !li || dragged === li) return;
    ev.preventDefault();
    var box = li.getBoundingClientRect();
    var after = ev.clientY > box.top + box.height / 2;
    li.parentNode.insertBefore(dragged, after ? li.nextSibling : li);
  });
  document.addEventListener("drop", function (ev) {
    var li = row(ev);
    if (!dragged || !li) return;
    ev.preventDefault();
    var list = li.parentNode;
    var form = document.getElementById(list.getAttribute("data-form"));
    if (!form) return;
    Array.prototype.forEach.call(list.children, function (r) {
      var input = document.createElement("input");
      input.type = "hidden";
      input.name = "group";
      input.value = r.getAttribute("data-group");
      form.appendChild(input);
    });
    form.submit();
  });
})();
