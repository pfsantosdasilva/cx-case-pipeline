'use strict';
// All case data is rendered with textContent / DOM APIs, never innerHTML.
const STATUSES = ['received', 'classified', 'auto_replied', 'routed', 'human_queue', 'resolved'];
const RESOLVABLE = ['auto_replied', 'routed', 'human_queue'];
const ID_RE = /^[A-Za-z0-9_-]{1,64}$/;
const app = document.getElementById('app');
const updated = document.getElementById('updated');

function el(tag, props, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (k === 'class') n.className = v; else if (k === 'text') n.textContent = v; else n.setAttribute(k, v);
  }
  for (const c of kids) n.append(c);
  return n;
}
const badge = (s) => el('span', { class: 'badge ' + s, text: s });
const when = (iso) => new Date(iso).toLocaleString();

async function getJSON(url, headers) {
  const r = await fetch(url, { headers, credentials: 'same-origin' });
  if (r.status === 304) return { status: 304 };
  if (!r.ok) throw new Error('HTTP ' + r.status);
  return { status: 200, etag: r.headers.get('ETag'), data: await r.json() };
}

// ---- list view ----
let filter = '';
let etag = '';
let timer = null;

function renderList(cases) {
  const filters = el('div', { class: 'filters' });
  for (const s of ['', ...STATUSES]) {
    const b = el('button', { type: 'button', 'aria-pressed': String(filter === s), text: s || 'all' });
    b.addEventListener('click', () => { filter = s; etag = ''; refresh(); });
    filters.append(b);
  }
  const table = el('table', {}, el('thead', {}, el('tr', {},
    el('th', { text: 'Subject' }), el('th', { text: 'Status' }),
    el('th', { class: 'hide-sm', text: 'Category' }), el('th', { class: 'hide-sm', text: 'Source' }),
    el('th', { text: 'Updated' }))));
  const body = el('tbody');
  for (const c of cases) {
    if (!ID_RE.test(c.id)) continue;
    const a = el('a', { href: '/agent/case?id=' + encodeURIComponent(c.id), text: c.subject || '(no subject)' });
    body.append(el('tr', {}, el('td', {}, a), el('td', {}, badge(c.status)),
      el('td', { class: 'hide-sm', text: c.category || '-' }), el('td', { class: 'hide-sm', text: c.source }),
      el('td', { text: when(c.updated_at) })));
  }
  table.append(body);
  app.replaceChildren(filters, cases.length ? table : el('p', { class: 'muted', text: 'No cases.' }));
}

async function refresh() {
  try {
    const q = filter ? '?status=' + encodeURIComponent(filter) : '';
    const res = await getJSON('/v1/agent/cases' + q, etag ? { 'If-None-Match': etag } : {});
    if (res.status === 200) { etag = res.etag || ''; renderList(res.data.cases); }
    updated.textContent = 'updated ' + new Date().toLocaleTimeString();
  } catch (e) {
    updated.textContent = 'refresh failed: ' + e.message;
  }
}

// Polling costs one API call every 5 s, so it stops while the tab is hidden
// and after 15 minutes without user activity (any click or key resumes it).
const POLL_MS = 5000;
const IDLE_MS = 15 * 60 * 1000;
let lastActive = Date.now();

function startPolling() {
  if (timer) return;
  refresh();
  timer = setInterval(() => {
    if (Date.now() - lastActive > IDLE_MS) {
      stopPolling();
      updated.textContent = 'paused (idle) - click to resume';
      return;
    }
    refresh();
  }, POLL_MS);
}

function stopPolling() {
  clearInterval(timer);
  timer = null;
}

function showList() {
  for (const ev of ['click', 'keydown']) {
    document.addEventListener(ev, () => { lastActive = Date.now(); if (!document.hidden) startPolling(); });
  }
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) stopPolling(); else { lastActive = Date.now(); startPolling(); }
  });
  startPolling();
}

// ---- detail view ----
async function showCase(id) {
  if (!ID_RE.test(id)) { app.replaceChildren(el('p', { class: 'error', text: 'Invalid case id.' })); return; }
  let res;
  try {
    res = await getJSON('/v1/agent/cases/' + encodeURIComponent(id));
  } catch (e) {
    app.replaceChildren(el('p', { class: 'error', text: 'Could not load case: ' + e.message }));
    return;
  }
  const { case: c, history } = res.data;
  const card = el('div', { class: 'card' },
    el('h2', { text: c.subject || '(no subject)' }),
    el('p', {}, badge(c.status), ' ', el('span', { class: 'muted', text: [c.category, c.source, c.customer_email].filter(Boolean).join(' / ') })),
    el('pre', { text: c.body }),
    el('p', { class: 'muted', text: 'created ' + when(c.created_at) + ', updated ' + when(c.updated_at) }));
  const hist = el('ol', { class: 'history' });
  for (const h of history) {
    const data = Object.entries(h.data || {}).map(([k, v]) => k + '=' + v).join(', ');
    hist.append(el('li', {}, el('strong', { text: h.kind }), el('span', { class: 'muted', text: ' ' + h.actor + ' ' + when(h.at) }),
      data ? el('div', { class: 'muted', text: data }) : ''));
  }
  const parts = [el('p', {}, el('a', { href: '/agent/', text: '< all cases' })), card,
    el('div', { class: 'card' }, el('h3', { text: 'History' }), hist)];
  if (RESOLVABLE.includes(c.status)) parts.push(resolveForm(id));
  app.replaceChildren(...parts);
}

function resolveForm(id) {
  const ta = el('textarea', { maxlength: '2000', required: '', 'aria-label': 'Resolution' });
  const msg = el('p', { class: 'muted' });
  const btn = el('button', { type: 'submit', class: 'primary', text: 'Resolve' });
  const form = el('form', { class: 'card' }, el('h3', { text: 'Resolve' }), ta, el('p', {}, btn), msg);
  form.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    btn.disabled = true;
    try {
      const r = await fetch('/v1/agent/cases/' + encodeURIComponent(id) + '/resolve', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, credentials: 'same-origin',
        body: JSON.stringify({ resolution: ta.value }),
      });
      if (!r.ok) throw new Error('HTTP ' + r.status);
      await showCase(id);
    } catch (e) {
      msg.textContent = 'Resolve failed: ' + e.message;
      msg.className = 'error';
      btn.disabled = false;
    }
  });
  return form;
}

if (location.pathname === '/agent/case') {
  showCase(new URLSearchParams(location.search).get('id') || '');
} else {
  showList();
}
