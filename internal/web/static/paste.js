/* The token fields of Connect and of "Replace a token". Any field takes any
   token; the server says which field a token belongs to and whose it is, and
   lists every field as it now is. A token only travels in the POST: the
   field is emptied as soon as it is read. */
(() => {
  const root = document.querySelector('[data-tokens]');
  if (!root) return;
  const form = root.closest('form');
  const url = root.dataset.tokens;
  const setup = root.dataset.mode === 'setup';
  const rows = [...root.querySelectorAll('[data-slot]')];
  const next = setup ? form.querySelector('button[value="continue"]') : null;
  const error = root.querySelector('[data-paste-error]');
  const report = document.querySelector('[data-connect-report]');
  const pageLink = document.querySelector('[data-tokens-link]');
  const part = (row, name) => row.querySelector('[data-slot-' + name + ']');
  const csrf = () => form.elements.csrf.value;
  const wait = ms => new Promise(done => setTimeout(done, ms));
  if (next) next.disabled = true;

  // Continue waits for two things: the required tokens are in (ready), and
  // the "what works here" block for those tokens has arrived (reported). A
  // block that takes longer than reportWait says so in plain words and
  // lets the person go on; the server checks the tokens again on Continue.
  const reportWait = () => Number(root.dataset.reportWait) || 8000;
  let ready = false;
  let reported = !report;
  let asked = 0;
  let slow = null;
  let late = false;
  const gate = () => {
    if (next) next.disabled = !(ready && (reported || late));
    const line = report && report.querySelector('[data-report-slow]');
    if (late && ready && !line) {
      const p = document.createElement('p');
      p.className = 'muted';
      p.dataset.reportSlow = '';
      p.textContent = 'Still checking… you can continue';
      report.prepend(p);
    } else if (!late && line) {
      line.remove();
    }
  };

  const draw = reply => {
    for (const field of reply.fields || []) {
      const row = rows.find(r => r.dataset.slot === field.slot);
      if (!row) continue;
      row.dataset.state = field.state;
      part(row, 'status').textContent = field.text || '';
      part(row, 'note').textContent = field.note || '';
      row.querySelector('input').placeholder = field.hint || row.dataset.prefix + '…';
      if (field.link) part(row, 'link').href = field.link;
      if (field.link && pageLink && row.dataset.required === 'true') pageLink.href = field.link;
      if (field.moved_from) {
        const from = rows.find(r => r.dataset.slot === field.moved_from);
        if (from) part(from, 'moved').textContent = 'Moved to ' + row.dataset.label + '.';
      }
    }
    ready = !!reply.ready;
    gate();
  };

  // One request at a time: the server answers the newest paste only.
  let queue = Promise.resolve();
  const post = async params => {
    const body = new URLSearchParams({csrf: csrf(), action: 'credential', ...params});
    for (let attempt = 0; attempt < 4; attempt++) {
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), 12000);
      try {
        const response = await fetch(url, {method: 'POST', body, signal: controller.signal});
        if (response.status === 409) { await wait(250); continue; }
        if (!response.ok) throw new Error();
        return await response.json();
      } finally {
        clearTimeout(timer);
      }
    }
    throw new Error();
  };
  const send = (params, failed) => (queue = queue.then(async () => {
    try {
      const reply = await post(params);
      draw(reply);
      return reply;
    } catch (_) {
      if (failed) failed();
    }
  }));
  // The block is being read again: Continue waits for it, up to reportWait.
  const awaitReport = () => {
    if (!setup || !report) return 0;
    const mine = ++asked;
    reported = late = false;
    gate();
    clearTimeout(slow);
    slow = setTimeout(() => {
      if (mine !== asked || reported) return;
      late = true;
      gate();
    }, reportWait());
    return mine;
  };
  const showReport = (refresh, mine = awaitReport()) => {
    if (!mine) return;
    send(refresh ? {report: '1', refresh: '1'} : {report: '1'}).then(reply => {
      if (mine !== asked) return;
      clearTimeout(slow);
      // No answer (the request failed): Continue still works, the server checks.
      if (reply) report.innerHTML = reply.report || '';
      reported = true;
      late = false;
      gate();
    });
  };

  for (const row of rows) {
    const input = row.querySelector('input');
    input.addEventListener('input', () => {
      const text = input.value;
      if (!text.trim()) return;
      input.value = '';
      error.textContent = '';
      for (const r of rows) part(r, 'moved').textContent = '';
      // Say "Checking" where the token will land, as far as its start tells.
      const landing = rows.filter(r => text.includes(r.dataset.prefix));
      const before = new Map();
      for (const r of landing.length ? landing : [row]) {
        before.set(r, part(r, 'status').textContent);
        part(r, 'status').textContent = 'Checking…';
      }
      // What works here is not known for the new token until its block is in.
      const mine = awaitReport();
      send({token: text, field: row.dataset.slot}, () => {
        for (const [r, old] of before) part(r, 'status').textContent = old;
        error.textContent = 'ChatKeeper could not check that. Paste it again.';
      }).then(reply => {
        if (!reply) {
          // Nothing changed: the block on the page still describes the tokens.
          if (mine && mine === asked) { clearTimeout(slow); reported = true; late = false; gate(); }
          return;
        }
        for (const [r, old] of before) if (part(r, 'status').textContent === 'Checking…') part(r, 'status').textContent = old;
        if (reply.problem && !(reply.fields || []).some(f => f.slot === reply.slot && f.text === reply.problem)) error.textContent = reply.problem;
        showReport(true, mine);
      });
    });
  }
  // Enter in a field must not leave the screen before a token is checked.
  form.addEventListener('keydown', event => {
    if (event.key === 'Enter' && event.target.closest('[data-slot]')) event.preventDefault();
  });
  document.addEventListener('ck:app-update', event => {
    const reply = event.detail || {};
    for (const slot of reply.retoken || []) {
      const row = rows.find(r => r.dataset.slot === slot);
      if (!row) continue;
      row.dataset.state = 'problem';
      part(row, 'status').textContent = reply.sentence;
      row.querySelector('input').placeholder = row.dataset.prefix + '…';
    }
    const first = rows.find(r => (reply.retoken || []).includes(r.dataset.slot));
    if (first) first.querySelector('input').focus();
    if (reply.done) showReport(true);
  });
  if (setup) {
    // If the fields cannot be read, Continue still works: the server checks.
    send({}, () => { ready = true; gate(); });
    showReport(false);
  }
})();

/* The update-the-app panel: Check again asks the server to look, and says
   what it found. The panel can sit on any page. */
document.addEventListener('click', async event => {
  const tokens = event.target.closest('[data-app-update-tokens]');
  if (tokens) {
    const id = tokens.closest('[data-workspace]')?.dataset.workspace || '';
    if (id && id !== '~setup') {
      event.preventDefault();
      location.href = '/settings/connect?workspace=' + encodeURIComponent(id);
    }
    return;
  }
  const button = event.target.closest('[data-app-update-check]');
  if (!button) return;
  const panel = button.closest('[data-app-update-panel]');
  const scope = button.closest('[data-workspace]');
  const out = panel.querySelector('[data-app-update-result]');
  const csrf = document.querySelector('input[name="csrf"]');
  out.textContent = 'Checking…';
  button.disabled = true;
  try {
    const body = new URLSearchParams({csrf: csrf ? csrf.value : '', workspace: scope?.dataset.workspace || '~setup', want: scope?.dataset.want || ''});
    const response = await fetch('/api/app-update/check', {method: 'POST', body});
    if (!response.ok) throw new Error();
    const reply = await response.json();
    out.textContent = reply.sentence || '';
    panel.dataset.done = reply.done ? 'true' : 'false';
    document.dispatchEvent(new CustomEvent('ck:app-update', {detail: reply}));
  } catch (_) {
    out.textContent = 'ChatKeeper could not check just now. Try again.';
  } finally {
    button.disabled = false;
  }
});
