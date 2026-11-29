// Behavioural proof of the shipped telemetry panes (#780 Phase 4, RL-122), runnable by any reviewer
// and by CI:
//
//   node web/conformance/test-telemetry-panes.js
//   make conformance                       # same command, local<->CI parity
//
// It evaluates the WHOLE shipped app.js (the bytes served to the browser and embedded via
// //go:embed static) in a vm context over a stub DOM, fires DOMContentLoaded so the real wiring
// runs, and then drives the real controls and TelemetryViewModel against the shared report goldens
// in internal/telemetry/testdata/telemetry-dto/ (a third copy would drift, DEP:35).
//
// Why this exists: the Go-side checks in web/internal/web/telemetry_test.go are source scans. They
// can see that a renderer reads `breakdowns`, but not whether it prints one line per entry, whether
// the run_line row leaks into the step list, whether a flat at-close figure reaches the screen, or
// whether a control's value ever reaches the request. The goldens are unfiltered and the browser
// filters nothing (DD:392), so every count below is derived from the payload at run time.
'use strict';
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const APP = path.join(__dirname, '..', 'internal', 'web', 'static', 'app.js');
const GOLDEN = path.join(__dirname, '..', '..', 'internal', 'telemetry', 'testdata', 'telemetry-dto');
const src = fs.readFileSync(APP, 'utf8');

let pass = 0, fail = 0;
function ok(name, cond, extra) {
  if (cond) { pass++; } else { fail++; console.log('FAIL', name, extra === undefined ? '' : extra); }
}
function eq(name, got, want) {
  const g = JSON.stringify(got), w = JSON.stringify(want);
  ok(name, g === w, 'got ' + g + ' want ' + w);
}

// --- the copy the panes print (RL-117, RL-122, RL-124) -----------------------------------

const COPY_COMPAT = 'This af is older than the console: it reports no filter options or cost figures, so the model, step and time-range filters are turned off. Upgrade af to use them.';
const COPY_NO_COST = 'this af reports no cost';
const COPY_COVER = 'figures cover records since ';
const COPY_COVER_NULL = 'figures cover records since — no record is retained yet';
const COPY_RANGE_ALL = 'all retained records, since ';
const COPY_RANGE_NONE = 'all retained records (none retained yet)';
const COPY_NO_RATE = 'no rate';
const COPY_NO_RATE_GW = 'no rate: ran through a gateway';
const COPY_METRICS_BEFORE = 'Every step in this range was recorded before the upgrade; figures are exact from ';
const COPY_METRICS_NONE = 'No step closed in the selected range';
const COPY_IDLE = 'No session metrics in this window';
const RUNLINE_WORDS = {
  before_first_step: 'before the first step', between_steps: 'between steps',
  after_last_step: 'after the last step', improvement: 'improvement session',
};

const NEW_CONTROLS = ['tel-model', 'tel-step', 'tel-since', 'tel-until',
  'tel-range-24h', 'tel-range-7d', 'tel-range-30d', 'tel-range-all'];
const CONTRACT_IDS = ['tel-banner', 'tel-gate', 'tel-endpoint', 'tel-agent', 'tel-instance', 'tel-filter-err',
  'tel-fresh', 'tel-refresh', 'tel-steps', 'tel-steps-note', 'tel-tokens', 'tel-tokens-note', 'tel-window',
  'tel-metrics', 'tel-metrics-note', 'tel-model', 'tel-model-note', 'tel-step', 'tel-since', 'tel-until',
  'tel-range-24h', 'tel-range-7d', 'tel-range-30d', 'tel-range-all', 'tel-compat', 'tel-breakdowns',
  'tel-breakdowns-note'];

const AT_CLOSE = ['out_tokens', 'think_tokens_est', 'peak_ctx_tokens', 'subagent_tokens', 'cum_tokens_delta'];
// Separators are matched too, so a switch to toLocaleString cannot make the sentinel vacuous.
const AT_CLOSE_RE = /987[\s,.  ']?654[\s,.  ']?321/;
const USAGE_RE = /555[\s,.  ']?555[\s,.  ']?555|444[\s,.  ']?444[\s,.  ']?444/;
const RUN_LINE_MARKER = 'zz-run-line-row';
const HYGIENE_RE = /(^|[^A-Za-z])(null|undefined|NaN)([^A-Za-z]|$)|\[object Object\]|Invalid Date/;
const T0 = Date.UTC(2026, 10, 23, 12);
const HOUR = 3600000, DAY = 86400000;

// --- goldens, re-read per use so one case's mutations cannot leak into another ------------

function golden(name) { return JSON.parse(fs.readFileSync(path.join(GOLDEN, name), 'utf8')); }

// prepReport plants the at-close sentinel on every row and gives the run_line row an identity no
// other text carries, so its absence from a pane is a fact about that row and nothing else.
function prepReport(name) {
  const p = golden(name);
  (p.rows || []).forEach((r) => {
    AT_CLOSE.forEach((k) => { r[k] = 987654321; });
    if (r.kind === 'run_line') { r.step = RUN_LINE_MARKER; r.step_title = RUN_LINE_MARKER; }
  });
  return p;
}
function prepUsage() {
  const u = golden('usage-ok.json');
  u.tokens.rows[0].total_tokens = 555555555;
  u.tokens.rows[0].input_tokens = 555555555;
  u.metrics.rows[0].value = '444444444';
  return u;
}
function olderAfReport() {
  const p = prepReport('report-rows.json');
  ['filters', 'run_lines', 'breakdowns', 'unattributed', 'totals', 'rates', 'coverage', 'requests', 'definitions']
    .forEach((k) => { delete p[k]; });
  p.rows.forEach((r) => {
    ['kind', 'step_id', 'step_label', 'step_title', 'formula', 'start_ts', 'end_ts', 'profile', 'models', 'cost']
      .forEach((k) => { delete r[k]; });
  });
  return p;
}
const okEnv = (data) => ({ code: 200, body: { ok: true, data } });

// --- a DOM small enough to read and real enough to lie about nothing ---------------------

function makeDom() {
  const ids = {};
  const requested = new Set();
  const unknownTel = new Set();
  const errors = [];
  const docListeners = {};

  function walk(node, out) {
    node.children.forEach((c) => { out.push(c); walk(c, out); });
    return out;
  }
  function hasClass(n, c) { return String(n.className || '').split(/\s+/).indexOf(c) >= 0; }
  function parseCompound(s) {
    const c = { tag: null, id: null, cls: [], attr: null, val: null };
    let rest = s;
    const ab = rest.indexOf('[');
    if (ab >= 0) {
      const inner = rest.slice(ab + 1, rest.lastIndexOf(']'));
      rest = rest.slice(0, ab);
      const e = inner.indexOf('=');
      if (e < 0) { c.attr = inner; } else { c.attr = inner.slice(0, e); c.val = inner.slice(e + 1).replace(/^"|"$/g, ''); }
    }
    rest.split(/(?=[.#])/).forEach((p) => {
      if (p[0] === '.') { c.cls.push(p.slice(1)); } else if (p[0] === '#') { c.id = p.slice(1); } else if (p) { c.tag = p; }
    });
    return c;
  }
  function matches(n, c) {
    if (c.tag && n.tag !== c.tag) { return false; }
    if (c.id && n.attrs.id !== c.id) { return false; }
    if (c.cls.some((k) => !hasClass(n, k))) { return false; }
    if (c.attr) {
      if (!Object.prototype.hasOwnProperty.call(n.attrs, c.attr)) { return false; }
      if (c.val !== null && n.attrs[c.attr] !== c.val) { return false; }
    }
    return true;
  }
  function query(scope, sel) {
    let current = [scope];
    String(sel).trim().split(/\s+/).map(parseCompound).forEach((c) => {
      const next = new Set();
      current.forEach((s) => walk(s, []).forEach((n) => { if (matches(n, c)) { next.add(n); } }));
      current = Array.from(next);
    });
    const hit = new Set(current);
    return walk(scope, []).filter((n) => hit.has(n));
  }

  function Node(tag) {
    this.tag = tag;
    this.attrs = {};
    this.className = '';
    this.children = [];
    this.parent = null;
    this.hidden = false;
    this.disabled = false;
    this.selected = false;
    this.checked = false;
    this.type = '';
    this.style = {};
    this.dataset = {};
    this._text = '';
    this._on = {};
  }
  Node.prototype.setAttribute = function (k, v) {
    this.attrs[k] = String(v);
    if (k === 'id') { ids[v] = this; }
    if (k === 'class') { this.className = String(v); }
    if (k === 'hidden') { this.hidden = true; }
    if (k === 'disabled') { this.disabled = true; }
  };
  Node.prototype.getAttribute = function (k) {
    if (k === 'class') { return this.className; }
    return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null;
  };
  Node.prototype.hasAttribute = function (k) { return this.getAttribute(k) !== null; };
  Node.prototype.removeAttribute = function (k) {
    delete this.attrs[k];
    if (k === 'hidden') { this.hidden = false; }
    if (k === 'disabled') { this.disabled = false; }
  };
  Node.prototype.appendChild = function (n) {
    if (n.parent) { n.parent.removeChild(n); }
    n.parent = this; this.children.push(n); return n;
  };
  Node.prototype.insertBefore = function (n, ref) {
    if (n.parent) { n.parent.removeChild(n); }
    const i = ref ? this.children.indexOf(ref) : -1;
    n.parent = this;
    if (i < 0) { this.children.push(n); } else { this.children.splice(i, 0, n); }
    return n;
  };
  Node.prototype.removeChild = function (n) {
    const i = this.children.indexOf(n);
    if (i >= 0) { this.children.splice(i, 1); n.parent = null; }
    return n;
  };
  Node.prototype.remove = function () { if (this.parent) { this.parent.removeChild(this); } };
  Node.prototype.addEventListener = function (evt, fn) { (this._on[evt] || (this._on[evt] = [])).push(fn); };
  Node.prototype.removeEventListener = function (evt, fn) {
    if (this._on[evt]) { this._on[evt] = this._on[evt].filter((f) => f !== fn); }
  };
  Node.prototype.click = function () { fire(this, 'click'); };
  Node.prototype.focus = function () {};
  Node.prototype.blur = function () {};
  Node.prototype.scrollIntoView = function () {};
  Node.prototype.querySelector = function (sel) { return query(this, sel)[0] || null; };
  Node.prototype.querySelectorAll = function (sel) { return query(this, sel); };
  Object.defineProperty(Node.prototype, 'classList', {
    get() {
      const n = this;
      const list = () => String(n.className || '').split(/\s+/).filter(Boolean);
      return {
        add(...c) { const l = list(); c.forEach((x) => { if (l.indexOf(x) < 0) { l.push(x); } }); n.className = l.join(' '); },
        remove(...c) { n.className = list().filter((x) => c.indexOf(x) < 0).join(' '); },
        contains(c) { return list().indexOf(c) >= 0; },
        toggle(c, force) {
          const on = force === undefined ? !this.contains(c) : !!force;
          if (on) { this.add(c); } else { this.remove(c); }
          return on;
        },
      };
    },
  });
  Object.defineProperty(Node.prototype, 'firstChild', { get() { return this.children[0] || null; } });
  Object.defineProperty(Node.prototype, 'lastChild', { get() { return this.children[this.children.length - 1] || null; } });
  Object.defineProperty(Node.prototype, 'id', {
    get() { return this.attrs.id || ''; },
    set(v) { this.setAttribute('id', v); },
  });
  // Real DOM semantics: the getter is the node's own text plus every descendant's, so a pane's
  // textContent is what the operator reads; the setter replaces the children.
  Object.defineProperty(Node.prototype, 'textContent', {
    get() { return this._text + this.children.map((c) => c.textContent).join(''); },
    set(v) { this._text = v == null ? '' : String(v); this.children = []; },
  });
  Object.defineProperty(Node.prototype, 'innerHTML', {
    get() { return ''; },
    // RL-129 enforced rather than described: clear with innerHTML, build with el()/textContent.
    set(v) { if (v !== '') { throw new Error('non-empty innerHTML assignment: ' + v); } this.children = []; this._text = ''; },
  });
  Object.defineProperty(Node.prototype, 'options', {
    get() { return walk(this, []).filter((n) => n.tag === 'option'); },
  });
  Object.defineProperty(Node.prototype, 'value', {
    get() {
      if (this.tag !== 'select') { return this._value === undefined ? '' : this._value; }
      const opts = this.options;
      const on = opts.filter((o) => o.selected);
      if (on.length) { return on[on.length - 1]._value || ''; }
      // A value no <option> carries leaves the select reading '' — not its first option.
      if (this._value !== undefined) {
        return opts.some((o) => (o._value || '') === this._value) ? this._value : '';
      }
      return opts.length ? (opts[0]._value || '') : '';
    },
    set(v) {
      this._value = String(v);
      if (this.tag === 'select') { this.options.forEach((o) => { o.selected = ((o._value || '') === this._value); }); }
    },
  });

  // fire mirrors the browser's user-initiated events: a disabled control dispatches nothing, and
  // the event bubbles so delegated listeners are reached as they would be.
  function fire(node, type) {
    if (node.disabled) { return false; }
    const evt = { type, target: node, currentTarget: node, preventDefault() {}, stopPropagation() {} };
    const chain = [];
    for (let n = node; n; n = n.parent) { chain.push(n); }
    chain.forEach((n) => (n._on[type] || []).forEach((fn) => {
      try { evt.currentTarget = n; fn.call(n, evt); } catch (e) { errors.push(e); }
    }));
    (docListeners[type] || []).forEach((fn) => { try { fn(evt); } catch (e) { errors.push(e); } });
    return true;
  }

  const root = new Node('body');
  const doc = {
    readyState: 'loading',
    body: root,
    documentElement: root,
    createElement(tag) { return new Node(String(tag).toLowerCase()); },
    createTextNode(t) { const n = new Node('#text'); n._text = String(t); return n; },
    // Telemetry ids resolve only if this harness's markup carries them, as in the browser; any other
    // id is auto-created detached, because boot() and wire() touch non-telemetry ids unguarded.
    getElementById(id) {
      requested.add(id);
      if (ids[id]) { return ids[id]; }
      if (String(id).indexOf('tel-') === 0) { unknownTel.add(id); return null; }
      const n = new Node('div'); n.setAttribute('id', id); return n;
    },
    querySelector(sel) { return query(root, sel)[0] || null; },
    querySelectorAll(sel) { return query(root, sel); },
    addEventListener(evt, fn) { (docListeners[evt] || (docListeners[evt] = [])).push(fn); },
    removeEventListener() {},
  };
  return { doc, root, ids, requested, unknownTel, errors, docListeners, fire, query, hasClass, Node };
}

// buildTelemetryDom mirrors the Phase 4 index.html: it is written out, not
// parsed, so an id the code binds and the markup lacks shows up here as a failure. The four new
// controls and four presets ship disabled; JS enables them once a report carrying `filters` arrives.
function buildTelemetryDom(dom) {
  const { doc, root } = dom;
  const section = doc.createElement('section');
  section.setAttribute('id', 'view-telemetry');
  root.appendChild(section);
  function add(tag, id, opts) {
    const n = doc.createElement(tag);
    n.setAttribute('id', id);
    Object.assign(n, opts || {});
    section.appendChild(n);
    return n;
  }
  function select(id, allLabel, disabled) {
    const s = add('select', id, { className: 'field', disabled: !!disabled });
    const o = doc.createElement('option'); o.value = ''; o.textContent = allLabel; s.appendChild(o);
    return s;
  }
  add('div', 'tel-banner', { className: 'tel-banner' });
  select('tel-agent', 'All agents');
  select('tel-instance', 'All runs');
  select('tel-model', 'All models', true);
  add('p', 'tel-model-note', { className: 'tel-note' });
  select('tel-step', 'All steps', true);
  add('input', 'tel-since', { type: 'datetime-local', disabled: true });
  add('input', 'tel-until', { type: 'datetime-local', disabled: true });
  [['tel-range-24h', 'Last 24 hours'], ['tel-range-7d', '7 days'], ['tel-range-30d', '30 days'], ['tel-range-all', 'All retained']]
    .forEach(([id, label]) => { add('button', id, { type: 'button', className: 'ghost inline tel-preset', disabled: true }).textContent = label; });
  add('button', 'tel-refresh', { type: 'button', className: 'ghost inline' }).textContent = 'Refresh';
  add('div', 'tel-filter-err', { className: 'validation', hidden: true });
  add('p', 'tel-compat', { className: 'tel-note', hidden: true });
  add('span', 'tel-fresh').textContent = 'not loaded yet';
  add('span', 'tel-endpoint').textContent = '—';
  add('p', 'tel-gate').textContent = 'recording state not read yet';
  add('div', 'tel-steps', { className: 'tel-pane' });
  add('p', 'tel-steps-note', { className: 'tel-note' });
  add('div', 'tel-breakdowns', { className: 'tel-pane' });
  add('p', 'tel-breakdowns-note', { className: 'tel-note' });
  add('span', 'tel-window').textContent = '—';
  add('div', 'tel-tokens', { className: 'tel-pane' });
  add('p', 'tel-tokens-note', { className: 'tel-note' });
  add('div', 'tel-metrics', { className: 'tel-pane' });
  add('p', 'tel-metrics-note', { className: 'tel-note' });
  return section;
}

// --- one browser: app.js loaded whole, booted, with its fetches captured -----------------

const allRequested = new Set();
const allUnknownTel = new Set();
let currentWorld = null;
process.on('unhandledRejection', (e) => { if (currentWorld) { currentWorld.dom.errors.push(e); } });

function flush() {
  let p = Promise.resolve();
  for (let i = 0; i < 8; i++) { p = p.then(() => new Promise((r) => setImmediate(r))); }
  return p;
}

async function makeWorld() {
  const dom = makeDom();
  const section = buildTelemetryDom(dom);
  const clock = { now: T0 };
  const timers = { intervals: 0, timeouts: 0 };
  const reqs = [];
  const routes = {
    status: okEnv(golden('status-healthy-all-green.json')),
    report: okEnv(prepReport('report-empty.json')),
    usage: okEnv(prepUsage()),
  };
  const recordInterval = () => { timers.intervals++; return timers.intervals; };
  const recordTimeout = () => { timers.timeouts++; return 1000 + timers.timeouts; };
  const window = {
    sessionStorage: { getItem: () => null, setItem() {} },
    setTimeout: recordTimeout,
    clearTimeout() {},
    prompt: () => '',
    location: { hash: '', pathname: '/' },
  };
  const ctx = vm.createContext({
    window, document: dom.doc, console,
    setInterval: recordInterval, setTimeout: recordTimeout, clearTimeout() {}, clearInterval() {},
    __clock: clock,
  });
  // Presets are anchored to a clock the harness moves, so "Refresh does not re-anchor" is observable.
  vm.runInContext(
    '(function () { var R = Date; class D extends R {' +
    ' constructor(...a) { if (a.length === 0) { super(__clock.now); } else { super(...a); } }' +
    ' static now() { return __clock.now; } } globalThis.Date = D; })();', ctx);
  // Bodies are parsed inside the context so `instanceof Array` and friends hold in app.js's realm.
  const CP = vm.runInContext('Promise', ctx);
  const CJSON = vm.runInContext('JSON', ctx);
  ctx.fetch = function (p) {
    reqs.push(p);
    let route = { code: 200, body: { ok: true, data: [] } };
    if (p.indexOf('/api/telemetry/report') === 0) { route = routes.report; }
    else if (p.indexOf('/api/telemetry/usage') === 0) { route = routes.usage; }
    else if (p === '/api/telemetry' || p.indexOf('/api/telemetry?') === 0) { route = routes.status; }
    const text = JSON.stringify(route.body);
    return CP.resolve({ status: route.code, json: () => CP.resolve(CJSON.parse(text)) });
  };
  vm.runInContext(src, ctx, { filename: 'app.js' });
  (dom.docListeners.DOMContentLoaded || []).forEach((fn) => { try { fn(); } catch (e) { dom.errors.push(e); } });
  await flush();
  const w = {
    dom, section, clock, timers, reqs, routes, ctx,
    bootIntervals: timers.intervals, bootTimeouts: timers.timeouts, refreshClicks: 0,
    VM: window.TelemetryViewModel,
    byId: (id) => dom.ids[id] || null,
    async activate() {
      try { await w.VM.activate(); } catch (e) { dom.errors.push(e); }
      await flush();
    },
    async fire(id, type) {
      const n = w.byId(id);
      if (!n) { return false; }
      if (id === 'tel-refresh' && type === 'click' && !n.disabled) { w.refreshClicks++; }
      const fired = dom.fire(n, type);
      await flush();
      return fired;
    },
    async set(id, value) {
      const n = w.byId(id);
      if (!n) { return false; }
      n.value = value;
      return w.fire(id, 'change');
    },
    lastReq(prefix) {
      for (let i = reqs.length - 1; i >= 0; i--) { if (reqs[i].indexOf(prefix) === 0) { return reqs[i]; } }
      return null;
    },
    params(prefix) {
      const p = w.lastReq(prefix);
      return p === null ? null : new URL(p, 'http://h').searchParams;
    },
  };
  currentWorld = w;
  return w;
}

function finishWorld(name, w) {
  w.dom.requested.forEach((id) => allRequested.add(id));
  w.dom.unknownTel.forEach((id) => allUnknownTel.add(id));
  const errs = w.dom.errors.map((e) => String(e && e.message || e));
  ok(name + ': no exception thrown inside app.js renders or handlers', errs.length === 0, errs.slice(0, 3));
  ok(name + ': the telemetry view registers no interval', w.timers.intervals === w.bootIntervals,
    'boot ' + w.bootIntervals + ', now ' + w.timers.intervals);
  ok(name + ': no telemetry interaction registers a timeout beyond the Refresh toast',
    w.timers.timeouts - w.bootTimeouts <= w.refreshClicks,
    (w.timers.timeouts - w.bootTimeouts) + ' timeouts for ' + w.refreshClicks + ' Refresh clicks');
}

async function guarded(name, fn) {
  try { await fn(); } catch (e) {
    ok(name + ': ran to completion', false, String(e && e.stack || e).split('\n').slice(0, 3).join(' | '));
  }
}

// --- reading what the operator sees ---------------------------------------------------------

function ownTexts(node, out) {
  out = out || [];
  if (node._text) { out.push(node._text); }
  node.children.forEach((c) => ownTexts(c, out));
  return out;
}
function q(scope, sel) { return scope ? scope.querySelectorAll(sel) : []; }
function directUsd(tr, dom) { return tr.children.filter((c) => c.tag === 'td' && dom.hasClass(c, 'tel-usd'))[0] || null; }
function optionValues(sel) { return sel ? sel.options.map((o) => o._value || '').filter((v) => v !== '') : []; }
function keysOf(params) { return params ? Array.from(params.keys()).sort() : null; }

const isStepRow = (r) => !Object.prototype.hasOwnProperty.call(r, 'kind') || r.kind === 'step';
const lineCount = (cost) => Math.max(1, ((cost && cost.parts) || []).length);

// The dollar-cell rule (D20, telUSD): a figure is printed verbatim, an unpriced model says so, a
// gateway says why, and a partial figure is never shown as a sum.
function usdCheck(name, cell, fig) {
  if (!cell) { ok(name + ': has a td.tel-usd dollar cell', false); return; }
  const t = cell.textContent;
  if (fig.usd !== null && fig.usd !== undefined) {
    ok(name + ': prints "$' + fig.usd + '" verbatim', fig.after_as_of ? t.indexOf('$' + fig.usd) === 0 : t === '$' + fig.usd, JSON.stringify(t));
  } else if (fig.rate_state === 'no_rate') {
    const want = fig.via_gateway ? COPY_NO_RATE_GW : COPY_NO_RATE;
    eq(name + ': says "' + want + '"', t, want);
  } else if (fig.rate_state === 'partial') {
    ok(name + ': a partial figure shows no sum (starts "no sum", no "$")', t.indexOf('no sum') === 0 && t.indexOf('$') < 0, JSON.stringify(t));
  }
}

function assertPanes(tag, w, rep) {
  const dom = w.dom;
  const steps = w.byId('tel-steps');
  const bd = w.byId('tel-breakdowns');
  const tok = w.byId('tel-tokens');
  const met = w.byId('tel-metrics');
  const all = ownTexts(w.section);
  const joined = w.section.textContent;

  ok(tag + ': no "null", "undefined", "NaN", "[object Object]" or "Invalid Date" in the rendered section',
    !all.some((t) => HYGIENE_RE.test(t)), all.filter((t) => HYGIENE_RE.test(t)).slice(0, 3));
  ok(tag + ': no flat at-close figure (987654321) reaches any pane', !AT_CLOSE_RE.test(joined) && !all.some((t) => AT_CLOSE_RE.test(t)),
    all.filter((t) => AT_CLOSE_RE.test(t)).slice(0, 3));
  ok(tag + ': no usage-payload figure reaches any pane (RL-121: usage is the banner\'s only)', !USAGE_RE.test(joined),
    all.filter((t) => USAGE_RE.test(t)).slice(0, 3));
  ok(tag + ': ' + COPY_IDLE + ' is never printed', joined.indexOf(COPY_IDLE) < 0);

  const stepRows = (rep.rows || []).filter(isStepRow);
  const trs = q(steps, 'tr.tel-step-row');
  eq(tag + ': Step timings lists one tr.tel-step-row per kind-step row', trs.length, stepRows.length);
  stepRows.forEach((r, i) => {
    const title = r.step_title || r.step;
    ok(tag + ': step row ' + i + ' names its step "' + title + '"', !!trs[i] && trs[i].textContent.indexOf(title) >= 0);
    if (trs[i] && r.cost && r.cost.total) { usdCheck(tag + ': step row "' + title + '" dollar cell', directUsd(trs[i], dom), r.cost.total); }
    if (trs[i] && r.cost && !r.cost.total) {
      const c = directUsd(trs[i], dom);
      ok(tag + ': step row "' + title + '" with no cost total prints no dollar figure', !c || !/\$\d/.test(c.textContent), c && c.textContent);
    }
  });
  // RL-126 by position, not by source text: the cell under "Model" holds the reported ids and the
  // cell under "Configured profile" holds the profile. Both often name the same model, so only a
  // row whose two values differ can tell a swap apart — report-cost has such rows.
  const profileText = (r) => (Object.prototype.hasOwnProperty.call(r, 'profile')
    ? (r.profile === null ? '—' : r.profile) : (r.model ? r.model : '—'));
  const cellUnder = (scope, tr, heading) => {
    const i = q(scope, 'th').map((th) => th.textContent).indexOf(heading);
    const tds = tr.children.filter((c) => c.tag === 'td');
    return i >= 0 && tds[i] ? tds[i].textContent : null;
  };
  stepRows.forEach((r, i) => {
    if (!trs[i]) { return; }
    const models = (r.models || []).length > 0 ? r.models.join(', ') : '—';
    eq(tag + ': step row ' + i + ' shows its reported ids under "Model"', cellUnder(steps, trs[i], 'Model'), models);
    eq(tag + ': step row ' + i + ' shows its profile under "Configured profile"', cellUnder(steps, trs[i], 'Configured profile'), profileText(r));
  });
  if (rep.totals) {
    const want = [];
    const push = (cost, profile) => {
      const parts = (cost && cost.parts) || [];
      if (parts.length === 0) { want.push(['—', profile]); return; }
      parts.forEach((p) => want.push([p.reported_model, profile]));
    };
    stepRows.forEach((r) => push(r.cost, profileText(r)));
    (rep.run_lines || []).forEach((l) => push(l.cost, '—'));
    (rep.unattributed || []).forEach((u) => push(u.cost, '—'));
    const toks = q(tok, 'tr.tel-tok-row');
    const got = toks.map((tr) => [cellUnder(tok, tr, 'Model'), cellUnder(tok, tr, 'Configured profile')]);
    eq(tag + ': Token usage shows each line\'s reported model under "Model" and its profile under "Configured profile"',
      JSON.stringify(got), JSON.stringify(want));
  }
  if ((rep.rows || []).some((r) => r.kind === 'run_line')) {
    ok(tag + ': the kind run_line row is not listed in Step timings', steps && steps.textContent.indexOf(RUN_LINE_MARKER) < 0);
    ok(tag + ': the kind run_line row is not listed in Token usage', tok && tok.textContent.indexOf(RUN_LINE_MARKER) < 0);
  }

  const b = rep.breakdowns || { by_agent: [], by_model: [], by_run: [], by_step: [] };
  const tables = [['tel-bd-agent', b.by_agent, 'agent'], ['tel-bd-model', b.by_model, 'reported_model'],
    ['tel-bd-run', b.by_run, 'instance_id'], ['tel-bd-step', b.by_step, 'step_label']];
  tables.forEach(([cls, entries, key]) => {
    const rows = q(bd, 'table.' + cls + ' tr.tel-bd-row');
    eq(tag + ': Breakdowns table.' + cls + ' has one tr.tel-bd-row per entry', rows.length, entries.length);
    entries.forEach((e, i) => {
      if (!rows[i]) { return; }
      const t = rows[i].textContent;
      ok(tag + ': ' + cls + ' row ' + i + ' names "' + e[key] + '" and carries in_tokens ' + e.in_tokens + ' and requests ' + e.requests,
        t.indexOf(e[key]) >= 0 && t.indexOf(String(e.in_tokens)) >= 0 && t.indexOf(String(e.requests)) >= 0, JSON.stringify(t));
      usdCheck(tag + ': ' + cls + ' "' + e[key] + '" dollar cell', directUsd(rows[i], dom), e);
    });
  });
  const wantLines = b.by_run.reduce((n, r) => n + (r.steps ? 1 : 0) + (r.lines || []).length, 0);
  const wantGrading = b.by_run.reduce((n, r) => n + (r.grading ? 1 : 0), 0);
  eq(tag + ': tel-bd-run has one tr.tel-bd-line per steps sub-line and lines[] scope', q(bd, 'table.tel-bd-run tr.tel-bd-line').length, wantLines);
  eq(tag + ': tel-bd-run has one tr.tel-bd-grading per grading sub-line', q(bd, 'table.tel-bd-run tr.tel-bd-grading').length, wantGrading);
  ok(tag + ': the Breakdowns pane is never blank', !!bd && bd.textContent.trim() !== '');

  const wantTok = stepRows.reduce((n, r) => n + lineCount(r.cost), 0)
    + (rep.run_lines || []).reduce((n, l) => n + lineCount(l.cost), 0)
    + (rep.unattributed || []).reduce((n, u) => n + lineCount(u.cost), 0);
  eq(tag + ': Token usage has one tr.tel-tok-row per part (or one per part-less line)', q(tok, 'tr.tel-tok-row').length, wantTok);
  const totals = q(tok, 'tr.tel-total');
  if (wantTok > 0) { eq(tag + ': Token usage ends in exactly one tr.tel-total', totals.length, 1); }
  if (wantTok > 0 && rep.totals && rep.totals.total) {
    usdCheck(tag + ': the Token usage total dollar cell', totals[0] ? directUsd(totals[0], dom) : null, rep.totals.total);
    if (rep.totals.total.usd === null) {
      ok(tag + ': the totals line shows no "$" figure (totals.total.usd is null)', !!totals[0] && !/\$\d/.test(totals[0].textContent), totals[0] && JSON.stringify(totals[0].textContent));
    }
  }
  // The per-entry dollar checks above only run on rows that exist; these keep the "no rate" and
  // gateway wording from passing vacuously on a pane that renders no rows at all.
  const usdTexts = q(w.section, 'td.tel-usd').map((c) => c.textContent);
  const figs = b.by_agent.concat(b.by_model, b.by_run, b.by_step)
    .concat(stepRows.map((r) => r.cost && r.cost.total).filter(Boolean));
  if (figs.some((f) => f.usd === null && f.rate_state === 'no_rate' && !f.via_gateway)) {
    ok(tag + ': an unpriced model\'s dollar cell says "' + COPY_NO_RATE + '"', usdTexts.indexOf(COPY_NO_RATE) >= 0);
  }
  if (figs.some((f) => f.usd === null && f.rate_state === 'no_rate' && f.via_gateway)) {
    ok(tag + ': a gateway\'s dollar cell says "' + COPY_NO_RATE_GW + '"', usdTexts.indexOf(COPY_NO_RATE_GW) >= 0);
  }

  const wantMet = b.by_agent.length + b.by_run.length;
  const wantModels = b.by_agent.concat(b.by_run).reduce((n, e) => n + (e.models || []).length, 0);
  eq(tag + ': Session metrics has one tr.tel-met-row per by_agent and by_run entry', q(met, 'tr.tel-met-row').length, wantMet);
  eq(tag + ': Session metrics has one tr.tel-model-row per models[] entry', q(met, 'tr.tel-model-row').length, wantModels);

  const oldest = rep.coverage ? rep.coverage.oldest_retained_ts : null;
  const cover = oldest ? COPY_COVER + oldest : COPY_COVER_NULL;
  q(w.section, 'tr.tel-total').forEach((t, i) => {
    ok(tag + ': tr.tel-total ' + i + ' states "' + cover + '"', t.textContent.indexOf(cover) >= 0, JSON.stringify(t.textContent));
  });
  if (b.by_agent.length > 0) {
    ok(tag + ': the Breakdowns header states "' + cover + '"', !!bd && bd.textContent.indexOf(cover) >= 0);
    ok(tag + ': the Session metrics header states "' + cover + '"', !!met && met.textContent.indexOf(cover) >= 0);
  }
  const win = w.byId('tel-window');
  eq(tag + ': the default range (no since/until) states its oldest date', win && win.textContent,
    oldest ? COPY_RANGE_ALL + oldest : COPY_RANGE_NONE);

  NEW_CONTROLS.forEach((id) => {
    const n = w.byId(id);
    ok(tag + ': #' + id + ' is enabled once a report carrying filters arrives', !!n && n.disabled === false);
  });
  const compat = w.byId('tel-compat');
  ok(tag + ': #tel-compat stays hidden for a report carrying filters', !!compat && compat.hidden === true);
}

// --- the cases ---------------------------------------------------------------------------

async function paneCase(name, mutate) {
  await guarded(name, async () => {
    const w = await makeWorld();
    const rep = prepReport(name);
    if (mutate) { mutate(rep); }
    w.routes.report = okEnv(rep);
    await w.activate();
    assertPanes(name, w, rep);
    if (name === 'report-cost.json') {
      // Positive control for the sentinel: a cost.total integer does reach the screen, so the
      // at-close absence above is a fact about those keys and not about an empty pane.
      ok(name + ': positive control — cost.total in_tokens 123456789 appears in Step timings',
        w.byId('tel-steps').textContent.indexOf('123456789') >= 0);
    }
    const met = w.byId('tel-metrics').textContent;
    if (name === 'report-rows.json') {
      ok(name + ': Session metrics says every step was recorded before the upgrade', met.indexOf(COPY_METRICS_BEFORE) >= 0, JSON.stringify(met));
    }
    if (name === 'report-empty.json') {
      ok(name + ': Session metrics says "' + COPY_METRICS_NONE + '"', met.indexOf(COPY_METRICS_NONE) >= 0, JSON.stringify(met));
    }
    if (name === 'report-corrupt.json') {
      const s = w.byId('tel-steps').textContent;
      ok(name + ': the loss line is printed and "No step records yet" is not', s.indexOf('unreadable lines skipped') >= 0 && s.indexOf('No step records yet') < 0, JSON.stringify(s));
    }
    finishWorld(name, w);
  });
}

async function kindStrippedCase() {
  const name = 'report-rows.json with every kind removed';
  await guarded(name, async () => {
    const w = await makeWorld();
    const rep = prepReport('report-rows.json');
    rep.rows.forEach((r) => { delete r.kind; });
    w.routes.report = okEnv(rep);
    await w.activate();
    eq(name + ': a row with no kind is listed as a step', q(w.byId('tel-steps'), 'tr.tel-step-row').length, rep.rows.length);
    finishWorld(name, w);
  });
}

// No golden reaches the third empty branch (D19): steps closed, none before the upgrade, none with
// a figure. Without this case the idle sentence could return on that branch unseen.
async function figurelessCase() {
  const name = 'report-rows.json with only figureless closed scopes';
  await guarded(name, async () => {
    const w = await makeWorld();
    const rep = prepReport('report-rows.json');
    rep.coverage.scopes_by_state.before_upgrade = 0;
    rep.coverage.scopes_by_state.unmeasured = 1;
    rep.coverage.no_figure_by_reason.transcript_expired = 1;
    w.routes.report = okEnv(rep);
    await w.activate();
    const met = w.byId('tel-metrics').textContent;
    ok(name + ': Session metrics says no step in this range has a figure yet', met.indexOf('No step in this range has a figure yet') >= 0, JSON.stringify(met));
    ok(name + ': ' + COPY_IDLE + ' is never printed', met.indexOf(COPY_IDLE) < 0);
    finishWorld(name, w);
  });
}

async function controlsCase() {
  const name = 'controls';
  await guarded(name, async () => {
    const w = await makeWorld();
    const rep = prepReport('report-cost.json');
    // An agent with no row: offered only if options come from the payload, not from rows (RL-118).
    rep.filters.options.agents.push('echo');
    const o = rep.filters.options;
    w.routes.report = okEnv(rep);
    await w.activate();

    eq(name + ': tel-agent offers filters.options.agents in order', optionValues(w.byId('tel-agent')), o.agents);
    eq(name + ': tel-instance offers filters.options.runs in order', optionValues(w.byId('tel-instance')), o.runs);
    eq(name + ': tel-model offers filters.options.models in order', optionValues(w.byId('tel-model')), o.models);
    eq(name + ': tel-step offers steps[].value then run_lines', optionValues(w.byId('tel-step')), o.steps.map((s) => s.value).concat(o.run_lines));
    const stepOpts = w.byId('tel-step') ? w.byId('tel-step').options : [];
    o.steps.forEach((s) => {
      const opt = stepOpts.filter((x) => x._value === s.value)[0];
      ok(name + ': step option ' + s.value + ' shows its title and formula', !!opt && opt.textContent.indexOf(s.title) >= 0 && opt.textContent.indexOf(s.formula) >= 0, opt && opt.textContent);
    });
    o.run_lines.forEach((l) => {
      const opt = stepOpts.filter((x) => x._value === l)[0];
      ok(name + ': run-line option ' + l + ' reads "' + RUNLINE_WORDS[l] + '"', !!opt && opt.textContent.indexOf(RUNLINE_WORDS[l]) >= 0, opt && opt.textContent);
    });

    const R = '/api/telemetry/report', U = '/api/telemetry/usage';
    const LOCAL_SINCE = '2026-08-10T09:00', LOCAL_UNTIL = '2026-08-11T09:00';
    const CDate = vm.runInContext('Date', w.ctx);
    const want = { agent: 'alpha', instance: 'a-1', model: 'claude-opus-5-5', step: o.steps[0].value };
    await w.set('tel-agent', want.agent);
    eq(name + ': tel-agent puts agent on the report request', w.params(R) && w.params(R).get('agent'), want.agent);
    await w.set('tel-instance', want.instance);
    eq(name + ': tel-instance puts instance on the report request', w.params(R) && w.params(R).get('instance'), want.instance);
    await w.set('tel-model', want.model);
    eq(name + ': tel-model puts model on the report request', w.params(R) && w.params(R).get('model'), want.model);
    await w.set('tel-step', want.step);
    eq(name + ': tel-step puts step on the report request', w.params(R) && w.params(R).get('step'), want.step);
    await w.set('tel-since', LOCAL_SINCE);
    await w.set('tel-until', LOCAL_UNTIL);
    const p = w.params(R);
    eq(name + ': with all six set, the report request carries exactly the six keys', keysOf(p), ['agent', 'instance', 'model', 'since', 'step', 'until']);
    Object.keys(want).forEach((k) => eq(name + ': report ' + k + ' decodes to the chosen value', p && p.get(k), want[k]));
    [['since', LOCAL_SINCE], ['until', LOCAL_UNTIL]].forEach(([k, local]) => {
      const v = p && p.get(k);
      ok(name + ': report ' + k + ' is the chosen local time as a UTC instant', !!v && /Z$/.test(v) && Date.parse(v) === new CDate(local).getTime(), v);
    });
    const u = w.params(U);
    eq(name + ': the usage request carries only agent and instance (RL-121)', keysOf(u), ['agent', 'instance']);
    eq(name + ': usage agent and instance are the chosen values', u && [u.get('agent'), u.get('instance')], [want.agent, want.instance]);
    if (p && p.get('since') && p.get('until')) {
      eq(name + ': the range line states the chosen range', w.byId('tel-window').textContent, p.get('since') + ' to ' + p.get('until'));
    }

    // Presets compute two instants once (RL-123): Refresh re-sends them; re-picking re-anchors.
    const iso = (ms) => new Date(ms).toISOString();
    await w.fire('tel-range-24h', 'click');
    let pr = w.params(R);
    eq(name + ': Last 24 hours sends since = now-24h, until = now', pr && [pr.get('since'), pr.get('until')], [iso(T0 - DAY), iso(T0)]);
    eq(name + ': a preset keeps the other four filters on the request', pr && ['agent', 'instance', 'model', 'step'].map((k) => pr.get(k)),
      [want.agent, want.instance, want.model, want.step]);
    w.clock.now = T0 + HOUR;
    await w.fire('tel-refresh', 'click');
    pr = w.params(R);
    eq(name + ': Refresh an hour later re-sends the same instants (no re-anchor)', pr && [pr.get('since'), pr.get('until')], [iso(T0 - DAY), iso(T0)]);
    await w.fire('tel-range-24h', 'click');
    pr = w.params(R);
    eq(name + ': picking Last 24 hours again re-anchors to the new now', pr && [pr.get('since'), pr.get('until')], [iso(T0 + HOUR - DAY), iso(T0 + HOUR)]);
    await w.fire('tel-range-7d', 'click');
    pr = w.params(R);
    eq(name + ': 7 days sends since = now-7d', pr && [pr.get('since'), pr.get('until')], [iso(T0 + HOUR - 7 * DAY), iso(T0 + HOUR)]);
    await w.fire('tel-range-30d', 'click');
    pr = w.params(R);
    eq(name + ': 30 days sends since = now-30d', pr && [pr.get('since'), pr.get('until')], [iso(T0 + HOUR - 30 * DAY), iso(T0 + HOUR)]);
    await w.fire('tel-range-all', 'click');
    pr = w.params(R);
    ok(name + ': All retained sends neither since nor until', !!pr && !pr.has('since') && !pr.has('until') && pr.has('agent'), pr && keysOf(pr));
    await w.set('tel-model', '');
    pr = w.params(R);
    ok(name + ': clearing tel-model drops model from the request', !!pr && !pr.has('model') && pr.has('agent'), pr && keysOf(pr));
    finishWorld(name, w);
  });
}

async function olderAfCase() {
  const name = 'older af (no filters key)';
  await guarded(name, async () => {
    const w = await makeWorld();
    w.routes.report = okEnv(prepReport('report-cost.json'));
    await w.activate();
    // Positive control: the controls are live before the older af answers, so their being disabled
    // afterwards is the older-af branch's doing and not the markup's default.
    ok(name + ': precondition — the new controls are enabled against a new af', NEW_CONTROLS.every((id) => w.byId(id) && w.byId(id).disabled === false));
    await w.set('tel-model', 'claude-opus-5-5');
    await w.fire('tel-range-24h', 'click');

    const old = olderAfReport();
    w.routes.report = okEnv(old);
    await w.fire('tel-refresh', 'click');
    NEW_CONTROLS.forEach((id) => ok(name + ': #' + id + ' is disabled', !!w.byId(id) && w.byId(id).disabled === true));
    ['tel-agent', 'tel-instance'].forEach((id) => ok(name + ': #' + id + ' stays enabled', w.byId(id).disabled === false));
    const compat = w.byId('tel-compat');
    ok(name + ': #tel-compat is shown', !!compat && compat.hidden === false);
    eq(name + ': #tel-compat explains the older af', compat && compat.textContent, COPY_COMPAT);
    eq(name + ': agent options fall back to the rows (RL-118)', optionValues(w.byId('tel-agent')), ['manager']);
    eq(name + ': run options fall back to the rows (RL-118)', optionValues(w.byId('tel-instance')), ['af-580-1']);
    eq(name + ': Step timings still lists every row', q(w.byId('tel-steps'), 'tr.tel-step-row').length, old.rows.length);
    ['tel-breakdowns', 'tel-tokens', 'tel-metrics'].forEach((id) => {
      ok(name + ': #' + id + ' says "' + COPY_NO_COST + '"', !!w.byId(id) && w.byId(id).textContent.indexOf(COPY_NO_COST) >= 0, w.byId(id) && JSON.stringify(w.byId(id).textContent));
    });
    const all = ownTexts(w.section);
    ok(name + ': no "null" or "undefined" in the rendered section', !all.some((t) => HYGIENE_RE.test(t)), all.filter((t) => HYGIENE_RE.test(t)).slice(0, 3));
    ok(name + ': no flat at-close figure reaches any pane', !AT_CLOSE_RE.test(w.section.textContent));

    // A disabled control dispatches nothing, as in the browser; the next read sends only the two
    // filters an older af understands (DD:395).
    await w.set('tel-model', 'claude-opus-5-5');
    await w.fire('tel-range-24h', 'click');
    await w.fire('tel-refresh', 'click');
    const keys = keysOf(w.params('/api/telemetry/report')) || [];
    ok(name + ': the next report request sends no flag an older af would reject', keys.every((k) => k === 'agent' || k === 'instance'), keys);
    finishWorld(name, w);
  });
}

// RL-117: the error envelope and a relay failure lack `filters` too, and neither is an older af.
async function notOlderAfCase(label, route, shown) {
  const name = 'not an older af: ' + label;
  await guarded(name, async () => {
    const w = await makeWorld();
    w.routes.report = okEnv(prepReport('report-cost.json'));
    await w.activate();
    const before = ['tel-agent', 'tel-instance', 'tel-model', 'tel-step'].map((id) => optionValues(w.byId(id)));
    ok(name + ': precondition — options were offered and the new controls enabled',
      before.every((v) => v.length > 0) && NEW_CONTROLS.every((id) => w.byId(id) && w.byId(id).disabled === false));
    w.routes.report = route;
    await w.fire('tel-refresh', 'click');
    NEW_CONTROLS.forEach((id) => ok(name + ': #' + id + ' is not disabled', !!w.byId(id) && w.byId(id).disabled === false));
    ok(name + ': #tel-compat stays hidden', !!w.byId('tel-compat') && w.byId('tel-compat').hidden === true);
    eq(name + ': the options are not wiped', ['tel-agent', 'tel-instance', 'tel-model', 'tel-step'].map((id) => optionValues(w.byId(id))), before);
    ok(name + ': Step timings prints "' + shown + '"', w.byId('tel-steps').textContent.indexOf(shown) >= 0, JSON.stringify(w.byId('tel-steps').textContent));
    finishWorld(name, w);
  });
}

function contractSurface() {
  ['renderTelemetryBreakdowns', 'telQuery', 'telUSD', 'telStateLabel', 'telExactFrom', 'telCoverSince',
    'telRangeText', 'telPresetRange', 'telOlderAf', 'telFillStepSelect'].forEach((n) => {
    ok('contract: app.js defines function ' + n, src.indexOf('function ' + n + '(') >= 0);
  });
  ['TEL_REASON_LABELS', 'TEL_STATE_LABELS', 'TEL_PART_WORDS', 'TEL_RUNLINE_WORDS'].forEach((n) => {
    ok('contract: app.js defines table ' + n, src.indexOf('var ' + n + ' = ') >= 0);
  });
}

async function vmSurface() {
  await guarded('view model', async () => {
    const w = await makeWorld();
    const V = w.VM || {};
    ['choosePreset', 'setFilter', 'freezeOptions'].forEach((m) => ok('contract: TelemetryViewModel.' + m + ' is a method', typeof V[m] === 'function'));
    eq('contract: TelemetryViewModel range and filter fields start empty', [V.model, V.step, V.since, V.until], ['', '', '', '']);
    eq('contract: TelemetryViewModel starts on the all-retained preset and a new af', [V.preset, V.olderAf], ['all', false]);
    finishWorld('view model', w);
  });
}

(async function main() {
  contractSurface();
  await vmSurface();
  for (const g of ['report-empty.json', 'report-rows.json', 'report-corrupt.json', 'report-requests.json']) { await paneCase(g); }
  await paneCase('report-cost.json', (rep) => { rep.rows[0].cost.total.in_tokens = 123456789; });
  await kindStrippedCase();
  await figurelessCase();
  await controlsCase();
  await olderAfCase();
  await notOlderAfCase('error envelope', okEnv({ v: 1, state: 'error', error: '--since is after --until' }), '--since is after --until');
  await notOlderAfCase('relay failure', { code: 502, body: { ok: false, message: 'the relay could not run af' } }, 'the relay could not run af');

  // The behavioural twin of HostsPresent: every contract id is bound by the code, and the code binds
  // no telemetry id the contract's markup does not carry.
  CONTRACT_IDS.forEach((id) => ok('app.js binds #' + id, allRequested.has(id)));
  ok('app.js binds no telemetry id outside the contract', allUnknownTel.size === 0, Array.from(allUnknownTel));

  // --- report ----------------------------------------------------------------------------

  console.log((fail === 0 ? 'PASS' : 'FAIL') + ': telemetry panes behaviour — ' + pass + ' passed, ' + fail + ' failed');
  process.exit(fail === 0 ? 0 : 1);
})();
