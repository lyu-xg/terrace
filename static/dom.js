/* Shared DOM and HTML helpers */
(function (root) {
  "use strict";

  const $ = (id) => document.getElementById(id);

  function escHtml(s) {
    return String(s ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  const api = { $, escHtml };
  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  } else {
    root.TerraceDOM = api;
  }
})(typeof window !== "undefined" ? window : globalThis);
