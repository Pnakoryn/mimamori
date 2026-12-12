// SPDX-License-Identifier: GPL-3.0-or-later
// Copy buttons: <button data-copy="id-of-element" data-copy-say="id-of-feedback" hidden> puts that
// element's text on the clipboard. Without the script (or without a clipboard) the text is still on
// the page to select. The feedback element (role="status", empty at load, right after the button)
// says whether it worked; the button keeps its label, since a button's text is not announced.
// navigator.clipboard is missing over plain HTTP on the LAN, so execCommand stays as the fallback.
(function () {
  "use strict";
  // VoiceOver skips a message equal to the last one, even after the region was emptied: a repeat
  // gets a no-break space, which is not read aloud.
  var nbsp = String.fromCharCode(160);
  var last = "";
  Array.prototype.forEach.call(document.querySelectorAll("button[data-copy]"), function (b) {
    var src = document.getElementById(b.getAttribute("data-copy"));
    if (!src) return;
    var say = document.getElementById(b.getAttribute("data-copy-say"));
    var timer = 0;
    var tell = function (text) {
      if (!say) return;
      if (text === last) text += nbsp;
      last = text;
      clearTimeout(timer);
      say.textContent = text;
      timer = setTimeout(function () { say.textContent = ""; }, 5000);
    };
    var done = function () { tell("Copied"); };
    var failed = function () { tell("Copy failed: select the token and copy it"); };
    b.hidden = false;
    b.addEventListener("click", function () {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(src.textContent.trim()).then(done, failed);
        return;
      }
      var r = document.createRange();
      r.selectNodeContents(src);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(r);
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
      if (ok) done(); else failed();
    });
  });
})();
