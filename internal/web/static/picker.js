// Custom emoji images that fail to load (blocked, expired or missing) are
// replaced by their :name: text so no broken image is shown.
const emojiFallback = (img) => {
  const text = document.createElement("span");
  text.className = "emoji-text";
  text.textContent = img.alt || "";
  img.replaceWith(text);
};
document.addEventListener("error", (e) => {
  if (e.target instanceof HTMLImageElement && e.target.matches("img[data-emoji]")) emojiFallback(e.target);
}, true);
document.addEventListener("DOMContentLoaded", () => {
  for (const img of document.querySelectorAll("img[data-emoji]")) {
    if (img.complete && img.naturalWidth === 0) emojiFallback(img);
  }
});

// Progressive enhancement for the reaction picker: search, category tabs and a
// live list of selected emoji. Without JavaScript the grid of checkboxes works.
document.addEventListener("DOMContentLoaded", () => {
  for (const picker of document.querySelectorAll("[data-picker]")) {
    const search = picker.querySelector("[data-picker-search]");
    const tabs = picker.querySelector("[data-picker-tabs]");
    const selected = picker.querySelector("[data-picker-selected]");
    const items = [...picker.querySelectorAll("label.emoji")];
    search.hidden = false;
    tabs.hidden = false;
    const render = () => {
      selected.textContent = "";
      for (const item of items) {
        const box = item.querySelector("input");
        if (!box.checked) continue;
        const chip = document.createElement("span");
        chip.className = "chip";
        chip.textContent = (item.querySelector(".glyph").textContent || "") + " :" + box.value + ":";
        selected.append(chip, " ");
      }
      if (!selected.textContent) selected.textContent = "none yet";
    };
    search.addEventListener("input", () => {
      const q = search.value.trim().toLowerCase().replaceAll(":", "");
      for (const item of items) item.hidden = q !== "" && !item.dataset.keywords.includes(q);
      for (const section of picker.querySelectorAll("[data-group-section]")) {
        section.hidden = ![...section.querySelectorAll("label.emoji")].some((i) => !i.hidden);
      }
    });
    search.addEventListener("keydown", (e) => {
      if (e.key !== "Enter") return;
      e.preventDefault();
      const first = items.find((i) => !i.hidden);
      if (first) { first.querySelector("input").checked = true; render(); }
    });
    for (const tab of tabs.querySelectorAll("[data-group]")) {
      tab.addEventListener("click", () => {
        const section = [...picker.querySelectorAll("[data-group-section]")].find((s) => s.dataset.groupSection === tab.dataset.group);
        if (section) section.scrollIntoView({ block: "nearest" });
      });
    }
    picker.addEventListener("change", render);
    render();
  }
});

// Copy buttons: data-copy names the element whose text is copied. Falls back to
// selecting the text where the Clipboard API is unavailable (plain-HTTP servers).
document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-copy]");
  if (!button) return;
  const source = document.getElementById(button.dataset.copy);
  if (!source) return;
  const label = button.textContent;
  try {
    await navigator.clipboard.writeText(source.textContent);
    button.textContent = "Copied ✓";
  } catch {
    const range = document.createRange();
    range.selectNodeContents(source);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    button.textContent = "Selected · press Ctrl/⌘+C";
  }
  setTimeout(() => { button.textContent = label; }, 2000);
});

// ---------------------------------------------------------------------------
// Pickers of the Workflow editor (design §2.3): an emoji picker laid out like
// the chat app's own and a people picker with People and Apps & bots. Both read only
// the local copy through /api/emoji and /api/people; "Refresh list" asks
// for a new read with POST /api/facts/refresh. Each raises the DOM event
// ck:pick {name, value, label} on its element when the choice changes.
(() => {
  const lists = new Map(); // url -> Promise of the parsed JSON
  const load = (url, fresh) => {
    if (fresh || !lists.has(url)) {
      lists.set(url, fetch(url, {headers: {"Accept": "application/json"}, credentials: "same-origin"})
        .then((r) => r.ok ? r.json() : Promise.reject(new Error("ChatKeeper could not read the list.")))
        .catch((e) => { lists.delete(url); throw e; }));
    }
    return lists.get(url);
  };
  const csrfFor = (el) => {
    const input = el.closest("form")?.querySelector("input[name=csrf]") || document.querySelector("input[name=csrf]");
    return input ? input.value : "";
  };
  const refresh = async (el, workspace, kind) => {
    const body = new URLSearchParams({workspace, kind, csrf: csrfFor(el)});
    const r = await fetch("/api/facts/refresh", {method: "POST", body, credentials: "same-origin"});
    const doc = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(doc.problem || "The list could not be read again. Try again in a minute.");
  };
  const el = (tag, props = {}, ...children) => {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(props)) {
      if (k === "dataset") Object.assign(node.dataset, v);
      else if (k in node && typeof v !== "string") node[k] = v;
      else node.setAttribute(k, v);
    }
    node.append(...children.filter((c) => c !== null && c !== undefined));
    return node;
  };
  const pick = (target, name, value, label) => {
    target.dispatchEvent(new CustomEvent("ck:pick", {bubbles: true, detail: {name, value, label}}));
  };
  // A popover stays open until Esc, a pick or a click elsewhere.
  let open = null;
  const close = (focus) => {
    if (!open) return;
    const {pop, button} = open;
    open = null;
    pop.hidden = true;
    button.setAttribute("aria-expanded", "false");
    if (focus) button.focus();
  };
  document.addEventListener("pointerdown", (e) => {
    if (open && !open.pop.contains(e.target) && !open.button.contains(e.target)) close(false);
  });
  const place = (pop, button) => {
    pop.hidden = false;
    const r = button.getBoundingClientRect();
    const width = pop.offsetWidth, height = pop.offsetHeight;
    const left = Math.max(8, Math.min(window.scrollX + r.left, window.scrollX + document.documentElement.clientWidth - width - 8));
    const below = r.bottom + height + 8 <= window.innerHeight || r.top < height + 8;
    pop.style.left = left + "px";
    pop.style.top = (below ? window.scrollY + r.bottom + 4 : window.scrollY + r.top - height - 4) + "px";
  };
  // Arrow keys move through the visible items of a grid or list.
  const arrows = (e, items, columns) => {
    const visible = items.filter((i) => !i.hidden && i.offsetParent !== null);
    const at = visible.indexOf(document.activeElement);
    const step = {ArrowRight: 1, ArrowLeft: -1, ArrowDown: columns, ArrowUp: -columns}[e.key];
    if (step === undefined || !visible.length) return false;
    e.preventDefault();
    if (at < 0) { visible[0].focus(); return true; }
    const next = at + step;
    if (next < 0) return "top";
    visible[Math.min(next, visible.length - 1)].focus();
    return true;
  };

  // ------------------------------------------------------------------ emoji
  const groupIcons = {
    "Frequently used": "🕘", "Smileys & Emotion": "😀", "People & Body": "👋", "Animals & Nature": "🌿",
    "Food & Drink": "🍔", "Travel & Places": "✈️", "Activities": "⚽", "Objects": "💡", "Symbols": "☮️", "Flags": "🏁", "Custom": "◆",
  };
  const groupTitle = (g) => g === "Custom" ? "Custom emoji" : g;
  const defaults = ["file_cabinet", "white_check_mark", "eyes", "wastebasket", "inbox_tray"];
  const recentKey = (ws) => "ck:emoji:used:" + ws;
  const remember = (ws, name) => {
    try {
      const used = JSON.parse(localStorage.getItem(recentKey(ws)) || "{}");
      used[name] = (used[name] || 0) + 1;
      localStorage.setItem(recentKey(ws), JSON.stringify(used));
    } catch { /* storage may be off; frequent emoji then come from the workflow only */ }
  };
  // Frequently used: the emoji in this workflow, then the ones picked most
  // in this browser, then a few that suit a workflow. The platform has no API for
  // a person's frequent emoji, so none of this is claimed to be theirs.
  const frequent = (ws, byName) => {
    const out = [];
    const add = (n) => { if (n && byName.has(n) && !out.includes(n) && out.length < 18) out.push(n); };
    for (const input of document.querySelectorAll("[data-emoji-picker] [data-ep-value]")) add(input.value);
    try {
      const used = JSON.parse(localStorage.getItem(recentKey(ws)) || "{}");
      Object.entries(used).sort((a, b) => b[1] - a[1]).forEach(([n]) => add(n));
    } catch { /* see remember */ }
    defaults.forEach(add);
    return out;
  };
  const face = (e) => e.glyph ? document.createTextNode(e.glyph)
    : e.image ? el("img", {src: e.image, alt: ":" + e.name + ":", loading: "lazy", width: "22", height: "22", dataset: {emoji: ""}})
    : el("span", {class: "emoji-text"}, ":" + e.name + ":");
  // Search ranks like the chat app does: every word typed must match the
  // name or the start of a keyword, and the closest matches come first:
  // "cab" puts file_cabinet first, "recycling" finds recycle.
  const wordScore = (e, w) => {
    if (e.name === w) return 0;
    if (e.name.startsWith(w)) return 1;
    if (e.name.split(/[_-]/).some((p) => p.startsWith(w))) return 2;
    if (e.keywords.includes(w)) return 3;
    if (e.keywords.some((k) => k.startsWith(w))) return 4;
    if (e.name.includes(w)) return 5;
    return -1;
  };
  const rank = (items, words, boost) => {
    const out = [];
    items.forEach((e, i) => {
      let score = 0;
      for (const w of words) {
        const s = wordScore(e, w);
        if (s < 0) return;
        score += s;
      }
      out.push({e, score: score - (boost.has(e.name) ? 0.5 : 0), i});
    });
    out.sort((a, b) => a.score - b.score || a.e.name.length - b.e.name.length || a.i - b.i);
    return out.map((r) => r.e);
  };

  // One popover per workspace, built once and reused by every emoji field.
  const emojiPops = new Map();
  const emojiPop = (ws) => {
    if (emojiPops.has(ws)) return emojiPops.get(ws);
    const search = el("input", {type: "search", class: "ep-search", placeholder: "Search all emoji", "aria-label": "Search all emoji", autocomplete: "off"});
    const tabs = el("nav", {class: "ep-tabs", "aria-label": "Emoji categories"});
    const scroll = el("div", {class: "ep-scroll"});
    const status = el("p", {class: "ep-status muted", role: "status"});
    const previewFace = el("span", {class: "ep-preview-face", "aria-hidden": "true"});
    const previewName = el("span", {class: "ep-preview-name"});
    const problem = el("p", {class: "ep-pop-problem", role: "alert", hidden: true});
    const pop = el("div", {class: "ep-pop", role: "dialog", "aria-label": "Choose an emoji", hidden: true},
      search, problem, tabs, scroll, status, el("div", {class: "ep-preview"}, previewFace, previewName));
    document.body.append(pop);
    const state = {pop, search, tabs, scroll, status, problem, previewFace, previewName, items: [], byName: new Map(), buttons: new Map(), freq: null, owner: null, ws};

    const item = (e) => el("button", {type: "button", class: "ep-item", title: ":" + e.name + ":", "aria-label": e.name.replaceAll("_", " "), dataset: {name: e.name}}, face(e));
    const preview = (e) => {
      state.previewFace.replaceChildren(face(e));
      state.previewName.textContent = ":" + e.name + ":";
    };
    const build = (list) => {
      state.items = list;
      state.byName = new Map(list.map((e) => [e.name, e]));
      state.buttons = new Map();
      const groups = new Map();
      for (const e of list) {
        const g = e.group || "Other";
        if (!groups.has(g)) groups.set(g, []);
        groups.get(g).push(e);
      }
      // The usual order: standard categories as the table gives them, custom last.
      const order = [...groups.keys()].filter((g) => g !== "Custom");
      if (groups.has("Custom")) order.push("Custom");
      const sections = [], tabButtons = [];
      const section = (g, entries, extra) => {
        const grid = el("div", {class: "ep-grid", role: "group", "aria-label": groupTitle(g)});
        const frag = document.createDocumentFragment();
        for (const e of entries) {
          const b = item(e);
          frag.append(b);
          if (g !== "Frequently used") state.buttons.set(e.name, b);
        }
        grid.append(frag);
        const s = el("section", {class: "ep-section", dataset: {group: g}}, el("h4", {}, groupTitle(g)), grid, extra);
        sections.push(s);
        tabButtons.push(el("button", {type: "button", class: "ep-tab", title: groupTitle(g), "aria-label": groupTitle(g), dataset: {group: g}}, groupIcons[g] || "•"));
        return s;
      };
      const freqNames = frequent(ws, state.byName);
      state.freq = section("Frequently used", freqNames.map((n) => state.byName.get(n)));
      state.results = el("section", {class: "ep-section ep-results", hidden: true, dataset: {group: "Search results"}}, el("h4", {}, "Search results"), el("div", {class: "ep-grid", role: "group", "aria-label": "Search results"}));
      for (const g of order) section(g, groups.get(g));
      const refreshButton = el("button", {type: "button", class: "ep-refresh secondary", dataset: {epRefresh: ""}}, "Refresh list");
      const tail = el("p", {class: "ep-tail muted"}, "Added an emoji recently? ", refreshButton);
      if (!list.length) {
        state.scroll.replaceChildren(el("p", {class: "ep-empty muted"}, "No emoji to show yet. They appear once your workspace is connected. "), tail);
      } else {
        state.scroll.replaceChildren(state.results, ...sections, el("p", {class: "ep-empty muted", hidden: true, dataset: {epNone: ""}}, "No emoji match. Try another word."), tail);
      }
      state.tabs.replaceChildren(...tabButtons);
      if (list.length) preview(state.byName.get(freqNames[0]) || list[0]);
    };
    const filter = () => {
      const q = state.search.value.trim().toLowerCase().replaceAll(":", "");
      const words = q.split(/\s+/).filter(Boolean);
      for (const s of state.scroll.querySelectorAll(".ep-section")) s.hidden = q !== "" ? s !== state.results : s === state.results;
      let found = [];
      if (q && state.results) {
        const boost = new Set(frequent(ws, state.byName));
        found = rank(state.items, words, boost).slice(0, 180);
        state.results.querySelector(".ep-grid").replaceChildren(...found.map(item));
        state.results.hidden = found.length === 0;
      }
      const none = state.scroll.querySelector("[data-ep-none]");
      if (none) none.hidden = q === "" || found.length > 0;
      state.scroll.scrollTop = 0;
      if (found.length) preview(found[0]);
      if (state.mark) state.mark();
    };
    const visibleItems = () => [...state.scroll.querySelectorAll(".ep-item")].filter((b) => !b.hidden && !b.closest("section").hidden);
    const columns = () => {
      const grid = state.scroll.querySelector(".ep-grid");
      return grid ? getComputedStyle(grid).gridTemplateColumns.split(" ").length : 9;
    };
    const choose = (name) => {
      const picker = state.owner;
      if (!picker || !state.byName.has(name)) return;
      if (picker.excluded().has(name)) {
        state.problem.textContent = picker.why;
        state.problem.hidden = false;
        return;
      }
      picker.set(state.byName.get(name));
      remember(ws, name);
      close(true);
    };

    search.addEventListener("input", filter);
    search.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        const first = visibleItems()[0];
        if (first) choose(first.dataset.name);
      } else if (e.key === "ArrowDown") {
        e.preventDefault();
        visibleItems()[0]?.focus();
      }
    });
    scroll.addEventListener("click", async (e) => {
      const item = e.target.closest(".ep-item");
      if (item) { choose(item.dataset.name); return; }
      if (e.target.closest("[data-ep-refresh]")) {
        status.textContent = "Reading the list again…";
        try {
          await refresh(pop, ws, "emoji");
          build(await load("/api/emoji?workspace=" + encodeURIComponent(ws), true));
          filter();
          mark();
          status.textContent = "List updated.";
        } catch (err) {
          status.textContent = err.message;
        }
      }
    });
    scroll.addEventListener("focusin", (e) => {
      const item = e.target.closest(".ep-item");
      if (item && state.byName.has(item.dataset.name)) preview(state.byName.get(item.dataset.name));
    });
    scroll.addEventListener("pointerover", (e) => {
      const item = e.target.closest(".ep-item");
      if (item && state.byName.has(item.dataset.name)) preview(state.byName.get(item.dataset.name));
    });
    tabs.addEventListener("click", (e) => {
      const tab = e.target.closest(".ep-tab");
      if (!tab) return;
      if (search.value) { search.value = ""; filter(); }
      const s = [...scroll.querySelectorAll(".ep-section")].find((x) => x.dataset.group === tab.dataset.group);
      if (s) scroll.scrollTop = s.offsetTop - scroll.offsetTop;
    });
    pop.addEventListener("keydown", (e) => {
      if (e.key === "Escape") { e.preventDefault(); close(true); return; }
      if (e.target.closest(".ep-item")) {
        if (arrows(e, visibleItems(), columns()) === "top") search.focus();
      }
    });
    // Emoji that must differ from the field's own are shown faded.
    const mark = () => {
      for (const b of pop.querySelectorAll(".ep-item[aria-disabled]")) { b.removeAttribute("aria-disabled"); b.classList.remove("ep-taken"); }
      if (!state.owner) return;
      for (const name of state.owner.excluded()) {
        for (const b of pop.querySelectorAll(`.ep-item[data-name="${CSS.escape(name)}"]`)) {
          b.setAttribute("aria-disabled", "true");
          b.classList.add("ep-taken");
        }
      }
      for (const b of pop.querySelectorAll(".ep-item[aria-current]")) b.removeAttribute("aria-current");
      for (const b of pop.querySelectorAll(`.ep-item[data-name="${CSS.escape(state.owner.value())}"]`)) b.setAttribute("aria-current", "true");
    };
    state.mark = mark;
    state.ready = load("/api/emoji?workspace=" + encodeURIComponent(ws)).then(build, (err) => {
      scroll.replaceChildren(el("p", {class: "ep-empty muted"}, err.message));
    });
    state.show = async (picker) => {
      state.owner = picker;
      state.problem.hidden = true;
      search.value = "";
      await state.ready;
      // Frequently used follows the workflow's current emoji.
      if (state.items.length) {
        const fresh = frequent(ws, state.byName);
        const grid = state.freq.querySelector(".ep-grid");
        grid.replaceChildren(...fresh.map((n) => item(state.byName.get(n))));
      }
      filter();
      mark();
    };
    emojiPops.set(ws, state);
    return state;
  };

  const emojiPicker = (root) => {
    const input = root.querySelector("[data-ep-value]");
    const button = root.querySelector("[data-ep-open]");
    const glyph = root.querySelector("[data-ep-glyph]");
    const name = root.querySelector("[data-ep-name]");
    const problem = root.querySelector("[data-ep-problem]");
    const ws = root.dataset.workspace || "";
    // What the field is for ("Waiting emoji: "), kept in its name when the emoji changes.
    const what = /^([^:]+: )/.exec(button.getAttribute("aria-label") || "")?.[1] || "";
    const fixed = new Set((root.dataset.exclude || "").split(/\s+/).filter(Boolean));
    // An excluded name that is another emoji field's value follows that
    // field when it changes, so the rule "the emoji must differ" stays true.
    const scope = root.closest("form") || document;
    const linked = [...scope.querySelectorAll("[data-emoji-picker]")].filter((o) => o !== root && fixed.has(o.querySelector("[data-ep-value]").value));
    const linkedNames = new Set(linked.map((o) => o.querySelector("[data-ep-value]").value));
    const picker = {
      why: root.dataset.excludeWhy,
      value: () => input.value,
      excluded: () => {
        const out = new Set([...fixed].filter((n) => !linkedNames.has(n)));
        for (const o of linked) out.add(o.querySelector("[data-ep-value]").value);
        out.delete("");
        return out;
      },
      set: (e) => {
        input.value = e.name;
        glyph.replaceChildren(face(e));
        name.textContent = e.name;
        button.setAttribute("aria-label", what + ":" + e.name + ":, change");
        problem.hidden = true;
        pick(root, input.name, e.name, e.glyph || ":" + e.name + ":");
      },
    };
    root.ckPicker = picker;
    if (input.value) {
      load("/api/emoji?workspace=" + encodeURIComponent(ws)).then((list) => {
        const e = list.find((x) => x.name === input.value);
        if (e) glyph.replaceChildren(face(e));
      }, () => {});
    }
    button.addEventListener("click", async () => {
      if (open && open.button === button) { close(true); return; }
      close(false);
      const state = emojiPop(ws);
      open = {pop: state.pop, button};
      button.setAttribute("aria-expanded", "true");
      place(state.pop, button);
      state.search.focus();
      await state.show(picker);
      if (open && open.button === button) place(state.pop, button);
    });
  };

  // ----------------------------------------------------------------- people
  const peoplePicker = (root) => {
    const ws = root.dataset.workspace || "";
    const fieldName = root.dataset.name;
    const chosen = root.querySelector("[data-pp-chosen]");
    const button = root.querySelector("[data-pp-open]");
    const warnings = root.querySelector("[data-pp-warnings]");
    const url = "/api/people?workspace=" + encodeURIComponent(ws);
    let people = new Map(); // id -> {id, label, kind, badge}
    let pop = null;
    const ids = () => [...chosen.querySelectorAll("input[type=hidden]")].map((i) => i.value);
    const labelOf = (id) => people.get(id)?.label || "Someone chosen earlier";
    const chip = (id) => {
      const p = people.get(id);
      return el("li", {class: "pp-chip", dataset: {id}},
        el("input", {type: "hidden", name: fieldName, value: id}),
        el("span", {class: "pp-label", dataset: {ppLabel: ""}}, labelOf(id)),
        p?.kind === "bot" ? el("span", {class: "pp-badge"}, p.badge || "APP") : null,
        el("button", {type: "button", class: "pp-remove", "aria-label": "Remove " + labelOf(id), dataset: {ppRemove: ""}}, "×"));
    };
    // Choosing an app or bot lets it delete: say so, every time it is listed.
    const warn = () => {
      const bots = ids().map((id) => people.get(id)).filter((p) => p && p.kind === "bot");
      const sentence = (p) => el("p", {class: "pp-warning"},
        el("strong", {}, p.label), " will be able to save ", el("em", {}, "and delete"), " threads by reacting. Only add apps you control.");
      warnings.replaceChildren(...bots.map(sentence));
      // Said again inside the open list, which covers the field.
      if (pop) pop.ckWarn.replaceChildren(...bots.map(sentence));
    };
    const render = (list) => {
      const current = ids();
      chosen.replaceChildren(...list.map(chip));
      warn();
      if (list.join(" ") !== current.join(" ")) {
        pick(root, fieldName, list, list.map(labelOf).join(", "));
      }
    };
    const relabel = () => {
      for (const li of chosen.querySelectorAll(".pp-chip")) li.replaceWith(chip(li.dataset.id));
      warn();
    };
    load(url).then((list) => { people = new Map(list.map((p) => [p.id, p])); relabel(); }, () => {});
    chosen.addEventListener("click", (e) => {
      const remove = e.target.closest("[data-pp-remove]");
      if (!remove) return;
      const id = remove.closest(".pp-chip").dataset.id;
      render(ids().filter((x) => x !== id));
      button.focus();
    });

    const build = () => {
      const tabPeople = el("button", {type: "button", role: "tab", class: "pp-tab", "aria-selected": "true", dataset: {kind: "person"}}, "People");
      const tabBots = el("button", {type: "button", role: "tab", class: "pp-tab", "aria-selected": "false", dataset: {kind: "bot"}}, "Apps & bots");
      const search = el("input", {type: "search", class: "pp-search", placeholder: "Search people", "aria-label": "Search", autocomplete: "off"});
      const list = el("ul", {class: "pp-list", role: "listbox", "aria-multiselectable": "true"});
      const status = el("p", {class: "pp-status muted", role: "status"});
      const refreshButton = el("button", {type: "button", class: "secondary pp-refresh"}, "Refresh list");
      const done = el("button", {type: "button", class: "pp-done"}, "Done");
      const popWarn = el("div", {class: "pp-pop-warnings"});
      pop = el("div", {class: "pp-pop", role: "dialog", "aria-label": "Choose people or apps", hidden: true},
        el("div", {class: "pp-tabs", role: "tablist"}, tabPeople, tabBots), search, list, popWarn, status,
        el("div", {class: "pp-actions"}, refreshButton, done));
      document.body.append(pop);
      let kind = "person";
      const fill = () => {
        const q = search.value.trim().toLowerCase();
        const chosenNow = new Set(ids());
        const rows = [...people.values()].filter((p) => p.kind === kind);
        if (!rows.length) {
          list.replaceChildren(el("li", {class: "pp-empty muted"}, kind === "bot" ? "No apps or bots in this workspace yet." : "No other people in this workspace yet."));
          return;
        }
        const shown = rows.filter((p) => !q || p.label.toLowerCase().includes(q));
        if (!shown.length) {
          list.replaceChildren(el("li", {class: "pp-empty muted"}, "Nobody matches. Try another name."));
          return;
        }
        list.replaceChildren(...shown.map((p) => {
          const box = el("input", {type: "checkbox", value: p.id, checked: chosenNow.has(p.id)});
          return el("li", {role: "option", "aria-selected": String(chosenNow.has(p.id))},
            el("label", {class: "pp-row"}, box, el("span", {class: "pp-name"}, p.label), p.kind === "bot" ? el("span", {class: "pp-badge"}, p.badge || "APP") : null));
        }));
      };
      const switchTo = (k) => {
        kind = k;
        tabPeople.setAttribute("aria-selected", String(k === "person"));
        tabBots.setAttribute("aria-selected", String(k === "bot"));
        search.placeholder = k === "bot" ? "Search apps and bots" : "Search people";
        fill();
      };
      tabPeople.addEventListener("click", () => switchTo("person"));
      tabBots.addEventListener("click", () => switchTo("bot"));
      search.addEventListener("input", fill);
      search.addEventListener("keydown", (e) => {
        if (e.key === "ArrowDown") { e.preventDefault(); list.querySelector("input")?.focus(); }
      });
      list.addEventListener("change", (e) => {
        const box = e.target;
        const now = ids().filter((x) => x !== box.value);
        if (box.checked) now.push(box.value);
        box.closest("li").setAttribute("aria-selected", String(box.checked));
        render(now);
      });
      pop.addEventListener("keydown", (e) => {
        if (e.key === "Escape") { e.preventDefault(); close(true); return; }
        if (e.target.matches(".pp-list input") && arrows(e, [...list.querySelectorAll("input")], 1) === "top") search.focus();
      });
      refreshButton.addEventListener("click", async () => {
        status.textContent = "Reading the list again…";
        try {
          await refresh(pop, ws, "people");
          people = new Map((await load(url, true)).map((p) => [p.id, p]));
          relabel();
          fill();
          status.textContent = "List updated.";
        } catch (err) {
          status.textContent = err.message;
        }
      });
      done.addEventListener("click", () => close(true));
      pop.ckShow = async () => {
        search.value = "";
        status.textContent = "";
        try {
          people = new Map((await load(url)).map((p) => [p.id, p]));
        } catch (err) {
          status.textContent = err.message;
        }
        fill();
        warn();
      };
      pop.ckSearch = search;
      pop.ckWarn = popWarn;
    };
    button.addEventListener("click", async () => {
      if (open && open.button === button) { close(true); return; }
      close(false);
      if (!pop) build();
      open = {pop, button};
      button.setAttribute("aria-expanded", "true");
      place(pop, button);
      pop.ckSearch.focus();
      await pop.ckShow();
      if (open && open.button === button) place(pop, button);
    });
  };

  const idle = window.requestIdleCallback || ((f) => setTimeout(f, 200));
  const init = () => {
    for (const root of document.querySelectorAll("[data-emoji-picker]:not([data-ready])")) {
      root.dataset.ready = "";
      emojiPicker(root);
      // Built while the page is idle, from the local copy, so the first
      // open is instant.
      idle(() => emojiPop(root.dataset.workspace || ""));
    }
    for (const root of document.querySelectorAll("[data-people-picker]:not([data-ready])")) { root.dataset.ready = ""; peoplePicker(root); }
  };
  document.addEventListener("DOMContentLoaded", init);
  // Pages that swap their editor in (htmx) get working pickers too.
  document.addEventListener("htmx:afterSettle", init);
  // So do pages that swap it in themselves (the Workflow page after a save).
  document.addEventListener("ck:swap", init);
})();
