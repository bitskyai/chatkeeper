// Shows each <time datetime> tooltip in the browser's own time zone and
// locale; the server-rendered tooltip is the fallback without JavaScript.
(() => {
  const localize = (root) => {
    for (const el of root.querySelectorAll("time[datetime]")) {
      const d = new Date(el.getAttribute("datetime"));
      if (!isNaN(d)) el.title = d.toLocaleString(undefined, { dateStyle: "full", timeStyle: "long" });
    }
  };
  document.addEventListener("DOMContentLoaded", () => localize(document));
  document.addEventListener("htmx:afterSettle", (e) => localize(e.target || document));
})();
