// SPDX-License-Identifier: GPL-3.0-or-later
// The bulk bar of the series list: its fieldset is disabled until a row is ticked, and says
// how many are. Without the script the page is served with the same state and a <noscript>
// copy of the buttons; the server refuses an empty selection either way.
(function () {
  "use strict";
  var bar = document.querySelector("fieldset[data-bulk]");
  var form = bar && bar.form;
  if (!form) return;
  var count = bar.querySelector("[data-bulk-count]");
  var sync = function () {
    var n = form.querySelectorAll("input[type=checkbox][name=series]:checked").length;
    bar.disabled = n === 0;
    if (count) count.textContent = n + " selected";
  };
  form.addEventListener("change", sync);
  sync();
})();
