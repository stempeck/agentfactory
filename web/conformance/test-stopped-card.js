// Behavioural proof of the shipped stopped-agent card, its Up button and the start report:
//
//   node web/conformance/test-stopped-card.js
//   make conformance                       # same command, local<->CI parity
//
// It drives the SHIPPED FloorViewModel, render, renderDarkGroup, darkCard and their helpers (the same
// bytes served to the browser) over a stub DOM and a scripted API whose replies the script releases
// by hand, and asserts what the operator sees and what the page sends. Web/internal/web's Go tests
// are source scans; these rules are only visible when the code runs:
//
//     if (!a || !(a.open_step_id || a.step_id)) return null;   // a fallback draws another agent's step
//     var open = a.step_state === 'error' ? null : openStepOf(a); // stale data drawn as current fact
//     starting: {},                                            // "constructor" reads as in flight forever
'use strict';
const fs = require('fs');
const path = require('path');

const APP = path.join(__dirname, '..', 'internal', 'web', 'static', 'app.js');
const src = fs.readFileSync(APP, 'utf8');

let pass = 0, fail = 0;
function ok(name, cond, extra) {
  if (cond) { pass++; } else { fail++; console.log('FAIL', name, extra === undefined ? '' : extra); }
}
function eq(name, got, want) {
  const g = JSON.stringify(got), w = JSON.stringify(want);
  ok(name, g === w, 'got ' + g + ' want ' + w);
}

// --- extract the shipped source --------------------------------------------------------

function sliceBalanced(from) {
  const open = src.indexOf('{', from);
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === '{') { depth++; }
    else if (src[i] === '}') { depth--; if (depth === 0) { return src.slice(from, i + 1); } }
  }
  throw new Error('unbalanced braces at ' + from);
}
// A missing function is reported and left out, so the cases still run and each one says what it
// could not see, instead of one throw hiding every case.
const missing = [];
function funcSrc(name) {
  const at = src.indexOf('function ' + name + '(');
  if (at < 0) { missing.push('function ' + name); return ''; }
  return sliceBalanced(at);
}
function varSrc(name) {
  const at = src.indexOf('var ' + name + ' = ');
  if (at < 0) { missing.push('var ' + name); return ''; }
  let depth = 0;
  for (let i = at; i < src.length; i++) {
    const c = src[i];
    if (c === '{' || c === '[' || c === '(') { depth++; }
    else if (c === '}' || c === ']' || c === ')') { depth--; }
    else if (c === ';' && depth === 0) { return src.slice(at, i + 1); }
  }
  throw new Error('app.js: unterminated var ' + name);
}

const SHIPPED = ['FILTERS', 'STATUS', 'FloorViewModel'].map(varSrc).concat([
  'el', 'recoveryLook', 'contextLook', 'badgeEl', 'appendHealthBadges', 'showError', 'render',
  'renderDarkGroup', 'card', 'summarizeInputs', 'darkCard', 'tickStale',
  'openStepOf', 'openStepLabel', 'showStartReport',
].map(funcSrc)).join('\n');
missing.forEach((m) => ok('harness: app.js declares ' + m, false));

// eslint-disable-next-line no-new-func
const factory = new Function('API', 'byId', 'document', 'toast', 'AppViewModel', 'ConfirmViewModel',
  'report', 'syncFilterButtons', SHIPPED + '\n return { vm: FloorViewModel };');

// --- a stub DOM --------------------------------------------------------------------------

function makeDom() {
  const ids = {};
  function Node(tag) {
    this.tag = tag;
    this.attrs = {};
    this.className = '';
    this.children = [];
    this.hidden = false;
    this.disabled = false;
    this.type = '';
    this.parent = null;
    this._text = '';
  }
  Node.prototype.setAttribute = function (k, v) { this.attrs[k] = String(v); if (k === 'id') { ids[v] = this; } };
  Node.prototype.getAttribute = function (k) {
    return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null;
  };
  Node.prototype.appendChild = function (n) { n.parent = this; this.children.push(n); return n; };
  Node.prototype.addEventListener = function (evt, fn) { (this._on || (this._on = {}))[evt] = fn; };
  // Like test-settings.js's stub, click() fires on a disabled button too, so "a second click sends
  // nothing" is held by the POST count and the view-model's own guard, not by the stub.
  Node.prototype.click = function () { if (this._on && this._on.click) { this._on.click(); } };
  // A browser scrolls nothing to a hidden element, so whether the node was hidden is kept with each call.
  Node.prototype.scrollIntoView = function (opts) {
    (this._scrolls || (this._scrolls = [])).push({ opts, hidden: this.hidden });
  };
  Object.defineProperty(Node.prototype, 'textContent', {
    get() { return this._text; },
    set(v) { this._text = String(v); this.children = []; },
  });
  Object.defineProperty(Node.prototype, 'innerHTML', {
    get() { return ''; },
    set(v) { if (v !== '') { throw new Error('non-empty innerHTML assignment: ' + v); } this.children = []; },
  });
  const doc = {
    createElement(tag) { return new Node(tag); },
    createTextNode(t) { const n = new Node('#text'); n._text = String(t); return n; },
    getElementById(id) { return ids[id] || null; },
  };
  function add(tag, id, hidden) {
    const n = doc.createElement(tag);
    n.setAttribute('id', id);
    n.hidden = !!hidden;
    return n;
  }
  add('ul', 'grid');
  add('span', 'lit-count');
  add('span', 'lit-label');
  add('div', 'empty', true);
  add('div', 'errbox', true);
  add('span', 'errmsg');
  add('ul', 'dark-grid', true);
  add('div', 'dark-label', true);
  add('span', 'dark-count');
  add('span', 'stale');
  const report = add('section', 'start-report', true);
  report.appendChild(add('h3', 'start-report-title'));
  report.appendChild(add('pre', 'start-report-text'));
  report.appendChild(add('button', 'start-report-dismiss'));
  return { doc, ids };
}

// --- one page: a fresh view-model, DOM and API per case ----------------------------------

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function flush() {
  let p = Promise.resolve();
  for (let i = 0; i < 12; i++) { p = p.then(() => new Promise((r) => setImmediate(r))); }
  return p;
}

let currentPage = null;
process.on('unhandledRejection', (e) => { if (currentPage) { currentPage.errors.push(e); } });

function makePage() {
  const dom = makeDom();
  const gets = [], posts = [], toasts = [];
  const API = {
    get(p, opts) { const d = deferred(); gets.push({ path: p, opts, d }); return d.promise; },
    post(p, body) { const d = deferred(); posts.push({ path: p, body, d }); return d.promise; },
  };
  const AppViewModel = { lastUpdated: '', navigate() {} };
  const ConfirmViewModel = { request() {} };
  const report = () => (env) => env;
  const byId = (id) => dom.doc.getElementById(id);
  const { vm } = factory(API, byId, dom.doc, (m) => toasts.push(m), AppViewModel, ConfirmViewModel,
    report, () => {});
  const page = { dom, vm, gets, posts, toasts, errors: [], answered: 0 };
  page.byId = byId;
  // answer releases the oldest unanswered GET /api/agents with `env`, or rejects it with an Error.
  page.answer = async (env) => {
    const g = gets[page.answered++];
    if (!g) { throw new Error('no GET /api/agents is waiting for an answer'); }
    if (env instanceof Error) { g.d.reject(env); } else { g.d.resolve(env); }
    await flush();
  };
  page.load = async (agents) => {
    vm.refresh();
    await page.answer({ ok: true, data: agents });
  };
  page.reply = async (i, env) => {
    if (env instanceof Error) { posts[i].d.reject(env); } else { posts[i].d.resolve(env); }
    await flush();
  };
  currentPage = page;
  return page;
}

async function guarded(name, fn) {
  try { await fn(); } catch (e) {
    ok(name + ': ran to completion', false, String(e && e.stack || e).split('\n').slice(0, 3).join(' | '));
  }
}

// healthy is asserted in every case that is not about a failure: a throw inside darkCard is caught by
// refresh's catch and drawn as an error, so without it a "no Up" assertion would pass on a crash.
function healthy(name, page) {
  ok(name + ': no error box', page.byId('errbox').hidden === true, page.byId('errmsg')._text);
  ok(name + ': readFailed is false', page.vm.readFailed === false, page.vm.readFailed);
  ok(name + ': no exception escaped', page.errors.length === 0, page.errors.map(String).slice(0, 2));
}

// --- reading what the operator sees ------------------------------------------------------

function walk(node, out) {
  node.children.forEach((c) => { out.push(c); walk(c, out); });
  return out;
}
function textOf(node) {
  return [node._text].concat(walk(node, []).map((n) => n._text)).join('');
}
function hasClass(n, c) { return String(n.className || '').split(/\s+/).indexOf(c) >= 0; }
function darkCardOf(page, name) {
  return page.byId('dark-grid').children.filter((c) => c.attrs['data-name'] === name)[0] || null;
}
function buttonsOf(card) { return card ? walk(card, []).filter((n) => n.tag === 'button') : []; }
function upOf(card) { return buttonsOf(card).filter((b) => b._text !== 'View')[0] || null; }
function stepLines(card) {
  return card ? card.children.filter((c) => c.tag === 'div' && hasClass(c, 'step')) : [];
}
function currentStepOf(card) {
  const line = stepLines(card).filter((s) => s.children.some((c) => c._text === 'Current Step:'))[0];
  if (!line) { return null; }
  const tt = line.children.filter((c) => hasClass(c, 'tt'))[0];
  return { nm: line.children.filter((c) => hasClass(c, 'nm')).map((c) => c._text).join(''), tt: tt ? tt._text : null };
}
function unknownLine(card) {
  return stepLines(card).some((s) => textOf(s) === 'step unknown: the issue store could not be read');
}
function onlyView(card) {
  const b = buttonsOf(card);
  return b.length === 1 && b[0]._text === 'View';
}
function upPosts(page) { return page.posts.map((p) => p.path); }

// existing is what the card drew before this feature, held for every row a case renders.
function existing(name, card, a) {
  if (!card) { ok('existing elements: ' + name + ': the card is drawn', false); return; }
  ok('existing elements: ' + name + ': root class', card.className === 'sign s-idle dark', card.className);
  ok('existing elements: ' + name + ': data-status', card.attrs['data-status'] === 'stopped', card.attrs);
  const badge = walk(card, []).filter((n) => n.tag === 'span' && hasClass(n, 'badge') && hasClass(n, 'neutral'))[0];
  ok('existing elements: ' + name + ': Stopped badge', !!badge && textOf(badge) === 'Stopped');
  const nm = card.children.filter((c) => c.tag === 'div' && hasClass(c, 'name'))[0];
  ok('existing elements: ' + name + ': name', !!nm && nm._text === a.name);
  const first = stepLines(card)[0];
  const want = a.formula ? 'last: ' + a.formula : 'no recorded formula';
  ok('existing elements: ' + name + ': first line', !!first && textOf(first) === want, first && textOf(first));
  const view = buttonsOf(card).filter((b) => b._text === 'View')[0];
  ok('existing elements: ' + name + ': View is btn primary', !!view && view.className === 'btn primary' && view.type === 'button');
}

function stopped(name, extra) {
  return Object.assign({ name, type: 'specialist', formula: 'build-it', running: false, status: 'stopped',
    step_id: '', step_title: '', step_state: 'no_formula', open_step_id: '', open_step_title: '',
    gate_id: '', inputs: {}, recovery: 'none', context_state: 'none', context_pct: -1 }, extra);
}
const READY = { step_id: 'mem-2', step_title: 'Step: Build it', step_state: 'ready',
  open_step_id: 'mem-2', open_step_title: 'Step: Build it' };
const BLOCKED = { step_id: '', step_title: '', step_state: 'blocked',
  open_step_id: 'mem-6', open_step_title: 'Step: Wait for review' };
const INTO_VIEW = { opts: { block: 'nearest' }, hidden: false };

// renderOne loads one stopped row and returns its card.
async function renderOne(a) {
  const page = makePage();
  await page.load([a]);
  return { page, card: darkCardOf(page, a.name) };
}

// --- the card -------------------------------------------------------------------------------

async function cases() {
  await guarded('ready step', async () => {
    const a = stopped('alpha', READY);
    const { page, card } = await renderOne(a);
    eq('ready step: the Current Step line', currentStepOf(card), { nm: 'Current Step:', tt: 'Build it' });
    const up = upOf(card);
    ok('ready step: an Up button', !!up && up._text === 'Up' && up.className === 'btn', up && up._text);
    ok('ready step: Up is type=button and enabled', !!up && up.type === 'button' && up.disabled === false);
    eq('ready step: nothing is posted before a click', upPosts(page), []);
    if (up) { up.click(); }
    await flush();
    eq('ready step: one click sends one POST for this agent', upPosts(page), ['/api/agents/alpha/up']);
    existing('ready step', card, a);
    healthy('ready step', page);
  });

  await guarded('not-ready step', async () => {
    const a = stopped('alpha', BLOCKED);
    const { page, card } = await renderOne(a);
    eq('not-ready step: the Current Step line', currentStepOf(card), { nm: 'Current Step:', tt: 'Wait for review' });
    ok('not-ready step: an Up button', !!upOf(card) && upOf(card)._text === 'Up');
    existing('not-ready step', card, a);
    healthy('not-ready step', page);
  });

  await guarded('no fallback to step_id', async () => {
    const a = stopped('alpha', { step_id: 'mem-2', step_title: 'Step: Build it', step_state: 'ready' });
    const { page, card } = await renderOne(a);
    ok('no fallback to step_id: no Current Step line', currentStepOf(card) === null, currentStepOf(card));
    ok('no fallback to step_id: View is the only button', onlyView(card), buttonsOf(card).map((b) => b._text));
    existing('no fallback to step_id', card, a);
    healthy('no fallback to step_id', page);
  });

  await guarded('unrecognised state', async () => {
    const withStep = stopped('alpha', Object.assign({}, READY, { step_state: 'paused-by-operator' }));
    const without = stopped('beta', { step_state: 'paused-by-operator' });
    const page = makePage();
    await page.load([withStep, without]);
    const c1 = darkCardOf(page, 'alpha'), c2 = darkCardOf(page, 'beta');
    eq('unrecognised state: with open_step_id, the line', currentStepOf(c1), { nm: 'Current Step:', tt: 'Build it' });
    ok('unrecognised state: with open_step_id, Up', !!upOf(c1) && upOf(c1)._text === 'Up');
    ok('unrecognised state: without, no line', currentStepOf(c2) === null);
    ok('unrecognised state: without, View only', onlyView(c2), buttonsOf(c2).map((b) => b._text));
    existing('unrecognised state alpha', c1, withStep);
    existing('unrecognised state beta', c2, without);
    healthy('unrecognised state', page);
  });

  await guarded('no open step', async () => {
    const rows = [
      stopped('nf', { formula: '', step_state: 'no_formula' }),
      stopped('done', { formula: 'build-it', step_state: 'all_complete' }),
      { name: 'bare', running: false },
    ];
    const page = makePage();
    await page.load(rows);
    rows.forEach((a) => {
      const c = darkCardOf(page, a.name);
      ok('no open step: ' + a.name + ': no line', currentStepOf(c) === null && !unknownLine(c));
      ok('no open step: ' + a.name + ': View only', onlyView(c), buttonsOf(c).map((b) => b._text));
      existing('no open step ' + a.name, c, a);
    });
    healthy('no open step', page);
  });

  await guarded('error row', async () => {
    const a = stopped('alpha', { step_state: 'error' });
    const { page, card } = await renderOne(a);
    ok('error row: the step-unknown line', unknownLine(card), card && textOf(card));
    ok('error row: no Current Step line', currentStepOf(card) === null);
    ok('error row: View is the only button', onlyView(card), buttonsOf(card).map((b) => b._text));
    existing('error row', card, a);
    healthy('error row', page);
  });

  await guarded('error wins over open_step_id', async () => {
    const a = stopped('alpha', Object.assign({}, READY, { step_state: 'error' }));
    const { page, card } = await renderOne(a);
    ok('error wins over open_step_id: the step-unknown line', unknownLine(card), card && textOf(card));
    ok('error wins over open_step_id: no Current Step line', currentStepOf(card) === null, currentStepOf(card));
    ok('error wins over open_step_id: View only', onlyView(card), buttonsOf(card).map((b) => b._text));
    existing('error wins over open_step_id', card, a);
    healthy('error wins over open_step_id', page);
  });

  await guarded('title label', async () => {
    const titles = [
      ['Step: Build it', 'Build it'],
      ['Build it', 'Build it'],
      ['', 'mem-2'],
      ['Step: Step: twice', 'Step: twice'],
      ['Build Step: later', 'Build Step: later'],
    ];
    const rows = titles.map((t, i) => stopped('a' + i, Object.assign({}, READY, { open_step_title: t[0] })));
    const page = makePage();
    await page.load(rows);
    titles.forEach((t, i) => {
      const got = currentStepOf(darkCardOf(page, 'a' + i));
      ok('title label: ' + JSON.stringify(t[0]) + ' reads ' + JSON.stringify(t[1]), !!got && got.tt === t[1], got);
    });
    healthy('title label', page);
  });

  await guarded('no state words', async () => {
    const rows = [
      stopped('alpha', Object.assign({}, READY, { is_gate: true, gate_id: 'gate-zeta',
        inputs: { issue: 'af-7731', mode: 'quokka-input' } })),
      stopped('beta', Object.assign({}, BLOCKED, { gate_id: 'gate-eta', inputs: { issue: 'af-7732' } })),
    ];
    const page = makePage();
    await page.load(rows);
    [['alpha', ['gate-zeta', 'af-7731', 'quokka-input', 'issue', 'ready']],
      ['beta', ['gate-eta', 'af-7732', 'blocked']]].forEach(([name, words]) => {
      const text = textOf(darkCardOf(page, name));
      words.forEach((w) => ok('no state words: ' + name + ' card has no ' + JSON.stringify(w), text.indexOf(w) < 0, text));
    });
    healthy('no state words', page);
  });

  // --- the click ----------------------------------------------------------------------------

  await guarded('in flight', async () => {
    const page = makePage();
    const rows = [stopped('alpha', READY)];
    await page.load(rows);
    upOf(darkCardOf(page, 'alpha')).click();
    await flush();
    ok('in flight: the start is announced', page.toasts.indexOf('Starting alpha…') >= 0, page.toasts);
    let up = upOf(darkCardOf(page, 'alpha'));
    ok('in flight: the button is disabled', !!up && up.disabled === true);
    ok('in flight: the button reads Starting…', !!up && up._text === 'Starting…', up && up._text);
    page.vm.refresh();
    await page.answer({ ok: true, data: rows });
    up = upOf(darkCardOf(page, 'alpha'));
    ok('in flight: a poll rebuilds the card still disabled', !!up && up.disabled === true && up._text === 'Starting…', up && up._text);
    up.click();
    await flush();
    eq('in flight: a second click sends nothing', upPosts(page), ['/api/agents/alpha/up']);
    await page.reply(0, { ok: true, message: 'Started alpha', data: { exit_code: 0 } });
    await page.answer({ ok: true, data: rows });
    up = upOf(darkCardOf(page, 'alpha'));
    ok('in flight: once replied, Up is offered again', !!up && up.disabled === false && up._text === 'Up', up && up._text);
    healthy('in flight', page);
  });

  await guarded('queued', async () => {
    const page = makePage();
    await page.load([stopped('alpha', READY), stopped('beta', BLOCKED)]);
    upOf(darkCardOf(page, 'alpha')).click();
    upOf(darkCardOf(page, 'beta')).click();
    await flush();
    const a = upOf(darkCardOf(page, 'alpha')), b = upOf(darkCardOf(page, 'beta'));
    ok('queued: the first reads Starting…', !!a && a._text === 'Starting…' && a.disabled === true, a && a._text);
    ok('queued: the second reads Queued', !!b && b._text === 'Queued' && b.disabled === true, b && b._text);
    healthy('queued', page);
  });

  await guarded('two clicks in order', async () => {
    const page = makePage();
    const rows = [stopped('alpha', READY), stopped('beta', BLOCKED)];
    await page.load(rows);
    upOf(darkCardOf(page, 'alpha')).click();
    upOf(darkCardOf(page, 'beta')).click();
    await flush();
    eq('two clicks in order: one POST at a time', upPosts(page), ['/api/agents/alpha/up']);
    await page.reply(0, { ok: true, message: 'Started alpha', data: { exit_code: 0 } });
    eq('two clicks in order: nothing more before the refresh is answered', upPosts(page), ['/api/agents/alpha/up']);
    await page.answer({ ok: true, data: rows });
    eq('two clicks in order: the second follows the first reply', upPosts(page),
      ['/api/agents/alpha/up', '/api/agents/beta/up']);
    await page.reply(1, { ok: true, message: 'Started beta', data: { exit_code: 0 } });
    await page.answer({ ok: true, data: rows });
    eq('two clicks in order: the next reply replaces the report', page.byId('start-report-title')._text,
      'Up beta: af up exited 0, and beta is not running');
    eq('two clicks in order: each report is brought into view', scrolls(page), [INTO_VIEW, INTO_VIEW]);
    eq('two clicks in order: both sent, once each', upPosts(page), ['/api/agents/alpha/up', '/api/agents/beta/up']);
    healthy('two clicks in order', page);
  });

  // --- the report ---------------------------------------------------------------------------

  // startAndReply clicks Up on b, answers the POST with `reply` and the refresh with `after`.
  async function startAndReply(name, reply, after) {
    const page = makePage();
    const b = stopped('b', READY);
    await page.load([b]);
    const done = page.vm.upAgent ? page.vm.upAgent('b') : Promise.reject(new Error('FloorViewModel has no upAgent'));
    let settled = 'pending';
    done.then(() => { settled = 'resolved'; }, () => { settled = 'rejected'; });
    await flush();
    ok(name + ': the report is hidden until a reply', page.byId('start-report').hidden === true);
    eq(name + ': nothing is scrolled before a reply', scrolls(page), []);
    await page.reply(0, reply);
    await page.answer(after(b));
    return { page, b, settled: () => settled };
  }
  function scrolls(page) { return page.byId('start-report')._scrolls || []; }
  function shown(page) {
    return { hidden: page.byId('start-report').hidden, title: page.byId('start-report-title')._text,
      text: page.byId('start-report-text')._text };
  }
  async function staysThenDismiss(name, page, data) {
    const before = shown(page), scrolled = scrolls(page).length;
    page.vm.refresh();
    await page.answer({ ok: true, data });
    eq(name + ': it stays after a re-render', shown(page), before);
    eq(name + ': a poll does not scroll to it again', scrolls(page).length, scrolled);
    if (page.vm.dismissStartReport) { page.vm.dismissStartReport(); }
    ok(name + ': Dismiss hides it', page.byId('start-report').hidden === true);
  }

  await guarded('report running', async () => {
    const msg = 'Created worktree wt-1 for b\nStarted b';
    const running = stopped('b', Object.assign({}, READY, { running: true, status: 'working' }));
    const { page, settled } = await startAndReply('report running', { ok: true, message: msg, data: { exit_code: 0 } },
      () => ({ ok: true, data: [running] }));
    eq('report running: title and text', shown(page),
      { hidden: false, title: 'Up b: af up exited 0, and b is running', text: msg });
    eq('report running: the shown report is brought into view', scrolls(page), [INTO_VIEW]);
    ok('report running: upAgent resolves once the report is shown', settled() === 'resolved', settled());
    await staysThenDismiss('report running', page, [running]);
    healthy('report running', page);
  });

  await guarded('report not running', async () => {
    const { page } = await startAndReply('report not running', { ok: true, message: 'b: nothing to do', data: { exit_code: 0 } },
      (b) => ({ ok: true, data: [b] }));
    eq('report not running: title and text', shown(page),
      { hidden: false, title: 'Up b: af up exited 0, and b is not running', text: 'b: nothing to do' });
    eq('report not running: the shown report is brought into view', scrolls(page), [INTO_VIEW]);
    healthy('report not running', page);
  });

  await guarded('report another agent running', async () => {
    const other = stopped('a', Object.assign({}, READY, { running: true, status: 'working' }));
    const { page } = await startAndReply('report another agent running',
      { ok: true, message: 'b: nothing to do', data: { exit_code: 0 } }, (b) => ({ ok: true, data: [other, b] }));
    eq('report another agent running: the title is about b alone', shown(page),
      { hidden: false, title: 'Up b: af up exited 0, and b is not running', text: 'b: nothing to do' });
    healthy('report another agent running', page);
  });

  await guarded('report failure', async () => {
    const msg = 'af up b: exit 3\nchecking b\nrefusing: the context window is too small';
    const { page, b } = await startAndReply('report failure', { ok: false, message: msg, _status: 502 },
      (row) => ({ ok: true, data: [row] }));
    eq('report failure: title and text with line breaks', shown(page),
      { hidden: false, title: 'Up b: the start did not complete', text: msg });
    eq('report failure: the shown report is brought into view', scrolls(page), [INTO_VIEW]);
    await staysThenDismiss('report failure', page, [b]);
    healthy('report failure', page);
  });

  await guarded('report no reply', async () => {
    const page = makePage();
    const rows = [stopped('b', READY), stopped('c', BLOCKED)];
    await page.load(rows);
    let settled = 'pending';
    const done = page.vm.upAgent ? page.vm.upAgent('b') : Promise.reject(new Error('FloorViewModel has no upAgent'));
    done.then(() => { settled = 'resolved'; }, () => { settled = 'rejected'; });
    if (page.vm.upAgent) { page.vm.upAgent('c'); }
    await flush();
    const gotBefore = page.gets.length;
    await page.reply(0, new Error('network down'));
    ok('report no reply: a rejected request also refreshes first', page.gets.length === gotBefore + 1,
      page.gets.length - gotBefore);
    await page.answer({ ok: true, data: rows });
    eq('report no reply: title and text', shown(page),
      { hidden: false, title: 'Up b: no reply from the console', text: 'Error: network down' });
    eq('report no reply: the shown report is brought into view', scrolls(page), [INTO_VIEW]);
    ok('report no reply: upAgent resolves, never rejects', settled === 'resolved', settled);
    eq('report no reply: the queued name is still sent', upPosts(page), ['/api/agents/b/up', '/api/agents/c/up']);
    healthy('report no reply', page);

    const p2 = makePage();
    await p2.load(rows);
    delete p2.dom.ids['start-report-title'];
    p2.vm.upAgent('b');
    p2.vm.upAgent('c');
    await flush();
    await p2.reply(0, { ok: true, message: 'Started b', data: { exit_code: 0 } });
    await p2.answer({ ok: true, data: rows });
    eq('report no reply: a report that throws does not stall the queue either', upPosts(p2),
      ['/api/agents/b/up', '/api/agents/c/up']);
  });

  // --- a failed read ------------------------------------------------------------------------

  await guarded('readFailed', async () => {
    const page = makePage();
    const rows = [stopped('alpha', READY), stopped('omega', { step_state: 'error' })];
    await page.load(rows);
    ok('readFailed: a good read draws the line and Up', !!currentStepOf(darkCardOf(page, 'alpha')) && !!upOf(darkCardOf(page, 'alpha')));
    const checkWithheld = (how) => {
      ok('readFailed: ' + how + ': the flag is set', page.vm.readFailed === true, page.vm.readFailed);
      ok('readFailed: ' + how + ': the error is shown', page.byId('errbox').hidden === false);
      const a = darkCardOf(page, 'alpha'), o = darkCardOf(page, 'omega');
      ok('readFailed: ' + how + ': no step line', currentStepOf(a) === null, currentStepOf(a));
      ok('readFailed: ' + how + ': no Up', onlyView(a), buttonsOf(a).map((b) => b._text));
      ok('readFailed: ' + how + ': no step-unknown line', !unknownLine(o));
      existing('readFailed ' + how, a, rows[0]);
    };
    page.vm.refresh();
    await page.answer({ ok: false, message: 'af agents list: exit 1' });
    checkWithheld('a not-ok reply');
    await page.load(rows);
    ok('readFailed: the next good read brings them back', !!currentStepOf(darkCardOf(page, 'alpha')) && !!upOf(darkCardOf(page, 'alpha')));
    healthy('readFailed: after a good read', page);
    page.vm.refresh();
    await page.answer(new Error('Failed to fetch'));
    checkWithheld('a rejected read');
    await page.load(rows);
    healthy('readFailed: after the second good read', page);

    const { page: p2 } = await startAndReply('readFailed', { ok: true, message: 'Started b', data: { exit_code: 0 } },
      () => ({ ok: false, message: 'af agents list: exit 1' }));
    eq('readFailed: a start whose refresh fails says so', shown(p2).title,
      'Up b: af up exited 0; the Floor could not be re-read');
    eq('readFailed: that report is brought into view too', scrolls(p2), [INTO_VIEW]);
  });

  await guarded('agent named constructor', async () => {
    const page = makePage();
    await page.load([stopped('constructor', READY), stopped('toString', BLOCKED)]);
    ['constructor', 'toString'].forEach((name) => {
      const up = upOf(darkCardOf(page, name));
      ok('agent named constructor: ' + name + ' shows Up enabled before a click',
        !!up && up._text === 'Up' && up.disabled === false, up && [up._text, up.disabled]);
    });
    const up = upOf(darkCardOf(page, 'constructor'));
    if (up) { up.click(); }
    await flush();
    eq('agent named constructor: one click posts once', upPosts(page), ['/api/agents/constructor/up']);
    healthy('agent named constructor', page);
  });
}

cases().then(() => {
  console.log((fail === 0 ? 'PASS' : 'FAIL') +
    ': stopped card, Up and start report — ' + pass + ' passed, ' + fail + ' failed');
  process.exit(fail === 0 ? 0 : 1);
});
