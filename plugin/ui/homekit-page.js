// @ts-nocheck -- plain browser JS served as-is by the core
// homekit-page: the paired HomeKit accessories (list, remove) and, inside the
// "Gerät hinzufügen" dialog, the search and pairing form (homekit-add-page).
// The plugin validates again and stays authoritative. DOM is built with
// createElement/textContent only.
const PLUGIN_ID = 'homekit';
const REFRESH_MS = 5000;

// --- texts ---------------------------------------------------------------------
// Inside the sandbox frame of market plugins the page has an opaque origin: it
// cannot fetch /api and cannot submit forms. Texts therefore come from
// window.smarthome.t (the bridge knows the plugin's translations); only
// outside the sandbox the config-schema endpoint is the fallback.

let texts = {};

async function loadTexts() {
  if (window.origin === 'null') return; // sandboxed: no fetch of /api possible
  try {
    const res = await fetch(`/api/v1/admin/plugins/${PLUGIN_ID}/config-schema`, { credentials: 'same-origin' });
    if (!res.ok) return;
    const tr = (await res.json()).translations || {};
    const lang = (document.documentElement.lang || 'de').slice(0, 2);
    texts = { ...(tr.de || {}), ...(tr[lang] || {}) };
  } catch {
    texts = {};
  }
}

/** The text for key, or undefined if neither the bridge nor the fallback knows it. */
function lookup(key) {
  const t = window.smarthome && window.smarthome.t;
  if (typeof t === 'function') {
    const v = t(key);
    if (typeof v === 'string' && v !== '' && v !== key) return v;
  }
  return texts[key];
}

function tr(key, params) {
  let msg = lookup(key);
  if (msg === undefined) msg = key;
  if (params) msg = msg.replace(/\{(\w+)\}/g, (whole, name) => (name in params ? String(params[name]) : whole));
  return msg;
}

const call = (action, payload) => window.smarthome.pluginAction(PLUGIN_ID, action, payload || {});

/** The plugin's own error code ("plugin_duplicate" -> "duplicate"). */
function errorCode(e) {
  const code = e && e.code ? String(e.code) : '';
  return code.startsWith('plugin_') ? code.slice('plugin_'.length) : code;
}

function errorText(e) {
  const code = errorCode(e);
  const known = code ? lookup(`homekit.err.${code}`) : undefined;
  if (known !== undefined) return known;
  return e && e.message ? e.message : String(e);
}


// --- validation, the same rules as the plugin (actions.go) ----------------------

/** The setup code as XXX-XX-XXX, or null. */
export function normalizeCode(input) {
  const s = String(input).trim();
  if (!/^[0-9 -]+$/.test(s)) return null;
  const d = s.replace(/[^0-9]/g, '');
  return d.length === 8 ? `${d.slice(0, 3)}-${d.slice(3, 5)}-${d.slice(5)}` : null;
}

const isIPv4 = (s) => /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.test(s) && s.split('.').every((p) => Number(p) <= 255);

export function validHost(h) {
  if (h.length === 0 || h.length > 253) return false;
  if (isIPv4(h)) return true;
  if (h.includes(':')) return /^[0-9a-fA-F:.]+$/.test(h) && (h.match(/:/g) || []).length >= 2;
  return h.split('.').every((l) => l.length > 0 && l.length <= 63 && /^[A-Za-z0-9_-]+$/.test(l));
}

/** Error text per field for the manual details (empty object: valid). */
export function validateManual(v) {
  const errors = {};
  if (v.host.trim() !== '' || v.port.trim() !== '') {
    if (!validHost(v.host.trim())) errors.host = tr('homekit.val.host');
    if (!/^\d+$/.test(v.port.trim()) || Number(v.port) < 1 || Number(v.port) > 65535) errors.port = tr('homekit.val.port');
  }
  if ([...v.name.trim()].length > 64) errors.name = tr('homekit.val.name_long');
  return errors;
}

// --- DOM -----------------------------------------------------------------------

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

function button(label, onClick, className = '') {
  const b = el('button', { type: 'button', textContent: label, className });
  b.addEventListener('click', onClick);
  return b;
}

const style = `
  :host { display: block; padding: 1rem; font-family: inherit; }
  h2 { margin: 0 0 .75rem; font-size: 1.25rem; }
  h3 { margin: 1rem 0 .5rem; font-size: 1rem; }

  section { border: 1px solid var(--color-border, #8884); border-radius: .5rem; padding: .75rem; margin-block: .75rem; }
  .row { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .meta { color: var(--color-text-muted, #888); font-size: .85rem; }
  .error { color: var(--color-problem, #c00); }
  .ok { color: var(--color-accent, #080); }
  .notice { border: 1px solid var(--color-warn, #b80); border-radius: .5rem; padding: .6rem .75rem; background: color-mix(in srgb, var(--color-warn, #b80) 15%, transparent); }
  .table-wrap { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: .35rem .6rem; border-bottom: 1px solid var(--color-border, #8883); white-space: nowrap; }
  td.actions { display: flex; gap: .5rem; align-items: center; }
  details { margin-block: .75rem; }
  summary { cursor: pointer; font-weight: 600; margin-bottom: .5rem; }
  label.field { display: grid; gap: .35rem; margin-block: .6rem; max-width: 28rem; }
  /* Same look as the app's controls: the theme tokens reach into the shadow DOM. */
  input, select {
    font: inherit; padding: var(--space-2, .5rem) var(--space-3, .75rem); min-height: var(--control-height, 2.5rem); box-sizing: border-box;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit); max-width: 100%;
  }
  input[aria-invalid="true"] { border-color: var(--color-problem, #c00); }
  input:focus-visible, select:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 1px; }
  button {
    font: inherit; font-weight: 600; cursor: pointer; padding: var(--space-1, .25rem) var(--space-3, .75rem); min-height: 2rem;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit);
  }
  button:hover:not(:disabled) { border-color: color-mix(in srgb, var(--color-text, #000) 30%, var(--color-border, #8884)); }
  button:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 2px; }
  button:disabled { opacity: .55; cursor: default; }
  button.primary, button.danger { min-height: var(--control-height, 2.5rem); padding-inline: var(--space-4, 1rem); border-color: transparent; }
  button.primary { background: var(--color-accent, #0c625c); color: var(--color-accent-text, #fff); }
  button.danger { background: var(--color-problem, #c0392b); color: #fff; }
`;


/** Accessories sorted by name (case-insensitive, natural numbers), then ID. */
function sortedByName(list) {
  const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true });
  return [...list].sort((a, b) => collator.compare(a.name, b.name) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

function messageNodes(message) {
  if (!message) return [];
  return [el('p', { className: message.kind, role: message.kind === 'error' ? 'alert' : 'status', textContent: message.text })];
}

class HomekitPage extends HTMLElement {
  data = null; // {pairings}
  message = null; // {kind: 'error' | 'ok', text}
  confirmId = null; // accessory waiting for the removal confirmation

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    await this.refresh();
    this.timer = setInterval(() => this.refresh(true), REFRESH_MS);
  }

  disconnectedCallback() {
    clearInterval(this.timer);
  }

  async refresh(quiet = false) {
    try {
      this.data = await call('list');
      if (!quiet) this.message = this.message && this.message.kind === 'ok' ? this.message : null;
    } catch (e) {
      if (!quiet) this.message = { kind: 'error', text: `${tr('homekit.ui.error')}: ${errorText(e)}` };
    }
    this.render();
  }

  render() {
    const parts = [el('style', { textContent: style }), ...messageNodes(this.message)];
    if (this.data) parts.push(this.table(sortedByName(this.data.pairings)));
    parts.push(el('p', {}, button(tr('homekit.ui.refresh'), () => this.refresh())));
    this.shadowRoot.replaceChildren(...parts);
  }

  table(list) {
    if (list.length === 0) return el('p', { className: 'meta', textContent: tr('homekit.ui.empty') });
    const th = (k) => el('th', { textContent: tr(k) });
    const rows = list.map((p) => {
      const state = p.connected ? tr('homekit.ui.state.connected') : p.error ? tr('homekit.ui.state.disconnected') : tr('homekit.ui.state.connecting');
      return el('tr', {}, el('td', { textContent: p.name }), el('td', { textContent: p.model || '' }),
        el('td', { textContent: `${p.host}:${p.port}` }),
        el('td', { className: p.connected ? 'ok' : p.error ? 'error' : 'meta', textContent: state }),
        el('td', { textContent: String(p.devices) }),
        el('td', { className: 'actions' }, ...this.actionsOf(p)));
    });
    return el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('homekit.ui.col.name'), th('homekit.ui.col.model'), th('homekit.ui.col.host'),
        th('homekit.ui.col.state'), th('homekit.ui.col.devices'), el('th'))),
      el('tbody', {}, ...rows)));
  }

  actionsOf(p) {
    if (this.confirmId === p.id) {
      return [el('span', { textContent: tr('homekit.ui.remove_confirm', { name: p.name }) }),
        button(tr('homekit.ui.remove_yes'), () => this.remove(p), 'danger'),
        button(tr('homekit.ui.remove_no'), () => { this.confirmId = null; this.render(); })];
    }
    return [button(tr('homekit.ui.remove'), () => { this.confirmId = p.id; this.render(); })];
  }

  async remove(p) {
    this.confirmId = null;
    this.message = null;
    try {
      const res = await call('remove', { id: p.id });
      this.message = { kind: 'ok', text: tr(res && res.unpaired ? 'homekit.ui.removed' : 'homekit.ui.removed_unreached', { name: p.name }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }
}

if (!customElements.get('homekit-page')) customElements.define('homekit-page', HomekitPage);

/**
 * The "Gerät hinzufügen" dialog: search accessories, pick one, enter the setup
 * code, pair. No <form>: the sandbox frame does not allow submitting, so the
 * buttons and Enter call the handlers directly.
 */
class HomekitAddPage extends HTMLElement {
  found = null; // list from discover, null while searching
  selected = null; // id of the chosen accessory
  values = { code: '', host: '', port: '', name: '' };
  shown = {};
  busy = false;
  message = null;
  detailsOpen = false;

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    this.render();
    await this.search();
  }

  async search() {
    this.found = null;
    this.render();
    try {
      const res = await call('discover');
      this.found = sortedByName(res.devices || []);
      if (this.selected && !this.found.some((d) => d.id === this.selected)) this.selected = null;
    } catch (e) {
      this.found = [];
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.render();
  }

  field(name, labelKey, props = {}) {
    const id = `f-${name}`;
    const input = el('input', { id, type: 'text', value: this.values[name], autocomplete: 'off', spellcheck: false, ...props });
    input.disabled = this.busy;
    const err = this.shown[name];
    if (err) input.setAttribute('aria-invalid', 'true');
    const kids = [el('span', { className: 'meta', textContent: tr(labelKey) }), input];
    if (err) kids.push(el('span', { className: 'error', role: 'alert', textContent: err }));
    input.addEventListener('input', () => { this.values[name] = input.value; });
    input.addEventListener('keydown', (ev) => {
      if (ev.key === 'Enter') { ev.preventDefault(); this.submit(); }
    });
    return el('label', { className: 'field', htmlFor: id }, ...kids);
  }

  list() {
    if (this.found === null) return el('p', { className: 'meta', role: 'status', textContent: tr('homekit.add.searching') });
    if (this.found.length === 0) return el('p', { className: 'notice', textContent: tr('homekit.add.none') });
    const rows = this.found.map((d) => {
      const status = d.added ? tr('homekit.add.added') : d.pairable ? tr('homekit.add.free') : tr('homekit.add.paired_elsewhere');
      const choose = d.pairable && !d.added
        ? button(tr(this.selected === d.id ? 'homekit.add.selected' : 'homekit.add.choose', { name: d.name }), () => { this.selected = d.id; this.shown = {}; this.render(); },
          this.selected === d.id ? 'primary' : '')
        : null;
      return el('tr', {}, el('td', { textContent: d.name }), el('td', { textContent: d.model || '' }),
        el('td', { textContent: d.host }), el('td', { className: d.pairable && !d.added ? 'ok' : 'meta', textContent: status }),
        el('td', {}, ...(choose ? [choose] : [])));
    });
    const th = (k) => el('th', { textContent: tr(k) });
    return el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('homekit.ui.col.name'), th('homekit.ui.col.model'), th('homekit.ui.col.host'), th('homekit.ui.col.state'), el('th'))),
      el('tbody', {}, ...rows)));
  }

  render() {
    const details = el('details', { open: this.detailsOpen },
      el('summary', { textContent: tr('homekit.add.more') }),
      el('p', { className: 'meta', textContent: tr('homekit.add.manual_hint') }),
      this.field('host', 'homekit.add.host', { placeholder: '192.168.1.20' }),
      this.field('port', 'homekit.add.port', { inputMode: 'numeric' }),
      this.field('name', 'homekit.add.name', { maxLength: 200, placeholder: tr('homekit.add.name_placeholder') }));
    details.addEventListener('toggle', () => { this.detailsOpen = details.open; });
    const submit = button(tr(this.busy ? 'homekit.add.busy' : 'homekit.add.submit'), () => this.submit(), 'primary');
    submit.disabled = this.busy;
    const again = button(tr('homekit.add.search_again'), () => this.search());
    again.disabled = this.busy || this.found === null;
    this.shadowRoot.replaceChildren(el('style', { textContent: style }), ...messageNodes(this.message),
      el('p', { className: 'meta', textContent: tr('homekit.add.intro') }),
      this.list(), el('p', {}, again),
      this.field('code', 'homekit.add.code', { placeholder: tr('homekit.add.code_placeholder'), inputMode: 'numeric' }),
      details, el('div', { className: 'row' }, submit));
  }

  async submit() {
    if (this.busy) return;
    this.message = null;
    this.shown = {};
    const v = this.values;
    const code = normalizeCode(v.code);
    if (code === null) this.shown.code = tr('homekit.val.code');
    const manual = v.host.trim() !== '' || v.port.trim() !== '';
    Object.assign(this.shown, validateManual(v));
    const dev = this.found && this.found.find((d) => d.id === this.selected);
    if (!dev && !manual) this.message = { kind: 'error', text: tr('homekit.val.choose') };
    if (Object.keys(this.shown).length > 0 || this.message) {
      if (Object.keys(this.shown).some((k) => k !== 'code')) this.detailsOpen = true;
      if (!this.message) this.message = { kind: 'error', text: tr('homekit.add.fix') };
      this.render();
      return;
    }
    this.busy = true;
    this.render();
    // The chosen accessory wins over manual details.
    const payload = dev
      ? { id: dev.id, name: v.name.trim() || dev.name, model: dev.model || '', host: dev.host, port: dev.port, code }
      : { name: v.name.trim(), host: v.host.trim(), port: Number(v.port), code };
    try {
      const added = await call('pair', payload);
      this.message = { kind: 'ok', text: tr('homekit.add.success', { name: added.name }) };
      this.values = { code: '', host: '', port: '', name: '' };
      this.selected = null;
      this.busy = false;
      await this.search();
      return;
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
      this.values.code = ''; // never keep a code the accessory has refused or used
    }
    this.busy = false;
    this.render();
  }
}

if (!customElements.get('homekit-add-page')) customElements.define('homekit-add-page', HomekitAddPage);
