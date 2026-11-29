/* Rules: every control saves as soon as it changes. Changes are sent in
   order; each reply replaces the rule, keeping open choices open. */
(() => {
  let chain = Promise.resolve();
  const send = (form, extra) => {
    const body = new URLSearchParams(new FormData(form));
    for (const [k, v] of Object.entries(extra || {})) body.set(k, v);
    chain = chain.then(async () => {
      const status = form.querySelector('.rules-status');
      try {
        const response = await fetch(form.getAttribute('action'), {method: 'POST', body, headers: {'X-Requested-With': 'rules'}});
        const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
        const next = doc.getElementById('rules');
        const current = document.getElementById('rules');
        if (!next || !current) throw new Error();
        const open = [...current.querySelectorAll('details[data-pop][open]')].map(d => d.dataset.pop);
        current.replaceWith(next);
        if (window.htmx) window.htmx.process(next);
        for (const d of next.querySelectorAll('details[data-pop]')) d.open = open.includes(d.dataset.pop);
      } catch (_) {
        const live = document.querySelector('#rules .rules-status');
        if (live) live.textContent = 'Could not save that change. Check your connection and try again.';
        else if (status) status.textContent = 'Could not save that change.';
      }
    });
  };
  // Capture phase: adjust the mode before the change is sent.
  document.addEventListener('change', event => {
    const form = event.target.closest('form[data-rules]');
    if (!form) return;
    const t = event.target;
    if (t.name === 'channels') {
      const pick = form.querySelector('input[name="channel_mode"][value="pick"]');
      if (pick) pick.checked = true;
    }
    if (t.name === 'owners' && t.checked) {
      const owner = form.querySelector('input[name="who"][value="owner"]');
      const people = form.querySelector('input[name="who"][value="people"]');
      if (owner && owner.checked && people) people.checked = true;
    }
    if (t.name === 'save_folder') return;
    // Only the who control changes who may save and delete.
    if (t.name === 'who' || t.name === 'owners') send(form, {who_changed: '1'});
    else send(form);
  }, true);
  document.addEventListener('focusout', event => {
    const form = event.target.closest('form[data-rules]');
    if (form && event.target.name === 'save_folder' && event.target.defaultValue !== event.target.value) send(form);
  });
  document.addEventListener('click', event => {
    const form = event.target.closest('form[data-rules]');
    if (!form) return;
    const consent = form.querySelector('[data-consent]');
    const recommend = form.querySelector('[data-recommend-consent]');
    if (event.target.closest('[data-delete-switch]')) {
      const on = event.target.closest('[data-delete-switch]').getAttribute('aria-checked') === 'true';
      if (on) send(form, {delete: 'off'});
      else if (consent) consent.hidden = false;
    } else if (event.target.closest('[data-consent-continue]')) {
      send(form, {delete: 'on', consent: '1'});
    } else if (event.target.closest('[data-recommend]')) {
      if (recommend) recommend.hidden = false;
    } else if (event.target.closest('[data-recommend-continue]')) {
      send(form, {recommended: '1', consent: '1'});
    } else if (event.target.closest('[data-owners-continue]')) {
      send(form, {who_changed: '1', owners_consent: '1'});
    } else if (event.target.closest('[data-owners-cancel]')) {
      window.location.assign(form.getAttribute('action'));
    } else if (event.target.closest('[data-consent-cancel]')) {
      if (consent) consent.hidden = true;
      if (recommend) recommend.hidden = true;
    }
  });
  // Enter in the subfolder box saves instead of submitting the page.
  document.addEventListener('submit', event => {
    const form = event.target.closest('form[data-rules]');
    if (!form) return;
    event.preventDefault();
    send(form);
  });
})();
