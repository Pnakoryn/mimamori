// SPDX-License-Identifier: GPL-3.0-or-later
// "Select all": <input type="checkbox" data-select-all="name" hidden> ticks every checkbox of that
// name in its form. Without the script the box stays hidden and the rows are ticked one by one.
(function () {
  "use strict";
  Array.prototype.forEach.call(document.querySelectorAll("input[data-select-all]"), function (all) {
    var form = all.form;
    if (!form) return;
    var name = all.getAttribute("data-select-all");
    var boxes = function () { return Array.prototype.slice.call(form.querySelectorAll("input[type=checkbox]")).filter(function (b) { return b.name === name; }); };
    all.closest("label").hidden = false;
    all.addEventListener("change", function () {
      boxes().forEach(function (b) { b.checked = all.checked; });
    });
  });
})();
