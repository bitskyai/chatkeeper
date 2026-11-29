/* Prefixes and labels are supplied by the plugin; secrets only travel in POSTs. */
(() => {
  const root = document.querySelector('[data-paste]');
  if (!root) return;
  const form = root.closest('form');
  const box = root.querySelector('textarea');
  const slots = [...root.querySelectorAll('[data-slot]')];
  const next = form.querySelector('button[value="continue"]');
  const error = root.querySelector('[data-paste-error]');
  const passed = new Set();
  let generation = 0;
  let controller;
  let busy = false;
  let pendingMatches = [];
  let waitingMatches = [];
  const ready = () => { next.disabled = busy || !slots.every(s => s.dataset.required !== 'true' || passed.has(s.dataset.slot)); };
  ready();
  const check = async (matches) => {
    matches = [...waitingMatches.filter(old => !matches.some(m => m.slot === old.slot)), ...matches];
    if (busy) matches = [...pendingMatches.filter(old => !matches.some(m => m.slot === old.slot)), ...matches];
    pendingMatches = matches;
    const current = ++generation;
    if (controller) controller.abort();
    const activeController = new AbortController();
    controller = activeController;
    busy = true;
    for (const {slot} of matches) {
      passed.delete(slot.dataset.slot);
      slot.textContent = 'Checking ' + slot.dataset.label + '…';
    }
    ready();
    const body = new URLSearchParams({csrf: form.elements.csrf.value, action: 'credential', paste: matches.map(m => m.token).filter(Boolean).join('\n'), saved: "true"});
    const timer = setTimeout(() => activeController.abort(), 3000);
    try {
      const response = await fetch(form.getAttribute('action'), {method: 'POST', body, signal: activeController.signal});
      if (!response.ok) throw new Error();
      const results = await response.json();
      if (current !== generation) return;
      for (const [key, result] of Object.entries(results)) {
        const slot = slots.find(s => s.dataset.slot === key);
        if (!slot) continue;
        passed.delete(key);
        slot.textContent = result.messages.join(' ') || (result.ok ? '✓ ' : 'Could not verify ') + slot.dataset.label;
        if (result.ok) passed.add(slot.dataset.slot);
      }
      // An instant-mode token pasted first waits in memory for the required
      // credential, then is checked again automatically with the next paste.
      const hasRequired = slots.every(s => s.dataset.required !== 'true' || passed.has(s.dataset.slot));
      waitingMatches = hasRequired ? [] : matches.filter(m => m.token && m.slot.dataset.required !== 'true' && !results[m.slot.dataset.slot]?.ok);
    } catch (_) {
      if (current === generation) for (const {slot} of matches) slot.textContent = 'Could not check ' + slot.dataset.label + '. Paste it again to retry.';
    } finally {
      clearTimeout(timer);
      if (current === generation) { busy = false; pendingMatches = []; ready(); }
    }
  };
  box.addEventListener('input', () => {
    if (!box.value.trim()) return;
    const matches = [];
    for (const slot of slots) {
      const prefix = slot.dataset.prefix.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      for (const token of box.value.match(new RegExp(prefix + '[A-Za-z0-9_-]+', 'g')) || []) {
        if (!matches.some(m => m.slot === slot && m.token === token)) matches.push({token, slot});
      }
    }
    if (!matches.length || new Set(matches.map(m => m.slot)).size !== matches.length) {
      error.textContent = 'Paste a token, with no conflicting tokens of the same kind.';
      return;
    }
    error.textContent = '';
    box.value = '';
    check(matches);
  });
  const available = slots.filter(s => s.dataset.available === 'true');
  if (available.length) check(available.map(slot => ({slot, token: ''})));
})();
