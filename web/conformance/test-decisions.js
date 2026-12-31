// Behavioural proof of the shipped Decisions page (#822 Phase 3, T16), runnable by any reviewer and
// by CI:
//
//   node web/conformance/test-decisions.js
//   make conformance                       # same command, local<->CI parity
//
// It evaluates the WHOLE shipped app.js in a vm context over a stub DOM built from the SHIPPED
// index.html (the skip link, the nav, #view-decisions, #dc and the toast are parsed from its bytes,
// not mirrored by hand, so names resolved through aria-labelledby are the ones that ship). It fires
// DOMContentLoaded so the real wiring runs, routes `fetch` to /api/decisions and the two POST routes,
// and drives the real controls against Phase 1's list goldens in internal/cmd/testdata/decision-list/.
//
// Why this exists: the Go trace (contracttrace_decisions_test.go) can find literal names in the
// source, but the page composes most of its names, states and sentences from ledger data at run
// time. Only booting the page shows what the operator reads and what Send actually posts.
'use strict';
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const STATIC = path.join(__dirname, '..', 'internal', 'web', 'static');
const GOLDEN = path.join(__dirname, '..', '..', 'internal', 'cmd', 'testdata', 'decision-list');
const src = fs.readFileSync(path.join(STATIC, 'app.js'), 'utf8');
const shellHTML = fs.readFileSync(path.join(STATIC, 'index.html'), 'utf8');

let pass = 0, fail = 0;
// Spec File 11 item 5: the first failed check ends the run, printed by name.
function ok(name, cond, extra) {
  if (cond) { pass++; return; }
  fail++;
  console.log('FAIL: ' + name + (extra === undefined ? '' : ' ' + (typeof extra === 'string' ? extra : JSON.stringify(extra))));
  process.exit(1);
}
function eq(name, got, want) {
  const g = JSON.stringify(got), w = JSON.stringify(want);
  ok(name, g === w, 'got ' + g + ' want ' + w);
}

// --- the copy the page prints (contract, RL-22, decisions D11-D28) -------------------------

const BUILD = 'build-t16';
const NEW_BUILD = 'build-t16-next';
const NOT_RUNNING_TAIL = 'The supervisor isn’t running, and answers will wait in its mailbox.';
const NOT_RUNNING_3H = 'Meters are frozen at the last sweep (3h ago). ' + NOT_RUNNING_TAIL;
const NOT_RUNNING_NEVER = 'Meters are frozen at the last sweep (no sweep yet). ' + NOT_RUNNING_TAIL;
const HALTED_RE = /The supervisor['’]s recovery breaker is latched, so its sweeps have stopped\. Check its mail, then run af recovery reset supervisor\./;
const NEVER_SWEPT = 'The supervisor has not finished a sweep yet, so this list may be incomplete.';
const STALE_RE = /The last sweep finished \S+ ago, so newer decisions may be missing\./;
const SOURCES_MAIL = 'The last sweep could not read mail, so this list may be incomplete.';
const INTEGRITY_2 = '2 decision records were closed outside af decision, so this list may be missing them.';
const BACKLOG_HEAD = 'The supervisor is still reading a backlog:';
const QUEUED_HEAD = 'The supervisor isn’t running, so your answer waits in its mailbox. Once it starts: ';
const LAUNCH_ALICE = 'This console was started inside agent session af-alice and cannot record your answer. Restart it from an operator shell.';
const LAUNCH_NO_SESSION = 'This console was started inside an agent session and cannot record your answer. Restart it from an operator shell.';
const LAUNCH_TAIL = 'and cannot record your answer. Restart it from an operator shell.';
const BUSY = 'another answer for this decision is being sent';
const RELAYED = 'ZQX-RELAYED the verb said no';
const AF_NO_VERB = 'af decision list: exit 1: Error: unknown command "decision" for "af"';
const NOT_A_LIST_RE = /The console['’]s answer is not a decision list\./;
const NO_OPTIONS_ERR = 'Write your answer. This decision has no options to pick from.';
const REPHRASE_EMPTY_ERR = 'Say what is confusing, so the supervisor knows what to ask.';
const QUIET = 'Nothing needs you';
const XSS = '<img src=x onerror=alert(1)>';
const HYGIENE_RE = /(^|[^A-Za-z])(null|undefined|NaN)([^A-Za-z]|$)|\[object Object\]|Invalid Date/;
const WHY = {
  halt: 'an agent is halted on it.',
  scan: 'nothing is halted on it.',
  rephrase: 'it is waiting on the supervisor to rephrase it.',
};
const BAND_RE = /^(Halted on you|Open|Waiting on the supervisor|Not confirmed yet|Confirmed) (\d+)$/;
// Literal names from .designs/822-decisions/final/design-contract.yaml (L21-470); U+2019 and U+00B7 as written there.
const NAME = {
  skip: 'Skip to decisions',
  view: 'Decisions',
  segGroup: 'Show decisions',
  halted: 'Halted only',
  sourceGroup: 'Source',
  sources: ['Mail', 'Doc', 'Gate', 'Review'],
  locationGroup: 'Location',
  locations: ['On a PR', 'Branch only'],
  close: 'Close and return to the wall',
  answer: 'Your answer',
  options: 'Pick an answer',
  note: 'Note optional · sent with your answer',
  noteRequired: 'Your answer required',
  rephOpen: 'Rephrase this',
  send: 'Send to supervisor',
  life: 'What happens to your answer',
  lifeDecided: 'What happened',
  confuse: 'What’s confusing? required',
  guide: 'Guidance for the rephrase optional',
  rephCancel: 'Cancel',
  rephSend: 'Send rephrase request',
  done: 'Back to the wall',
  fail: 'Couldn’t read the ledger',
  retry: 'Retry',
};
const DECISIONS_MEMBERS = {
  props: ['ledgerState', 'supervisor', 'decisions', 'decided', 'segment', 'filters', 'counts', 'bands', 'navLabel'],
  methods: ['load', 'setSegment', 'toggleHalted', 'toggleSource', 'setLocation', 'clearFilters', 'applyTally', 'open'],
};
const DECISION_MEMBERS = {
  props: ['decision', 'mode', 'choice', 'note', 'error', 'destination', 'rephrase', 'lifecycle'],
  methods: ['choose', 'send', 'openRephrase', 'cancelRephrase', 'sendRephrase', 'close'],
};

// --- goldens, re-read per use so one case's mutations cannot leak into another ------------

function golden(name) { return JSON.parse(fs.readFileSync(path.join(GOLDEN, name), 'utf8')); }
function wallWith(fn) { const d = golden('wall.json'); fn(d); return d; }
function item(list, id) { return list.open.concat(list.decided).filter((d) => d.id === id)[0]; }
const okList = (data, build) => ({ code: 200, body: { ok: true, data }, build });

// Derived states [B2-18]. Phase 1 ships four goldens; the rest are one field away from them.
// EMPTY: empty.json reads offline as shipped (not running, never swept), so the all-clear needs a
// running supervisor, a sweep inside the window, every source ok and no backlog.
function EMPTY() {
  const d = golden('empty.json');
  d.supervisor.running = true;
  d.supervisor.sweep.at = '2026-12-01T11:55:00Z';
  d.supervisor.sweep.stale = false;
  d.supervisor.sweep.complete = true;
  d.supervisor.sweep.sources = { mail: 'ok', branches: 'ok', prs: 'ok', agents: 'ok' };
  d.supervisor.sweep.backlog = { mail: 0, branches: 0, bytes: 0 };
  return d;
}
// BACKLOG_EMPTY: the EMPTY derivation with mail still unread, so nothing open is not yet "nothing needs you".
function BACKLOG_EMPTY() { const d = EMPTY(); d.supervisor.sweep.backlog.mail = 3; return d; }
// WALL_BACKLOG: a backlog only holds the page offline when nothing is open (RL-22 state rule).
const WALL_BACKLOG = () => wallWith((d) => { d.supervisor.sweep.backlog.mail = 3; });
const HALTED = () => wallWith((d) => { d.supervisor.recovery = 'halted'; });
const STALE = () => wallWith((d) => { d.supervisor.sweep.stale = true; });
const SOURCES = () => wallWith((d) => { d.supervisor.sweep.sources.mail = 'error'; });
const INTEGRITY = () => wallWith((d) => {
  d.integrity = [{ id: 'mem-70', close_reason: 'closed by hand' }, { id: 'mem-71', close_reason: 'closed by hand' }];
});
const NEVER = () => wallWith((d) => { d.supervisor.sweep.at = null; });
// BLOCK_REPH: the rephrasing decision mem-10 also blocks, to prove blocking wins the band.
const BLOCK_REPH = () => wallWith((d) => { item(d, 'mem-10').blocking = true; });
// NOT_HOLDING: mem-6's raiser runs but no longer holds on the question.
const NOT_HOLDING = () => wallWith((d) => { item(d, 'mem-6').raised_by.holding = false; });
const XSS_WALL = () => wallWith((d) => { item(d, 'mem-6').title = XSS; });
const AGENT = () => wallWith((d) => { d.caller = { authority: 'agent', session: 'af-alice' }; });
const AGENT_NO_SESSION = () => wallWith((d) => { d.caller = { authority: 'agent', session: '' }; });
const NO_REPO = () => wallWith((d) => { d.repo = ''; });
// NO_OPTIONS: mem-15 offers no options, so its answer is free text and required.
const NO_OPTIONS = () => wallWith((d) => { item(d, 'mem-15').options = []; });
// ODD_BRANCH: a branch name whose segments need encoding while its "/" must stay a path separator.
const ODD_BRANCH = () => wallWith((d) => { item(d, 'mem-15').branch = 'af/x y#1'; });
// ANSWERED(state, ref): mem-6 after an answer, moved to decided as the root reports it.
function ANSWERED(status, state, ref) {
  return wallWith((d) => {
    const m = item(d, 'mem-6');
    d.open = d.open.filter((x) => x.id !== 'mem-6');
    m.status = status;
    // A note unlike every option label, so "label (note)" and "note alone" read differently.
    m.answer = { choice: 'a', text: 'cache per profile', via: 'web', at: '2026-12-01T12:00:30Z' };
    m.delivery = { method: 'mail', target: 'alice', state, ref, at: ref ? '2026-12-01T12:01:00Z' : null, note: '' };
    d.decided.unshift(m);
  });
}
// ANSWERED_WITH(answer): ANSWERED's mem-6 carrying the recorded answer given.
function ANSWERED_WITH(answer) {
  const d = ANSWERED('answered', 'pending', '');
  Object.assign(item(d, 'mem-6').answer, answer);
  return d;
}

// DD:261, verbatim: what the page says once the delivery rule finds nothing to receive the answer.
const RULE5_NOTE = 'the run that asked has ended and nothing is waiting for this answer';
// The note may open a sentence, so only its first letter's case is left free.
const RULE5_RE = /[Tt]he run that asked has ended and nothing is waiting for this answer/;
// A decision found by scan never had a run, so its note drops the clause that would be false (DD:250-251).
const SCAN_RE = /[Nn]othing is waiting for this answer/;
const RAN_RE = /run that asked/;
// ruleFive: the decision once its raiser's run is no longer current and nothing can receive the
// answer, which the wire encodes as an empty target (decision_run.go:170-171). The wire's blocking
// is the recorded value AND holding (DD:746), so it drops with holding.
function ruleFive(id, method, answer, edit) {
  return wallWith((d) => {
    const m = item(d, id);
    m.blocking = false;
    m.raised_by = Object.assign({}, m.raised_by, { run_current: false, holding: false });
    m.destination = Object.assign({}, m.destination, { method, target: '' });
    edit(m);
    if (!answer) { return; }
    d.open = d.open.filter((x) => x.id !== id);
    m.status = 'answered';
    m.answer = Object.assign({ via: 'web', at: '2026-12-01T12:00:30Z' }, answer);
    m.delivery = { method, target: '', state: 'pending', ref: '', at: null, note: '' };
    d.decided.unshift(m);
  });
}
const RULE5_MAIL = (answer) => ruleFive('mem-6', 'mail', answer, (m) => { m.detected = 'agent'; m.raised_by.running = false; });
// With no branch there is no branch run to mail and nowhere for rule 3 to commit, so only rule 5 is left.
const RULE5_DOC_SCAN = (answer) => ruleFive('mem-8', 'doc', answer, (m) => { m.detected = 'scan'; m.branch = ''; });
const RULE5_GATE = (answer) => ruleFive('mem-13', 'gate', answer, (m) => { m.detected = 'agent'; m.raised_by.running = false; });

// --- the shipped shell: a small HTML reader over index.html --------------------------------

const VOID = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'source', 'track', 'wbr']);
function decode(s) {
  return String(s)
    .replace(/&#x([0-9a-f]+);/gi, (m, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (m, d) => String.fromCodePoint(parseInt(d, 10)))
    .replace(/&nbsp;/g, ' ').replace(/&lt;/g, '<').replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"').replace(/&#39;|&apos;/g, "'").replace(/&amp;/g, '&');
}
function parseAttrs(s) {
  const out = {};
  const re = /([^\s=\/>]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
  let m;
  while ((m = re.exec(s || ''))) {
    const v = m[2] !== undefined ? m[2] : m[3] !== undefined ? m[3] : m[4] !== undefined ? m[4] : '';
    out[m[1].toLowerCase()] = decode(v);
  }
  return out;
}
function parseHTML(text) {
  const top = { tag: '#root', attrs: {}, children: [] };
  const stack = [top];
  const re = /<!--[\s\S]*?-->|<![^>]*>|<\/([a-zA-Z][\w-]*)\s*>|<([a-zA-Z][\w-]*)((?:\s+[^\s=>\/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|([^<]+)|</g;
  let m;
  while ((m = re.exec(text))) {
    const cur = stack[stack.length - 1];
    if (m[1]) {
      const t = m[1].toLowerCase();
      for (let i = stack.length - 1; i > 0; i--) { if (stack[i].tag === t) { stack.length = i; break; } }
    } else if (m[2]) {
      const t = m[2].toLowerCase();
      const node = { tag: t, attrs: parseAttrs(m[3]), children: [] };
      cur.children.push(node);
      if (t === 'script' || t === 'style') {
        const end = text.toLowerCase().indexOf('</' + t, re.lastIndex);
        node.children.push({ tag: '#text', text: text.slice(re.lastIndex, end < 0 ? text.length : end) });
        re.lastIndex = end < 0 ? text.length : text.indexOf('>', end) + 1;
      } else if (!VOID.has(t) && !m[4]) {
        stack.push(node);
      }
    } else if (m[5] !== undefined) {
      cur.children.push({ tag: '#text', text: decode(m[5]) });
    } else if (m[0] === '<') {
      cur.children.push({ tag: '#text', text: '<' });
    }
  }
  return top;
}
function findPlain(n, pred, out) {
  out = out || [];
  (n.children || []).forEach((c) => { if (c.tag !== '#text' && pred(c)) { out.push(c); } findPlain(c, pred, out); });
  return out;
}
const SHELL = parseHTML(shellHTML);
const plainById = (id) => findPlain(SHELL, (n) => n.attrs.id === id)[0] || null;
const plainHasClass = (n, c) => String(n.attrs.class || '').split(/\s+/).indexOf(c) >= 0;
const SLICES = {
  skip: plainById('skip-to-decisions'),
  nav: findPlain(SHELL, (n) => n.tag === 'nav' && plainHasClass(n, 'nav'))[0] || null,
  main: findPlain(SHELL, (n) => n.tag === 'main')[0] || null,
  view: plainById('view-decisions'),
  dialog: plainById('dc'),
  toast: plainById('toast'),
};

// --- a DOM small enough to read and real enough to lie about nothing ---------------------
// Copied from test-telemetry-panes.js (conformance scripts share no modules) and extended: a
// selector engine with comma lists, `>`, several attributes and :checked/:not(); dialogs; radio
// clicks; implicit form submission; getElementById that answers only for nodes in the document.

function makeDom() {
  const ids = {};
  const errors = [];
  const docListeners = {};
  const created = [];
  const navigations = [];
  const unknownDecisionIds = new Set();

  function walk(node, out) {
    node.children.forEach((c) => { out.push(c); walk(c, out); });
    return out;
  }
  function hasClass(n, c) { return String(n.className || '').split(/\s+/).indexOf(c) >= 0; }

  function parseCompound(s) {
    const c = { tag: null, id: null, cls: [], attrs: [], pseudo: [] };
    let i = 0;
    let m = /^(\*|[a-zA-Z][\w-]*)/.exec(s);
    if (m) { if (m[1] !== '*') { c.tag = m[1].toLowerCase(); } i = m[0].length; }
    while (i < s.length) {
      const ch = s[i];
      if (ch === '#' || ch === '.') {
        m = /^[\w-]+/.exec(s.slice(i + 1));
        if (!m) { throw new Error('harness selector: cannot read ' + JSON.stringify(s)); }
        if (ch === '#') { c.id = m[0]; } else { c.cls.push(m[0]); }
        i += 1 + m[0].length;
      } else if (ch === '[') {
        const j = s.indexOf(']', i);
        const mm = /^\s*([\w-]+)\s*(?:([~|^$*]?=)\s*(?:"([^"]*)"|'([^']*)'|([^\s\]]*)))?\s*$/.exec(s.slice(i + 1, j));
        if (j < 0 || !mm) { throw new Error('harness selector: cannot read ' + JSON.stringify(s)); }
        c.attrs.push({ name: mm[1], op: mm[2] || null, val: mm[3] !== undefined ? mm[3] : mm[4] !== undefined ? mm[4] : mm[5] !== undefined ? mm[5] : null });
        i = j + 1;
      } else if (ch === ':') {
        m = /^:([\w-]+)/.exec(s.slice(i));
        if (!m) { throw new Error('harness selector: cannot read ' + JSON.stringify(s)); }
        i += m[0].length;
        if (m[1] === 'not' && s[i] === '(') {
          let depth = 0, j = i;
          for (; j < s.length; j++) { if (s[j] === '(') { depth++; } else if (s[j] === ')') { depth--; if (depth === 0) { break; } } }
          c.pseudo.push({ not: parseCompound(s.slice(i + 1, j).trim()) });
          i = j + 1;
        } else if (m[1] === 'checked' || m[1] === 'disabled') {
          c.pseudo.push({ name: m[1] });
        } else {
          // A pseudo-class this stub cannot evaluate fails loudly rather than matching everything.
          throw new Error('harness selector: unsupported pseudo-class :' + m[1]);
        }
      } else {
        throw new Error('harness selector: cannot read ' + JSON.stringify(s));
      }
    }
    return c;
  }
  function parseComplex(s) {
    const steps = [];
    let cur = '', pending = null, depth = 0, quote = null;
    const flush = () => { if (cur) { steps.push({ comb: steps.length ? (pending || ' ') : ' ', c: parseCompound(cur) }); cur = ''; pending = null; } };
    for (let i = 0; i < s.length; i++) {
      const ch = s[i];
      if (quote) { cur += ch; if (ch === quote) { quote = null; } continue; }
      if (ch === '"' || ch === "'") { quote = ch; cur += ch; continue; }
      if (ch === '[' || ch === '(') { depth++; }
      if (ch === ']' || ch === ')') { depth--; }
      if (depth === 0 && /[\s>]/.test(ch)) {
        flush();
        if (ch === '>') { pending = '>'; } else if (!pending) { pending = ' '; }
        continue;
      }
      cur += ch;
    }
    flush();
    return steps;
  }
  function parseSelector(sel) {
    const parts = [];
    let depth = 0, quote = null, cur = '';
    for (const ch of String(sel)) {
      if (quote) { cur += ch; if (ch === quote) { quote = null; } continue; }
      if (ch === '"' || ch === "'") { quote = ch; }
      if (ch === '[' || ch === '(') { depth++; }
      if (ch === ']' || ch === ')') { depth--; }
      if (ch === ',' && depth === 0) { parts.push(cur); cur = ''; continue; }
      cur += ch;
    }
    parts.push(cur);
    return parts.map((p) => parseComplex(p.trim())).filter((st) => st.length);
  }
  function attrOf(n, name) { return name === 'class' ? (n.className || null) : n.getAttribute(name); }
  function matchesC(n, c) {
    if (n.tag === '#text') { return false; }
    if (c.tag && n.tag !== c.tag) { return false; }
    if (c.id && n.attrs.id !== c.id) { return false; }
    if (c.cls.some((k) => !hasClass(n, k))) { return false; }
    for (const a of c.attrs) {
      const v = attrOf(n, a.name);
      if (v === null || v === undefined) { return false; }
      if (a.op === '=' && v !== a.val) { return false; }
      if (a.op === '~=' && String(v).split(/\s+/).indexOf(a.val) < 0) { return false; }
      if (a.op === '^=' && String(v).indexOf(a.val) !== 0) { return false; }
      if (a.op === '$=' && !String(v).endsWith(a.val)) { return false; }
      if (a.op === '*=' && String(v).indexOf(a.val) < 0) { return false; }
      if (a.op === '|=' && v !== a.val && String(v).indexOf(a.val + '-') !== 0) { return false; }
    }
    for (const p of c.pseudo) {
      if (p.not && matchesC(n, p.not)) { return false; }
      if (p.name === 'checked' && n.checked !== true) { return false; }
      if (p.name === 'disabled' && n.disabled !== true) { return false; }
    }
    return true;
  }
  function matchFrom(n, steps, k) {
    if (k === 0) { return true; }
    const prev = steps[k - 1].c;
    if (steps[k].comb === '>') { const p = n.parent; return !!p && matchesC(p, prev) && matchFrom(p, steps, k - 1); }
    for (let p = n.parent; p; p = p.parent) { if (matchesC(p, prev) && matchFrom(p, steps, k - 1)) { return true; } }
    return false;
  }
  function matchesSel(n, sel) {
    return parseSelector(sel).some((steps) => matchesC(n, steps[steps.length - 1].c) && matchFrom(n, steps, steps.length - 1));
  }
  function query(scope, sel) {
    const all = parseSelector(sel);
    return walk(scope, []).filter((n) => all.some((steps) => matchesC(n, steps[steps.length - 1].c) && matchFrom(n, steps, steps.length - 1)));
  }

  const kebab = (k) => String(k).replace(/[A-Z]/g, (c) => '-' + c.toLowerCase());
  function Node(tag) {
    const self = this;
    this.tag = tag;
    this.attrs = {};
    this.className = '';
    this.children = [];
    this.parent = null;
    this.hidden = false;
    this.disabled = false;
    this.selected = false;
    this.checked = false;
    this.open = false;
    this.type = '';
    this.style = {};
    this.dataset = new Proxy({}, {
      get(t, k) { if (typeof k !== 'string') { return undefined; } const v = self.getAttribute('data-' + kebab(k)); return v === null ? undefined : v; },
      set(t, k, v) { self.setAttribute('data-' + kebab(k), v); return true; },
      deleteProperty(t, k) { self.removeAttribute('data-' + kebab(k)); return true; },
    });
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
  Node.prototype.toggleAttribute = function (k, force) {
    const on = force === undefined ? !this.hasAttribute(k) : !!force;
    if (on) { this.setAttribute(k, ''); } else { this.removeAttribute(k); }
    return on;
  };
  Node.prototype.appendChild = function (n) {
    if (n.parent) { n.parent.removeChild(n); }
    n.parent = this; this.children.push(n); return n;
  };
  Node.prototype.append = function (...ns) {
    ns.forEach((n) => this.appendChild(typeof n === 'string' ? doc.createTextNode(n) : n));
  };
  Node.prototype.prepend = function (...ns) {
    ns.reverse().forEach((n) => this.insertBefore(typeof n === 'string' ? doc.createTextNode(n) : n, this.children[0] || null));
  };
  Node.prototype.replaceChildren = function (...ns) {
    this.children.slice().forEach((c) => this.removeChild(c));
    this._text = '';
    this.append(...ns);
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
  Node.prototype.replaceChild = function (n, old) {
    const i = this.children.indexOf(old);
    if (i < 0) { return old; }
    if (n.parent) { n.parent.removeChild(n); }
    this.children[i] = n; n.parent = this; old.parent = null;
    return old;
  };
  Node.prototype.remove = function () { if (this.parent) { this.parent.removeChild(this); } };
  Node.prototype.contains = function (n) { for (let x = n; x; x = x.parent) { if (x === this) { return true; } } return false; };
  Node.prototype.matches = function (sel) { return matchesSel(this, sel); };
  Node.prototype.closest = function (sel) { for (let x = this; x && x !== doc; x = x.parent) { if (matchesSel(x, sel)) { return x; } } return null; };
  Node.prototype.addEventListener = function (evt, fn) { (this._on[evt] || (this._on[evt] = [])).push(fn); };
  Node.prototype.removeEventListener = function (evt, fn) {
    if (this._on[evt]) { this._on[evt] = this._on[evt].filter((f) => f !== fn); }
  };
  Node.prototype.click = function () { fire(this, 'click'); };
  Node.prototype.focus = function (opts) { doc.activeElement = this; this.focusOptions = opts; };
  Node.prototype.blur = function () {};
  Node.prototype.select = function () {};
  Node.prototype.scrollIntoView = function () {};
  Node.prototype.getBoundingClientRect = function () { return { top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0 }; };
  Node.prototype.showModal = function () { this.open = true; this.attrs.open = ''; };
  Node.prototype.show = function () { this.open = true; this.attrs.open = ''; };
  Node.prototype.close = function (rv) {
    if (!this.open) { return; }
    this.open = false; delete this.attrs.open;
    if (rv !== undefined) { this.returnValue = rv; }
    fire(this, 'close');
  };
  Node.prototype.querySelector = function (sel) { return query(this, sel)[0] || null; };
  Node.prototype.querySelectorAll = function (sel) { return query(this, sel); };
  // RL-22 enforced rather than described: no markup strings reach the page.
  Node.prototype.insertAdjacentHTML = function (pos, html) {
    if (html !== '') { throw new Error('non-empty insertAdjacentHTML: ' + html); }
  };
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
  Object.defineProperty(Node.prototype, 'parentNode', { get() { return this.parent; } });
  Object.defineProperty(Node.prototype, 'parentElement', { get() { return this.parent; } });
  Object.defineProperty(Node.prototype, 'childNodes', { get() { return this.children; } });
  Object.defineProperty(Node.prototype, 'firstChild', { get() { return this.children[0] || null; } });
  Object.defineProperty(Node.prototype, 'lastChild', { get() { return this.children[this.children.length - 1] || null; } });
  Object.defineProperty(Node.prototype, 'firstElementChild', { get() { return this.children.filter((c) => c.tag !== '#text')[0] || null; } });
  Object.defineProperty(Node.prototype, 'nextElementSibling', {
    get() { if (!this.parent) { return null; } const s = this.parent.children.filter((c) => c.tag !== '#text'); return s[s.indexOf(this) + 1] || null; },
  });
  Object.defineProperty(Node.prototype, 'previousElementSibling', {
    get() { if (!this.parent) { return null; } const s = this.parent.children.filter((c) => c.tag !== '#text'); return s[s.indexOf(this) - 1] || null; },
  });
  Object.defineProperty(Node.prototype, 'tagName', { get() { return String(this.tag).toUpperCase(); } });
  Object.defineProperty(Node.prototype, 'nodeName', { get() { return String(this.tag).toUpperCase(); } });
  Object.defineProperty(Node.prototype, 'id', {
    get() { return this.attrs.id || ''; },
    set(v) { this.setAttribute('id', v); },
  });
  Object.defineProperty(Node.prototype, 'textContent', {
    get() { return this._text + this.children.map((c) => c.textContent).join(''); },
    set(v) { this._text = v == null ? '' : String(v); this.children.forEach((c) => { c.parent = null; }); this.children = []; },
  });
  Object.defineProperty(Node.prototype, 'innerText', {
    get() { return this.textContent; },
    set(v) { this.textContent = v; },
  });
  Object.defineProperty(Node.prototype, 'innerHTML', {
    get() { return ''; },
    set(v) { if (v !== '') { throw new Error('non-empty innerHTML assignment: ' + v); } this.children = []; this._text = ''; },
  });
  Object.defineProperty(Node.prototype, 'value', {
    get() { return this._value === undefined ? '' : this._value; },
    set(v) { this._value = String(v); },
  });

  function inputType(n) { return String(n.type || n.attrs.type || '').toLowerCase(); }
  function isSubmitter(n) {
    if (n.tag === 'button') { return (String(n.type || n.attrs.type || 'submit').toLowerCase()) === 'submit'; }
    return n.tag === 'input' && inputType(n) === 'submit';
  }
  function dispatch(node, type, extra) {
    const evt = Object.assign({
      type, target: node, currentTarget: node, defaultPrevented: false, _stop: false,
      preventDefault() { this.defaultPrevented = true; },
      stopPropagation() { this._stop = true; },
      stopImmediatePropagation() { this._stop = true; },
    }, extra || {});
    for (let n = node; n && !evt._stop; n = n.parent) {
      (n._on[type] || []).slice().forEach((fn) => {
        try { evt.currentTarget = n; fn.call(n, evt); } catch (e) { errors.push(e); }
      });
    }
    if (!evt._stop) { (docListeners[type] || []).forEach((fn) => { try { fn(evt); } catch (e) { errors.push(e); } }); }
    return evt;
  }
  // fire mirrors the browser's user-initiated events: a disabled control dispatches nothing, the
  // event bubbles, a radio click checks the radio first, and an unprevented click on a submit
  // button submits its form (an unprevented submit would navigate the whole console away).
  function fire(node, type, extra) {
    if (node.disabled) { return false; }
    const toggles = type === 'click' && node.tag === 'input' && (inputType(node) === 'radio' || inputType(node) === 'checkbox');
    if (toggles) {
      if (inputType(node) === 'radio') {
        const name = node.getAttribute('name');
        let scope = node;
        while (scope.parent && scope.tag !== 'form') { scope = scope.parent; }
        walk(scope, []).forEach((r) => { if (r !== node && r.tag === 'input' && r.getAttribute('name') === name) { r.checked = false; } });
        node.checked = true;
      } else {
        node.checked = !node.checked;
      }
    }
    const evt = dispatch(node, type, extra);
    if (toggles) { dispatch(node, 'input'); dispatch(node, 'change'); }
    if (type === 'click' && !evt.defaultPrevented && isSubmitter(node)) {
      let form = node.parent;
      while (form && form.tag !== 'form') { form = form.parent; }
      if (form) {
        const sub = dispatch(form, 'submit', { submitter: node });
        if (!sub.defaultPrevented) {
          if (String(form.getAttribute('method') || '').toLowerCase() === 'dialog') {
            let d = form.parent;
            while (d && d.tag !== 'dialog') { d = d.parent; }
            if (d) { d.close(); }
          } else {
            navigations.push('#' + (form.id || form.tag));
          }
        }
      }
    }
    return true;
  }

  const root = new Node('body');
  function attached(n) { for (let x = n; x; x = x.parent) { if (x === root) { return true; } } return false; }
  const isDecisionsId = (id) => id === 'dc' || /^(d|dc)-/.test(id) || /decisions/.test(id) || id === 'toast' || id === 'main';
  const doc = {
    readyState: 'loading',
    body: root,
    documentElement: root,
    activeElement: null,
    createElement(tag) { const t = String(tag).toLowerCase(); created.push(t); return new Node(t); },
    createTextNode(t) { const n = new Node('#text'); n._text = String(t); return n; },
    createDocumentFragment() { return new Node('#fragment'); },
    // As in the browser, only nodes in the document are found. The Floor, Sling and other views are
    // not part of this shell, so their ids are auto-created detached (boot and wire touch them
    // unguarded); a Decisions id the shipped markup or the page's own builders lack resolves to null.
    getElementById(id) {
      const hit = ids[id];
      if (hit && (attached(hit) || hit._auto)) { return hit; }
      const found = walk(root, []).filter((n) => n.attrs && n.attrs.id === id)[0];
      if (found) { return found; }
      if (isDecisionsId(String(id))) { unknownDecisionIds.add(id); return null; }
      const n = new Node('div'); n._auto = true; n.setAttribute('id', id); return n;
    },
    querySelector(sel) { return query(root, sel)[0] || null; },
    querySelectorAll(sel) { return query(root, sel); },
    addEventListener(evt, fn) { (docListeners[evt] || (docListeners[evt] = [])).push(fn); },
    removeEventListener() {},
  };
  return { doc, root, ids, errors, docListeners, created, navigations, unknownDecisionIds, fire, query, hasClass, Node, walk, attached };
}

// materialize turns a parsed slice of index.html into stub nodes. Leading text becomes the node's
// own text and formatting whitespace (containing a newline) is dropped, so `children` stays close to
// what the browser's element-only `children` would hold.
function materialize(dom, plain) {
  const n = new dom.Node(plain.tag);
  Object.keys(plain.attrs).forEach((k) => {
    n.setAttribute(k, plain.attrs[k]);
    if (k === 'type') { n.type = plain.attrs[k]; }
    if (k === 'value') { n._value = plain.attrs[k]; }
    if (k === 'checked') { n.checked = true; }
    if (k === 'open') { n.open = true; }
    if (k === 'for') { n.htmlFor = plain.attrs[k]; }
  });
  let seenElement = false;
  plain.children.forEach((c) => {
    if (c.tag === '#text') {
      if (!seenElement) { n._text += c.text; return; }
      if (/^\s*$/.test(c.text) && /\n/.test(c.text)) { return; }
      const t = new dom.Node('#text'); t._text = c.text; n.appendChild(t);
      return;
    }
    seenElement = true;
    n.appendChild(materialize(dom, c));
  });
  if (!seenElement && /^\s*$/.test(n._text) && /\n/.test(n._text)) { n._text = ''; }
  return n;
}
function mountShell(dom) {
  const { root, Node } = dom;
  root.className = 'app boot';
  const meta = new Node('meta');
  meta.setAttribute('name', 'af-build');
  meta.setAttribute('content', BUILD);
  root.appendChild(meta);
  if (SLICES.skip) { root.appendChild(materialize(dom, SLICES.skip)); }
  const header = new Node('header');
  header.setAttribute('class', 'topbar');
  root.appendChild(header);
  if (SLICES.nav) { header.appendChild(materialize(dom, SLICES.nav)); }
  const main = new Node('main');
  if (SLICES.main) { Object.keys(SLICES.main.attrs).forEach((k) => main.setAttribute(k, SLICES.main.attrs[k])); }
  root.appendChild(main);
  if (SLICES.view) { main.appendChild(materialize(dom, SLICES.view)); }
  if (SLICES.dialog) { root.appendChild(materialize(dom, SLICES.dialog)); }
  if (SLICES.toast) { root.appendChild(materialize(dom, SLICES.toast)); }
}

// --- one browser: app.js loaded whole, booted, with its fetches captured -----------------

let currentWorld = null;
process.on('unhandledRejection', (e) => { if (currentWorld) { currentWorld.dom.errors.push(e); } });

function flush() {
  let p = Promise.resolve();
  for (let i = 0; i < 24; i++) { p = p.then(() => new Promise((r) => setImmediate(r))); }
  return p;
}

// makeWorld boots the page. o.list is the /api/decisions route for every read until changed;
// o.storage is a Map reused across a re-boot; o.hold holds every read until w.release(), or until
// one held entry is called, with an optional response of its own.
async function makeWorld(o) {
  o = o || {};
  const dom = makeDom();
  mountShell(dom);
  const storage = o.storage || new Map();
  const w = {
    dom, storage, reqs: [], intervals: [], timeouts: [], reloads: 0, prompts: 0, held: [],
    list: o.list || okList(golden('wall.json')),
    answer: o.answer || okList({ state: 'ok', reason: '', id: '' }),
    rephrase: o.rephrase || okList({ state: 'ok', reason: '', id: '' }),
    hold: !!o.hold,
  };
  const recordInterval = (fn, ms) => { w.intervals.push({ fn, ms }); return w.intervals.length; };
  const recordTimeout = (fn, ms) => { w.timeouts.push({ fn, ms }); return 1000 + w.timeouts.length; };
  const window = {
    document: dom.doc,
    sessionStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => { storage.set(k, String(v)); },
      removeItem: (k) => { storage.delete(k); },
    },
    setTimeout: recordTimeout,
    clearTimeout() {},
    setInterval: recordInterval,
    clearInterval() {},
    prompt: () => { w.prompts++; return ''; },
    location: { hash: '', pathname: '/', search: '', reload() { w.reloads++; } },
    addEventListener() {},
    removeEventListener() {},
  };
  const clock = { now: Date.UTC(2026, 11, 1, 12, 0, 30) };
  const ctx = vm.createContext({
    window, document: dom.doc, console, URL, URLSearchParams,
    setInterval: recordInterval, setTimeout: recordTimeout, clearTimeout() {}, clearInterval() {},
    __clock: clock,
  });
  vm.runInContext(
    '(function () { var R = Date; class D extends R {' +
    ' constructor(...a) { if (a.length === 0) { super(__clock.now); } else { super(...a); } }' +
    ' static now() { return __clock.now; } } globalThis.Date = D; })();', ctx);
  // Bodies are parsed inside the context so `instanceof Array` and friends hold in app.js's realm.
  const CP = vm.runInContext('Promise', ctx);
  const CJSON = vm.runInContext('JSON', ctx);
  const respond = (r) => {
    const text = JSON.stringify(r.body);
    const build = r.build || BUILD;
    return {
      status: r.code,
      headers: { get: (k) => (String(k).toLowerCase() === 'x-af-build' ? build : null) },
      json: () => CP.resolve(CJSON.parse(text)),
    };
  };
  ctx.fetch = function (p, init) {
    init = init || {};
    const method = String(init.method || 'GET').toUpperCase();
    let body = null;
    try { body = init.body ? JSON.parse(init.body) : null; } catch (e) { body = init.body; }
    const where = String(p).split('?')[0];
    w.reqs.push({ path: String(p), where, method, body, headers: init.headers || {} });
    if (where === '/api/decisions' && method === 'GET') {
      if (w.hold) { return new CP((resolve) => { w.held.push((r) => resolve(respond(r || w.list))); }); }
      return CP.resolve(respond(w.list));
    }
    if (/^\/api\/decisions\/[^/]+\/answer$/.test(where)) { return CP.resolve(respond(w.answer)); }
    if (/^\/api\/decisions\/[^/]+\/rephrase$/.test(where)) { return CP.resolve(respond(w.rephrase)); }
    return CP.resolve(respond({ code: 200, body: { ok: true, data: [] } }));
  };
  currentWorld = w;
  vm.runInContext(src, ctx, { filename: 'app.js' });
  (dom.docListeners.DOMContentLoaded || []).forEach((fn) => { try { fn(); } catch (e) { dom.errors.push(e); } });
  await flush();
  Object.assign(w, {
    ctx, window,
    bootIntervals: w.intervals.length, bootTimeouts: w.timeouts.length,
    get Ds() { return window.DecisionsViewModel; },
    get D() { return window.DecisionViewModel; },
    get App() { return window.AppViewModel; },
    byId: (id) => dom.doc.getElementById(id),
    view: () => dom.doc.getElementById('view-decisions'),
    dialog: () => dom.doc.getElementById('dc'),
    async release() { const h = w.held.splice(0); h.forEach((f) => f()); await flush(); },
    async fire(node, type, extra) { if (!node) { return false; } const r = dom.fire(node, type, extra); await flush(); return r; },
    async click(node) { return w.fire(node, 'click'); },
    async go(route) {
      const a = dom.query(dom.root, 'nav a').filter((n) => n.getAttribute('data-route') === route)[0];
      if (a) { return w.click(a); }
      if (w.App) { try { w.App.navigate(route); } catch (e) { dom.errors.push(e); } }
      await flush();
      return false;
    },
    async tick5(n) {
      for (let i = 0; i < n; i++) {
        w.intervals.filter((t) => t.ms === 5000).forEach((t) => { try { t.fn(); } catch (e) { dom.errors.push(e); } });
        await flush();
      }
    },
    async type(node, text) {
      if (!node) { return; }
      node.value = text;
      dom.fire(node, 'input');
      dom.fire(node, 'change');
      await flush();
    },
    gets() { return w.reqs.filter((r) => r.where === '/api/decisions' && r.method === 'GET').length; },
    posts() { return w.reqs.filter((r) => r.method === 'POST' && r.where.indexOf('/api/decisions/') === 0); },
  });
  return w;
}

function finishWorld(name, w) {
  const errs = w.dom.errors.map((e) => String(e && e.message || e));
  ok(name + ': no exception thrown inside app.js renders or handlers', errs.length === 0, errs.slice(0, 3));
  eq(name + ': boot registers the shell\'s two intervals and nothing registers another', w.intervals.map((t) => t.ms), [5000, 1000]);
  // The shell's toast arms its own 2600 ms hide timer whenever it shows, boot included (a restored
  // route to an unknown id toasts, D24); the page itself must add none.
  const bootOwn = w.timeouts.slice(0, w.bootTimeouts).filter((t) => t.ms !== 2600).length;
  eq(name + ': boot registers the shell\'s one timeout (the boot class)', bootOwn, 1);
  const later = w.timeouts.slice(w.bootTimeouts).map((t) => t.ms).filter((ms) => ms !== 2600);
  ok(name + ': every later timeout is the toast\'s own 2600 ms one', later.length === 0, later);
  ok(name + ': no form submission went unprevented (it would navigate the console away)', w.dom.navigations.length === 0, w.dom.navigations);
  eq(name + ': the token prompt never opened', w.prompts, 0);
}

async function guarded(name, fn) {
  const before = fail;
  try { await fn(); } catch (e) {
    ok(name + ': ran to completion', false, String(e && e.stack || e).split('\n').slice(0, 3).join(' | '));
  }
  if (fail === before) { console.log('ok', name); }
}

// need reports, by name, why a case cannot run, instead of letting it throw on a missing page.
function need(name, w) {
  const vms = !!w.Ds && !!w.D;
  ok(name + ': app.js exports window.DecisionsViewModel and window.DecisionViewModel', vms);
  ok(name + ': the shipped index.html carries #view-decisions and #dc', !!w.view() && !!w.dialog());
  return vms && !!w.view() && !!w.dialog();
}

// --- reading what the operator sees --------------------------------------------------------

const norm = (s) => String(s == null ? '' : s).replace(/\s+/g, ' ').trim();
function walkAll(n) { const out = []; (function rec(x) { x.children.forEach((c) => { out.push(c); rec(c); }); })(n); return out; }
function shown(w, n) {
  if (!n || !w.dom.attached(n)) { return false; }
  for (let x = n; x; x = x.parent) {
    if (x.hidden) { return false; }
    if (x.tag === 'dialog' && !x.open) { return false; }
  }
  return true;
}
function visText(n) {
  if (!n || n.hidden || (n.tag === 'dialog' && !n.open)) { return ''; }
  return (n._text || '') + n.children.map(visText).join('');
}
function seen(w, n) { return shown(w, n) ? norm(visText(n)) : ''; }
function nameText(n) {
  if (n.hidden || n.getAttribute('aria-hidden') === 'true') { return ''; }
  return ownNameText(n);
}
// A node's own hidden state never blanks its name; only hidden or aria-hidden descendants drop out.
function ownNameText(n) { return (n._text || '') + n.children.map(nameText).join(''); }
function inputRole(n) {
  const t = String(n.type || n.attrs.type || 'text').toLowerCase();
  if (t === 'radio' || t === 'checkbox') { return t; }
  if (t === 'button' || t === 'submit' || t === 'reset') { return 'button'; }
  return 'textbox';
}
function role(w, n) {
  const r = n.getAttribute('role');
  if (r) { return r.split(/\s+/)[0]; }
  switch (n.tag) {
    case 'a': return 'link';
    case 'button': return 'button';
    case 'h1': case 'h2': case 'h3': case 'h4': case 'h5': case 'h6': return 'heading';
    case 'textarea': return 'textbox';
    case 'input': return inputRole(n);
    case 'dialog': return 'dialog';
    case 'fieldset': return 'group';
    case 'nav': return 'navigation';
    case 'td': return 'cell';
    case 'th': return 'columnheader';
    case 'output': return 'status';
    case 'section': return accName(w, n) ? 'region' : null;
    default: return null;
  }
}
const NAME_FROM_CONTENT = new Set(['link', 'button', 'heading', 'cell', 'columnheader', 'radio', 'checkbox', 'tab', 'option', 'switch', 'menuitem']);
// accName resolves a name in the order [PR: m-3.7] fixes: aria-label, aria-labelledby (the
// referenced nodes' text joined by spaces), label[for], then content for links, buttons, headings
// and cells. aria-hidden content never contributes; an sr-only span does.
function accName(w, n) {
  if (!n) { return null; }
  const al = n.getAttribute('aria-label');
  if (al && al.trim()) { return norm(al); }
  const lb = n.getAttribute('aria-labelledby');
  if (lb && lb.trim()) {
    return norm(lb.trim().split(/\s+/).map((id) => {
      const t = w.dom.walk(w.dom.root, []).filter((x) => x.attrs && x.attrs.id === id)[0];
      return t ? ownNameText(t) : '';
    }).join(' '));
  }
  const id = n.attrs.id;
  if (id) {
    const lab = w.dom.walk(w.dom.root, []).filter((x) => x.tag === 'label' && (x.attrs.for === id || x.htmlFor === id))[0];
    if (lab) { return norm(ownNameText(lab)); }
  }
  if (n.tag === 'input' || n.tag === 'textarea' || n.tag === 'select') {
    for (let x = n.parent; x; x = x.parent) { if (x.tag === 'label') { return norm(nameText(x)); } }
    return '';
  }
  const explicit = n.getAttribute('role');
  const r = explicit ? explicit.split(/\s+/)[0] : ({ a: 'link', button: 'button', h1: 'heading', h2: 'heading', h3: 'heading', h4: 'heading', h5: 'heading', h6: 'heading', td: 'cell', th: 'columnheader' })[n.tag];
  if (r && NAME_FROM_CONTENT.has(r)) { return norm(ownNameText(n)); }
  return '';
}
function byRoleName(w, scope, wantRole, name) {
  if (!scope) { return null; }
  return walkAll(scope).filter((n) => n.tag !== '#text' && shown(w, n) && role(w, n) === wantRole && accName(w, n) === name)[0] || null;
}
function hasRoleName(w, label, scope, wantRole, name) {
  const hit = byRoleName(w, scope, wantRole, name);
  const seenNames = scope ? walkAll(scope).filter((n) => n.tag !== '#text' && shown(w, n) && role(w, n) === wantRole).map((n) => accName(w, n)) : [];
  ok(label + ': a visible ' + wantRole + ' named "' + name + '"', !!hit, 'saw ' + JSON.stringify(seenNames.slice(0, 12)));
  return hit;
}
function hrefOf(n) { return n.getAttribute('href') || (typeof n.href === 'string' ? n.href : ''); }
function bandOf(w, n) {
  const host = w.byId('d-bands');
  for (let x = n && n.parent; x && x !== host; x = x.parent) {
    if (role(w, x) === 'region') { const m = BAND_RE.exec(accName(w, x)); if (m) { return m[1]; } }
  }
  return null;
}
function bandNames(w) {
  const host = w.byId('d-bands');
  if (!host) { return []; }
  return walkAll(host).filter((n) => n.tag !== '#text' && shown(w, n) && role(w, n) === 'region' && BAND_RE.test(accName(w, n))).map((n) => accName(w, n));
}
// signOf finds a decision's sign by its data-id, else by the name the contract builds from its title.
function signOf(w, list, d) {
  const host = w.byId('d-bands');
  if (!host) { return null; }
  const cands = walkAll(host).filter((n) => n.tag !== '#text' && shown(w, n) && (role(w, n) === 'link' || role(w, n) === 'button'));
  const byData = cands.filter((n) => n.getAttribute('data-id') === d.id)[0];
  if (byData) { return byData; }
  const titles = list.open.concat(list.decided).map((x) => x.title);
  const longer = titles.filter((t) => t !== d.title && t.indexOf(d.title) === 0);
  return cands.filter((n) => {
    const nm = accName(w, n);
    return nm.indexOf(norm(d.title) + ' ') === 0 && !longer.some((t) => nm.indexOf(norm(t) + ' ') === 0);
  })[0] || null;
}
function signBox(w, sign) {
  const host = w.byId('d-bands');
  for (let x = sign; x && x !== host; x = x.parent) { if (x.tag === 'li') { return x; } }
  return sign;
}
function hasClassUp(w, n, cls, stop) {
  for (let x = n; x && x !== stop; x = x.parent) { if (w.dom.hasClass(x, cls)) { return true; } }
  return false;
}
function bannerText(w) {
  const view = w.view();
  if (!view) { return ''; }
  return walkAll(view).filter((n) => n.tag !== '#text' && shown(w, n) && n.getAttribute('role') === 'status' && n.attrs.id !== 'd-result')
    .map((n) => norm(visText(n))).join(' | ');
}
function navName(w) { return accName(w, w.byId('nav-decisions')); }
function inGroup(w, groupName) {
  const view = w.view();
  return view ? walkAll(view).filter((n) => n.tag !== '#text' && role(w, n) === 'group' && accName(w, n) === groupName)[0] || null : null;
}
function buttonIn(w, scope, pred) {
  return scope ? walkAll(scope).filter((n) => n.tag !== '#text' && shown(w, n) && role(w, n) === 'button' && pred(accName(w, n)))[0] || null : null;
}
async function enter(w) { await w.go('decisions'); }
async function openSign(w, name, list, id) {
  const d = item(list, id);
  const sign = signOf(w, list, d);
  ok(name + ': a sign for ' + id + ' ("' + d.title + '") is on the wall', !!sign);
  if (sign) { await w.click(sign); } else { try { w.Ds.open(id); } catch (e) { w.dom.errors.push(e); } await flush(); }
  const dlg = w.dialog();
  ok(name + ': opening ' + id + ' opens #dc', !!dlg && dlg.open === true);
  ok(name + ': DecisionViewModel.decision is ' + id, !!w.D.decision && w.D.decision.id === id, w.D.decision && w.D.decision.id);
}
async function choose(w, name, label, key) {
  const radio = byRoleName(w, w.dialog(), 'radio', label);
  ok(name + ': the dialog offers "' + label + '" as a radio', !!radio);
  if (radio) { await w.click(radio); } else { try { w.D.choose(key); } catch (e) { w.dom.errors.push(e); } await flush(); }
  eq(name + ': DecisionViewModel.choice after picking "' + label + '"', w.D.choice, key);
}
async function send(w, name) {
  const before = w.posts().length;
  const btn = w.byId('dc-send');
  ok(name + ': #dc-send is in the dialog', !!btn && shown(w, btn));
  if (btn) { await w.click(btn); }
  return w.posts().slice(before);
}
function stepsOf(w) { return Array.isArray(w.D.lifecycle) ? w.D.lifecycle : []; }
function stepIndex(steps, label) { for (let i = 0; i < steps.length; i++) { if (steps[i].label === label) { return i; } } return -1; }
function stepKeyed(w, key) { return stepsOf(w).filter((s) => s.key === key)[0] || null; }
function laterStepDone(w) { const s = stepsOf(w), a = stepIndex(s, 'Answered'); return a >= 0 && s.slice(a + 1).some((x) => x.state === 'done'); }
// destValue reads the sentence of an area's "Where it goes" line without its key, the part the
// page rewrites in place on every read.
function destValue(w, areaId) {
  const area = w.byId(areaId);
  const line = area ? area.querySelector('.d-dest') : null;
  return line && line.lastChild ? seen(w, line.lastChild) : null;
}
function seenIn(w, areaId, sel) {
  const area = w.byId(areaId);
  const n = area ? area.querySelector(sel) : null;
  return n ? seen(w, n) : null;
}
// decidedSign reads a Decided sign: its stamp, its spoken summary, where the answer went, and the
// recorded answer without the "Answer" key or that destination.
function decidedSign(w, list, id) {
  const sign = signOf(w, list, item(list, id));
  const part = (sel) => { const n = sign ? sign.querySelector(sel) : null; return n ? seen(w, n) : ''; };
  const ans = sign ? sign.querySelector('.d-ans') : null;
  const answer = ans ? norm(ans.children.filter((c) => !w.dom.hasClass(c, 'd-ans-k') && !w.dom.hasClass(c, 'd-ans-to')).map(visText).join('')) : null;
  return { sign, band: bandOf(w, sign), stamp: part('.d-stamp'), said: part('#d-' + id + '-m'), to: part('.d-ans-to'), answer };
}
async function decidedSegment(w) { await w.click(buttonIn(w, inGroup(w, NAME.segGroup), (n) => n.indexOf('Decided') === 0)); }
function settledOf(list) { return list.decided.filter((d) => d.status === 'settled')[0]; }
// composedText is what the page itself writes about a decision: the meta line and the body, without the
// raiser's question and the history, which visText would read even inside a closed <details>.
function composedText(w) {
  const body = w.byId('dc-body');
  const parts = body ? body.children.filter((c) => c.getAttribute('id') !== 'dc-q' && !(c.tag === 'details' && w.dom.hasClass(c, 'd-fold'))) : [];
  return [seen(w, w.byId('dc-meta'))].concat(parts.map((c) => seen(w, c))).join(' ');
}
const NOT_TIED = 'This question is not tied to a review thread. Answer it here or in the supervisor chat.';
const BANNED = [/\banswered\b/i, /\bvia\b/i, /\byou\b/i, /\bthe operator\b/i];

// --- the cases -----------------------------------------------------------------------------

async function surfaceCase() {
  const name = 'surface';
  await guarded(name, async () => {
    ok(name + ': index.html carries the skip link #skip-to-decisions', !!SLICES.skip);
    ok(name + ': index.html carries #nav-decisions in the primary nav', !!SLICES.nav && findPlain(SLICES.nav, (n) => n.attrs.id === 'nav-decisions').length === 1);
    ok(name + ': index.html carries <main id="main">', !!SLICES.main && SLICES.main.attrs.id === 'main');
    ok(name + ': index.html carries #view-decisions inside <main>', !!SLICES.main && findPlain(SLICES.main, (n) => n.attrs.id === 'view-decisions').length === 1);
    ok(name + ': index.html carries the #dc dialog outside <main>', !!SLICES.dialog && SLICES.dialog.tag === 'dialog' &&
      !(SLICES.main && findPlain(SLICES.main, (n) => n.attrs.id === 'dc').length));
    const w = await makeWorld();
    const Ds = w.Ds || {}, D = w.D || {};
    DECISIONS_MEMBERS.props.forEach((p) => ok(name + ': DecisionsViewModel.' + p + ' is a member', Object.prototype.hasOwnProperty.call(Ds, p)));
    DECISIONS_MEMBERS.methods.forEach((m) => ok(name + ': DecisionsViewModel.' + m + ' is a method', typeof Ds[m] === 'function'));
    DECISION_MEMBERS.props.forEach((p) => ok(name + ': DecisionViewModel.' + p + ' is a member', Object.prototype.hasOwnProperty.call(D, p)));
    DECISION_MEMBERS.methods.forEach((m) => ok(name + ': DecisionViewModel.' + m + ' is a method', typeof D[m] === 'function'));
    finishWorld(name, w);
  });
}

async function stateCase(label, list, want) {
  const name = 'state ' + label;
  await guarded(name, async () => {
    const w = await makeWorld({ list });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    eq(name + ': ledgerState', w.Ds.ledgerState, want.state);
    eq(name + ': DecisionsViewModel.navLabel', w.Ds.navLabel, want.nav);
    eq(name + ': #nav-decisions is named', navName(w), want.nav);
    const text = seen(w, w.view());
    eq(name + ': "' + QUIET + '" shows only in the empty state', text.indexOf(QUIET) >= 0, want.state === 'empty');
    if (want.state === 'empty') { hasRoleName(w, name, w.view(), 'region', QUIET); hasRoleName(w, name, w.view(), 'heading', QUIET); }
    if (want.state === 'unreadable') {
      hasRoleName(w, name, w.view(), 'region', NAME.fail);
      hasRoleName(w, name, w.view(), 'heading', NAME.fail);
      hasRoleName(w, name, w.view(), 'button', NAME.retry);
    }
    if (want.state !== 'unreadable') { ok(name + ': no failure sign', !byRoleName(w, w.view(), 'region', NAME.fail)); }
    if (want.text) { ok(name + ': the page says ' + JSON.stringify(String(want.text)), want.text instanceof RegExp ? want.text.test(text) : text.indexOf(want.text) >= 0, JSON.stringify(text.slice(0, 300))); }
    if (want.banner) {
      const b = bannerText(w);
      ok(name + ': the banner says ' + JSON.stringify(String(want.banner)), want.banner instanceof RegExp ? want.banner.test(b) : b.indexOf(want.banner) >= 0, JSON.stringify(b));
      (want.notBanner || []).forEach((s) => ok(name + ': the banner holds one cause, not ' + JSON.stringify(s.slice(0, 40)), b.indexOf(s) < 0, JSON.stringify(b)));
    }
    if (want.state === 'ok' || want.state === 'empty') { eq(name + ': no offline banner', bannerText(w), ''); }
    ok(name + ': no "null", "undefined", "NaN" or "Invalid Date" on the view', !HYGIENE_RE.test(text), JSON.stringify(text.slice(0, 200)));
    finishWorld(name, w);
  });
}

async function statesCases() {
  await guarded('state loading', async () => {
    const name = 'state loading';
    const w = await makeWorld({ hold: true });
    if (!need(name, w)) { finishWorld(name, w); return; }
    ok(name + ': boot issues the first nav read', w.gets() >= 1, w.gets());
    eq(name + ': ledgerState before the first read resolves', w.Ds.ledgerState, 'loading');
    eq(name + ': #nav-decisions is named', navName(w), 'Decisions, loading');
    await enter(w);
    eq(name + ': entering the view keeps loading until a read answers', w.Ds.ledgerState, 'loading');
    w.hold = false;
    await w.release();
    eq(name + ': the held read answers wall.json, so ledgerState', w.Ds.ledgerState, 'ok');
    eq(name + ': #nav-decisions is named after it answers', navName(w), 'Decisions, 6 open, 1 halted');
    finishWorld(name, w);
  });
  await stateCase('unreadable (error.json)', okList(golden('error.json')), {
    state: 'unreadable', nav: 'Decisions, count unknown', text: 'listing decision records: store unavailable',
  });
  await stateCase('unreadable (data: [])', okList([]), {
    state: 'unreadable', nav: 'Decisions, count unknown', text: NOT_A_LIST_RE,
  });
  await stateCase('offline (empty.json as shipped)', okList(golden('empty.json')), {
    state: 'offline', nav: 'Decisions, count unknown', banner: NOT_RUNNING_NEVER, notBanner: [NEVER_SWEPT, 'The last sweep finished', 'The last sweep could not read'],
  });
  await stateCase('offline (offline-supervisor-stopped.json)', okList(golden('offline-supervisor-stopped.json')), {
    state: 'offline', nav: 'Decisions, count unknown', banner: NOT_RUNNING_3H, notBanner: ['The last sweep finished'],
  });
  await stateCase('empty (derived)', okList(EMPTY()), { state: 'empty', nav: 'Decisions, none open' });
  await stateCase('offline (derived empty with a backlog)', okList(BACKLOG_EMPTY()), {
    state: 'offline', nav: 'Decisions, count unknown', banner: BACKLOG_HEAD,
  });
  await stateCase('ok (wall.json)', okList(golden('wall.json')), { state: 'ok', nav: 'Decisions, 6 open, 1 halted' });
  await stateCase('ok (wall.json with a backlog)', okList(WALL_BACKLOG()), { state: 'ok', nav: 'Decisions, 6 open, 1 halted' });
}

async function offlineSentencesCases() {
  await stateCase('offline (recovery halted)', okList(HALTED()), { state: 'offline', nav: 'Decisions, count unknown', banner: HALTED_RE });
  await stateCase('offline (never swept)', okList(NEVER()), { state: 'offline', nav: 'Decisions, count unknown', banner: NEVER_SWEPT });
  await stateCase('offline (stale sweep)', okList(STALE()), { state: 'offline', nav: 'Decisions, count unknown', banner: STALE_RE });
  await stateCase('offline (a source unread)', okList(SOURCES()), { state: 'offline', nav: 'Decisions, count unknown', banner: SOURCES_MAIL });
  await stateCase('offline (integrity)', okList(INTEGRITY()), { state: 'offline', nav: 'Decisions, count unknown', banner: INTEGRITY_2 });
}

async function bandsCase() {
  const name = 'bands';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    eq(name + ': segment starts on open', w.Ds.segment, 'open');
    eq(name + ': the open wall\'s bands, in order', bandNames(w), ['Halted on you 1', 'Open 4', 'Waiting on the supervisor 1']);
    const keys = (Array.isArray(w.Ds.bands) ? w.Ds.bands : []).map((b) => b && b.key);
    const order = ['halt', 'scan', 'rephrase'].map((k) => keys.indexOf(k));
    ok(name + ': DecisionsViewModel.bands runs halt -> scan -> rephrase', order.every((i) => i >= 0) && order[0] < order[1] && order[1] < order[2], JSON.stringify(keys));
    const want = { 'mem-6': 'Halted on you', 'mem-8': 'Open', 'mem-13': 'Open', 'mem-15': 'Open', 'mem-64': 'Open', 'mem-10': 'Waiting on the supervisor' };
    Object.keys(want).forEach((id) => eq(name + ': ' + id + ' sits in its band', bandOf(w, signOf(w, wall, item(wall, id))), want[id]));
    const reph = buttonIn(w, inGroup(w, NAME.segGroup), (n) => n.indexOf('Rephrasing') === 0);
    ok(name + ': the Rephrasing segment button is in the "' + NAME.segGroup + '" group', !!reph);
    await w.click(reph);
    eq(name + ': Rephrasing shows only the rephrasing band', bandNames(w), ['Waiting on the supervisor 1']);
    finishWorld(name, w);
  });
  await guarded('bands: blocking wins over rephrasing', async () => {
    const name = 'bands: blocking wins over rephrasing';
    const list = BLOCK_REPH();
    const w = await makeWorld({ list: okList(list) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    const sign = signOf(w, list, item(list, 'mem-10'));
    eq(name + ': mem-10 (blocking and rephrasing) is "Halted on you"', bandOf(w, sign), 'Halted on you');
    ok(name + ': mem-10 still carries the "Rephrase requested" badge', !!sign && seen(w, signBox(w, sign)).indexOf('Rephrase requested') >= 0, sign && seen(w, signBox(w, sign)));
    ok(name + ': no rephrase band holds it', bandNames(w).filter((b) => b.indexOf('Waiting on the supervisor') === 0 && b !== 'Waiting on the supervisor 0').length === 0, JSON.stringify(bandNames(w)));
    eq(name + ': counts.halted counts it', w.Ds.counts && w.Ds.counts.halted, 2);
    finishWorld(name, w);
  });
}

async function namesCase() {
  const name = 'names';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    const skip = w.byId('skip-to-decisions');
    ok(name + ': the skip link is hidden off the Decisions view', !!skip && !shown(w, skip));
    await enter(w);
    ok(name + ': the skip link shows on the Decisions view', !!skip && shown(w, skip));
    hasRoleName(w, name, w.dom.root, 'link', NAME.skip);
    hasRoleName(w, name, w.dom.root, 'link', 'Decisions, 6 open, 1 halted');
    ok(name + ': #nav-decisions is the current page', !!w.byId('nav-decisions') && w.byId('nav-decisions').getAttribute('aria-current') === 'page');
    hasRoleName(w, name, w.dom.root, 'region', NAME.view);
    hasRoleName(w, name, w.view(), 'heading', NAME.view);
    hasRoleName(w, name, w.view(), 'group', NAME.segGroup);
    hasRoleName(w, name, w.view(), 'group', NAME.sourceGroup);
    hasRoleName(w, name, w.view(), 'group', NAME.locationGroup);
    hasRoleName(w, name, w.view(), 'button', NAME.halted);
    NAME.sources.forEach((n) => hasRoleName(w, name, inGroup(w, NAME.sourceGroup), 'button', n));
    NAME.locations.forEach((n) => hasRoleName(w, name, inGroup(w, NAME.locationGroup), 'button', n));
    ['Open 6', 'Rephrasing 1', 'Decided 12'].forEach((n) => hasRoleName(w, name, inGroup(w, NAME.segGroup), 'button', n));
    ['Show all 6 open', 'Show only the 1 halted', 'Show the 12 decided'].forEach((n) => hasRoleName(w, name, w.byId('d-tally'), 'button', n));
    eq(name + ': counts', w.Ds.counts && ['open', 'halted', 'rephrasing', 'decided'].map((k) => w.Ds.counts[k]), [6, 1, 1, 12]);
    const whyOf = (d) => (d.blocking ? WHY.halt : d.status === 'rephrasing' ? WHY.rephrase : WHY.scan);
    wall.open.forEach((d) => {
      const nm = accName(w, signOf(w, wall, d));
      ok(name + ': ' + d.id + '\'s sign is named "' + d.title + ' Waiting …; ' + whyOf(d) + '"',
        !!nm && nm.indexOf(d.title + ' Waiting ') === 0 && nm.endsWith('; ' + whyOf(d)), JSON.stringify(nm));
    });
    const clear = w.byId('d-clear-all');
    ok(name + ': #d-clear-all is hidden with no filter on', !!clear && !shown(w, clear));
    await w.click(w.byId('d-halted'));
    eq(name + ': #d-halted is pressed', w.byId('d-halted') && w.byId('d-halted').getAttribute('aria-pressed'), 'true');
    eq(name + ': #d-clear-all is named for one filter', shown(w, clear) ? accName(w, clear) : null, 'Clear 1 filter');
    await w.click(buttonIn(w, inGroup(w, NAME.sourceGroup), (n) => n === 'Mail'));
    eq(name + ': #d-clear-all is named for two filters', shown(w, clear) ? accName(w, clear) : null, 'Clear 2 filters');
    await w.click(clear);
    ok(name + ': Clear hides #d-clear-all again', !!clear && !shown(w, clear));
    eq(name + ': Clear empties the filters', w.Ds.filters && [w.Ds.filters.halted, w.Ds.filters.sources, w.Ds.filters.location], [false, [], '']);

    await openSign(w, name, wall, 'mem-6');
    const dlg = w.dialog();
    hasRoleName(w, name, w.dom.root, 'dialog', 'Which cache key?');
    hasRoleName(w, name, dlg, 'heading', 'Which cache key?');
    hasRoleName(w, name, dlg, 'button', NAME.close);
    hasRoleName(w, name, dlg, 'region', NAME.answer);
    hasRoleName(w, name, dlg, 'group', NAME.options);
    hasRoleName(w, name, dlg, 'radio', 'Per profile');
    hasRoleName(w, name, dlg, 'radio', 'Global');
    hasRoleName(w, name, dlg, 'textbox', NAME.note);
    hasRoleName(w, name, dlg, 'button', NAME.rephOpen);
    hasRoleName(w, name, dlg, 'button', NAME.send);
    hasRoleName(w, name, dlg, 'region', NAME.life);
    hasRoleName(w, name, dlg, 'heading', NAME.life);
    eq(name + ': mode', w.D.mode, 'answer');
    await w.click(w.byId('dc-reph-open'));
    eq(name + ': Rephrase this switches the mode', w.D.mode, 'rephrase');
    hasRoleName(w, name, dlg, 'region', NAME.rephOpen);
    hasRoleName(w, name, dlg, 'heading', NAME.rephOpen);
    hasRoleName(w, name, dlg, 'textbox', NAME.confuse);
    hasRoleName(w, name, dlg, 'textbox', NAME.guide);
    hasRoleName(w, name, dlg, 'button', NAME.rephCancel);
    hasRoleName(w, name, dlg, 'button', NAME.rephSend);
    const postsBefore = w.posts().length;
    await w.click(w.byId('dc-reph-send'));
    eq(name + ': an empty rephrase posts nothing', w.posts().length, postsBefore);
    ok(name + ': an empty rephrase says what is missing', seen(w, dlg).indexOf(REPHRASE_EMPTY_ERR) >= 0, JSON.stringify(seen(w, dlg).slice(0, 300)));
    await w.click(w.byId('dc-reph-cancel'));
    eq(name + ': Cancel returns to the answer', w.D.mode, 'answer');
    ok(name + ': the answer area shows again', shown(w, w.byId('dc-answer')));
    await w.click(w.byId('dc-x'));
    ok(name + ': the close button closes #dc', !!dlg && dlg.open === false);
    eq(name + ': closing returns to the decisions route', w.App && w.App.currentRoute, 'decisions');
    ok(name + ': closing shows the wall', shown(w, w.view()));

    await w.click(buttonIn(w, inGroup(w, NAME.segGroup), (n) => n.indexOf('Decided') === 0));
    await openSign(w, name, wall, 'mem-45');
    eq(name + ': a decided item opens read-only', w.D.mode, 'readonly');
    hasRoleName(w, name, dlg, 'region', NAME.lifeDecided);
    hasRoleName(w, name, dlg, 'button', NAME.done);
    ok(name + ': a decided item offers no Send', !shown(w, w.byId('dc-send')));
    await w.click(byRoleName(w, dlg, 'button', NAME.done));
    ok(name + ': Back to the wall closes #dc', !!dlg && dlg.open === false);
    finishWorld(name, w);
  });
  await guarded('names: no options', async () => {
    const name = 'names: no options';
    const list = NO_OPTIONS();
    const w = await makeWorld({ list: okList(list) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, list, 'mem-15');
    const dlg = w.dialog();
    hasRoleName(w, name, dlg, 'textbox', NAME.noteRequired);
    ok(name + ': no option group', !byRoleName(w, dlg, 'group', NAME.options));
    const sent = await send(w, name);
    eq(name + ': Send with nothing written posts nothing', sent.length, 0);
    const err = w.byId('dc-err');
    ok(name + ': #dc-err is an alert', !!err && role(w, err) === 'alert');
    eq(name + ': #dc-err says what is missing', seen(w, err), NO_OPTIONS_ERR);
    eq(name + ': DecisionViewModel.error', w.D.error, NO_OPTIONS_ERR);
    finishWorld(name, w);
  });
}

async function lifecycleCase() {
  const name = 'lifecycle';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, wall, 'mem-6');
    await choose(w, name, 'Per profile', 'a');
    w.answer = okList({ state: 'ok', reason: '', id: 'mem-6' });
    w.list = okList(ANSWERED('answered', 'pending', ''));
    const sent = await send(w, name);
    eq(name + ': Send posts once', sent.length, 1);
    const post = sent[0] || {};
    eq(name + ': to the answer route', post.where, '/api/decisions/mem-6/answer');
    eq(name + ': with the choice', post.body && post.body.choice, 'a');
    eq(name + ': a fresh tab sends no session token', post.headers && post.headers['X-AF-Token'], undefined);
    eq(name + ': the dialog shows the sent answer', w.D.mode, 'sent');
    hasRoleName(w, name, w.dialog(), 'button', NAME.done);
    const checkUnlit = (when) => {
      const steps = stepsOf(w);
      const a = stepIndex(steps, 'Answered');
      ok(name + ' (' + when + '): Answered is done', a >= 0 && steps[a].state === 'done', JSON.stringify(steps));
      ok(name + ' (' + when + '): the step after Answered is pending', a >= 0 && !!steps[a + 1] && steps[a + 1].state === 'pending', JSON.stringify(steps));
      ok(name + ' (' + when + '): no later step is done without a delivery.ref', a >= 0 && steps.slice(a + 1).every((s) => s.state !== 'done'), JSON.stringify(steps));
    };
    checkUnlit('after the 200');
    // Background reads carry a new build here: a timer's response must never reload the page.
    w.list = okList(ANSWERED('answered', 'pending', ''), NEW_BUILD);
    let g = w.gets();
    await w.tick5(1);
    eq(name + ': while the answer is undelivered, a tick reads once', w.gets() - g, 1);
    g = w.gets();
    await w.tick5(1);
    eq(name + ': and the next tick reads once again', w.gets() - g, 1);
    checkUnlit('after a read with an empty ref');
    w.list = okList(ANSWERED('delivered', 'delivered', 'mem-99'), NEW_BUILD);
    await w.tick5(1);
    const steps = stepsOf(w);
    const d = stepIndex(steps, 'Delivered');
    ok(name + ': a read carrying delivery.ref lights Delivered', d >= 0 && steps[d].state === 'done', JSON.stringify(steps));
    eq(name + ': no background read reloaded the page', w.reloads, 0);
    g = w.gets();
    await w.tick5(6);
    eq(name + ': once delivered, reads fall back to one per six ticks', w.gets() - g, 1);
    eq(name + ': still no reload', w.reloads, 0);
    finishWorld(name, w);
  });
}

async function filtersCase() {
  const name = 'filters';
  await guarded(name, async () => {
    const storage = new Map();
    const w = await makeWorld({ list: okList(golden('wall.json')), storage });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await w.click(buttonIn(w, inGroup(w, NAME.segGroup), (n) => n.indexOf('Decided') === 0));
    await w.click(w.byId('d-halted'));
    await w.click(buttonIn(w, inGroup(w, NAME.sourceGroup), (n) => n === 'Mail'));
    await w.click(buttonIn(w, inGroup(w, NAME.locationGroup), (n) => n === 'On a PR'));
    eq(name + ': segment after the clicks', w.Ds.segment, 'decided');
    eq(name + ': filters after the clicks', w.Ds.filters && [w.Ds.filters.halted, w.Ds.filters.sources, w.Ds.filters.location], [true, ['MAIL'], 'pr']);
    ok(name + ': they are kept under af-decisions-view', storage.has('af-decisions-view'), JSON.stringify(Array.from(storage.keys())));
    eq(name + ': the page keeps nothing else in sessionStorage', Array.from(storage.keys()).filter((k) => k !== 'af-decisions-view'), []);
    const before = { segment: w.Ds.segment, filters: JSON.parse(JSON.stringify(w.Ds.filters || null)) };
    finishWorld(name, w);

    const w2 = await makeWorld({ list: okList(golden('wall.json')), storage });
    await enter(w2);
    eq(name + ': a re-booted page restores the segment', w2.Ds.segment, before.segment);
    eq(name + ': a re-booted page restores the filters', JSON.parse(JSON.stringify(w2.Ds.filters || null)), before.filters);
    const pressed = (n) => (n ? n.getAttribute('aria-pressed') : null);
    eq(name + ': the restored buttons are pressed', [
      pressed(buttonIn(w2, inGroup(w2, NAME.segGroup), (n) => n.indexOf('Decided') === 0)),
      pressed(buttonIn(w2, inGroup(w2, NAME.segGroup), (n) => n.indexOf('Open') === 0)),
      pressed(w2.byId('d-halted')),
      pressed(buttonIn(w2, inGroup(w2, NAME.sourceGroup), (n) => n === 'Mail')),
      pressed(buttonIn(w2, inGroup(w2, NAME.sourceGroup), (n) => n === 'Doc')),
      pressed(buttonIn(w2, inGroup(w2, NAME.locationGroup), (n) => n === 'On a PR')),
    ], ['true', 'false', 'true', 'true', 'false', 'true']);
    finishWorld(name + ' (re-booted)', w2);
  });
}

async function conflictCase(label, list, reply, want) {
  const name = '409 ' + label;
  await guarded(name, async () => {
    const w = await makeWorld({ list: okList(list), answer: reply });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, list, 'mem-6');
    await choose(w, name, 'Per profile', 'a');
    const getsBefore = w.gets();
    let sent = await send(w, name);
    if (!sent.length && label.indexOf('agent') >= 0) {
      try { await w.D.send(); } catch (e) { w.dom.errors.push(e); }
      await flush();
      sent = w.posts();
    }
    eq(name + ': Send posts once', sent.length, 1);
    const err = w.byId('dc-err');
    const errText = seen(w, err);
    ok(name + ': #dc-err shows ' + JSON.stringify(want.shows), errText.indexOf(want.shows) >= 0, JSON.stringify(errText));
    if (want.hides) {
      ok(name + ': the relayed reason is not on screen', seen(w, w.dialog()).indexOf(want.hides) < 0 && seen(w, w.byId('toast')).indexOf(want.hides) < 0);
    }
    ok(name + ': a 409 reloads the decision', w.gets() > getsBefore, (w.gets() - getsBefore) + ' reads');
    const toast = w.byId('toast');
    ok(name + ': the toast is re-hosted inside the open dialog', !!toast && !!w.dialog() && w.dialog().contains(toast));
    ok(name + ': the toast says it too', seen(w, toast).indexOf(want.shows) >= 0, JSON.stringify(seen(w, toast)));
    await w.click(w.byId('dc-x'));
    ok(name + ': closing the dialog restores the toast outside it', !!toast && !w.dialog().contains(toast) && w.dom.attached(toast));
    finishWorld(name, w);
  });
}

async function conflictCases() {
  const c409 = (message) => ({ code: 409, body: { ok: false, message } });
  await conflictCase('superseded (operator)', golden('wall.json'), c409(RELAYED + ': superseded'), { shows: RELAYED + ': superseded' });
  await conflictCase('refused (operator)', golden('wall.json'), c409(RELAYED + ': refused'), { shows: RELAYED + ': refused' });
  await conflictCase('refused (agent)', AGENT(), c409(RELAYED + ': refused'), { shows: LAUNCH_ALICE, hides: RELAYED });
  await conflictCase('busy (agent)', AGENT(), c409(BUSY), { shows: LAUNCH_ALICE, hides: BUSY });
  await conflictCase('busy (operator)', golden('wall.json'), c409(BUSY), { shows: BUSY });
}

async function ledgerTextCase() {
  const name = 'ledger text';
  await guarded(name, async () => {
    const list = XSS_WALL();
    const w = await makeWorld({ list: okList(list) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    ok(name + ': the hostile title shows as text on the wall', seen(w, w.byId('d-bands')).indexOf(XSS) >= 0);
    await openSign(w, name, list, 'mem-6');
    eq(name + ': and as the dialog\'s title', seen(w, w.byId('dc-title')), XSS);
    ok(name + ': no img element was ever created', w.dom.created.indexOf('img') < 0);
    ok(name + ': no img node is in the document', w.dom.walk(w.dom.root, []).every((n) => n.tag !== 'img'));
    finishWorld(name, w);
  });
}

async function holdingCase() {
  const name = 'holding';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    const s = signOf(w, wall, item(wall, 'mem-6'));
    ok(name + ': a holding, blocking, running raiser reads "waiting on this"', !!s && seen(w, signBox(w, s)).indexOf('waiting on this') >= 0, s && seen(w, signBox(w, s)));
    finishWorld(name, w);

    const nh = NOT_HOLDING();
    const w2 = await makeWorld({ list: okList(nh) });
    await enter(w2);
    const s2 = signOf(w2, nh, item(nh, 'mem-6'));
    const t2 = s2 ? seen(w2, signBox(w2, s2)) : '';
    ok(name + ': not holding is never "waiting on this"', !!s2 && t2.indexOf('waiting on this') < 0, JSON.stringify(t2));
    ok(name + ': a running raiser that does not hold reads "online"', t2.indexOf('online') >= 0, JSON.stringify(t2));
    await openSign(w2, name, nh, 'mem-6');
    ok(name + ': nor does its dialog say "waiting on this"', seen(w2, w2.dialog()).indexOf('waiting on this') < 0, JSON.stringify(seen(w2, w2.dialog()).slice(0, 300)));
    finishWorld(name + ' (not holding)', w2);

    const off = golden('offline-supervisor-stopped.json');
    const w3 = await makeWorld({ list: okList(off) });
    await enter(w3);
    const s3 = signOf(w3, off, item(off, 'mem-4'));
    const t3 = s3 ? seen(w3, signBox(w3, s3)) : '';
    ok(name + ': a raiser that is not running reads "offline"', !!s3 && t3.indexOf('offline') >= 0 && t3.indexOf('online') < 0 && t3.indexOf('waiting on this') < 0, JSON.stringify(t3));
    finishWorld(name + ' (not running)', w3);
  });
}

async function launchContextCase() {
  const name = 'launch context';
  await guarded(name, async () => {
    const cases = [['session af-alice', AGENT(), LAUNCH_ALICE], ['no session', AGENT_NO_SESSION(), LAUNCH_NO_SESSION]];
    for (const [label, list, want] of cases) {
      const w = await makeWorld({ list: okList(list) });
      if (!need(name, w)) { finishWorld(name, w); return; }
      await enter(w);
      await openSign(w, name + ' (' + label + ')', list, 'mem-6');
      eq(name + ' (' + label + '): DecisionViewModel.destination', w.D.destination, want);
      const t = seen(w, w.dialog());
      ok(name + ' (' + label + '): the destination line says it', t.indexOf(want) >= 0, JSON.stringify(t.slice(0, 400)));
      ok(name + ' (' + label + '): the dialog prints no "null", "undefined" or "NaN"', !HYGIENE_RE.test(t), JSON.stringify(t.slice(0, 400)));
      finishWorld(name + ' (' + label + ')', w);
    }
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    await enter(w);
    await openSign(w, name + ' (operator)', wall, 'mem-6');
    ok(name + ' (operator): an operator console never shows the launch-context sentence',
      String(w.D.destination).indexOf(LAUNCH_TAIL) < 0 && seen(w, w.dialog()).indexOf(LAUNCH_TAIL) < 0, JSON.stringify(w.D.destination));
    finishWorld(name + ' (operator)', w);
  });
}

async function afWithoutVerbCase() {
  const name = 'af without the verb';
  await guarded(name, async () => {
    const w = await makeWorld({ list: { code: 502, body: { ok: false, message: AF_NO_VERB } } });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    eq(name + ': ledgerState', w.Ds.ledgerState, 'unreadable');
    eq(name + ': #nav-decisions is named', navName(w), 'Decisions, count unknown');
    const fs1 = byRoleName(w, w.view(), 'region', NAME.fail);
    ok(name + ': the failure sign is shown', !!fs1);
    ok(name + ': it carries af\'s own message', !!fs1 && seen(w, fs1).indexOf(AF_NO_VERB) >= 0, fs1 && seen(w, fs1));
    ok(name + ': no list is shown, stale or empty', bandNames(w).length === 0, JSON.stringify(bandNames(w)));
    w.hold = true;
    w.list = okList(golden('wall.json'), NEW_BUILD);
    await w.click(w.byId('d-retry'));
    eq(name + ': Retry shows loading first', w.Ds.ledgerState, 'loading');
    w.hold = false;
    await w.release();
    eq(name + ': then the result', w.Ds.ledgerState, 'ok');
    eq(name + ': Retry is the operator\'s own request, so a new build reloads once', w.reloads, 1);
    finishWorld(name, w);
  });
}

async function offlineUnderBannerCase() {
  const name = 'offline-supervisor-stopped under the banner';
  await guarded(name, async () => {
    const off = golden('offline-supervisor-stopped.json');
    const w = await makeWorld({ list: okList(off) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    ok(name + ': the banner is shown', bannerText(w).indexOf(NOT_RUNNING_TAIL) >= 0, JSON.stringify(bannerText(w)));
    const order = w.dom.walk(w.dom.root, []);
    const banner = order.filter((n) => n.tag !== '#text' && shown(w, n) && n.getAttribute('role') === 'status' && n.attrs.id !== 'd-result' && w.view().contains(n))[0];
    off.open.forEach((d) => {
      const s = signOf(w, off, d);
      ok(name + ': ' + d.id + '\'s sign is shown below the banner', !!s && !!banner && order.indexOf(s) > order.indexOf(banner));
    });
    const meters = w.byId('d-bands') ? w.byId('d-bands').querySelectorAll('.d-meter') : [];
    ok(name + ': the wall has meters', meters.length >= off.open.length, meters.length);
    ok(name + ': every meter is hatched (under .d-frozen)', meters.length > 0 && meters.every((m) => hasClassUp(w, m, 'd-frozen', w.dom.root)));
    ok(name + ': no all-clear', seen(w, w.view()).indexOf(QUIET) < 0);
    await openSign(w, name, off, 'mem-4');
    ok(name + ': the destination line uses the queued wording', String(w.D.destination).indexOf(QUEUED_HEAD) === 0, JSON.stringify(w.D.destination));
    finishWorld(name, w);

    const wall = golden('wall.json');
    const w2 = await makeWorld({ list: okList(wall) });
    await enter(w2);
    const m2 = w2.byId('d-bands') ? w2.byId('d-bands').querySelectorAll('.d-meter') : [];
    ok(name + ': a live wall hatches no meter', m2.length > 0 && m2.every((m) => !hasClassUp(w2, m, 'd-frozen', w2.dom.root)), m2.length);
    finishWorld(name + ' (live wall)', w2);
  });
}

async function decidedCase() {
  const name = 'decided';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await w.click(buttonIn(w, inGroup(w, NAME.segGroup), (n) => n.indexOf('Decided') === 0));
    eq(name + ': segment', w.Ds.segment, 'decided');
    eq(name + ': the decided wall\'s bands, in order', bandNames(w), ['Not confirmed yet 4', 'Confirmed 8']);
    ['mem-30', 'mem-25', 'mem-21', 'mem-18'].forEach((id) => eq(name + ': ' + id + ' is not confirmed yet', bandOf(w, signOf(w, wall, item(wall, id))), 'Not confirmed yet'));
    ['mem-60', 'mem-57', 'mem-53', 'mem-49', 'mem-45', 'mem-40', 'mem-35', 'mem-69'].forEach((id) => eq(name + ': ' + id + ' is confirmed', bandOf(w, signOf(w, wall, item(wall, id))), 'Confirmed'));
    const bands = w.byId('d-bands');
    ['mem-30', 'mem-25', 'mem-21'].forEach((id) => ok(name + ': failed ' + id + ' carries the fail meter', hasClassUp(w, signOf(w, wall, item(wall, id)), 'd-m-fail', bands)));
    ok(name + ': answered mem-18 does not', !hasClassUp(w, signOf(w, wall, item(wall, 'mem-18')), 'd-m-fail', bands));
    ok(name + ': no posted ref is a link', w.dom.walk(w.dom.root, []).every((n) => hrefOf(n) !== item(wall, 'mem-49').delivery.ref));

    await openSign(w, name, wall, 'mem-18');
    let g = w.gets();
    await w.tick5(2);
    eq(name + ': an open answered item with no ref reads every tick', w.gets() - g, 2);
    await w.click(w.byId('dc-x'));
    await openSign(w, name, wall, 'mem-60');
    g = w.gets();
    await w.tick5(5);
    ok(name + ': a withdrawn item with a pending delivery never reads per tick', w.gets() - g <= 1, (w.gets() - g) + ' reads in five ticks');
    await w.click(w.byId('dc-x'));
    await openSign(w, name, wall, 'mem-57');
    ok(name + ': withdrawn mem-57 (no answer) opens read-only', w.D.mode === 'readonly', w.D.mode);
    finishWorld(name, w);
  });
}

async function settledCase() {
  const name = 'settled';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const s = settledOf(wall);
    ok(name + ': the golden holds a settled entry', !!s);
    if (!s) { return; }
    const classed = (w, root, cls) => (root ? walkAll(root).filter((n) => n.tag !== '#text' && w.dom.hasClass(n, cls)) : []);
    const readAs = (w) => classed(w, w.byId('dc-body'), 'd-prov').map((n) => seen(w, n)).filter((t) => t.indexOf('Read as') === 0)[0] || '';
    const dialogHrefs = (w) => walkAll(w.dialog()).filter((n) => n.tag !== '#text').map(hrefOf).filter((h) => !!h);
    const prLine = (w) => walkAll(w.byId('dc-body')).filter((n) => n.tag === 'a' && seen(w, n) === 'On PR #808')[0] || null;
    const settledWorld = async (label, list) => {
      const w = await makeWorld({ list: okList(list) });
      if (!need(label, w)) { finishWorld(label, w); return null; }
      await enter(w);
      await decidedSegment(w);
      return w;
    };

    eq(name + ': a settled entry has no answer', s.answer, null);
    ok(name + ': a settled entry is not in .open', !wall.open.some((d) => d.id === s.id));
    const open = await makeWorld({ list: okList(wall) });
    if (!need(name, open)) { finishWorld(name, open); return; }
    await enter(open);
    ok(name + ': the awaiting queue leaves it out', !open.Ds.decisions.some((d) => d.id === s.id));
    ok(name + ': no sign on the open segment carries its id', walkAll(open.byId('d-bands')).every((n) => n.tag === '#text' || n.getAttribute('data-id') !== s.id));

    await openSign(open, name, wall, 'mem-10');
    ok(name + ': an open REVIEW decision with no link says it is not tied to a thread', seen(open, open.byId('dc-body')).indexOf(NOT_TIED) >= 0);
    eq(name + ': its answer goes to the pull request', destValue(open, 'dc-answer'), 'The supervisor will reply on PR #808.');
    await open.click(open.byId('dc-x'));
    await openSign(open, name, wall, 'mem-6');
    ok(name + ': a MAIL decision never shows the no-link line', seen(open, open.dialog()).indexOf(NOT_TIED) < 0);
    finishWorld(name + ' (open)', open);

    const tiedWall = wallWith((d) => { item(d, 'mem-10').pr.comment = 4242; });
    const tied = await makeWorld({ list: okList(tiedWall) });
    if (!need(name + ' (tied)', tied)) { finishWorld(name + ' (tied)', tied); return; }
    await enter(tied);
    await openSign(tied, name, tiedWall, 'mem-10');
    ok(name + ': a REVIEW decision tied to a thread has no no-link line', seen(tied, tied.dialog()).indexOf(NOT_TIED) < 0);
    eq(name + ': its answer goes to the review thread', destValue(tied, 'dc-answer'), 'The supervisor will reply on PR #808’s review thread.');
    finishWorld(name + ' (tied)', tied);

    const w = await settledWorld(name, wall);
    if (!w) { return; }
    const x = decidedSign(w, wall, s.id);
    eq(name + ': its band', x.band, 'Confirmed');
    eq(name + ': its stamp', x.stamp, 'Settled on the pull request');
    ok(name + ': its spoken summary', x.said.endsWith('Settled on the pull request.'), x.said);
    eq(name + ': the sign shows the reply', x.answer, s.settlement.text);
    eq(name + ': the sign reads it as the matched option', x.to, 'Read as: Per profile');
    const footNode = x.sign ? x.sign.querySelector('.d-mtext') : null;
    const foot = footNode ? seen(w, footNode) : '';
    ok(name + ': the foot says where it was settled', foot.indexOf('settled on the pull request') === 0, foot);
    const signText = [x.stamp, x.said, x.answer, x.to, foot].join(' ');
    BANNED.forEach((re) => ok(name + ': the sign never says ' + re, !re.test(signText), signText));
    ok(name + ': the sign holds no link', !!x.sign && walkAll(x.sign).every((n) => n.tag !== 'a'));
    ok(name + ': the sign is clean text', !!x.sign && !HYGIENE_RE.test(seen(w, signBox(w, x.sign))));
    const confirmed = walkAll(w.byId('d-bands')).filter((n) => n.tag !== '#text' && role(w, n) === 'region' && accName(w, n).indexOf('Confirmed') === 0)[0];
    const why = confirmed ? confirmed.querySelector('.d-band-why') : null;
    eq(name + ': the Confirmed band says why', why ? norm(visText(why)) : null, 'Each answer here landed, the question was settled on its pull request, or the decision was withdrawn.');

    await openSign(w, name, wall, s.id);
    eq(name + ': the dialog is read-only', w.D.mode, 'readonly');
    eq(name + ': the dialog stamp', seenIn(w, 'dc-meta', '.d-stamp'), 'Settled on the pull request');
    eq(name + ': where it went', destValue(w, 'dc-body'), 'Nothing goes out: the answer is on the pull request.');
    eq(name + ': the reply text', seenIn(w, 'dc-body', '.d-answered-t'), s.settlement.text);
    ok(name + ': the reply block', seen(w, w.byId('dc-body')).indexOf('The reply') >= 0);
    const ro = classed(w, w.byId('dc-body'), 'd-ro');
    eq(name + ': the closing line', ro.length ? seen(w, ro[ro.length - 1]) : null, 'If this reply is not your answer, give your answer in the supervisor chat. It replaces this.');
    ok(name + ': no reopen instruction', seen(w, w.dialog()).indexOf('To reopen it') < 0);
    const badge = walkAll(w.byId('dc-badges')).filter((n) => n.tag !== '#text' && w.dom.hasClass(n, 'd-kind'))[0];
    eq(name + ': the REVIEW badge title', badge ? badge.getAttribute('title') : null, 'A question raised in a pull-request review');
    const composed = composedText(w);
    BANNED.forEach((re) => ok(name + ': the dialog never says ' + re, !re.test(composed), composed));
    ok(name + ': the dialog is clean text', !HYGIENE_RE.test(seen(w, w.dialog())));
    eq(name + ': the dialog reads it as the matched option', readAs(w), 'Read as: Per profile');

    const link = prLine(w);
    ok(name + ': the reply links to its pull request', !!link);
    eq(name + ': the reply link is the reply itself', link ? hrefOf(link) : null, 'https://github.com/acme/widgets/pull/808#discussion_r3');
    eq(name + ': the reply link opens a tab', link ? link.getAttribute('target') : null, '_blank');
    eq(name + ': the reply link has no opener', link ? link.getAttribute('rel') : null, 'noopener');

    eq(name + ': the lifecycle has no Answered step', stepIndex(stepsOf(w), 'Answered'), -1);
    const st = stepKeyed(w, 'settled');
    eq(name + ': the settled step', st ? [st.label, st.state] : null, ['Settled on the pull request', 'done']);
    ok(name + ': nothing is moving or landed', stepKeyed(w, 'moving') === null && stepKeyed(w, 'landed') === null);
    ok(name + ': no later step is done', !laterStepDone(w));

    const g = w.gets();
    await w.tick5(5);
    ok(name + ': a settled dialog is not read per tick', w.gets() - g <= 1, (w.gets() - g) + ' reads in five ticks');
    await w.click(w.byId('dc-x'));

    await openSign(w, name, wall, 'mem-18');
    ok(name + ': an answered decision says how to reopen it', seen(w, w.dialog()).indexOf('To reopen it, run af decision reopen mem-18 --reason "<why>" in your own shell.') >= 0);
    await w.click(w.byId('dc-x'));
    for (const id of ['mem-60', 'mem-57']) {
      await openSign(w, name, wall, id);
      const text = seen(w, w.dialog());
      ok(name + ': withdrawn ' + id + ' is kept as a record', text.indexOf('This decision is closed and kept as a record.') >= 0, text);
      ok(name + ': withdrawn ' + id + ' cannot be reopened', text.indexOf('To reopen it') < 0, text);
      await w.click(w.byId('dc-x'));
    }
    finishWorld(name, w);

    const global = wallWith((d) => { const t = settledOf(d); t.options = [{ key: 'b', label: 'Global' }]; t.settlement.matched = 'b'; });
    const wg = await settledWorld(name + ' (read as Global)', global);
    if (wg) {
      eq(name + ': the sign reads the other option', decidedSign(wg, global, s.id).to, 'Read as: Global');
      await openSign(wg, name, global, s.id);
      eq(name + ': the dialog reads the other option', readAs(wg), 'Read as: Global');
      finishWorld(name + ' (read as Global)', wg);
    }

    const unmatched = wallWith((d) => { settledOf(d).settlement.matched = ''; });
    const wu = await settledWorld(name + ' (no match)', unmatched);
    if (wu) {
      ok(name + ': an unmatched sign shows no Read as', decidedSign(wu, unmatched, s.id).to === '');
      await openSign(wu, name, unmatched, s.id);
      ok(name + ': an unmatched dialog shows no Read as', seen(wu, wu.dialog()).indexOf('Read as') < 0);
      finishWorld(name + ' (no match)', wu);
    }

    for (const ref of ['javascript:alert(1)', 'https://github.com/evil/x/pull/808#discussion_r1']) {
      const unsafe = wallWith((d) => { settledOf(d).settlement.ref = ref; });
      const wx = await settledWorld(name + ' (unsafe ref)', unsafe);
      if (!wx) { continue; }
      await openSign(wx, name, unsafe, s.id);
      ok(name + ': an unsafe ref still names the pull request', seen(wx, wx.byId('dc-body')).indexOf('On PR #808') >= 0, ref);
      ok(name + ': an unsafe ref is never a link', prLine(wx) === null, ref);
      ok(name + ': no dialog link follows an unsafe ref', dialogHrefs(wx).every((h) => h.indexOf('javascript:') !== 0 && h.indexOf('evil/') < 0), JSON.stringify(dialogHrefs(wx)));
      finishWorld(name + ' (unsafe ref)', wx);
    }

    const noRepo = NO_REPO();
    const wn = await settledWorld(name + ' (no repo)', noRepo);
    if (wn) {
      await openSign(wn, name, noRepo, s.id);
      eq(name + ': with no repo the dialog has no GitHub links', dialogHrefs(wn).filter((h) => h.indexOf('github.com') >= 0), []);
      ok(name + ': with no repo the dialog still names the pull request', seen(wn, wn.dialog()).indexOf('On PR #808') >= 0);
      finishWorld(name + ' (no repo)', wn);
    }
  });
}

async function timersCase() {
  const name = 'timers';
  await guarded(name, async () => {
    const w = await makeWorld({ list: okList(golden('wall.json'), NEW_BUILD) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    ok(name + ': boot reads the list once for the nav count', w.gets() === 1, w.gets());
    eq(name + ': a boot read carrying a new build does not reload', w.reloads, 0);
    const g = w.gets();
    await w.tick5(6);
    eq(name + ': six ticks on another view read once', w.gets() - g, 1);
    eq(name + ': that background read carrying a new build does not reload', w.reloads, 0);
    await enter(w);
    eq(name + ': entering the view is the operator\'s request, so it reloads once', w.reloads, 1);
    finishWorld(name, w);

    const w2 = await makeWorld({ list: okList(golden('wall.json')) });
    await enter(w2);
    const bands = w2.byId('d-bands');
    const meter = bands ? bands.querySelector('.d-meter') : null;
    ok(name + ': the first wall paints with the sweep class over its meters', !!meter && hasClassUp(w2, meter, 'd-sweeping', w2.dom.root));
    const bars = bands ? bands.querySelectorAll('.d-meter > i') : [];
    ok(name + ': the wall has staggered meters to sweep', bars.length > 1, bars.length);
    const sweeping = () => w2.dom.walk(w2.dom.root, []).some((n) => w2.dom.hasClass(n, 'd-sweeping'));
    await w2.fire(bars[0], 'animationend', { animationName: 'd-sweep' });
    ok(name + ': the first meter finishing keeps the sweep running for the later meters', sweeping());
    await w2.fire(bars[bars.length - 1], 'animationend', { animationName: 'powerOn' });
    ok(name + ': another animation ending on the wall keeps it too', sweeping());
    await w2.fire(bars[bars.length - 1], 'animationend', { animationName: 'd-sweep' });
    ok(name + ': the last meter finishing removes it', !sweeping());
    finishWorld(name + ' (first paint)', w2);
  });
}

async function routesCase() {
  const name = 'routes';
  await guarded(name, async () => {
    const storage = new Map([['af-build-route', 'decisions/mem-6']]);
    const w = await makeWorld({ list: okList(golden('wall.json')), storage });
    if (!need(name, w)) { finishWorld(name, w); return; }
    ok(name + ': a build reload restores decisions/mem-6 with its dialog open', !!w.dialog() && w.dialog().open === true);
    ok(name + ': on mem-6', !!w.D.decision && w.D.decision.id === 'mem-6');
    eq(name + ': the Decisions tab is lit', w.byId('nav-decisions') && w.byId('nav-decisions').getAttribute('aria-current'), 'page');
    ok(name + ': the restored route key is consumed', !storage.has('af-build-route'));
    finishWorld(name, w);

    const w2 = await makeWorld({ list: okList(golden('wall.json')), storage: new Map([['af-build-route', 'decisions/mem-999']]) });
    ok(name + ': an id the ledger lacks opens no dialog', !!w2.dialog() && w2.dialog().open === false);
    eq(name + ': it lands on the wall', w2.App && w2.App.currentRoute, 'decisions');
    ok(name + ': and says so', seen(w2, w2.byId('toast')).indexOf('There is no decision mem-999.') >= 0, JSON.stringify(seen(w2, w2.byId('toast'))));
    await w2.go('floor');
    ok(name + ': the skip link hides again off the view', !shown(w2, w2.byId('skip-to-decisions')));
    finishWorld(name + ' (unknown id)', w2);
  });
}

async function heldInputCase() {
  const name = 'held input';
  await guarded(name, async () => {
    const bad = { code: 400, body: { ok: false, message: 'invalid body' }, build: NEW_BUILD };
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall), answer: bad });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, wall, 'mem-6');
    await choose(w, name, 'Per profile', 'a');
    await w.type(w.byId('dc-note'), 'keep this');
    const sent = await send(w, name);
    eq(name + ': Send posts once', sent.length, 1);
    eq(name + ': a typed note holds the build reload back', w.reloads, 0);
    eq(name + ': the typed note survives the failure', w.byId('dc-note') && w.byId('dc-note').value, 'keep this');
    ok(name + ': the failure is shown in #dc-err', seen(w, w.byId('dc-err')).indexOf('invalid body') >= 0, JSON.stringify(seen(w, w.byId('dc-err'))));
    finishWorld(name, w);

    const w2 = await makeWorld({ list: okList(wall), answer: bad });
    await enter(w2);
    await openSign(w2, name + ' (control)', wall, 'mem-6');
    await choose(w2, name + ' (control)', 'Per profile', 'a');
    await send(w2, name + ' (control)');
    eq(name + ' (control): with nothing typed the same response reloads once', w2.reloads, 1);
    finishWorld(name + ' (control)', w2);
  });
}

async function linksCase() {
  const name = 'links';
  await guarded(name, async () => {
    const hrefs = (w) => w.dom.walk(w.view(), []).map(hrefOf).filter(Boolean);
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    ['https://github.com/acme/widgets/tree/feat/docs', 'https://github.com/acme/widgets/pull/808'].forEach((h) =>
      ok(name + ': the wall links ' + h, hrefs(w).indexOf(h) >= 0, JSON.stringify(hrefs(w).filter((x) => x.indexOf('github') >= 0))));
    hasRoleName(w, name, w.byId('d-bands'), 'region', 'No issue PR #808 Branch feat/docs');
    hasRoleName(w, name, w.byId('d-bands'), 'link', 'PR #808');
    hasRoleName(w, name, w.byId('d-bands'), 'link', 'Branch feat/docs');
    finishWorld(name, w);

    const odd = ODD_BRANCH();
    const w2 = await makeWorld({ list: okList(odd) });
    await enter(w2);
    const want = 'https://github.com/acme/widgets/tree/af/x%20y%231';
    ok(name + ': a branch URL encodes each segment and keeps the "/"', hrefs(w2).indexOf(want) >= 0, JSON.stringify(hrefs(w2).filter((x) => x.indexOf('/tree/') >= 0)));
    finishWorld(name + ' (odd branch)', w2);

    const w3 = await makeWorld({ list: okList(NO_REPO()) });
    await enter(w3);
    eq(name + ': with no repo there are no GitHub links', hrefs(w3).filter((h) => h.indexOf('github.com') >= 0), []);
    ok(name + ': the chips still say where the work lives', seen(w3, w3.byId('d-bands')).indexOf('PR #808') >= 0);
    finishWorld(name + ' (no repo)', w3);
  });
}

// F8-12: a deep link the read has not resolved yet belongs to its route; once the operator leaves
// that route, the late read must neither open the dialog over another view nor pull them back.
async function staleDeepLinkCase() {
  const name = 'stale deep link';
  await guarded(name, async () => {
    const w = await makeWorld({ list: okList(golden('wall.json')), hold: true });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await w.go('decisions/mem-6');
    eq(name + ': the deep link waits on the read', w.D.pendingId, 'mem-6');
    await w.go('floor');
    eq(name + ': the operator is on the Floor', w.App.currentRoute, 'floor');
    w.hold = false;
    await w.release();
    eq(name + ': the read lands', w.Ds.ledgerState, 'ok');
    ok(name + ': no dialog opens over the Floor', w.dialog().open !== true);
    eq(name + ': the route stays floor', w.App.currentRoute, 'floor');
    eq(name + ': the stale id is dropped', w.D.pendingId, '');
    finishWorld(name, w);

    const w2 = await makeWorld({ list: { code: 502, body: { ok: false, message: AF_NO_VERB } } });
    await w2.go('decisions/mem-999');
    eq(name + ' (unknown id): the ledger is unreadable', w2.Ds.ledgerState, 'unreadable');
    await w2.go('floor');
    w2.list = okList(golden('wall.json'));
    await w2.tick5(6);
    eq(name + ' (unknown id): the background read lands', w2.Ds.ledgerState, 'ok');
    eq(name + ' (unknown id): the operator stays on the Floor', w2.App.currentRoute, 'floor');
    ok(name + ' (unknown id): no dialog opens', w2.dialog().open !== true);
    ok(name + ' (unknown id): no toast about the id', seen(w2, w2.byId('toast')).indexOf('mem-999') < 0, seen(w2, w2.byId('toast')));
    finishWorld(name + ' (unknown id)', w2);
  });
}

// F8-124: "Where it goes" follows every read while the dialog is open, without rebuilding the
// form the operator is typing into.
async function destinationFollowsReadCase() {
  const name = 'destination follows the read';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const stopped = () => wallWith((d) => { d.supervisor.running = false; });
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, wall, 'mem-6');
    const dest = () => { const a = w.byId('dc-answer'); return a ? a.querySelector('.d-dest') : null; };
    ok(name + ': the answer area says where it goes', !!dest() && seen(w, dest()).indexOf('Will be mailed to') >= 0, dest() && seen(w, dest()));
    ok(name + ': not queued while the supervisor runs', !!dest() && !w.dom.hasClass(dest(), 'd-queued'));
    const note = w.byId('dc-note');
    await w.type(note, 'half-typed');
    w.list = okList(stopped());
    await w.tick5(6);
    eq(name + ': the read applied', w.Ds.ledgerState, 'offline');
    ok(name + ': the line now uses the queued wording', !!dest() && seen(w, dest()).indexOf(QUEUED_HEAD.trim()) >= 0, dest() && seen(w, dest()));
    ok(name + ': and is marked queued', !!dest() && w.dom.hasClass(dest(), 'd-queued'));
    ok(name + ': DecisionViewModel.destination agrees', String(w.D.destination).indexOf(QUEUED_HEAD) === 0, w.D.destination);
    ok(name + ': the note box is the same node', w.byId('dc-note') === note);
    eq(name + ': the typed note survives', w.byId('dc-note') && w.byId('dc-note').value, 'half-typed');

    w.list = okList(wall);
    await w.tick5(6);
    ok(name + ': a running supervisor brings the online wording back', !!dest() && seen(w, dest()).indexOf('Will be mailed to') >= 0 && !w.dom.hasClass(dest(), 'd-queued'), dest() && seen(w, dest()));
    finishWorld(name, w);

    const w2 = await makeWorld({ list: okList(wall) });
    await enter(w2);
    await openSign(w2, name + ' (rephrase)', wall, 'mem-6');
    await w2.click(w2.byId('dc-reph-open'));
    eq(name + ' (rephrase): mode', w2.D.mode, 'rephrase');
    const rdest = () => { const a = w2.byId('dc-reph'); return a ? a.querySelector('.d-dest') : null; };
    ok(name + ' (rephrase): the request goes to the running supervisor', !!rdest() && seen(w2, rdest()).indexOf('To the supervisor.') >= 0, rdest() && seen(w2, rdest()));
    await w2.type(w2.byId('dc-confuse'), 'which profile?');
    w2.list = okList(stopped());
    await w2.tick5(6);
    ok(name + ' (rephrase): the request now waits in the mailbox', !!rdest() && seen(w2, rdest()).indexOf('mailbox') >= 0, rdest() && seen(w2, rdest()));
    const adest = w2.byId('dc-answer') ? w2.byId('dc-answer').querySelector('.d-dest') : null;
    ok(name + ' (rephrase): the hidden answer line is queued too', !!adest && w2.dom.hasClass(adest, 'd-queued'));
    eq(name + ' (rephrase): the typed question survives', w2.byId('dc-confuse') && w2.byId('dc-confuse').value, 'which profile?');
    finishWorld(name + ' (rephrase)', w2);

    const w4 = await makeWorld({ list: okList(wall) });
    await enter(w4);
    await openSign(w4, name + ' (sent)', wall, 'mem-6');
    await choose(w4, name + ' (sent)', 'Per profile', 'a');
    w4.answer = okList({ state: 'ok', reason: '', id: 'mem-6' });
    w4.list = okList(wallWith((d) => { const m = item(d, 'mem-6'); m.status = 'answered'; }));
    await send(w4, name + ' (sent)');
    eq(name + ' (sent): mode', w4.D.mode, 'sent');
    const sdest = () => { const b = w4.byId('dc-body'); return b ? b.querySelector('.d-dest') : null; };
    ok(name + ' (sent): not queued while the supervisor runs', !!sdest() && !w4.dom.hasClass(sdest(), 'd-queued'), sdest() && seen(w4, sdest()));
    w4.list = okList(wallWith((d) => { item(d, 'mem-6').status = 'answered'; d.supervisor.running = false; }));
    await w4.tick5(1);
    ok(name + ' (sent): the line now uses the queued wording', !!sdest() && seen(w4, sdest()).indexOf(QUEUED_HEAD.trim()) >= 0, sdest() && seen(w4, sdest()));
    ok(name + ' (sent): and is marked queued', !!sdest() && w4.dom.hasClass(sdest(), 'd-queued'));
    const sline = () => { const m = w4.byId('dc-meta'); return m ? m.querySelector('.d-sentline') : null; };
    ok(name + ' (sent): the sent line agrees', !!sline() && seen(w4, sline()).indexOf('Queued') === 0 && w4.dom.hasClass(sline(), 'd-queued'), sline() && seen(w4, sline()));
    finishWorld(name + ' (sent)', w4);
  });
}

// Liveness: one ledger read at a time. A slow af must not pile reads up, and the read that is out
// must still apply; an operator's request outranks the one already out.
async function oneReadInFlightCase() {
  const name = 'one read in flight';
  await guarded(name, async () => {
    const w = await makeWorld({ list: okList(ANSWERED('answered', 'pending', '')) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    w.Ds.setSegment('decided');
    await flush();
    w.Ds.open('mem-6');
    await flush();
    ok(name + ': the dialog waits on a delivery proof', w.dialog().open === true && !!w.D.decision && w.D.decision.status === 'answered');
    w.hold = true;
    w.list = okList(ANSWERED('delivered', 'delivered', 'msg-42'));
    const g = w.gets();
    await w.tick5(4);
    eq(name + ': four ticks with a read out issue one GET', w.gets() - g, 1);
    const first = w.held.shift();
    if (first) { first(); }
    await flush();
    eq(name + ': the read that was out applies when it lands', w.D.decision && w.D.decision.delivery && w.D.decision.delivery.ref, 'msg-42');

    // A slower af than the tick: each read lands after the next tick fired.
    w.list = okList(ANSWERED('answered', 'pending', ''));
    await w.tick5(6);
    w.hold = false;
    await w.release();
    w.hold = true;
    const noted = (k) => { const d = ANSWERED('answered', 'pending', ''); item(d, 'mem-6').delivery.note = 'read ' + k; return okList(d); };
    let answered = 0;
    for (let k = 0; k < 4; k++) {
      await w.tick5(1);
      await w.tick5(1);
      const r = w.held.shift();
      if (r) { r(noted(k)); answered++; }
      await flush();
    }
    const note = () => w.Ds.list && item(w.Ds.list, 'mem-6') && item(w.Ds.list, 'mem-6').delivery.note;
    eq(name + ': with af slower than the tick, the newest answered read applies', note(), 'read ' + (answered - 1));
    eq(name + ': and never more than one is out', w.held.length, 0);
    w.hold = false;
    await w.release();
    finishWorld(name, w);

    const titled = (t) => okList(wallWith((d) => { item(d, 'mem-6').title = t; }));
    const w2 = await makeWorld({ list: okList(golden('wall.json')) });
    await enter(w2);
    w2.hold = true;
    await w2.tick5(6);
    eq(name + ' (foreground): a background read is out', w2.held.length, 1);
    const g2 = w2.gets();
    let settled = false;
    const p = w2.Ds.load(false);
    if (p && typeof p.then === 'function') { p.then(() => { settled = true; }); }
    await flush();
    eq(name + ' (foreground): the operator\'s read waits for the one out', w2.gets() - g2, 0);
    const out = w2.held.shift();
    if (out) { out(titled('STALE READ')); }
    await flush();
    ok(name + ' (foreground): the superseded read does not apply', item(w2.Ds.list, 'mem-6').title !== 'STALE READ');
    eq(name + ' (foreground): a fresh read is issued once it settles', w2.gets() - g2, 1);
    eq(name + ' (foreground): load() has not settled yet', settled, false);
    const fresh = w2.held.shift();
    if (fresh) { fresh(titled('FRESH READ')); }
    await flush();
    eq(name + ' (foreground): the fresh read applies', item(w2.Ds.list, 'mem-6').title, 'FRESH READ');
    eq(name + ' (foreground): load() settles after it', settled, true);
    w2.hold = false;
    finishWorld(name + ' (foreground)', w2);
  });
}

// WCAG 2.4.3: a read rebuilds the wall and the tally, so the focused control is replaced, not lost.
async function focusSurvivesReadCase() {
  const name = 'focus survives a read';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    const sign = signOf(w, wall, item(wall, 'mem-6'));
    ok(name + ': the mem-6 sign is on the wall', !!sign);
    sign.focus();
    await w.tick5(6);
    ok(name + ': the read rebuilt the wall', !w.dom.attached(sign));
    const now = w.dom.doc.activeElement;
    ok(name + ': focus is on the rebuilt mem-6 sign', !!now && now !== sign && w.dom.attached(now) && now.getAttribute('data-id') === 'mem-6',
      now && [now.tag, now.getAttribute && now.getAttribute('data-id')]);
    ok(name + ': restoring focus does not scroll the page', !!now && !!now.focusOptions && now.focusOptions.preventScroll === true, now && now.focusOptions);

    const tally = () => w.byId('d-tally').querySelectorAll('[data-tally]').filter((n) => n.getAttribute('data-tally') === 'halted')[0];
    const tb = tally();
    ok(name + ': the halted tally button is shown', !!tb);
    tb.focus();
    await w.tick5(6);
    const now2 = w.dom.doc.activeElement;
    ok(name + ': focus is on the rebuilt halted tally button', !!now2 && now2 !== tb && w.dom.attached(now2) && now2.getAttribute('data-tally') === 'halted');

    const gone = signOf(w, wall, item(wall, 'mem-6'));
    gone.focus();
    w.list = okList(wallWith((d) => { d.open = d.open.filter((x) => x.id !== 'mem-6'); }));
    await w.tick5(6);
    ok(name + ': with the decision gone, focus is left alone', w.dom.doc.activeElement === gone);
    finishWorld(name, w);
  });
}

// Guard: rule 5's note replaces rule 5's words only. The other rules, review decisions and the
// Failed and Withdrawn records keep theirs, although mem-30 and mem-60 also carry an empty target.
async function ruleFiveLeavesOtherRulesCase() {
  const name = 'rule 5 leaves the other rules alone';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    const lines = [
      ['mem-6', 'rule 2, the raiser’s run is current', 'Will be mailed to alice, which is online and waiting on this answer.'],
      ['mem-8', 'rule 3, a doc on a branch with no live run', 'The supervisor will write it into docs/design.md › Open questions on feat/docs.'],
      ['mem-13', 'rule 1, a gate its raiser is parked on', 'Written into .designs/822/prototype-v2/feedback-form.md on feat/ui by the supervisor'],
      ['mem-10', 'rule 4, a review decision not tied to a thread', 'The supervisor will reply on PR #808.'],
    ];
    for (const [id, rule, want] of lines) {
      await openSign(w, name + ' (' + id + ')', wall, id);
      eq(name + ': ' + id + ' (' + rule + ') keeps its "Where it goes" line', destValue(w, 'dc-answer'), want);
      await w.click(w.byId('dc-x'));
    }
    finishWorld(name, w);

    const twoB = wallWith((d) => { item(d, 'mem-8').destination = { method: 'mail', target: 'bob', file: 'docs/design.md', section: 'Open questions' }; });
    const w2 = await makeWorld({ list: okList(twoB) });
    await enter(w2);
    await openSign(w2, name + ' (rule 2b)', twoB, 'mem-8');
    eq(name + ': rule 2b, mail to the run live on the branch, keeps its line', destValue(w2, 'dc-answer'), 'Will be mailed to bob, which is online.');
    finishWorld(name + ' (rule 2b)', w2);

    const review = wallWith((d) => { const m = item(d, 'mem-10'); m.pr = null; m.destination = { method: 'review', target: '', file: '', section: '' }; });
    const w3 = await makeWorld({ list: okList(review) });
    await enter(w3);
    await openSign(w3, name + ' (review, no pull request)', review, 'mem-10');
    eq(name + ': a review decision with no pull request keeps its line', destValue(w3, 'dc-answer'), 'The supervisor delivers it.');
    finishWorld(name + ' (review, no pull request)', w3);

    const w4 = await makeWorld({ list: okList(wall) });
    await enter(w4);
    await decidedSegment(w4);
    const failed = decidedSign(w4, wall, 'mem-30');
    ok(name + ': failed mem-30 still says why it failed', failed.said.endsWith('Failed: the run that asked has ended before reading the answer.'), JSON.stringify(failed.said));
    eq(name + ': failed mem-30 still names where its answer went', failed.to, 'mailed to bob');
    const withdrawn = decidedSign(w4, wall, 'mem-60');
    eq(name + ': withdrawn mem-60 keeps its stamp', withdrawn.stamp, 'Withdrawn');
    ok(name + ': withdrawn mem-60 still says it was withdrawn', withdrawn.said.endsWith(' Withdrawn.'), JSON.stringify(withdrawn.said));
    const pending = decidedSign(w4, wall, 'mem-18');
    eq(name + ': pending mem-18 (rule 2) keeps its stamp', pending.stamp, 'Pending no mail id seen yet');
    ok(name + ': pending mem-18 still says what it waits for', pending.said.endsWith('Pending: no mail id seen yet.'), JSON.stringify(pending.said));
    eq(name + ': pending mem-18 still names its recipient', pending.to, 'mailed to alice');
    const readonly = [
      ['mem-30', 'Answer mailed to bob. Failed: the run that asked has ended before reading the answer.', 'moving', 'the run that asked has ended before reading the answer'],
      ['mem-60', 'Nothing goes out: the decision was withdrawn.', 'landed', 'withdrawn'],
      ['mem-18', 'Answer mailed to alice. Pending: no mail id seen yet.', 'moving', 'not yet confirmed'],
    ];
    for (const [id, went, key, meta] of readonly) {
      await openSign(w4, name + ' (' + id + ')', wall, id);
      eq(name + ': ' + id + ' read-only keeps its "Where it goes" line', destValue(w4, 'dc-body'), went);
      eq(name + ': ' + id + '’s ' + key + ' step keeps its words', (stepKeyed(w4, key) || {}).meta, meta);
      await w4.click(w4.byId('dc-x'));
    }
    finishWorld(name + ' (decided)', w4);
  });
}

// Once the raiser's run has ended and nothing can receive the answer, no line names a
// recipient; each carries the spec's rule-5 note instead (DD:261).
async function ruleFiveMailCase() {
  const name = 'rule 5 mail';
  await guarded(name, async () => {
    const open = RULE5_MAIL(null);
    const w = await makeWorld({ list: okList(open) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, open, 'mem-6');
    const line = destValue(w, 'dc-answer');
    ok(name + ': "Where it goes" promises no mail', !/mailed to/.test(String(line)), JSON.stringify(line));
    ok(name + ': "Where it goes" carries the rule-5 note', RULE5_RE.test(String(line)), JSON.stringify(line));
    eq(name + ': DecisionViewModel.destination is that line', w.D.destination, line);

    await choose(w, name, 'Per profile', 'a');
    w.answer = okList({ state: 'ok', reason: '', id: 'mem-6' });
    w.list = okList(RULE5_MAIL({ choice: 'a', text: '' }));
    await send(w, name);
    eq(name + ' (sent): mode', w.D.mode, 'sent');
    eq(name + ' (sent): the read carrying the answer applied', w.D.decision && w.D.decision.status, 'answered');
    const sent = destValue(w, 'dc-body');
    ok(name + ' (sent): "Where it goes" promises no mail', !/mailed to/.test(String(sent)), JSON.stringify(sent));
    ok(name + ' (sent): "Where it goes" carries the rule-5 note', RULE5_RE.test(String(sent)), JSON.stringify(sent));
    const sline = seenIn(w, 'dc-meta', '.d-sentline');
    ok(name + ' (sent): the sent line promises no mail', !/mailed to/.test(String(sline)), JSON.stringify(sline));
    ok(name + ' (sent): the sent line carries the rule-5 note', RULE5_RE.test(String(sline)), JSON.stringify(sline));
    const moving = stepKeyed(w, 'moving');
    ok(name + ' (sent): the delivery step carries the rule-5 note', !!moving && RULE5_RE.test(String(moving.meta)), JSON.stringify(moving));
    ok(name + ' (sent): no step after Answered is done', !laterStepDone(w), JSON.stringify(stepsOf(w)));
    finishWorld(name, w);

    const decided = RULE5_MAIL({ choice: 'a', text: '' });
    const w2 = await makeWorld({ list: okList(decided) });
    await enter(w2);
    await decidedSegment(w2);
    const s = decidedSign(w2, decided, 'mem-6');
    eq(name + ' (decided): mem-6 is not confirmed yet', s.band, 'Not confirmed yet');
    eq(name + ' (decided): the stamp keeps "Pending" and its tail is the rule-5 note', s.stamp, 'Pending ' + RULE5_NOTE);
    ok(name + ' (decided): the sign says the rule-5 note', s.said.endsWith('Pending: ' + RULE5_NOTE + '.'), JSON.stringify(s.said));
    ok(name + ' (decided): the sign names no recipient', !/mailed to/.test(s.to), JSON.stringify(s.to));
    await openSign(w2, name + ' (read-only)', decided, 'mem-6');
    eq(name + ' (read-only): mode', w2.D.mode, 'readonly');
    eq(name + ' (read-only): "Where it goes" is the pending rule-5 note alone', destValue(w2, 'dc-body'), 'Pending: ' + RULE5_NOTE + '.');
    eq(name + ' (read-only): the stamp keeps "Pending" and its tail is the rule-5 note', seenIn(w2, 'dc-meta', '.d-stamp'), 'Pending ' + RULE5_NOTE);
    const ro = stepKeyed(w2, 'moving');
    ok(name + ' (read-only): the delivery step carries the rule-5 note', !!ro && RULE5_RE.test(String(ro.meta)), JSON.stringify(ro));
    finishWorld(name + ' (decided)', w2);
  });
}

// Doc and gate: an empty target with a file is rule 5 too (or "not known yet", which Send
// refuses all the same), so the file is not where Send leads.
async function ruleFiveDocGateCase() {
  const name = 'rule 5 doc found by scan';
  await guarded(name, async () => {
    const open = RULE5_DOC_SCAN(null);
    const w = await makeWorld({ list: okList(open) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, open, 'mem-8');
    const line = destValue(w, 'dc-answer');
    ok(name + ': "Where it goes" promises no write into the document', !/into docs\/design\.md/.test(String(line)), JSON.stringify(line));
    ok(name + ': "Where it goes" says nothing is waiting for the answer', SCAN_RE.test(String(line)), JSON.stringify(line));
    ok(name + ': "Where it goes" claims no run that asked', !RAN_RE.test(String(line)), JSON.stringify(line));
    finishWorld(name, w);

    const decided = RULE5_DOC_SCAN({ choice: 'b', text: '' });
    const w2 = await makeWorld({ list: okList(decided) });
    await enter(w2);
    await decidedSegment(w2);
    const s = decidedSign(w2, decided, 'mem-8');
    eq(name + ' (decided): mem-8 is not confirmed yet', s.band, 'Not confirmed yet');
    ok(name + ' (decided): the sign names no document to write into', !/into docs\/design\.md/.test(s.to), JSON.stringify(s.to));
    ok(name + ' (decided): the stamp keeps "Pending" and its tail says nothing is waiting', /^Pending [Nn]othing is waiting for this answer$/.test(s.stamp), JSON.stringify(s.stamp));
    await openSign(w2, name + ' (read-only)', decided, 'mem-8');
    const went = destValue(w2, 'dc-body');
    ok(name + ' (read-only): "Where it goes" is the pending note alone', /^Pending: [Nn]othing is waiting for this answer\.$/.test(String(went)), JSON.stringify(went));
    const ro = stepKeyed(w2, 'moving');
    ok(name + ' (read-only): the writing step says nothing is waiting', !!ro && SCAN_RE.test(String(ro.meta)) && !RAN_RE.test(String(ro.meta)), JSON.stringify(ro));
    finishWorld(name + ' (decided)', w2);
  });

  const gname = 'rule 5 gate';
  await guarded(gname, async () => {
    const open = RULE5_GATE(null);
    const w = await makeWorld({ list: okList(open) });
    if (!need(gname, w)) { finishWorld(gname, w); return; }
    await enter(w);
    await openSign(w, gname, open, 'mem-13');
    const line = destValue(w, 'dc-answer');
    ok(gname + ': "Where it goes" promises no write into the form', !/[Ww]ritten into|write it into/.test(String(line)), JSON.stringify(line));
    ok(gname + ': "Where it goes" carries the rule-5 note', RULE5_RE.test(String(line)), JSON.stringify(line));
    finishWorld(gname, w);

    const decided = RULE5_GATE({ choice: 'approve', text: '' });
    const w2 = await makeWorld({ list: okList(decided) });
    await enter(w2);
    await decidedSegment(w2);
    const s = decidedSign(w2, decided, 'mem-13');
    ok(gname + ' (decided): the sign names no form to write into', s.to.indexOf('feedback-form.md') < 0, JSON.stringify(s.to));
    eq(gname + ' (decided): the stamp keeps "Pending" and its tail is the rule-5 note', s.stamp, 'Pending ' + RULE5_NOTE);
    finishWorld(gname + ' (decided)', w2);
  });
}

// Guard: the recorded answers whose words stay as they are under "label (note)".
async function answerLabelKeptCase() {
  const kept = [['a note alone', { choice: '', text: 'do X' }, 'do X'], ['a key no option lists', { choice: 'z', text: '' }, 'z']];
  for (const [label, answer, want] of kept) {
    const name = 'answer label kept (' + label + ')';
    await guarded(name, async () => {
      const list = ANSWERED_WITH(answer);
      const w = await makeWorld({ list: okList(list) });
      if (!need(name, w)) { finishWorld(name, w); return; }
      await enter(w);
      await decidedSegment(w);
      eq(name + ': the Decided sign', decidedSign(w, list, 'mem-6').answer, want);
      await openSign(w, name, list, 'mem-6');
      eq(name + ': the read-only dialog', seenIn(w, 'dc-body', '.d-answered-t'), want);
      finishWorld(name, w);
    });
  }
  const name = 'answer label kept (sent, from the local choice)';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, wall, 'mem-6');
    await choose(w, name, 'Per profile', 'a');
    await w.type(w.byId('dc-note'), 'cache per profile');
    w.answer = okList({ state: 'ok', reason: '', id: 'mem-6' });
    w.list = okList(ANSWERED('answered', 'pending', ''));
    await send(w, name);
    eq(name + ': mode', w.D.mode, 'sent');
    eq(name + ': the sent dialog shows the label and the note', seenIn(w, 'dc-body', '.d-answered-t'), 'Per profile (cache per profile)');
    finishWorld(name, w);
  });
}

// A recorded answer reads "label (note)" on the Decided sign, in the read-only dialog and in
// the sent dialog, never the option's key.
async function answerLabelCase() {
  const cases = [
    ['choice only', ANSWERED_WITH({ choice: 'a', text: '' }), 'Per profile'],
    ['choice and note', ANSWERED('answered', 'pending', ''), 'Per profile (cache per profile)'],
  ];
  for (const [label, list, want] of cases) {
    const name = 'answer label (' + label + ')';
    await guarded(name, async () => {
      const w = await makeWorld({ list: okList(list) });
      if (!need(name, w)) { finishWorld(name, w); return; }
      await enter(w);
      await decidedSegment(w);
      eq(name + ': the Decided sign shows the option label', decidedSign(w, list, 'mem-6').answer, want);
      await openSign(w, name, list, 'mem-6');
      eq(name + ': the read-only dialog shows the option label', seenIn(w, 'dc-body', '.d-answered-t'), want);
      finishWorld(name, w);
    });
  }
  const name = 'answer label (sent, the record carries the answer)';
  await guarded(name, async () => {
    const wall = golden('wall.json');
    const w = await makeWorld({ list: okList(wall) });
    if (!need(name, w)) { finishWorld(name, w); return; }
    await enter(w);
    await openSign(w, name, wall, 'mem-6');
    await choose(w, name, 'Per profile', 'a');
    // The sent body is drawn once, at Send, from the decision the dialog holds, and an open
    // decision's record carries no answer; planting one is the only way to reach that branch.
    w.D.decision.answer = { choice: 'a', text: '', via: 'web', at: '2026-12-01T12:00:30Z' };
    w.answer = okList({ state: 'ok', reason: '', id: 'mem-6' });
    w.list = okList(ANSWERED_WITH({ choice: 'a', text: '' }));
    await send(w, name);
    eq(name + ': mode', w.D.mode, 'sent');
    eq(name + ': the sent dialog shows the option label', seenIn(w, 'dc-body', '.d-answered-t'), 'Per profile');
    finishWorld(name, w);
  });
}

(async function main() {
  await surfaceCase();
  await statesCases();
  await bandsCase();
  await namesCase();
  await lifecycleCase();
  await filtersCase();
  await conflictCases();
  await ledgerTextCase();
  await holdingCase();
  await launchContextCase();
  await offlineSentencesCases();
  await afWithoutVerbCase();
  await offlineUnderBannerCase();
  await decidedCase();
  await settledCase();
  await timersCase();
  await routesCase();
  await heldInputCase();
  await linksCase();
  await staleDeepLinkCase();
  await destinationFollowsReadCase();
  await oneReadInFlightCase();
  await focusSurvivesReadCase();
  await ruleFiveLeavesOtherRulesCase();
  await answerLabelKeptCase();
  await ruleFiveMailCase();
  await ruleFiveDocGateCase();
  await answerLabelCase();

  console.log((fail === 0 ? 'PASS' : 'FAIL') + ': decisions page behaviour — ' + pass + ' passed, ' + fail + ' failed');
  process.exit(fail === 0 ? 0 : 1);
})();
