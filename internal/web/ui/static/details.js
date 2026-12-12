// SPDX-License-Identifier: GPL-3.0-or-later
// Engine details sit in collapsed <details> blocks (docs/adr/0006-simple-to-run.md §8). A link or
// a form that returns to an anchor inside one ("/series/3#aliases") opens the blocks around it.
(function () {
  "use strict";
  function reveal() {
    var id = decodeURIComponent(location.hash.slice(1));
    var el = id && document.getElementById(id);
    for (; el; el = el.parentElement) {
      if (el.tagName === "DETAILS") el.open = true;
    }
  }
  reveal();
  window.addEventListener("hashchange", reveal);
})();
