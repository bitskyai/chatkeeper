/* Workflow: on the Workflow page every control saves as soon as it
   changes. Changes are sent in order; each reply replaces the page's
   workflow, keeping open choices open. On setup screen 2 nothing is sent
   until the person continues; the fields only show what was chosen. */
(() => {
  let chain = Promise.resolve();
  const send = (form, extra) => {
    const body = new URLSearchParams(new FormData(form));
    for (const [k, v] of Object.entries(extra || {})) body.set(k, v);
    const focused = document.activeElement && form.contains(document.activeElement) ? document.activeElement : null;
    const again = focused && (focused.name || focused.dataset.step) ? {name: focused.name, step: focused.dataset.step, value: focused.value, type: focused.type} : null;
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
        // The shared pickers in the new form start working (picker.js).
        document.dispatchEvent(new CustomEvent('ck:swap'));
        for (const d of next.querySelectorAll('details[data-pop]')) d.open = open.includes(d.dataset.pop);
        // Keep the keyboard where it was.
        if (again) {
          const same = again.step ? [...next.querySelectorAll('[data-step="' + again.step + '"]')] : [...next.querySelectorAll('[name]')].filter(e => e.name === again.name && e.type === again.type);
          const target = same.find(e => e.value === again.value) || same[0];
          if (target && target.getClientRects().length) target.focus({preventScroll: true});
        }
      } catch (_) {
        const live = document.querySelector('#rules .rules-status');
        if (live) live.textContent = 'Could not save that change. Check your connection and try again.';
        else if (status) status.textContent = 'Could not save that change.';
      }
    });
  };
  const emojiFields = ['reaction', 'notify_reaction', 'marker_reaction'];
  // A field shows what was just chosen in it.
  const show = control => {
    const pop = control.closest('details.pop');
    const shown = pop && pop.querySelector('summary [data-pop-value]');
    const label = control.closest('label') && control.closest('label').querySelector('[data-pop-label]');
    if (shown && label && control.type === 'radio') shown.textContent = label.dataset.popLabel;
    if (pop && emojiFields.includes(control.name)) {
      const name = pop.querySelector('summary .wf-emoji-name');
      if (name) name.textContent = control.value;
    }
  };
  // Setup screen 2: the sentence says what the fields say now.
  const redraw = form => {
    const part = name => form.querySelector('[data-s="' + name + '"]');
    const set = (name, text) => { const e = part(name); if (e && text) e.textContent = text; };
    const names = field => [...form.querySelectorAll('input[name="' + field + '"]:checked')].map(e => e.dataset.name).filter(Boolean);
    const glyph = field => {
      const picked = form.querySelector('input[name="' + field + '"]:checked');
      const label = picked && picked.closest('label').querySelector('[data-pop-label]');
      return label ? label.dataset.popLabel : '';
    };
    const who = (form.querySelector('input[name="who"]:checked') || {}).value;
    const you = form.querySelector('input[name="who"][value="owner"]');
    const youLabel = you ? you.closest('label').querySelector('[data-pop-label]').dataset.popLabel : 'you';
    // People chosen in the shared picker are its chips.
    const others = names('owners').concat([...form.querySelectorAll('[data-people-picker] [data-pp-label]')].map(e => e.textContent.trim()).filter(Boolean));
    const whoText = who === 'any' ? 'anyone' : who === 'people' && others.length ? 'you and ' + others.join(', ') : youLabel;
    set('who', whoText);
    set('verb', who === 'any' ? 'reacts' : 'react');
    const anyone = part('anyone-part');
    if (anyone) anyone.hidden = who !== 'any';
    set('emoji', glyph('reaction'));
    const mode = (form.querySelector('input[name="channel_mode"]:checked') || {}).value;
    const channels = mode === 'pick' ? (names('channels').join(', ') || 'no channels') : 'all channels ChatKeeper is in';
    set('channels', channels);
    const notify = form.querySelector('input[name="notify"]');
    const marks = part('marks-part');
    if (marks && notify) marks.hidden = !notify.checked;
    set('marks', glyph('notify_reaction'));
    const minutes = form.querySelector('select[name="minutes"]');
    if (minutes && minutes.selectedOptions[0]) set('delay', minutes.selectedOptions[0].textContent);
    // The two fields that are lists of names say the same as the sentence.
    for (const [pop, text] of [['who', whoText], ['channels', channels]]) {
      const shown = form.querySelector('details[data-pop="' + pop + '"] summary [data-pop-value]');
      if (shown) shown.textContent = text;
    }
  };
  // A step switch says on or off. Mark is on while either mark is ticked:
  // turning it off clears both, turning it on ticks the saved mark.
  const word = control => {
    const w = control.closest('.step-switch') && control.closest('.step-switch').querySelector('.step-switch-word');
    if (w) w.textContent = control.checked ? 'on' : 'off';
  };
  const marks = t => {
    const form = t.form;
    if (!form) return;
    const notify = form.querySelector('input[name="notify"]');
    const marker = form.querySelector('input[name="marker"]');
    const mark = form.querySelector('input[data-step="mark"]');
    if (!mark) return;
    if (t === mark) {
      if (notify && !notify.disabled) notify.checked = mark.checked;
      if (marker && !marker.disabled && !mark.checked) marker.checked = false;
    } else if (t === notify || t === marker) {
      mark.checked = !!((notify && notify.checked) || (marker && marker.checked));
    } else return;
    word(mark);
  };
  // Capture phase: adjust the mode before the change is sent.
  document.addEventListener('change', event => {
    const t = event.target;
    if (t.matches && t.matches('input[data-step]')) word(t);
    marks(t);
    const setup = t.closest('form[data-workflow-setup]');
    if (setup) {
      if (t.name === 'channels' && t.checked) {
        const pick = setup.querySelector('input[name="channel_mode"][value="pick"]');
        if (pick) { pick.checked = true; show(pick); }
      }
      if (t.name === 'owners' && t.checked) {
        const people = setup.querySelector('input[name="who"][value="people"]');
        const any = setup.querySelector('input[name="who"][value="any"]');
        if (people && !people.disabled && !(any && any.checked)) { people.checked = true; show(people); }
      }
      show(t);
      redraw(setup);
      if (emojiFields.includes(t.name) && t.closest('details.pop')) t.closest('details.pop').open = false;
      return;
    }
    const form = t.closest('form[data-rules]');
    if (!form) return;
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
    // A switch that asks first sends only its turning off; turning on waits for the consent (click below).
    if (t.matches('input[data-confirm]')) {
      send(form, {delete: t.checked ? 'on' : 'off'});
      return;
    }
    // An emoji is one choice: its list closes once it is made.
    if (emojiFields.includes(t.name) && t.closest('details.pop')) t.closest('details.pop').open = false;
    // Only the who control changes who may save and delete.
    if (t.name === 'who' || t.name === 'owners') send(form, {who_changed: '1'});
    else send(form);
  }, true);
  // The shared pickers say what was picked; the page saves it like any other change.
  document.addEventListener('ck:pick', event => {
    const name = event.detail && event.detail.name;
    const setup = event.target.closest && event.target.closest('form[data-workflow-setup]');
    if (setup) {
      // The picker names what it holds; the sentence follows.
      const part = {reaction: 'emoji', notify_reaction: 'marks'}[name];
      const strong = part && setup.querySelector('[data-s="' + part + '"]');
      if (strong && event.detail.label) strong.textContent = event.detail.label;
      if (name === 'owners') {
        // Choosing someone means "You and these people", as ticking a box does;
        // under "You" the server would leave them out.
        const people = setup.querySelector('input[name="who"][value="people"]');
        const any = setup.querySelector('input[name="who"][value="any"]');
        if ((event.detail.value || []).length && people && !people.disabled && !(any && any.checked)) people.checked = true;
        redraw(setup);
      }
      return;
    }
    const form = event.target.closest && event.target.closest('form[data-rules]');
    if (!form) return;
    if (name === 'owners') {
      const owner = form.querySelector('input[name="who"][value="owner"]');
      const people = form.querySelector('input[name="who"][value="people"]');
      if (owner && owner.checked && people) people.checked = true;
      send(form, {who_changed: '1'});
    } else send(form);
  });
  document.addEventListener('focusout', event => {
    const form = event.target.closest && event.target.closest('form[data-rules]');
    if (form && event.target.name === 'save_folder' && event.target.defaultValue !== event.target.value) send(form);
  });
  document.addEventListener('click', event => {
    const form = event.target.closest('form[data-rules]');
    if (!form) return;
    const consent = form.querySelector('[data-consent]');
    const recommend = form.querySelector('[data-recommend-consent]');
    if (event.target.matches('input[data-confirm]')) {
      // Turning on: the switch stays off until the person continues.
      if (event.target.checked) {
        event.preventDefault();
        if (consent) consent.hidden = false;
      }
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
  // Esc closes an open list and returns to its field; a click elsewhere closes it too.
  document.addEventListener('keydown', event => {
    if (event.key !== 'Escape') return;
    const pop = event.target.closest && event.target.closest('.wf details.pop[open]');
    if (!pop) return;
    pop.open = false;
    pop.querySelector('summary').focus();
  });
  document.addEventListener('click', event => {
    for (const pop of document.querySelectorAll('.wf details.pop[open]')) {
      if (!pop.contains(event.target)) pop.open = false;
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
