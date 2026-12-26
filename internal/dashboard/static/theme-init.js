// Applies the stored theme and sidebar before first paint (loaded synchronously
// in <head>; an inline script would be blocked by the dashboard's CSP).
try {
  var t = localStorage.getItem("stackfork-theme");
  if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
  var s = localStorage.getItem("stackfork-side");
  if (s === "names" || s === "icons") document.documentElement.dataset.side = s;
} catch (e) { /* storage unavailable: the OS theme applies */ }
