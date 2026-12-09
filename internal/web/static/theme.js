// Applies the saved colour theme before the page paints (so there is no flash). It is a separate,
// non-module script because the page's content security policy forbids inline scripts.
(function () {
  var saved = null;
  try {
    saved = localStorage.getItem("crux-theme");
  } catch (e) {}
  var dark = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
  document.documentElement.dataset.theme = saved === "light" || saved === "dark" ? saved : dark ? "dark" : "light";
})();
