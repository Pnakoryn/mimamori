// SPDX-License-Identifier: GPL-3.0-or-later
// The Test dropdown of a rule condition lists only the tests that fit the chosen field. The
// server renders the same list for a saved row; this keeps it in step while the field changes.
// "Add a condition" copies the empty row of <template id="cond-row"> to the end of the table
// and moves the focus to its field. Without scripts the button stays hidden and the form
// always ends with one spare empty row.
(function () {
  "use strict";
  function sync(row) {
    var field = row.querySelector('select[name="cond_field"]');
    var op = row.querySelector('select[name="cond_op"]');
    if (!field || !op) return;
    var labels = {};
    try { labels = JSON.parse(op.dataset.opLabels || "{}"); } catch (e) { labels = {}; }
    var chosen = field.options[field.selectedIndex];
    var list = (chosen && chosen.value ? chosen.dataset.ops : op.dataset.allOps) || "";
    var ops = list.split(" ").filter(Boolean);
    var current = op.value;
    op.textContent = "";
    ops.forEach(function (name) {
      var o = document.createElement("option");
      o.value = name;
      o.textContent = labels[name] || name;
      if (name === current) o.selected = true;
      op.appendChild(o);
    });
  }
  function watch(row) {
    var field = row.querySelector('select[name="cond_field"]');
    if (field) field.addEventListener("change", function () { sync(row); });
  }
  document.querySelectorAll("table.conds tbody tr").forEach(watch);

  var add = document.getElementById("add-cond");
  var tpl = document.getElementById("cond-row");
  var body = document.querySelector("table.conds tbody");
  if (!add || !tpl || !body) return;
  add.hidden = false;
  add.addEventListener("click", function () {
    var row = tpl.content.querySelector("tr").cloneNode(true);
    body.appendChild(row);
    watch(row);
    var field = row.querySelector('select[name="cond_field"]');
    if (field) field.focus();
  });
})();
