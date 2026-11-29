// "?" help popovers, a disclosure pattern: the "?" button toggles its region
// (click, Enter, Space) and carries aria-expanded/aria-controls. CSS also shows
// it on hover. Esc closes and returns focus to the button; moving focus out of
// the widget closes a pinned popover. The popover keeps inside the viewport.
document.addEventListener("DOMContentLoaded", () => {
  const helps = [...document.querySelectorAll("[data-help]")];
  const shown = (h) => getComputedStyle(h.querySelector(".help-pop")).display !== "none";
  const place = (h) => {
    const pop = h.querySelector(".help-pop");
    pop.style.removeProperty("--help-shift");
    if (!shown(h) || matchMedia("(max-width: 640px)").matches) return;
    const r = pop.getBoundingClientRect();
    const over = r.right - (document.documentElement.clientWidth - 16);
    if (over > 0) pop.style.setProperty("--help-shift", -Math.min(over, r.left - 16) + "px");
  };
  const sync = () =>
    requestAnimationFrame(() => {
      for (const h of helps) {
        const open = shown(h);
        const toggle = h.querySelector(".help-toggle");
        if (toggle.getAttribute("aria-expanded") !== String(open)) {
          toggle.setAttribute("aria-expanded", String(open));
          if (open) place(h);
        }
      }
    });
  const close = (h) => {
    h.classList.remove("open");
    h.classList.add("closed");
  };
  for (const h of helps) {
    const toggle = h.querySelector(".help-toggle");
    toggle.addEventListener("click", (e) => {
      e.preventDefault();
      if (h.classList.contains("open")) {
        close(h);
      } else {
        for (const other of helps) if (other !== h) other.classList.remove("open");
        h.classList.remove("closed");
        h.classList.add("open");
      }
      sync();
    });
    h.addEventListener("mouseenter", () => {
      h.classList.remove("closed");
      sync();
    });
    h.addEventListener("mouseleave", () => {
      if (!h.contains(document.activeElement)) h.classList.remove("closed");
      sync();
    });
    h.addEventListener("focusout", (e) => {
      if (e.relatedTarget && !h.contains(e.relatedTarget)) {
        h.classList.remove("open");
        h.classList.remove("closed");
      }
      sync();
    });
  }
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    for (const h of helps) {
      if (!shown(h)) continue;
      close(h);
      if (h.contains(document.activeElement)) h.querySelector(".help-toggle").focus();
    }
    sync();
  });
  document.addEventListener("click", (e) => {
    for (const h of helps) if (!h.contains(e.target) && h.classList.contains("open")) close(h);
    sync();
  });
  sync();
});
