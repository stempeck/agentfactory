/* ============================================================================
   app.js — Direction A · "Neon Bazaar" Floor view (Phase 1, vanilla JS).
   Implements the four Phase-1 view-models:
     AppViewModel · PowerBarViewModel · ConfirmViewModel · FloorViewModel
   No framework. Reads /api/agents (honest read-model) and drives the
   allowlisted control verbs (af up / af down / af down --reset) through the
   loopback server. Destructive verbs ALWAYS route through the confirm dialog
   and send confirm:true; the server enforces the same gate independently.
   ========================================================================== */
(function () {
  'use strict';

  // ---- tiny DOM helpers ----
  var $ = function (sel) { return document.querySelector(sel); };
  var byId = function (id) { return document.getElementById(id); };

  // Session token: required on every /api/ request only when AF_BIND is not loopback, where a
  // write's 401 prompts for it once (it is printed in the afweb startup log). On loopback no route
  // answers 401, so the prompt never opens.
  var TOKEN_KEY = 'af-token';
  function authToken() {
    try { return window.sessionStorage.getItem(TOKEN_KEY) || ''; } catch (e) { return ''; }
  }
  function setAuthToken(tok) {
    try { window.sessionStorage.setItem(TOKEN_KEY, tok); } catch (e) { /* ignore */ }
  }
  // First-write prompt: when a write is refused (401), ask the operator to paste the startup token
  // once, store it, and let the caller retry. Returns the trimmed token, or '' if dismissed.
  function promptForToken() {
    var tok = window.prompt('Paste the session token printed in the afweb startup log to authorize this write:');
    tok = (tok || '').trim();
    if (tok) setAuthToken(tok);
    return tok;
  }

  // The server writes its build into the shell's meta as it serves it. A page cannot read its own
  // document's headers, and learning the build from the first API response would be wrong if the
  // console was replaced before that response.
  var PAGE_BUILD = (function () {
    var m = document.querySelector('meta[name="af-build"]');
    return (m && m.getAttribute('content')) || '';
  })();
  // The build this tab last reloaded for, not a flag: a flag would block the next upgrade, and
  // comparing against it is what makes a reload loop impossible.
  var BUILD_RELOAD_KEY = 'af-build-reloaded-for';
  var BUILD_ROUTE_KEY = 'af-build-route';

  // ---- API layer ----
  // sendWrite issues one state-changing request carrying the current token; writeReq wraps it with a
  // single first-write retry: a 401 prompts the operator for the token and retries once. Reads never
  // require the token, so GET is unchanged.
  //
  // `extra` carries per-request headers. It exists because the settings CAS precondition travels as a
  // REQUEST HEADER (X-AF-If-Content-Hash, server.go:574) and the settings body is contractually the
  // bare document — there is no envelope field to hide a precondition in, the way the formulas editor
  // hides one in `base_sha256`.
  function sendWrite(method, path, body, extra) {
    var h = { 'Content-Type': 'application/json' };
    var t = authToken(); if (t) h['X-AF-Token'] = t;
    h['X-AF-Build'] = PAGE_BUILD;
    if (extra) {
      for (var k in extra) { if (Object.prototype.hasOwnProperty.call(extra, k)) h[k] = extra[k]; }
    }
    return fetch(path, {
      method: method, headers: h, credentials: 'same-origin',
      body: body ? JSON.stringify(body) : '{}'
    }).then(function (res) { observeBuild(res, false); return parse(res); });
  }
  function writeReq(method, path, body, extra) {
    return sendWrite(method, path, body, extra).then(function (env) {
      if (env && env._status === 401 && promptForToken()) {
        return sendWrite(method, path, body, extra); // retry once with the freshly-pasted token
      }
      return env;
    });
  }
  var API = {
    // opts.background marks a request no operator started (a timer's); its response never reloads.
    get: function (path, opts) {
      var h = {};
      var t = authToken(); if (t) h['X-AF-Token'] = t;
      h['X-AF-Build'] = PAGE_BUILD;
      var background = !!(opts && opts.background === true);
      return fetch(path, { headers: h, credentials: 'same-origin' })
        .then(function (res) { observeBuild(res, background); return parse(res); });
    },
    post: function (path, body) { return writeReq('POST', path, body); },
    // put sends the COMPLETE edited document as the request body (settings: fed to `af config <file>
    // set` on stdin; formulas: the {text, base_sha256} CAS save).
    put: function (path, body, extra) { return writeReq('PUT', path, body, extra); }
  };
  function parse(res) {
    return res.json().catch(function () { return { ok: false, message: 'bad response' }; })
      .then(function (env) { env._status = res.status; return env; });
  }

  // ---- build change: reload once, only on the operator's own request ----
  // A timer's response never reloads: reloading under an operator who is reading the page would be
  // an action they never asked for. A 401 belongs to the token prompt, and a
  // reload would not fix it because the token outlives the reload in sessionStorage.
  function observeBuild(res, background) {
    if (!(res && res.headers && res.headers.get)) return;
    var serverBuild = res.headers.get('X-AF-Build') || '';
    if (background) return;
    if (res.status === 401) return;
    reloadForBuild(serverBuild);
  }
  function reloadForBuild(serverBuild) {
    if (!serverBuild || serverBuild === PAGE_BUILD) return;
    try {
      if (serverBuild === window.sessionStorage.getItem(BUILD_RELOAD_KEY)) return;
      if (pageHoldsUnsavedInput()) return;
      window.sessionStorage.setItem(BUILD_RELOAD_KEY, serverBuild);
      window.sessionStorage.setItem(BUILD_ROUTE_KEY, AppViewModel.currentRoute);
    } catch (e) { return; }   // without sessionStorage nothing would stop the next response reloading again
    window.location.reload();
  }
  // pageHoldsUnsavedInput answers whether a reload would destroy anything the operator typed. When it
  // cannot tell, it answers yes: a held-back reload happens on a later request, lost input is gone.
  function pageHoldsUnsavedInput() {
    try {
      // Settings never loaded has no baselines to diff against, and nothing in it to lose.
      if (SettingsViewModel.data && SETTINGS_WRITABLE.some(function (f) { return settingsDiff(f).length > 0; })) return true;
      var held = ['agent-mail-subject', 'agent-mail-body', 'proto-notes', 'dc-note', 'dc-confuse', 'dc-guide'].some(function (id) {
        var box = byId(id);
        return !!(box && String(box.value || '').trim());
      });
      if (held) return true;
      if (document.querySelector('input[name="proto-verdict"]:checked')) return true;
      // A var field the form filled with its default holds no operator input: the reloaded form fills
      // in the same default. Anything else in it, an emptied default included, was the operator's.
      var schema = SlingViewModel.schema;
      if (schema) {
        var primary = schema.primary || '';
        var task = byId('sling-field-' + (primary || '__task__'));
        if (task && String(task.value || '').trim()) return true;
        var fields = schema.fields || [];
        for (var i = 0; i < fields.length; i++) {
          if (fields[i].name === primary) continue;
          var ctl = byId('sling-field-' + fields[i].name);
          var filled = fields[i].default ? String(fields[i].default) : '';
          if (ctl && String(ctl.value == null ? '' : ctl.value) !== filled) return true;
        }
      }
      var frame = byId('formulaFrame');
      if (!frame || !frame.getAttribute('src')) return false;
      // The frame survives route changes, so leaving the formulas view does not make its edits safe.
      // The wizard registers no beforeunload guard, so its fields are read directly.
      var doc = frame.contentWindow.document;
      var lineName = doc.getElementById('lineName');
      var lineDesc = doc.getElementById('lineDesc');
      if ((lineName && lineName.value.trim()) || (lineDesc && lineDesc.value.trim())) return true;
      // editor.html must stay byte-identical, so its own beforeunload guard is asked, with an event
      // built in the frame's realm: the shape RL-151 (5) was proven with.
      var probe = new frame.contentWindow.Event('beforeunload', { cancelable: true });
      frame.contentWindow.dispatchEvent(probe);
      return probe.defaultPrevented;
    } catch (e) {
      return true;
    }
  }

  // ---- status → look (honest mapping; never invents "working") ----
  var STATUS = {
    working: { cls: 's-working', label: 'Working' },
    gated:   { cls: 's-gate',    label: 'Gate', gate: true },
    blocked: { cls: 's-wait',    label: 'Waiting on dependencies' },
    idle:    { cls: 's-idle',    label: 'Idle', neutral: true },
    stopped: { cls: 's-idle',    label: 'Stopped', neutral: true },
    error:   { cls: 's-error',   label: 'Needs attention' }
  };
  // ---- occupancy + recovery → look (K10-web, #596) ----
  // These ride BESIDE the status badge and never feed STATUS, data-status or FILTERS: the honesty
  // enum keeps its three Phase-0 inputs, so a breaker-halted agent still reports "working" and it
  // is this badge that stops the card reading as fine.
  //
  // Both helpers decide on the STRING field and never on context_pct. An `af` predating Phase 4A
  // omits the keys entirely, Go decodes the absent int as 0, and 0 reads as "0% used = healthy" —
  // indistinguishable from a genuinely fresh agent. The emitted domains of context_state and
  // recovery both exclude "", so empty means exactly "this af has no datum to give".
  //
  // Each falls through to a terminal return rather than a lookup-map miss: a literal we do not
  // recognise still renders. Silently dropping an unknown state is how a malformed channel would
  // come to read as healthy, which is the defect class this phase closes.

  // recoveryLook returns the badge look for a breaker verdict, or null when there is nothing to
  // say. 'none' is the NORMAL healthy value every agent carries — not an absence.
  function recoveryLook(v) {
    if (!v || v === 'none') return null;
    if (v === 'halted') return { cls: 'badge halt', label: 'Recovery halted' };
    if (v === 'recovering') return { cls: 'badge warn', label: 'Recovering' };
    return { cls: 'badge halt', label: 'Recovery ' + v };
  }

  // contextLook returns the badge look for an occupancy channel. 'fresh' is the only healthy
  // state, and a fresh reading still renders its percentage: an exhausted-but-not-yet-halted
  // agent is visible ONLY through the number, and the web module cannot see af's threshold
  // config, so it reports the datum rather than inventing a verdict about it.
  function contextLook(state, pct) {
    if (!state) return null;
    var shown = (typeof pct === 'number' && pct >= 0) ? (pct + '%') : null;
    if (state === 'fresh') {
      return shown ? { cls: 'badge neutral', label: 'Context ' + shown } : null;
    }
    var label;
    if (state === 'stale') label = 'Context stale';
    else if (state === 'dark') label = 'Context dark';
    else if (state === 'none') label = 'No context datum';
    else if (state === 'malformed') label = 'Context malformed';
    else label = 'Context ' + state;
    return { cls: 'badge warn', label: shown ? (label + ' · ' + shown) : label };
  }

  // badgeEl builds one badge through el(), never innerHTML (module-wide lint).
  function badgeEl(look) {
    var b = el('span', look.cls);
    b.appendChild(el('span', 'pip'));
    b.appendChild(document.createTextNode(look.label));
    return b;
  }

  // appendHealthBadges puts the recovery badge first — it is the more urgent of the two.
  //
  // A STOPPED agent is the one case where 'none' says nothing: af reports state 'none' for every
  // agent outside its running-only occupancy sweep, so "no context datum" on a stopped card is
  // tautological rather than a finding. Every other state still renders there — stale/dark/
  // malformed all imply a datum once existed — and the recovery badge ALWAYS renders, because a
  // latched breaker outlives the session it halted and is exactly what an operator must see.
  function appendHealthBadges(host, a) {
    var r = recoveryLook(a && a.recovery);
    if (r) host.appendChild(badgeEl(r));
    if (a && a.running === false && a.context_state === 'none') return;
    var c = contextLook(a && a.context_state, a && a.context_pct);
    if (c) host.appendChild(badgeEl(c));
  }

  // filter id → the statuses it matches
  var FILTERS = {
    all: null,
    working: ['working'],
    gate: ['gated'],
    waiting: ['blocked'],
    attention: ['error']
  };

  // ---- toast ----
  var _tt;
  function toast(msg) {
    var t = byId('toast'); if (!t) return;
    t.textContent = msg; t.hidden = false;
    clearTimeout(_tt); _tt = setTimeout(function () { t.hidden = true; }, 2600);
  }

  // =========================================================================
  // ConfirmViewModel — the destructive-action gate. NEVER acts directly.
  // =========================================================================
  var ConfirmViewModel = {
    open: false,
    consequence: '',
    target: '',
    _action: null,
    /** show the modal, naming exactly what is lost; stash the async action. */
    request: function (target, scope, action) {
      this.target = target; this.open = true; this._action = action;
      var who = target || 'this agent';
      byId('resetTitle').textContent = scope === 'factory'
        ? 'Reset the entire factory?' : 'Reset ' + who + '?';
      this.consequence = scope === 'factory'
        ? 'This stops every agent and removes all work-in-progress branches and worktrees across the factory.'
        : "This removes " + who + "'s work-in-progress branch and worktree.";
      byId('resetWhat').textContent = this.consequence;
      byId('resetLose').textContent = 'Unmerged work will be lost — this cannot be undone.';
      var dlg = byId('resetDlg');
      if (dlg && typeof dlg.showModal === 'function') dlg.showModal();
    },
    /** invoked when the dialog closes with the confirm value. */
    confirm: function () {
      this.open = false;
      var act = this._action; this._action = null;
      return act ? Promise.resolve(act()) : Promise.resolve();
    },
    cancel: function () { this.open = false; this._action = null; }
  };

  // wire the native <dialog> close → confirm/cancel
  (function wireDialog() {
    var dlg = byId('resetDlg'); if (!dlg) return;
    dlg.addEventListener('close', function () {
      if (dlg.returnValue === 'confirm') ConfirmViewModel.confirm();
      else ConfirmViewModel.cancel();
    });
  })();

  // =========================================================================
  // PowerBarViewModel — factory-wide up / down / down+reset.
  // =========================================================================
  var PowerBarViewModel = {
    factoryRunning: false,
    transitioning: false,
    startFactory: function () {
      this.transitioning = true;
      return API.post('/api/factory/up').then(report('Factory starting — signs will light on the next refresh'))
        .then(done(this));
    },
    shutDown: function () {
      this.transitioning = true;
      return API.post('/api/factory/down', { reset: false, confirm: false })
        .then(report('Shutting the factory down…')).then(done(this));
    },
    shutDownReset: function () {
      // Destructive: route through the confirm dialog; the action sends confirm:true.
      ConfirmViewModel.request('the entire factory', 'factory', function () {
        return API.post('/api/factory/down', { reset: true, confirm: true })
          .then(report('Factory reset — work-in-progress discarded'));
      });
    }
  };

  // =========================================================================
  // FloorViewModel — the live agent skyline.
  // =========================================================================
  var FloorViewModel = {
    agents: [],
    lastUpdated: '',          // ISO assembled_at
    statusFilter: 'all',
    query: '',
    loading: false,
    readFailed: false,
    starting: Object.create(null),
    startQueue: [],
    startBusy: false,

    refresh: function (background) {
      this.loading = true;
      var self = this;
      return API.get('/api/agents', { background: background }).then(function (env) {
        self.loading = false;
        if (!env.ok) { self.readFailed = true; showError(env.message || 'read failed'); renderDarkGroup(self.query); return; }
        self.readFailed = false;
        byId('errbox').hidden = true;
        self.agents = env.data || [];
        if (self.agents.length && self.agents[0].assembled_at) {
          self.lastUpdated = self.agents[0].assembled_at;
          AppViewModel.lastUpdated = self.lastUpdated;
        }
        render();
        tickStale();
      }).catch(function (e) { self.loading = false; self.readFailed = true; showError(String(e)); renderDarkGroup(self.query); });
    },
    search: function (q) { this.query = (q || '').toLowerCase(); render(); },
    filterByStatus: function (f) { this.statusFilter = f || 'all'; syncFilterButtons(); render(); },
    viewAgent: function (name) { AppViewModel.navigate('agent/' + name); },
    downAgent: function (name) {
      return API.post('/api/agents/' + encodeURIComponent(name) + '/down', { reset: false, confirm: false })
        .then(report(name + ' is stopping')).then(function () { FloorViewModel.refresh(); });
    },
    resetAgent: function (name) {
      ConfirmViewModel.request(name, 'agent', function () {
        return API.post('/api/agents/' + encodeURIComponent(name) + '/down', { reset: true, confirm: true })
          .then(report(name + ' was reset — work-in-progress discarded'))
          .then(function () { FloorViewModel.refresh(); });
      });
    },
    // Starts are sent one at a time: two that both need a new worktree contend on its creation lock,
    // which fails at once when held, while typed at a shell the same two run one after the other.
    upAgent: function (name) {
      var self = this;
      if (self.starting[name]) return Promise.resolve();
      self.starting[name] = 'queued';
      var reported = new Promise(function (resolve) { self.startQueue.push({ name: name, resolve: resolve }); });
      renderDarkGroup(self.query);
      self.sendNextStart();
      return reported;
    },
    // Every stage turns a rejection into a value and the last one always runs, so a failed request,
    // refresh or report never leaves the queued cards disabled until a reload.
    sendNextStart: function () {
      var self = this;
      if (self.startBusy || !self.startQueue.length) return;
      var job = self.startQueue.shift();
      self.startBusy = true;
      self.starting[job.name] = 'starting';
      renderDarkGroup(self.query);
      toast('Starting ' + job.name + '…');
      API.post('/api/agents/' + encodeURIComponent(job.name) + '/up')
        .then(function (env) { return { env: env }; }, function (e) { return { error: e }; })
        .then(function (reply) { return self.refresh().then(function () { return reply; }, function () { return reply; }); })
        .then(function (reply) { showStartReport(job.name, reply); })
        .catch(function () {})
        .then(function () {
          delete self.starting[job.name];
          self.startBusy = false;
          renderDarkGroup(self.query);
          job.resolve();
          self.sendNextStart();
        });
    },
    dismissStartReport: function () { var r = byId('start-report'); if (r) r.hidden = true; }
  };

  // =========================================================================
  // SlingViewModel — pick an idle agent, build its form, sling a task.
  // Issues the identical `af sling --agent <name> --reset --var k=v …` argv
  // the operator would run by hand; the server hides identity-bearing vars
  // and rejects unknown keys. Sling is fire-and-forget: success copy
  // says "starting", never "working".
  // =========================================================================
  var SlingViewModel = {
    agents: [],     // idle agents (read-model Running == false)
    selected: '',   // selected agent name
    schema: null,   // current form schema {name, fields:[…]}
    query: '',

    activate: function () {
      showSling();
      return this.refresh();
    },
    refresh: function () {
      var self = this;
      return API.get('/api/agents').then(function (env) {
        if (!env.ok) { toast(env.message || 'read failed'); return; }
        self.agents = (env.data || []).filter(function (a) { return !a.running; });
        renderIdleList();
      }).catch(function (e) { toast(String(e)); });
    },
    search: function (q) { this.query = (q || '').toLowerCase(); renderIdleList(); },
    pick: function (name) {
      this.selected = name;
      this.schema = null;
      byId('sling-form-agent').textContent = name;
      byId('sling-success').hidden = true;
      clearSlingError();
      syncIdleSelection();
      var host = byId('sling-form-host');
      host.innerHTML = '';
      host.appendChild(el('p', 'keyhint', 'Loading ' + name + "'s task form…"));
      var self = this;
      return API.get('/api/agents/' + encodeURIComponent(name) + '/form').then(function (env) {
        if (self.selected !== name) return; // a newer pick won
        if (!env.ok) {
          host.innerHTML = '';
          var v = el('p', 'validation', env.message || 'could not load the task form');
          v.hidden = false; host.appendChild(v);
          return;
        }
        self.schema = env.data || { fields: [] };
        renderForm(self.schema);
      }).catch(function (e) { toast(String(e)); });
    },
    sling: function () {
      if (!this.selected || !this.schema) return;
      var primary = this.schema.primary || '';
      // The task box is ALWAYS rendered; it is keyed on the primary field when present, else on a
      // synthetic sentinel. Read its value BEFORE collectFormValues so the task never travels as a --var.
      var taskKey = primary || '__task__';
      var taskCtl = byId('sling-field-' + taskKey);
      var task = taskCtl ? String(taskCtl.value).trim() : '';
      if (!task) { showTaskError(taskKey); return; }

      var vars = collectFormValues(this.schema);
      if (primary) delete vars[primary]; // the task is the positional; it must not double-bind as a --var.

      // Validate EVERY required field (not just the task) before dispatch. required_unless
      // fields are a hint only — the CLI is the arbiter — so they are intentionally not blocked here.
      var fields = (this.schema.fields || []);
      for (var i = 0; i < fields.length; i++) {
        var f = fields[i];
        if (f.required && f.name !== primary) {
          var v = vars[f.name];
          if (!v || v.trim() === '') { showTaskError(f.name); return; }
        }
      }

      var name = this.selected;
      var self = this;
      var dispatch = function () { return self._postSling(name, task, vars); };

      // --reset blast-radius guard: always-`--reset` would discard a live formula step. If the
      // chosen idle agent still holds a live (non-terminal) step, require a browser confirm first.
      // This is a UI affordance, NOT an af-core runtime prompt (ADR-014 unaffected).
      var sel = this._agentByName(name);
      if (sel && sel.step_id && !isTerminalStep(sel.step_state)) {
        ConfirmViewModel.request(name, 'agent', dispatch);
        return;
      }
      return dispatch();
    },
    _agentByName: function (name) {
      for (var i = 0; i < this.agents.length; i++) { if (this.agents[i].name === name) return this.agents[i]; }
      return null;
    },
    _postSling: function (name, task, vars) {
      var btn = byId('sling-btn');
      if (btn) { btn.disabled = true; btn.textContent = 'Slinging…'; }
      clearSlingError();
      return API.post('/api/agents/' + encodeURIComponent(name) + '/sling', { task: task, vars: vars }).then(function (env) {
        if (btn) btn.textContent = 'Sling agent';
        if (env && env.ok) {
          byId('sling-success-agent').textContent = name;
          byId('sling-success').hidden = false;
          byId('sling-success').scrollIntoView({ block: 'nearest' });
          FloorViewModel.refresh(); // so the agent is lit when the operator returns to the Floor
        } else {
          if (btn) btn.disabled = false;
          showSlingError((env && env.message) || 'sling failed');
        }
        return env;
      }).catch(function (e) {
        if (btn) { btn.textContent = 'Sling agent'; btn.disabled = false; }
        showSlingError(String(e));
      });
    }
  };

  // ---- view toggles (exactly one #view-* section visible at a time) ----
  var VIEW_IDS = ['view-floor', 'view-sling', 'view-dispatch', 'view-settings', 'view-prototypes', 'view-agent',
    'view-formulas', 'view-telemetry', 'view-decisions'];
  function showView(id) {
    VIEW_IDS.forEach(function (v) { var s = byId(v); if (s) s.hidden = (v !== id); });
    var skip = byId('skip-to-decisions'); if (skip) skip.hidden = (id !== 'view-decisions');
  }
  function showFloor() { showView('view-floor'); }
  function showSling() { showView('view-sling'); }
  function showDispatch() { showView('view-dispatch'); }
  function showSettings() { showView('view-settings'); }
  function showPrototypes() { showView('view-prototypes'); }
  function showFormulas() { showView('view-formulas'); }
  function showTelemetry() { showView('view-telemetry'); }
  function showDecisions() { showView('view-decisions'); dcMeasureTopbar(); }

  // ---- sling view: idle-agent list ----
  function renderIdleList() {
    var list = byId('sling-agentlist'); if (!list) return;
    var q = SlingViewModel.query;
    var shown = SlingViewModel.agents.filter(function (a) {
      return !q || a.name.toLowerCase().indexOf(q) > -1;
    });
    list.innerHTML = '';
    shown.forEach(function (a) {
      var b = el('button', null);
      b.type = 'button';
      b.setAttribute('role', 'option');
      b.setAttribute('data-name', a.name);
      b.setAttribute('aria-pressed', a.name === SlingViewModel.selected ? 'true' : 'false');
      b.appendChild(el('span', 'an', a.name));
      b.appendChild(el('span', 'idle', 'idle'));
      b.addEventListener('click', function () { SlingViewModel.pick(a.name); });
      list.appendChild(b);
    });
    byId('sling-idle-count').textContent = String(SlingViewModel.agents.length);
    byId('sling-empty').hidden = SlingViewModel.agents.length !== 0;
  }
  function syncIdleSelection() {
    document.querySelectorAll('#sling-agentlist button').forEach(function (b) {
      b.setAttribute('aria-pressed', b.getAttribute('data-name') === SlingViewModel.selected ? 'true' : 'false');
    });
  }

  // ---- sling view: generated form ----
  function renderForm(schema) {
    var host = byId('sling-form-host'); if (!host) return;
    host.innerHTML = '';
    var fields = (schema && schema.fields) || [];
    // Server-authoritative: which field the positional task effectively binds to. Blank == the
    // synthetic-task-box signal (e.g. design-v7, whose issue is hook-sourced) — never re-derived client-side.
    var primary = (schema && schema.primary) || '';
    var primaryField = null;
    for (var i = 0; i < fields.length; i++) { if (fields[i].name === primary) { primaryField = fields[i]; break; } }

    var form = el('form', null); form.id = 'sling-form';
    form.addEventListener('submit', function (e) { e.preventDefault(); SlingViewModel.sling(); });

    // ALWAYS render the prominent task box: the real primary field when present, else a synthetic one.
    form.appendChild(taskBox(primaryField));

    // any other required fields, surfaced.
    fields.forEach(function (f) { if (f.required && f.name !== primary) form.appendChild(fieldRow(f, true)); });

    // optional fields collapsed under Advanced.
    var optional = fields.filter(function (f) { return !f.required; });
    if (optional.length) {
      var det = el('details', 'advanced');
      var sum = document.createElement('summary'); sum.textContent = 'Advanced · optional variables';
      det.appendChild(sum);
      var body = el('div', 'body');
      optional.forEach(function (f) { body.appendChild(fieldRow(f, false)); });
      det.appendChild(body);
      form.appendChild(det);
    }

    var row = el('div', 'formrow'); row.style.marginTop = '18px';
    var btn = el('button', 'btn primary block', 'Sling agent');
    btn.type = 'submit'; btn.id = 'sling-btn';
    btn.disabled = true; // the task box always exists; gated until it has a task (onTaskInput keeps it in sync).
    row.appendChild(btn);
    row.appendChild(el('p', 'keyhint', 'The button stays off until the task box has a task.'));
    form.appendChild(row);

    host.appendChild(form);
  }
  // The prominent task box. `f` is the primary field (its value → positional task), or null for a
  // synthetic box (schema.primary == "") whose value still flows to the positional → assignment bead.
  function taskBox(f) {
    var key = (f && f.name) || '__task__';
    var synthetic = !f;
    var wrap = el('div', 'formrow taskbox');
    var lbl = el('label', 'lbl');
    lbl.setAttribute('for', 'sling-field-' + key);
    // Drive the label from the primary field so distinct agents visibly differ, rather than
    // the same hardcoded placeholder/label for every agent.
    lbl.appendChild(document.createTextNode(synthetic ? 'Task / issue reference' : (f.description || f.name)));
    lbl.appendChild(document.createTextNode(' '));
    lbl.appendChild(el('span', 'req', 'required'));
    wrap.appendChild(lbl);
    var ta = el('textarea', 'field w');
    ta.id = 'sling-field-' + key;
    ta.setAttribute('data-key', key);
    ta.setAttribute('aria-describedby', 'sling-field-err-' + key);
    // Name the bound field in the placeholder so the box is distinct per agent, same reasoning
    // as the label above.
    ta.placeholder = synthetic
      ? 'Paste a GitHub issue/PR URL, a path to a problem description, or describe the task…'
      : 'Paste a GitHub issue/PR URL, a path, or a description — this becomes “' + (f.name || f.description) + '”.';
    ta.addEventListener('input', onTaskInput);
    wrap.appendChild(ta);
    // design-v7 discoverability: explain where a no-visible-vars agent gets its issue.
    if (synthetic) {
      wrap.appendChild(el('p', 'keyhint', 'This agent takes its issue from the task you paste here.'));
    }
    var err = el('p', 'validation', 'Give the agent a task before slinging.');
    err.id = 'sling-field-err-' + key; err.hidden = true;
    wrap.appendChild(err);
    return wrap;
  }
  function fieldRow(f, required) {
    var row = el('div', 'formrow');
    var lbl = el('label', 'lbl');
    lbl.setAttribute('for', 'sling-field-' + f.name);
    lbl.appendChild(document.createTextNode(f.name));
    lbl.appendChild(document.createTextNode(' '));
    var ru = f.required_unless || []; // conditional-required group carried through from the schema
    if (required) {
      lbl.appendChild(el('span', 'req', 'required'));
    } else if (ru.length) {
      // af enforces this at sling time; surface it so the operator knows it's conditionally required.
      lbl.appendChild(el('span', 'req', 'required unless ' + ru.join(', ') + ' set'));
    } else {
      lbl.appendChild(el('span', 'opt', f.default ? ('optional · default ' + f.default) : 'optional'));
    }
    row.appendChild(lbl);
    var ctl = controlFor(f);
    row.appendChild(ctl);
    // Required (non-primary) fields get the same per-field error machinery as the task box —
    // generalized, not a parallel system: same sling-field-err-<name> id + clear-on-input.
    if (required) {
      ctl.addEventListener('input', onFieldInput);
      var err = el('p', 'validation', (f.description || f.name) + ' is required.');
      err.id = 'sling-field-err-' + f.name; err.hidden = true;
      row.appendChild(err);
    }
    return row;
  }
  function controlFor(f) {
    var t = (f.type || '').toLowerCase();
    var input = el('input', 'field w');
    input.type = (t === 'int' || t === 'integer' || t === 'number') ? 'number' : 'text';
    input.id = 'sling-field-' + f.name;
    input.setAttribute('data-key', f.name);
    if (f.default) input.value = f.default;
    return input;
  }
  function onTaskInput(e) {
    var ta = e.target;
    var nonEmpty = ta.value.trim().length > 0;
    var btn = byId('sling-btn');
    if (btn) btn.disabled = !nonEmpty;
    if (nonEmpty) {
      var err = byId('sling-field-err-' + ta.getAttribute('data-key'));
      if (err) err.hidden = true;
    }
  }
  // required non-primary field: clear its own inline error on input (the submit button stays gated
  // on the task box alone, via onTaskInput). Reuses the sling-field-err-<name> convention.
  function onFieldInput(e) {
    var ctl = e.target;
    if (ctl.value.trim().length > 0) {
      var err = byId('sling-field-err-' + ctl.getAttribute('data-key'));
      if (err) err.hidden = true;
    }
  }
  function showTaskError(key) {
    var err = byId('sling-field-err-' + key); if (err) err.hidden = false;
    var ta = byId('sling-field-' + key); if (ta) ta.focus();
  }
  // Persistent inline failure surface: a sling failure renders env.message here, not as an
  // ephemeral toast. Reuses the .validation danger class (the sling-error region in index.html).
  function showSlingError(msg) {
    var box = byId('sling-error'); if (!box) return;
    box.textContent = msg || 'sling failed';
    box.hidden = false;
    box.scrollIntoView({ block: 'nearest' });
  }
  function clearSlingError() {
    var box = byId('sling-error'); if (box) { box.hidden = true; box.textContent = ''; }
  }
  // A live (non-terminal) formula step means re-slinging (always `--reset`) would discard work.
  // step_state strings come from the /api/agents read-model (af-core agents.go): ready/blocked are
  // live; all_complete/no_formula/error/empty (and the empty string) are terminal.
  function isTerminalStep(state) {
    return state === '' || state === 'all_complete' || state === 'no_formula' || state === 'error' || state === 'empty';
  }
  function collectFormValues(schema) {
    var vars = {};
    (schema.fields || []).forEach(function (f) {
      var ctl = byId('sling-field-' + f.name);
      if (!ctl) return;
      var val = ctl.value == null ? '' : String(ctl.value);
      if (val.trim() === '') return; // omit empties so af uses the declared default
      vars[f.name] = val;
    });
    return vars;
  }

  // =========================================================================
  // DispatchViewModel — read-only dispatch history (poll/refresh) + a "new
  // dispatch" indicator. Backed by GET /api/dispatch (af dispatch status --json).
  // af-core computes dispatcher + per-agent liveness, so the table reflects them
  // directly. "new" is a diff against the entries seen on the previous poll.
  // =========================================================================
  var DispatchViewModel = {
    entries: [],
    dispatcherRunning: false,
    seen: null,        // Set-like map of seen entry keys; null until the first load
    lastUpdated: '',

    activate: function () { showDispatch(); return this.refresh(); },
    refresh: function (background) {
      var self = this;
      return API.get('/api/dispatch', { background: background }).then(function (env) {
        if (!env || !env.ok) { toast((env && env.message) || 'dispatch read failed'); return; }
        var data = env.data || {};
        self.dispatcherRunning = !!data.dispatcher_running;
        self.entries = data.entries || [];
        if (data.assembled_at) { self.lastUpdated = data.assembled_at; AppViewModel.lastUpdated = data.assembled_at; }
        renderDispatch();
        tickStale();
      }).catch(function (e) { toast(String(e)); });
    }
  };

  function renderDispatch() {
    var vm = DispatchViewModel;

    // status line + stat cards
    var statusEl = byId('dispatch-status'); var statusTxt = byId('dispatch-status-text');
    if (statusEl && statusTxt) {
      if (vm.dispatcherRunning) { statusEl.classList.remove('off'); statusTxt.textContent = 'Dispatcher ONLINE'; }
      else { statusEl.classList.add('off'); statusTxt.textContent = 'Dispatcher OFFLINE'; }
    }
    var stats = byId('dispatch-stats');
    if (stats) {
      stats.innerHTML = '';
      var running = vm.entries.filter(function (e) { return e.agent_running; }).length;
      stats.appendChild(statCard('dispatches', String(vm.entries.length)));
      stats.appendChild(statCard('agents running', String(running)));
    }

    // feed: one <li> per entry, with the "new" highlight computed by diffing against the last poll.
    var feed = byId('dispatch-feed'); if (!feed) return;
    feed.innerHTML = '';
    var firstLoad = vm.seen === null;
    if (firstLoad) vm.seen = {};
    vm.entries.forEach(function (e) {
      var key = (e.issue || '') + '|' + (e.dispatched_at || '');
      var isNew = !firstLoad && !vm.seen[key];
      feed.appendChild(dispatchRow(e, isNew));
      vm.seen[key] = true;
    });
    var empty = byId('dispatch-empty');
    if (empty) empty.hidden = vm.entries.length !== 0;
    feed.hidden = vm.entries.length === 0;
  }

  function statCard(k, v) {
    var d = el('div', 'stat');
    d.appendChild(el('div', 'k', k));
    d.appendChild(el('div', 'v', v));
    return d;
  }
  function dispatchRow(e, isNew) {
    var li = el('li', isNew ? 'new' : null);
    li.appendChild(el('span', 'when', relTime(e.dispatched_at)));
    li.appendChild(el('span', 'tag', e.source || 'issue'));
    var route = el('span', 'route');
    route.appendChild(el('span', 'ar', '→'));
    route.appendChild(document.createTextNode(' ' + (e.agent || '—') + ' '));
    route.appendChild(el('span', 'ar', '←'));
    route.appendChild(document.createTextNode(' ' + (e.issue || '')));
    if (e.agent_running) {
      var run = el('span', 'tag'); run.style.background = 'var(--neon-violet)'; run.textContent = 'running';
      route.appendChild(document.createTextNode(' '));
      route.appendChild(run);
    }
    li.appendChild(route);
    if (isNew) li.appendChild(el('span', 'pill-new', 'new'));
    return li;
  }
  function relTime(iso) {
    if (!iso) return '';
    var t = new Date(iso).getTime();
    if (isNaN(t)) return '';
    var s = Math.max(0, Math.round((Date.now() - t) / 1000));
    if (s < 60) return s + 's ago';
    if (s < 3600) return Math.round(s / 60) + 'm ago';
    if (s < 86400) return Math.round(s / 3600) + 'h ago';
    return Math.round(s / 86400) + 'd ago';
  }

  // =========================================================================
  // PrototypesViewModel — list agent-built prototypes (GET /api/prototypes), view the selected one
  // in a SANDBOXED iframe (src GET /proto/{id}/), and answer the prototype's GATE decision (POST
  // /api/prototypes/{id}/feedback); the supervisor then writes the form on the agent's branch. The
  // feedback panel is disabled with an honest "feedback not currently open" message whenever no open
  // GATE decision waits on the listed iteration (feedback_open=false). "Request changes" deliberately
  // leaves the Decision blank (REJECTED would HALT the agent) and relies on the notes so the design
  // loop iterates.
  // =========================================================================
  var PrototypesViewModel = {
    protos: [],
    selected: null,   // the selected prototype object {id, version, path, feedback_open}

    activate: function () { showPrototypes(); return this.refresh(); },
    refresh: function () {
      var self = this;
      return API.get('/api/prototypes').then(function (env) {
        if (!env || !env.ok) { toast((env && env.message) || 'prototypes read failed'); return; }
        self.protos = env.data || [];
        // keep the current selection if it still exists (with refreshed feedback_open).
        if (self.selected) {
          self.selected = self.protos.filter(function (p) { return p.id === self.selected.id; })[0] || null;
        }
        renderProtoList();
        if (self.selected) { renderFeedbackPanel(self.selected); }
        else { clearProtoViewer(); }
      }).catch(function (e) { toast(String(e)); });
    },
    pick: function (id) {
      var p = this.protos.filter(function (x) { return x.id === id; })[0];
      if (!p) return;
      this.selected = p;
      syncProtoSelection();
      byId('proto-vpath').textContent = p.path || p.id;
      var frame = byId('proto-frame');
      if (frame) frame.src = '/proto/' + encodeURIComponent(p.id) + '/';
      renderFeedbackPanel(p);
    },
    send: function () {
      var p = this.selected;
      if (!p) { toast('Pick a prototype first'); return; }
      if (!p.feedback_open) { return; } // panel is disabled when the gate is not open
      var checked = document.querySelector('input[name="proto-verdict"]:checked');
      var verdict = checked ? checked.value : '';
      var notes = (byId('proto-notes').value || '').trim();
      if (!verdict && !notes) { showProtoErr('Choose Approve / Request changes, or write notes.'); return; }
      hide('proto-fb-err');
      var body = { notes: notes };
      if (verdict === 'approve') { body.decision = 'APPROVED'; }
      // verdict 'changes' => decision left blank so the agent iterates on the notes (not REJECTED).
      var btn = byId('proto-fb-send');
      if (btn) { btn.disabled = true; btn.textContent = 'Sending…'; }
      return API.post('/api/prototypes/' + encodeURIComponent(p.id) + '/feedback', body).then(function (env) {
        if (btn) { btn.disabled = false; btn.textContent = 'Send feedback'; }
        if (env && env.ok) {
          byId('proto-fb-ok-msg').textContent = 'Sent to the supervisor, which writes the form on the agent’s branch.';
          byId('proto-fb-ok').hidden = false;
          byId('proto-fb-ok').scrollIntoView({ block: 'nearest' });
        } else {
          showProtoErr((env && env.message) || 'feedback failed');
        }
        return env;
      }).catch(function (e) {
        if (btn) { btn.disabled = false; btn.textContent = 'Send feedback'; }
        toast(String(e));
      });
    }
  };

  function renderProtoList() {
    var vm = PrototypesViewModel;
    var list = byId('proto-list'); if (!list) return;
    list.innerHTML = '';
    vm.protos.forEach(function (p) {
      var b = el('button', null);
      b.type = 'button';
      b.setAttribute('role', 'option');
      b.setAttribute('data-id', p.id);
      b.setAttribute('aria-pressed', vm.selected && vm.selected.id === p.id ? 'true' : 'false');
      b.appendChild(el('div', 'pp', p.path || p.id));
      b.appendChild(el('div', 'pm', 'iteration ' + (p.version || 1)));
      var meta = el('div', 'pm');
      meta.appendChild(el('span', 'pstatus ' + (p.feedback_open ? 'await' : 'ok'),
        p.feedback_open ? 'Awaiting feedback' : 'Feedback closed'));
      b.appendChild(meta);
      b.addEventListener('click', function () { PrototypesViewModel.pick(p.id); });
      list.appendChild(b);
    });
    byId('proto-count').textContent = String(vm.protos.length);
    byId('proto-empty').hidden = vm.protos.length !== 0;
  }
  function syncProtoSelection() {
    var sel = PrototypesViewModel.selected;
    document.querySelectorAll('#proto-list button').forEach(function (b) {
      b.setAttribute('aria-pressed', sel && b.getAttribute('data-id') === sel.id ? 'true' : 'false');
    });
  }
  function setFeedbackEnabled(open) {
    var form = byId('proto-fb-form'); if (!form) return;
    form.querySelectorAll('input, textarea, button').forEach(function (c) { c.disabled = !open; });
  }
  function renderFeedbackPanel(p) {
    byId('proto-fb-ok').hidden = true;
    hide('proto-fb-err');
    var open = !!(p && p.feedback_open);
    var closed = byId('proto-fb-closed'); if (closed) closed.hidden = open;
    setFeedbackEnabled(open);
  }
  function clearProtoViewer() {
    var vp = byId('proto-vpath'); if (vp) vp.textContent = 'Select a prototype';
    var frame = byId('proto-frame'); if (frame) frame.src = 'about:blank';
    var closed = byId('proto-fb-closed'); if (closed) closed.hidden = true;
    byId('proto-fb-ok').hidden = true;
    hide('proto-fb-err');
    setFeedbackEnabled(false);
  }
  function showProtoErr(msg) { var e = byId('proto-fb-err'); if (e) { e.textContent = msg; e.hidden = false; } }

  // =========================================================================
  // SettingsViewModel — #620 M1/U1. One panel per config document under
  // .agentfactory/, and one save per panel: `af config <file> set` stays the
  // single canonical validator and writer, and a save carries back EVERYTHING
  // the console read.
  //
  // THE PROPERTY THIS VIEW EXISTS FOR. The console never builds a document out
  // of form state. Every payload STARTS as the document the server sent — per
  // file AND per mapping row — and the controls overwrite only the members they
  // own. So a canonical key af grows tomorrow survives a save today, with nobody
  // editing this file. That is not a style preference. The same defect — a
  // hand-maintained enumeration of keys sitting on a whole-document replace
  // path — erased `improvement`, then `telemetry`, then `workflows` /
  // `mappings[].model` / the 14-key `recovery` block, and each of the first two
  // was "fixed" by adding one more key to the enumeration, i.e. by re-arming it.
  // Phase 2 deleted the substrate on the server; collectMappings below was the
  // same defect one level down, at row granularity.
  //
  // The reading test for any future edit here: if af grows a canonical key
  // tomorrow and nobody touches app.js, does it still survive a save?
  // =========================================================================

  // The documents the console may write, in panel order. The server's tier table is the authority on
  // WHY each one is writable; every panel renders that row's own `reason` rather than restating it.
  var SETTINGS_WRITABLE = ['dispatch', 'startup', 'messaging', 'statusline'];

  // UNMANAGED_FILES is an explicit ALLOW-list, and must stay one. The served files map carries a
  // `.agentfactory/secrets/` row (web/internal/config/tier.go:163-169), so a panel built from
  // `!writable` or from `tier === 'excluded'` would render the secrets directory — C-1 says the
  // console never reads, lists or names it. Naming the five files that ARE listed is the only shape
  // in which that cannot happen by accident.
  var UNMANAGED_FILES = ['models', 'telemetry', 'build-host', 'plugins', 'litellm.yaml'];

  // Who owns each unmanaged file instead. Each row's `reason` already says this in prose; these are
  // the commands, so the panel routes a secret-bearing workflow to the CLI rather than to a dead end.
  var UNMANAGED_CLI = {
    models: 'af config models set',
    telemetry: 'af telemetry on|off — which writes the .telemetry-gate file; telemetry.json itself has no CLI writer',
    'build-host': 'af config build-host',
    plugins: 'af plugin install|remove write it; af plugin list|verify inspect it',
    'litellm.yaml': 'the gateway owns it — af has no seam for it'
  };

  // The statusline element vocabulary (internal/config/statusline.go:48), listed so the panel can
  // offer the ones nobody has enabled yet. An element in the document that is NOT here still renders,
  // marked unknown — dropping it from this list is exactly how it would get dropped from the file.
  var STATUSLINE_ELEMENTS = ['model', 'dir', 'branch', 'diff', 'elapsed', 'context', 'session', 'daily'];

  // The four startup gates, each an on|off|default enum (internal/config/startup.go:173-178).
  var STARTUP_GATES = ['quality', 'fidelity', 'improvement', 'telemetry'];

  var SettingsViewModel = {
    data: null,       // the full GET /api/settings document
    agents: [],       // secret-free agent summaries (the mapping picker's options)
    profiles: [],     // model-profile NAMES only (the mapping row's model picker)
    baselines: {},    // file -> JSON text of the document AS READ; the diff's immutable other side
    rows: [],         // one descriptor per mapping row: { node, base, removed }

    activate: function () { showSettings(); return this.load(); },
    load: function () {
      var self = this;
      return API.get('/api/settings').then(function (env) {
        if (!env || !env.ok) { toast((env && env.message) || 'settings read failed'); return; }
        self.data = env.data || {};
        self.agents = self.data.agents || [];
        self.profiles = self.data.profiles || [];
        self.baselines = snapshotBaselines(self.data.files || {});
        renderSettings();
      }).catch(function (e) { toast(String(e)); });
    },
    addRow: function () {
      var host = byId('mapRows');
      if (host) { host.appendChild(settingsMapRow(null)); refreshSettingsPanel('dispatch'); }
    },
    // save writes EXACTLY ONE file. Each panel's button calls it with that panel's own noun; no caller
    // passes two, and saveSettingsFile has no second write for one to reach. See AC-5 there.
    save: function (file) { return saveSettingsFile(file); }
  };

  function settingsFiles() {
    var d = SettingsViewModel.data || {};
    return d.files || {};
  }

  // snapshotBaselines freezes every document AS READ, as TEXT, before any control can touch it. The
  // rows hold references into these documents, so a baseline kept by reference would drift along with
  // them and every diff would come out empty — which is the failure mode where the console shows "No
  // unsaved changes" over a panel full of them.
  //
  // A file the payload omits entirely is stored as the text "null", not skipped, so `undefined`
  // ("this console never read that file") stays distinguishable from `null` ("af has no document").
  function snapshotBaselines(files) {
    var out = {};
    for (var k in files) {
      if (Object.prototype.hasOwnProperty.call(files, k)) {
        out[k] = JSON.stringify(files[k].doc === undefined ? null : files[k].doc);
      }
    }
    return out;
  }

  function renderSettings() {
    var files = settingsFiles();
    renderSkewBanner();
    renderDisposition('dispatch');
    renderDisposition('startup');
    renderDisposition('messaging');
    renderDisposition('statusline');
    renderDisposition('factory');
    renderDispatchPanel(files.dispatch);
    renderStartupPanel(files.startup);
    renderRawEditor('messaging', files.messaging);
    renderStatuslinePanel(files.statusline);
    renderFactoryPanel(files.factory);
    renderUnmanagedPanel(files);
    // Success notices are per-save and do not survive a re-read. Error notices deliberately DO: they
    // stay until the operator dismisses them or starts another save of that same panel.
    SETTINGS_WRITABLE.forEach(function (file) { hide('set-' + file + '-ok'); refreshSettingsPanel(file); });
  }

  // renderDisposition prints the server's own words about a file: why the console may or may not
  // change it, and when a change lands. Nothing here restates them — a second copy of a disposition
  // is a second thing that has to be kept true.
  function renderDisposition(file) {
    var view = settingsFiles()[file] || {};
    var reason = byId('set-reason-' + file);
    if (reason) { reason.textContent = view.reason || ''; }
    var when = byId('set-when-' + file);
    if (!when) { return; }
    // doc===null means two different things: for a RAW row the file is absent from disk, for a
    // projected or excluded row the tier serves no document at all. Branch on tier, never on doc.
    // Only a panel with a save path can promise not to invent a document; on a read-only row the
    // sentence would be describing a choice the console never had.
    var absent = view.tier === 'raw' && !view.doc && view.writable;
    when.textContent = 'Takes effect: ' + (view.effective_when || 'unknown')
      + (absent ? ' · this file does not exist yet, and the console will not invent one — nothing is written until you enter a document.' : '');
  }

  function renderDispatchPanel(view) {
    view = view || {};
    var doc = view.doc || null;
    var trigger = byId('set-trigger');
    if (trigger) { trigger.value = (doc && doc.trigger_label) || ''; }

    SettingsViewModel.rows = [];
    var host = byId('mapRows');
    if (host) {
      host.innerHTML = '';
      ((doc && doc.mappings) || []).forEach(function (m) { host.appendChild(settingsMapRow(m)); });
    }
    renderRawEditor('dispatch', view);
  }

  // settingsMapRow builds one route row and — the point of the whole exercise — keeps the raw mapping
  // object it was read with as `base`. Every collect starts from a fresh copy of that, so `source`,
  // any label past the first, and every key this console has never heard of ride through. A row added
  // by "+ Add route" has a base of {} for the same reason.
  //
  // `base` is never written to. The row is the file half of this view in miniature, and the file half
  // learned the hard way (see settingsPayload) that an accumulator behind a preview that runs on every
  // keystroke will keep values the operator has already taken back off the screen.
  function settingsMapRow(mapping) {
    var raw = mapping || {};
    var row = el('div', 'map-row');
    var desc = { node: row, base: raw, removed: false };
    var labels = raw.labels || (raw.label ? [raw.label] : []);

    var input = el('input', 'field');
    input.setAttribute('aria-label', 'Labels');
    input.setAttribute('data-role', 'label');
    input.placeholder = 'label, another-label';
    input.value = labels.join(', ');
    row.appendChild(input);

    row.appendChild(el('span', 'ar', '→'));

    var sel = el('select', 'field');
    sel.setAttribute('aria-label', 'Agent');
    sel.setAttribute('data-role', 'agent');
    if (!raw.agent) {
      var o0 = el('option', null, '— choose an agent —'); o0.value = ''; o0.selected = true;
      sel.appendChild(o0);
    }
    SettingsViewModel.agents.forEach(function (a) {
      var o = el('option', null, a.name); o.value = a.name;
      if (raw.agent === a.name) o.selected = true;
      sel.appendChild(o);
    });
    // if the mapping references an agent no longer in agents.json, keep it visible (don't silently drop).
    if (raw.agent && !SettingsViewModel.agents.some(function (a) { return a.name === raw.agent; })) {
      var o2 = el('option', null, raw.agent + ' (unknown)'); o2.value = raw.agent; o2.selected = true;
      sel.appendChild(o2);
    }
    row.appendChild(sel);

    // The per-row model pin, fed by the payload's `profiles` projection — profile NAMES only, because
    // every profile BODY in models.json is a map of gateway credentials and never leaves the server.
    // Blank means the agent's own model, matching DispatchMapping.Model's own semantics.
    var msel = el('select', 'field');
    msel.setAttribute('aria-label', 'Model profile');
    msel.setAttribute('data-role', 'model');
    var none = el('option', null, 'agent default'); none.value = '';
    msel.appendChild(none);
    SettingsViewModel.profiles.forEach(function (p) {
      var o = el('option', null, p); o.value = p;
      if (raw.model === p) o.selected = true;
      msel.appendChild(o);
    });
    // Same house norm as the unknown agent above: a pin naming a profile models.json no longer lists
    // stays visible rather than being silently unpinned.
    if (raw.model && SettingsViewModel.profiles.indexOf(raw.model) < 0) {
      var o3 = el('option', null, raw.model + ' (unknown)'); o3.value = raw.model; o3.selected = true;
      msel.appendChild(o3);
    }
    row.appendChild(msel);

    var rm = el('button', 'rm', '×');
    rm.type = 'button';
    rm.setAttribute('aria-label', 'Remove route');
    rm.addEventListener('click', function () {
      desc.removed = true;
      row.remove();
      refreshSettingsPanel('dispatch');
    });
    row.appendChild(rm);

    SettingsViewModel.rows.push(desc);
    return row;
  }

  // collectMappings merges each row's controls onto a fresh copy of the RAW ROW OBJECT the document
  // was read with. Nothing here constructs a mapping, which is why `source` and every key af grows
  // after this console shipped survive: no line of this function has ever heard of them.
  //
  // It is pure, for the same reason settingsPayload is: the diff calls it on every keystroke, so a
  // version that wrote back onto the row would keep values the operator had already taken off the
  // screen — add a route, type a label, delete it, and the panel would go on PUTting a row that is
  // visible nowhere.
  //
  // `seed` is the mappings array the Advanced editor currently holds, if any. `source` has no curated
  // control, so that box is its only editor; merging onto the seed at the same position is what keeps
  // a `source` typed there from being dropped the moment a model pin is touched on that row.
  //
  // The labels/label duality is the sharp edge. af-core rejects a mapping carrying BOTH as ambiguous
  // (internal/config/dispatch.go:170-172), so writing `labels` must delete a lone `label` — and a row
  // the operator did not touch keeps whichever form it arrived in, so an untouched document is not
  // rewritten just by being looked at.
  // The fields a route ROW owns: the labels box, the agent picker and the model picker. Everything
  // else in a mapping — `source` today, whatever af adds after this console shipped — has no control,
  // so the Advanced editor is its only editor.
  function mappingRoleFields(m) {
    return JSON.stringify([m.labels || (m.label ? [m.label] : []), m.agent, m.model]);
  }

  // firstReroutedIndex answers "does position i in the Advanced text still mean the same route as row
  // i above?", and returns the first position where it does not (-1 when they all do).
  //
  // Equal lengths are not enough. Swap two routes in the text and every count still matches, but row
  // 1's labels would be merged onto route 2's `source`. Comparing only the fields the rows own keeps
  // editing `source` there a merge, and makes reordering — or retyping a label there while also
  // editing a row — the disagreement it actually is.
  function firstReroutedIndex(raw, was) {
    for (var i = 0; i < was.length; i++) {
      if (mappingRoleFields(raw[i] || {}) !== mappingRoleFields(was[i])) { return i; }
    }
    return -1;
  }

  function collectMappings(seed) {
    var out = [];
    SettingsViewModel.rows.forEach(function (desc, i) {
      if (desc.removed) { return; }
      var from = (seed && isPlainObject(seed[i])) ? seed[i] : desc.base;
      var row = cloneDoc(from);
      var labels = splitList(readRole(desc.node, 'label'));
      var agent = readRole(desc.node, 'agent');
      var model = readRole(desc.node, 'model');
      // A row added and never filled in is not an edit. Anything else — including a row the operator
      // deliberately blanked — goes to af and comes back as a 422, rather than vanishing quietly.
      if (!labels.length && agent === '' && isEmptyObject(row)) { return; }
      var was = row.labels || (row.label ? [row.label] : []);
      if (!sameJSON(labels, was)) {
        row.labels = labels;
        delete row.label;
      }
      // A route that arrived WITHOUT an agent key must not grow one just by being looked at — that is
      // the same harm as dropping a key, from the other direction. But a route the operator blanked
      // keeps its now-empty key and goes to af for the 422, rather than quietly losing the agent.
      setMember(row, 'agent', agent, agent !== '' || hasMember(row, 'agent'));
      setMember(row, 'model', model, model !== '');
      out.push(row);
    });
    return out;
  }

  function renderStartupPanel(view) {
    view = view || {};
    var doc = view.doc || null;

    var sd = byId('set-startdispatch');
    if (sd) { sd.checked = !!(doc && doc.start_dispatch); }

    // The agents sentinel is three-valued and is read back as three: absent or null means ALL, an
    // empty array means none, a non-empty array is a list (internal/config/startup.go:106).
    var agents = doc ? doc.agents : undefined;
    var mode = 'all';
    if (agents && agents.length) { mode = 'list'; }
    else if (agents) { mode = 'none'; }
    setRadio('set-startup-agents-mode', mode);
    var names = byId('set-startup-agents');
    if (names) { names.value = (agents && agents.length) ? agents.join(', ') : ''; }

    STARTUP_GATES.forEach(function (g) {
      var sel = byId('set-gate-' + g);
      if (sel) { selectWithUnknown(sel, (doc && typeof doc[g] === 'string') ? doc[g] : ''); }
    });

    renderRawEditor('startup', view);
  }

  // The names box only means anything in "Just these" mode. Left live in the other two it would
  // accept a list the save then silently discards — a small instance of exactly the harm this view
  // exists to remove, so the control says so instead of the operator finding out later.
  function syncStartupControls() {
    var names = byId('set-startup-agents');
    if (names) { names.disabled = getRadio('set-startup-agents-mode', 'all') !== 'list'; }
  }

  function renderStatuslinePanel(view) {
    view = view || {};
    var doc = view.doc || null;
    renderStatuslineElements(doc);
    // `color` is a *bool where ABSENT means ON, and af-core deliberately never fills it in
    // (internal/config/statusline.go:25-40). A plain two-state checkbox would write a value the
    // operator never typed into a document that had no such key — the same harm as dropping one they
    // did type, one file over. So it gets the same three-way control the agents sentinel gets.
    var color = doc ? doc.color : undefined;
    setRadio('set-statusline-color', color === true ? 'on' : (color === false ? 'off' : 'default'));
    renderRawEditor('statusline', view);
  }

  function renderStatuslineElements(doc) {
    var host = byId('set-statusline-elements');
    if (!host) { return; }
    host.innerHTML = '';
    var chosen = (doc && doc.elements) || [];
    var order = [], seen = {};
    // The document's own order first, so enabling a ninth element never reorders the operator's eight.
    chosen.forEach(function (n) { if (!seen[n]) { seen[n] = true; order.push(n); } });
    STATUSLINE_ELEMENTS.forEach(function (n) { if (!seen[n]) { seen[n] = true; order.push(n); } });
    var group = el('div', 'radios');
    order.forEach(function (name) {
      var lab = el('label');
      var cb = el('input');
      cb.type = 'checkbox';
      cb.value = name;
      cb.setAttribute('data-role', 'sl-element');
      cb.checked = chosen.indexOf(name) >= 0;
      lab.appendChild(cb);
      var unknown = STATUSLINE_ELEMENTS.indexOf(name) < 0 ? ' (unknown)' : '';
      lab.appendChild(document.createTextNode(' ' + name + unknown));
      group.appendChild(lab);
    });
    host.appendChild(group);
  }

  function collectStatuslineElements() {
    var out = [];
    document.querySelectorAll('#set-statusline-elements [data-role="sl-element"]').forEach(function (cb) {
      if (cb.checked) { out.push(cb.value); }
    });
    return out;
  }

  function renderFactoryPanel(view) {
    view = view || {};
    var pre = byId('set-factory');
    if (!pre) { return; }
    pre.textContent = view.doc ? JSON.stringify(view.doc, null, 2)
      : 'factory.json is not present at this factory root.';
  }

  function renderUnmanagedPanel(files) {
    var host = byId('set-unmanaged');
    if (!host) { return; }
    host.innerHTML = '';
    UNMANAGED_FILES.forEach(function (file) {
      var view = files[file];
      if (!view) { return; }
      var item = el('div', 'set-unmanaged-item');
      item.appendChild(el('p', 'set-file', file.indexOf('.') >= 0 ? file : file + '.json'));
      item.appendChild(el('p', 'muted', view.reason || ''));
      var facts = el('div', 'facts');
      facts.appendChild(settingsFactRow('Managed by', UNMANAGED_CLI[file] || 'not managed by af'));
      facts.appendChild(settingsFactRow('Takes effect', view.effective_when || 'unknown'));
      item.appendChild(facts);
      host.appendChild(item);
    });
  }

  function settingsFactRow(k, v) {
    var row = el('div', 'fact');
    row.appendChild(el('span', 'fk', k));
    row.appendChild(el('span', 'fv', v));
    return row;
  }

  // renderRawEditor fills a panel's Advanced textarea with the document as read. It is deliberately
  // BLANK for a file that does not exist: an empty box is how the console says "af never wrote this",
  // and a pretty-printed {} would be the console inventing a document — which is precisely what the
  // deleted defaultStartup() did, and why a save then materialized defaults nobody chose.
  function renderRawEditor(file, view) {
    var box = byId('set-adv-' + file);
    if (!box) { return; }
    var doc = (view && view.doc) || null;
    box.value = doc ? JSON.stringify(doc, null, 2) : '';
  }

  // ---- the settings skew banner ----
  //
  // This reports what the console can honestly know about version skew, and nothing more. The design's
  // intent is to compare `schema_fingerprint` — the running af's own config-schema digest — against
  // the fixtures this console was BUILT against. That baseline does not exist: nothing in web/ embeds
  // af-core's congruence fixtures or a hash of them (they are reached only at test time, through a
  // repo-relative walk-up, which no shipped binary can do). Rather than invent one, this renders the
  // two skew facts that ARE real today: af could not report a fingerprint at all, and the fingerprint
  // changed between two reads. Adding a build-time baseline is an ADR-008 embed-plus-drift-test job on
  // the Go side, not something the client can conjure.
  //
  // The remembered fingerprint lives in sessionStorage — per tab, gone when the tab closes. That is
  // the right lifetime for "af changed under you", and it is the only browser storage this view uses.
  var SETTINGS_SKEW_KEY = 'af-settings-schema-fingerprint';

  function renderSkewBanner() {
    var host = byId('set-banner');
    if (!host) { return; }
    host.innerHTML = '';
    var seen = (SettingsViewModel.data || {}).schema_fingerprint;
    if (seen === undefined) { return; }
    if (seen === '') {
      telLine(host,
        'This factory’s af did not report a config-schema fingerprint, so the console cannot check whether the two agree on what these documents look like.',
        'Settings still load and save — af remains the validator either way. If `af config fingerprint --json` is unavailable, upgrade af.',
        'unknown');
      return;
    }
    // The remembered value is advanced on EVERY read, so the banner reports the read at which af
    // changed and then stops. Remembering only the first read instead would leave the sentence below
    // on screen for the rest of the tab's life, still claiming a change that has long since been
    // taken in — a warning that cannot be cleared is one an operator learns to scroll past.
    var previous = settingsSkewBaseline();
    rememberSettingsSkewBaseline(seen);
    if (previous && previous !== seen) {
      telLine(host,
        'The af binary’s config schema fingerprint changed between this read and the last one — the af serving this console is not the af it was.',
        'Anything you had typed was written against the older schema. Check it against the panels above before saving.',
        'unknown');
    }
  }

  function settingsSkewBaseline() {
    try { return window.sessionStorage.getItem(SETTINGS_SKEW_KEY) || ''; } catch (e) { return ''; }
  }
  function rememberSettingsSkewBaseline(v) {
    try { window.sessionStorage.setItem(SETTINGS_SKEW_KEY, v); } catch (e) { /* no sessionStorage — the comparison simply cannot be made */ }
  }

  // ---- building the payload ----
  //
  // settingsPayload returns the EXACT object one panel will PUT. It throws when the Advanced editor
  // does not parse, and returns null when there is nothing to write at all (an absent file nobody
  // has authored).
  //
  // It is a PURE FUNCTION OF THE CURRENT CONTROL STATE, rebuilt from the document as read on every
  // call — it accumulates nothing. That is not tidiness. The diff runs this on every keystroke, and
  // an accumulating version leaves the last value it wrote behind: type "b" over "a", change your
  // mind, type "a" again, and the control now agrees with the file while the document still holds
  // "b" — a save that writes a value the operator can no longer see anywhere on screen.
  //
  // Starting from the document as read is also what carries the unknown keys: the payload BEGINS as
  // a copy of exactly what the server sent, and the controls only overwrite the members they own.
  //
  // The diff preview calls this too, deliberately. One function builds the payload, so the preview
  // cannot describe a document the save will not send — the two-sources drift that a separately
  // derived preview would reintroduce.
  function settingsPayload(file) {
    var view = settingsFiles()[file] || {};
    var box = byId('set-adv-' + file);
    var text = box ? (box.value || '').trim() : '';
    // The Advanced editor holds the WHOLE document (renderRawEditor puts it there), so when it has
    // content it is the document. An empty box is not an instruction to delete anything — it is the
    // absence of one — so the document as read stands, and for a file af never wrote that is {}.
    var doc;
    try { doc = text !== '' ? JSON.parse(text) : settingsBaseline(file); }
    catch (e) {
      throw new Error('The raw JSON in this panel is not valid JSON: ' + String((e && e.message) || e));
    }

    var base = settingsBaseline(file);
    if (file === 'dispatch') { applyDispatchControls(doc, base); }
    else if (file === 'startup') { applyStartupControls(doc, base); }
    else if (file === 'statusline') { applyStatuslineControls(doc, base); }
    // messaging has no curated control in v1 — its raw editor IS the panel.

    // null means "there is nothing here to write", which is only true of a file af has never written
    // and that the operator has not authored. An EXISTING document emptied to `{}` is an edit — and a
    // legal one — so it goes to af. Refusing it here would be the console deciding which documents af
    // is allowed to store, on top of a message ("this file does not exist") that would be false.
    if (view.doc == null && text === '' && isEmptyObject(doc)) { return null; }
    return doc;
  }

  // settingsBaseline is the document AS READ, parsed fresh on every call so no caller can hand a
  // mutated copy to the next one. It is the same snapshot the diff is computed against.
  //
  // The curated controls compare themselves to it to decide whether they have anything to say, which
  // is what makes "the operator did not touch this control" and "this control has no opinion" the
  // same thing. Without that, a control would assert its rendered value over the Advanced editor on
  // every save, and typing a key into the raw JSON box would be undone by a control nobody touched.
  function settingsBaseline(file) {
    var text = SettingsViewModel.baselines[file];
    if (text === undefined) { return {}; }
    var doc = JSON.parse(text);
    return isPlainObject(doc) ? doc : {};
  }

  // Every apply* below follows one rule: a control that still reads what it was RENDERED with says
  // nothing. Only a control the operator actually moved writes to the document.
  function applyDispatchControls(doc, base) {
    var trigger = byId('set-trigger');
    var t = trigger ? (trigger.value || '').trim() : '';
    if (t !== (base.trigger_label || '')) { setMember(doc, 'trigger_label', t, t !== ''); }

    // Two editors over one array. `source` has no curated control, so the raw box is its only editor
    // and its row-level edits must survive — but the route rows and the raw text can also disagree
    // about WHICH routes exist, and then no merge is defined. The three cases, and the one refusal:
    //
    //   only the raw box changed the list  → the rows have no opinion; the raw text stands
    //   only the rows changed              → the rows win, as the panel copy says
    //   both changed, same routes in the
    //   same order                         → merge row-wise by position (this is what carries `source`)
    //   both changed, and the text no
    //   longer lines up with the rows      → REFUSE. Seeding by position here does not merge, it
    //                                        transplants: one route's `source` lands on another
    //                                        route's labels — a legal document af accepts, so the
    //                                        damage reaches disk. Refusing is the only answer that
    //                                        does not require guessing.
    var was = base.mappings || [];
    var raw = Array.isArray(doc.mappings) ? doc.mappings : null;
    var rawChanged = raw !== null && !sameJSON(raw, was);
    var live = SettingsViewModel.rows.filter(function (d) { return !d.removed; }).length;
    var counted = rawChanged && raw.length === was.length && live === was.length;
    var off = counted ? firstReroutedIndex(raw, was) : -1;
    var aligned = counted && off < 0;

    var maps = collectMappings(aligned ? raw : null);
    if (sameJSON(maps, was)) { return; }
    // Two editors that arrived at the same array are not in disagreement, whatever route they took.
    // Deleting a route with × AND deleting it in the text is the common shape, and refusing it would
    // be the console insisting there is a conflict the operator can plainly see there is not.
    if (rawChanged && !aligned && !sameJSON(maps, raw)) {
      // Every refusal names the cheap way out. Emptying the box makes `settingsPayload` fall back to
      // the document as read, so the raw edits go and the row edits stay — without it the only exit
      // is Reload, which discards every panel's work.
      throw new Error((counted
        ? 'The raw JSON below changes a label, agent or model — the fields the route rows above own —'
          + ' so route ' + (off + 1) + ' in the text is no longer the same route as row ' + (off + 1)
          + ' above. Nothing was sent, because pairing them up would write one route\'s settings onto'
          + ' another. Change labels, agents and models in the rows above, and use the JSON for the'
          + ' keys they do not cover.'
        : 'The route rows and the raw JSON below have both changed which routes exist (' + live
          + ' in the rows, ' + raw.length + ' in the JSON, ' + was.length + ' on disk), so a route in'
          + ' the text can no longer be matched to the row it belongs to. Nothing was sent, because'
          + ' saving would have to guess. Change routes in one of the two places at a time.')
        + ' Emptying the JSON box restores the document as af wrote it and keeps your row edits.');
    }
    doc.mappings = maps;
  }

  function applyStartupControls(doc, base) {
    // The sentinel is compared as the THREE-VALUED thing it is: undefined (⇒ ALL), [] (⇒ none), or a
    // list. Rendering `null` as ALL and then writing back "absent" would edit a byte nobody asked
    // about, so an untouched control compares equal to null too and leaves it exactly as it was.
    var mode = getRadio('set-startup-agents-mode', 'all');
    var names = byId('set-startup-agents');
    var want = mode === 'none' ? [] : (mode === 'list' ? splitList(names ? names.value : '') : undefined);
    var had = (base.agents && base.agents.length) ? base.agents : (base.agents ? [] : undefined);
    // "Just these:" with nothing typed yet is an unfinished thought, not the None sentinel. Writing
    // `[]` here would silently start no agents at all under a radio that says "Just these".
    if (mode === 'list' && !want.length) { want = had; }
    if (!sameJSON(want, had)) {
      if (want === undefined) { dropUnlessExplicitNull(doc, 'agents'); }
      else { doc.agents = want; }
    }

    var sd = byId('set-startdispatch');
    var on = !!(sd && sd.checked);
    if (on !== !!base.start_dispatch) { setMember(doc, 'start_dispatch', on, on); }

    STARTUP_GATES.forEach(function (g) {
      var sel = byId('set-gate-' + g);
      var v = sel ? sel.value : '';
      if (v !== (typeof base[g] === 'string' ? base[g] : '')) { setMember(doc, g, v, v !== ''); }
    });
  }

  function applyStatuslineControls(doc, base) {
    var elems = collectStatuslineElements();
    // An operator who unchecks everything means "show nothing", which is `[]`. Removing the key
    // instead would hand the statusline back its defaults — the opposite of what they just said.
    if (!sameJSON(elems, base.elements || [])) { doc.elements = elems; }

    var mode = getRadio('set-statusline-color', 'default');
    var want = mode === 'on' ? true : (mode === 'off' ? false : undefined);
    var had = base.color === true ? true : (base.color === false ? false : undefined);
    if (!sameJSON(want, had)) {
      if (want === undefined) { dropUnlessExplicitNull(doc, 'color'); }
      else { doc.color = want; }
    }
  }

  // ---- the pre-save diff ----
  //
  // settingsDiff names the keys a save would change, computed from the SAME object settingsPayload
  // hands to PUT and from the snapshot taken before any control could touch it.
  //
  // It returns either an ARRAY of key names or a STRING saying why no save is possible right now,
  // because those are the only two things the panel ever has to report — and the string is the
  // payload builder's own sentence, so the panel cannot describe the problem differently from the
  // save that refused for it.
  function settingsDiff(file) {
    var payload;
    try { payload = settingsPayload(file); }
    catch (e) { return String((e && e.message) || e); }
    var text = SettingsViewModel.baselines[file];
    return diffKeys(text === undefined ? null : JSON.parse(text), payload);
  }

  // diffKeys names changes at the granularity an operator reasons at: a top-level key, or a member of
  // one array element ("mappings[2].model").
  function diffKeys(a, b) {
    var out = [], seen = {}, k;
    a = a || {};
    b = b || {};
    for (k in a) {
      if (!Object.prototype.hasOwnProperty.call(a, k)) { continue; }
      seen[k] = true;
      if (!Object.prototype.hasOwnProperty.call(b, k)) { out.push(k + ' (removed)'); }
      else if (JSON.stringify(a[k]) !== JSON.stringify(b[k])) { out = out.concat(diffElements(k, a[k], b[k])); }
    }
    for (k in b) {
      if (Object.prototype.hasOwnProperty.call(b, k) && !seen[k]) { out.push(k + ' (added)'); }
    }
    return out;
  }

  function diffElements(key, a, b) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) { return [key]; }
    var out = [];
    for (var i = 0; i < a.length; i++) {
      if (JSON.stringify(a[i]) === JSON.stringify(b[i])) { continue; }
      if (!isPlainObject(a[i]) || !isPlainObject(b[i])) { out.push(key + '[' + i + ']'); continue; }
      var sub = diffKeys(a[i], b[i]);
      if (!sub.length) { out.push(key + '[' + i + ']'); continue; }
      out = out.concat(sub.map(function (s) { return key + '[' + i + '].' + s; }));
    }
    return out.length ? out : [key];
  }

  // refreshSettingsPanel recomputes one panel's diff and, from it, whether there is anything to save.
  // Dirty-state and the preview are the same computation, so a panel can never offer to save nothing,
  // nor refuse to save something.
  function refreshSettingsPanel(file) {
    var view = settingsFiles()[file] || {};
    if (file === 'startup') { syncStartupControls(); }
    disarmSettingsReload();
    var diff = settingsDiff(file);
    var blocked = typeof diff === 'string';
    var host = byId('set-diff-' + file);
    if (host) {
      host.innerHTML = '';
      if (blocked) {
        host.appendChild(el('p', 'tel-unknown', diff));
      } else if (!diff.length) {
        host.appendChild(el('p', 'tel-empty', 'No unsaved changes.'));
      } else {
        host.appendChild(el('p', 'set-diff-keys', 'Will change: ' + diff.join(', ')));
      }
    }
    var btn = byId('set-save-' + file);
    if (btn) { btn.disabled = !view.writable || blocked || !diff.length; }
  }

  // ---- the save ----
  //
  // saveSettingsFile writes EXACTLY ONE config file. That is the whole of AC-5. The chained save this
  // replaced PUT dispatch and then, in an unconditional .then, PUT startup — so a rejected first write
  // did not stop the second. The fix is not a guard on the second write; it is that this function has
  // no second write for a guard to protect, so no later edit can invert a branch and bring the defect
  // back.
  //
  // The re-read lives inside the ok arm, so af's normalization (a lone label coming back as labels;
  // recovery defaults materialized on first save) is reflected only when something was actually
  // written. writeReq has already resolved its one 401 retry by the time this sees `env`, so a token
  // prompt cannot read as a failed save.
  function saveSettingsFile(file) {
    var self = SettingsViewModel;
    if (!self.data) { return Promise.resolve(); }
    hide('set-' + file + '-ok');
    dismissSettingsError(file);

    var payload;
    // settingsPayload's own sentence is shown verbatim: it is the same string the panel's preview is
    // already displaying, so the refusal cannot be described one way above the button and another below.
    try { payload = settingsPayload(file); }
    catch (e) {
      showSettingsError(file, String((e && e.message) || e) + ' Nothing was sent.');
      return Promise.resolve();
    }
    if (payload === null) {
      showSettingsError(file, 'Nothing to save: this file does not exist and no document has been entered for it.');
      return Promise.resolve();
    }

    var btn = byId('set-save-' + file);
    var label = btn ? btn.textContent : '';
    if (btn) { btn.disabled = true; btn.textContent = 'Saving…'; }

    // The precondition is the fingerprint THIS panel read. A file with no document on disk carries no
    // fingerprint, and an unparseable precondition is a 400 — so send no header at all rather than an
    // empty or invented one.
    var extra = {};
    var fp = (settingsFiles()[file] || {}).fingerprint;
    if (fp) { extra['X-AF-If-Content-Hash'] = fp; }

    return API.put('/api/settings/' + file, payload, extra).then(function (env) {
      if (env && env.ok) {
        return self.load().then(function () { show('set-' + file + '-ok'); });
      }
      showSettingsError(file, settingsFailureCopy(file, env));
      return null;
    }).catch(function (e) {
      showSettingsError(file, String(e));
      return null;
    }).then(function () {
      if (btn) { btn.disabled = false; btn.textContent = label; }
      refreshSettingsPanel(file);
    });
  }

  // settingsFailureCopy turns one refused write into a sentence the operator can act on. The arms are
  // distinguishable ONLY through _status: 400, 409, 422 and 502 all arrive as {ok:false, message}.
  // 409 is the odd one out — it is not a rejection of the document at all. Nothing was written, and
  // the edit is still valid; it was just based on a read that has since gone stale.
  function settingsFailureCopy(file, env) {
    var msg = (env && env.message) || (file + '.json could not be saved');
    var status = env ? env._status : 0;
    if (status === 409) {
      return msg + ' — nothing was written. Reload the settings, re-apply this edit, and save again.';
    }
    if (status === 502) { return 'af could not run, so nothing was written: ' + msg; }
    return msg;
  }

  // A failed save stays on screen until the operator dismisses it or starts another save of the same
  // panel. A notice that clears itself is a notice the operator can miss.
  function showSettingsError(file, msg) {
    showValidation('set-' + file + '-err', msg);
    show('set-dismiss-' + file);
  }
  function dismissSettingsError(file) {
    hide('set-' + file + '-err');
    hide('set-dismiss-' + file);
  }

  // reloadSettings re-reads every panel, which throws away whatever is unsaved in all four of them. It
  // names them and asks again rather than doing it on the first click: the panels already compute a
  // live dirty state, so the console knows exactly what it is about to discard and can say so.
  function reloadSettings() {
    var btn = byId('set-reload');
    // A refusal counts as dirty: settingsDiff answers with a reason STRING there, and a panel the
    // operator cannot save yet is exactly the one whose work a reload would throw away.
    var dirty = SETTINGS_WRITABLE.filter(function (f) {
      return settingsDiff(f).length > 0;
    });
    if (dirty.length && btn && btn.getAttribute('data-armed') !== '1') {
      btn.setAttribute('data-armed', '1');
      btn.textContent = 'Discard unsaved edits in ' + dirty.join(', ') + '? Click again';
      return Promise.resolve();
    }
    disarmSettingsReload();
    return SettingsViewModel.load();
  }
  function disarmSettingsReload() {
    var btn = byId('set-reload');
    if (btn && btn.getAttribute('data-armed') === '1') {
      btn.removeAttribute('data-armed');
      btn.textContent = 'Reload settings';
    }
  }

  // wireSettingsPanels binds each panel's own Save and Dismiss and recomputes that panel's diff on
  // every edit. One button, one noun: there is no wiring here through which two files could be asked
  // for at once.
  function wireSettingsPanels() {
    SETTINGS_WRITABLE.forEach(function (file) {
      var btn = byId('set-save-' + file);
      if (btn) { btn.addEventListener('click', function () { SettingsViewModel.save(file); }); }
      var dis = byId('set-dismiss-' + file);
      if (dis) { dis.addEventListener('click', function () { dismissSettingsError(file); }); }
      var panel = byId('set-panel-' + file);
      if (panel) {
        panel.addEventListener('input', function () { refreshSettingsPanel(file); });
        panel.addEventListener('change', function () { refreshSettingsPanel(file); });
      }
    });
  }

  // ---- small settings helpers ----

  function readRole(node, role) {
    var e = node.querySelector('[data-role="' + role + '"]');
    return e ? (e.value || '').trim() : '';
  }
  function splitList(s) {
    return String(s || '').split(',').map(function (p) { return p.trim(); }).filter(Boolean);
  }
  function hasMember(o, key) {
    return Object.prototype.hasOwnProperty.call(o, key);
  }
  function isEmptyObject(o) {
    for (var k in o) { if (Object.prototype.hasOwnProperty.call(o, k)) { return false; } }
    return true;
  }
  function isPlainObject(v) {
    return v !== null && typeof v === 'object' && !Array.isArray(v);
  }
  // sameJSON compares two values the way the diff does, so "this control has nothing to say" and
  // "this key is absent from the diff" can never disagree. undefined vs [] stays a difference, which
  // is the whole point for the two three-valued sentinels.
  function sameJSON(a, b) {
    return JSON.stringify(a) === JSON.stringify(b);
  }
  // cloneDoc copies a document (or one row of one) through JSON, the same encoding it arrived in and
  // will leave in. Every key survives, including the ones this console has never heard of — which is
  // the property, and is why the copy is structural rather than a list of members.
  function cloneDoc(o) {
    return JSON.parse(JSON.stringify(o));
  }
  // setMember writes a member the panel owns, or REMOVES it when the control says "not set". Writing a
  // key the operator never typed is the same class of harm as dropping one they did.
  function setMember(doc, key, value, present) {
    if (present) { doc[key] = value; }
    else { dropMember(doc, key); }
  }
  function dropMember(doc, key) {
    if (hasMember(doc, key)) { delete doc[key]; }
  }
  // dropUnlessExplicitNull backs off from a document that already says null. To af, null and absent
  // mean the same thing for both three-valued sentinels, so rewriting one as the other would be the
  // console editing a byte nobody asked it to.
  function dropUnlessExplicitNull(doc, key) {
    if (hasMember(doc, key) && doc[key] === null) { return; }
    dropMember(doc, key);
  }
  function setRadio(name, value) {
    document.querySelectorAll('input[name="' + name + '"]').forEach(function (o) { o.checked = (o.value === value); });
  }
  function getRadio(name, fallback) {
    var out = fallback;
    document.querySelectorAll('input[name="' + name + '"]').forEach(function (o) { if (o.checked) { out = o.value; } });
    return out;
  }
  // selectWithUnknown selects `cur`, keeping a value the enum does not list VISIBLE rather than
  // letting the browser silently select nothing and the save then drop it.
  function selectWithUnknown(sel, cur) {
    sel.querySelectorAll('option[data-unknown]').forEach(function (o) { o.remove(); });
    if (cur !== '' && !settingsHasOption(sel, cur)) {
      var o = el('option', null, cur + ' (unknown)');
      o.value = cur;
      o.setAttribute('data-unknown', '1');
      sel.appendChild(o);
    }
    sel.value = cur;
  }
  function settingsHasOption(sel, value) {
    var opts = sel.querySelectorAll('option');
    for (var i = 0; i < opts.length; i++) { if (opts[i].value === value) { return true; } }
    return false;
  }
  function show(id) { var e = byId(id); if (e) e.hidden = false; }
  function hide(id) { var e = byId(id); if (e) e.hidden = true; }
  function showValidation(id, msg) { var e = byId(id); if (e) { e.textContent = msg; e.hidden = false; } }

  // =========================================================================
  // AgentDetailViewModel — the sixth view (route "agent/<name>", #500). Renders
  // the honest per-agent detail from GET /api/agents/{name}/detail: a status
  // header + receipt-anchored freshness, a conditional gate banner, the
  // facts grid (RUNNING vs DECLARED formula kept DISTINCT — #455), a read-only
  // session snapshot filled via textContent ONLY, and a mail composer.
  // Ages anchor to Date.now() at RESPONSE RECEIPT — the
  // clock-skew-vulnerable server-stamp math in tickStale is deliberately NOT reused.
  // =========================================================================
  var AgentDetailViewModel = {
    name: '',
    data: null,        // last successful detail payload {agent, declared_formula, tail}
    receivedAt: 0,     // Date.now() at receipt of `data` — the anchor for every age
    stale: false,      // true after a failed refresh: keep the last snapshot, warn honestly, keep polling

    activate: function (name) {
      this.name = name;
      this.data = null;
      this.receivedAt = 0;
      this.stale = false;
      byId('agent-name').textContent = name;
      byId('agent-mail-ok').hidden = true;
      hide('agent-mail-err');
      showView('view-agent');
      renderAgentDetail(); // paint the loading shell immediately
      return this.refresh();
    },
    refresh: function (background) {
      var self = this;
      var name = this.name;
      if (!name) return;
      return API.get('/api/agents/' + encodeURIComponent(name) + '/detail', { background: background }).then(function (env) {
        if (self.name !== name) return; // a newer navigation won
        if (!env || !env.ok) {
          self.stale = true;   // keep the last snapshot; the freshness line flips to the explicit warning
          renderAgentDetail();
          return;
        }
        self.data = env.data || {};
        self.receivedAt = Date.now();
        self.stale = false;
        renderAgentDetail();
      }).catch(function () {
        if (self.name !== name) return;
        self.stale = true;
        renderAgentDetail();
      });
    },
    send: function () {
      var self = this;
      var name = this.name;
      if (!name) return;
      var subject = String((byId('agent-mail-subject') || {}).value || '').trim();
      var body = String((byId('agent-mail-body') || {}).value || '').trim();
      hide('agent-mail-err');
      byId('agent-mail-ok').hidden = true;
      if (!subject) { showAgentMailError('Add a subject before sending.'); return; }
      if (!body) { showAgentMailError('Write a message before sending.'); return; }
      var btn = byId('agent-mail-send');
      if (btn) { btn.disabled = true; btn.textContent = 'Sending…'; }
      return API.post('/api/agents/' + encodeURIComponent(name) + '/mail', { subject: subject, body: body }).then(function (env) {
        if (btn) { btn.disabled = false; btn.textContent = 'Send mail'; }
        if (env && env.ok) {
          var msg = 'Mail queued for ' + name + ' — the agent reads it when it next checks its inbox.';
          if (self.data && self.data.tail && self.data.tail.live) {
            msg += ' It will see a notification banner in its session.';
          }
          byId('agent-mail-ok-msg').textContent = msg;
          byId('agent-mail-ok').hidden = false;
          byId('agent-mail-ok').scrollIntoView({ block: 'nearest' });
          byId('agent-mail-subject').value = '';
          byId('agent-mail-body').value = '';
        } else {
          showAgentMailError((env && env.message) || 'mail failed');
        }
        return env;
      }).catch(function (e) {
        if (btn) { btn.disabled = false; btn.textContent = 'Send mail'; }
        showAgentMailError(String(e));
      });
    }
  };

  // Receipt-anchored age formatter: the argument is a millisecond delta measured from
  // Date.now() at RESPONSE RECEIPT — never new Date(serverStamp), which tickStale uses and which is
  // clock-skew-vulnerable. Returns a trailing-"ago" phrase (or "just now").
  function agoText(ms) {
    var s = Math.max(0, Math.round((ms || 0) / 1000));
    if (s < 2) return 'just now';
    if (s < 60) return s + 's ago';
    if (s < 3600) return Math.round(s / 60) + 'm ago';
    if (s < 86400) return Math.round(s / 3600) + 'h ago';
    return Math.round(s / 86400) + 'd ago';
  }

  function renderAgentDetail() {
    var vm = AgentDetailViewModel;
    var d = vm.data;
    var agent = (d && d.agent) || null;

    var badgeHost = byId('agent-badge');
    if (badgeHost) {
      badgeHost.innerHTML = '';
      var st = STATUS[(agent && agent.status)] || STATUS.idle;
      var badge = el('span', st.neutral ? 'badge neutral' : 'badge');
      if (!st.neutral) badge.appendChild(el('span', 'pip'));
      badge.appendChild(document.createTextNode(st.label));
      badgeHost.appendChild(badge);
      appendHealthBadges(badgeHost, agent);
    }

    // Freshness strip — receipt-anchored. Stale ⇒ explicit warning; else "Ns ago".
    var fresh = byId('agent-fresh');
    if (fresh) {
      if (vm.stale && vm.receivedAt) { fresh.textContent = 'snapshot may be stale — last captured ' + agoText(Date.now() - vm.receivedAt) + '; retrying'; }
      else if (vm.receivedAt) { fresh.textContent = 'updated ' + agoText(Date.now() - vm.receivedAt); }
      else if (vm.stale) { fresh.textContent = 'could not load — retrying'; }
      else { fresh.textContent = 'loading…'; }
    }

    // Gate banner (conditional): only when the agent is parked at a gate; the composer sits below it.
    var gate = byId('agent-gate');
    if (gate) {
      var isGate = !!(agent && agent.is_gate);
      gate.hidden = !isGate;
      if (isGate) { byId('agent-gate-text').textContent = 'Parked at gate ' + (agent.gate_id || '—') + ' — your input is needed'; }
    }

    renderAgentFacts(agent, d);
    renderAgentSnapshot(d);
  }

  // Facts grid. RUNNING (agent.formula) vs CONFIGURED (declared_formula) are DISTINCT labels —
  // never merged (#455). A reset agent with no recorded run state renders an honest empty state,
  // never blank cells that imply retained-but-hidden data.
  function renderAgentFacts(agent, d) {
    var host = byId('agent-facts'); if (!host) return;
    host.innerHTML = '';
    if (!agent) { host.appendChild(factRow('status', 'loading…')); return; }
    var noRun = !agent.step_id && !agent.step_state && !agent.formula;
    host.appendChild(factRow('status', (STATUS[agent.status] || STATUS.idle).label));
    host.appendChild(factRow('running formula', agent.formula || '—'));
    host.appendChild(factRow('configured formula', (d && d.declared_formula) || '—'));
    if (noRun) {
      host.appendChild(factRow('step', 'no recorded run state'));
    } else {
      host.appendChild(factRow('step', (agent.step_title || agent.step_id || '—') + (agent.step_state ? ' · ' + agent.step_state : '')));
    }
    host.appendChild(factRow('gate', agent.is_gate ? ('parked · ' + (agent.gate_id || '—')) : 'none'));
    if (agent.inputs && Object.keys(agent.inputs).length) {
      Object.keys(agent.inputs).forEach(function (k) { host.appendChild(factRow(k, String(agent.inputs[k]))); });
    }
  }
  function factRow(k, v) {
    var row = el('div', 'fact');
    row.appendChild(el('span', 'fk', k));
    row.appendChild(el('span', 'fv', v));
    return row;
  }

  // Read-only session snapshot. The pane is filled via textContent ONLY — NEVER
  // innerHTML — so terminal bytes can never inject markup. live=false renders the last-known state
  // plus a hint that mail still queues normally (the bead persists; only the delivery banner is
  // skipped); a per-pane "captured Ns ago" is receipt-anchored.
  function renderAgentSnapshot(d) {
    var pre = byId('agent-snapshot'); if (!pre) return;
    var note = byId('agent-snapshot-note');
    var captured = byId('agent-snapshot-captured');
    var tail = (d && d.tail) || null;
    // Follow the newest output ONLY when the operator is already pinned to the bottom, so a manual
    // scroll-back to read older output is never yanked away by the 5s refresh.
    var pinned = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 4;
    if (!tail) {
      pre.textContent = '';
      if (note) note.hidden = true;
      if (captured) captured.hidden = true;
    } else if (tail.live === false) {
      pre.textContent = tail.output || '';
      if (note) {
        note.textContent = 'No live session — showing last-known agent state. This agent is stopped — your mail will wait in its inbox.';
        note.hidden = false;
      }
      if (captured) captured.hidden = true;
    } else {
      pre.textContent = tail.output || '';
      if (note) note.hidden = true;
      if (captured) {
        if (tail.captured_at) { captured.textContent = 'captured ' + agoText(Date.now() - AgentDetailViewModel.receivedAt); captured.hidden = false; }
        else { captured.hidden = true; }
      }
    }
    if (pinned) pre.scrollTop = pre.scrollHeight;
  }

  function showAgentMailError(msg) {
    var box = byId('agent-mail-err'); if (!box) return;
    box.textContent = msg || 'mail failed';
    box.hidden = false;
    box.scrollIntoView({ block: 'nearest' });
  }

  // =========================================================================
  // TelemetryViewModel — the eighth view (route "telemetry", #580 W5).
  //
  // Registers NO timer. Decision 9: on-demand plus an explicit Refresh, no auto-poll and no
  // auto-retry against a rendered dark state — this panel makes the heaviest requests against a
  // routinely-dead upstream, and every fetch is a process spawn.
  //
  // All three reads are dispatched CONCURRENTLY. The obvious reading — "status first, it is the
  // fast local one" — is backwards: the status handler's budget is 35s because the CLI probes three
  // signals sequentially at a 10s ceiling each, while report is 5s and usage 15s. Status is the
  // SLOWEST read, and it is slowest precisely when the backend is dead, which is the case this
  // panel exists to serve. Chaining would blank the view for half a minute.
  //
  // Every pane reads the report. The usage payload is fetched for the banner's backend lines only.
  // =========================================================================
  var TEL_REASON_LABELS = {
    transcript_expired: 'not measurable: its transcript is no longer on the host',
    no_opening: 'not measurable: its opening was never recorded',
    opened_before_recording: 'covers this step only from when recording was turned on',
    unverified_shape: 'measured on a transcript shape this release does not know',
    forced_horizon: 'unverified: settled at the time limit before all of its records were written',
    transcript_not_found: 'not measured yet: its transcript was not found from this process',
    history_expired: 'no figure: its cost record was deleted with history older than 13 months'
  };

  var TEL_STATE_LABELS = {
    exact: 'exact',
    settling: "settling: can still grow until the step's grading is in",
    open: 'open',
    before_upgrade: 'recorded before the upgrade',
    partial: 'partial: part of it covers its step only from when recording was turned on',
    unverified: 'unverified: part of it was settled without proof that every record was complete, or on a shape this release does not know',
    unmeasured: 'incomplete: part of it has no figure'
  };

  var TEL_PART_WORDS = { own: 'own work', subagent: 'sub-agents', nested: 'nested sessions', grading: 'grading' };

  var TEL_RUNLINE_WORDS = { before_first_step: 'before the first step', between_steps: 'between steps', after_last_step: 'after the last step', improvement: 'improvement session' };

  var TelemetryViewModel = {
    seq: 0,            // monotonic request token; a response from an older seq is dropped
    status: null,      // last successful StateDTO
    report: null,      // last successful ReportDTO
    usage: null,       // last successful UsageDTO
    statusFail: '',    // relay/transport failure text, per pane — never blanks the pane
    reportFail: '',
    usageFail: '',
    filterFail: '',    // a 400 from the filter validators, or a from/to value that is not a date
    receivedAt: 0,     // Date.now() at the most recent successful receipt
    agent: '',
    instance: '',
    model: '',
    step: '',
    since: '',         // the UTC instants sent, exactly as sent; '' is no bound
    until: '',
    preset: 'all',
    olderAf: false,
    options: null,

    activate: function () {
      showTelemetry();
      renderTelemetry();                       // paint the shell synchronously, before any fetch
      return this.refresh();
    },

    refresh: function () {
      var self = this;
      this.seq += 1;
      var mine = this.seq;

      var fresh = function (env, kind) {
        if (self.seq !== mine) { return null; }   // a newer refresh won; drop this response
        if (!env || env.ok !== true) {
          if (env && env._status === 400) { self.filterFail = env.message || 'the filter was rejected'; }
          self[kind] = env && env.message ? env.message : 'the telemetry command could not be read; see the console log';
          return null;
        }
        self[kind] = '';
        self.receivedAt = Date.now();
        return env.data || null;
      };

      this.filterFail = '';
      var s = API.get('/api/telemetry').then(function (env) {
        var d = fresh(env, 'statusFail'); if (d) { self.status = d; }
        renderTelemetry();
      }, function () { if (self.seq === mine) { self.statusFail = 'the console could not reach its own telemetry route'; renderTelemetry(); } });

      var r = API.get('/api/telemetry/report' + telQuery([['agent', this.agent], ['instance', this.instance], ['model', this.model], ['step', this.step], ['since', this.since], ['until', this.until]])).then(function (env) {
        var d = fresh(env, 'reportFail');
        if (d) {
          self.report = d;
          // A 400, a relay failure and an error envelope carry no filters key either, and none of
          // them is an older af — so only a fresh, non-error report may decide the options and the
          // older-af flag.
          if (d.state !== 'error') {
            if ('filters' in d) {
              self.options = d.filters.options;
              self.olderAf = false;
            } else {
              // An older af refuses the four new flags. Sending them again would turn every refresh
              // into a relay failure, and this branch would never be reached again.
              self.olderAf = true;
              self.model = '';
              self.step = '';
              self.since = '';
              self.until = '';
              self.preset = 'all';
              self.freezeOptions(d);
            }
          }
        }
        renderTelemetry();
      }, function () { if (self.seq === mine) { self.reportFail = 'the console could not reach its own telemetry route'; renderTelemetry(); } });

      var u = API.get('/api/telemetry/usage' + telQuery([['agent', this.agent], ['instance', this.instance]])).then(function (env) {
        var d = fresh(env, 'usageFail'); if (d) { self.usage = d; }
        renderTelemetry();
      }, function () { if (self.seq === mine) { self.usageFail = 'the console could not reach its own telemetry route'; renderTelemetry(); } });

      return Promise.all([s, r, u]);
    },

    // The older-af fallback: an af with no filter options gets its agent and run lists from the
    // rows of the last UNFILTERED response. Once a filter is applied the response only contains
    // that filter's values, so deriving options from it would collapse the list to the single
    // selected entry.
    freezeOptions: function (rep) {
      if (this.agent || this.instance) { return; }
      var agents = [], runs = [];
      (rep.rows || []).forEach(function (row) {
        if (row.agent && agents.indexOf(row.agent) < 0) { agents.push(row.agent); }
        if (row.instance_id && runs.indexOf(row.instance_id) < 0) { runs.push(row.instance_id); }
      });
      this.options = { agents: agents.sort(), runs: runs.sort() };
    },

    // patch is null when a typed from/to value is not a date: nothing is sent, and the filter line
    // says why.
    setFilter: function (patch) {
      var self = this;
      if (patch === null) {
        this.filterFail = 'the from/to time is not a valid date';
        renderTelemetry();
        return Promise.resolve();
      }
      Object.keys(patch).forEach(function (k) { self[k] = patch[k]; });
      return this.refresh();
    },

    // The one place a preset reads the clock. Both instants come from that one reading, Refresh
    // re-sends them unchanged, and choosing the preset again re-anchors it.
    choosePreset: function (id) {
      var range = telPresetRange(id, Date.now());
      this.since = range.since;
      this.until = range.until;
      this.preset = id;
      return this.refresh();
    }
  };

  function telQuery(pairs) {
    var parts = [];
    pairs.forEach(function (p) {
      if (p[1] !== '') { parts.push(p[0] + '=' + encodeURIComponent(p[1])); }
    });
    return parts.length === 0 ? '' : '?' + parts.join('&');
  }

  function telPresetRange(preset, nowMs) {
    var day = 86400000;
    var spans = { '24h': day, '7d': 7 * day, '30d': 30 * day };
    if (preset === 'all' || !spans.hasOwnProperty(preset)) { return { since: '', until: '' }; }
    return { since: new Date(nowMs - spans[preset]).toISOString(), until: new Date(nowMs).toISOString() };
  }

  // A datetime-local value is the browser's local wall time; the request carries the UTC instant.
  function telInstantPatch(key, local) {
    var patch = { preset: 'custom' };
    if (local === '') { patch[key] = ''; return patch; }
    var d = new Date(local);
    if (isNaN(d.getTime())) { return null; }
    patch[key] = d.toISOString();
    return patch;
  }

  // Shows a sent instant in the browser's zone, to the minute, without rewriting what is sent.
  function telLocalInput(iso) {
    if (iso === '') { return ''; }
    var d = new Date(iso);
    if (isNaN(d.getTime())) { return ''; }
    var pad = function (n) { return (n < 10 ? '0' : '') + String(n); };
    return String(d.getFullYear()) + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function telOlderAf(vm) {
    return vm.reportFail === '' && !!vm.report && vm.report.state !== 'error' && vm.olderAf === true;
  }

  function telStateLabel(cost) {
    if (cost.reason !== null && cost.reason !== undefined) {
      if (TEL_REASON_LABELS.hasOwnProperty(cost.reason)) { return TEL_REASON_LABELS[cost.reason]; }
      return cost.state + ' (reason ' + cost.reason + ')';
    }
    return TEL_STATE_LABELS.hasOwnProperty(cost.state) ? TEL_STATE_LABELS[cost.state] : cost.state;
  }

  // The dollar figure is the payload's string, printed as given. A figure with an unpriced part has
  // no sum at all: a partial dollar amount would read as the whole.
  function telUSD(fig, names) {
    if (fig.usd !== null) { return '$' + fig.usd; }
    if (fig.rate_state === 'no_rate') { return fig.via_gateway ? 'no rate: ran through a gateway' : 'no rate'; }
    if (fig.rate_state === 'partial') {
      var why = names.length > 0 ? names.map(function (m) { return 'no rate for ' + m; }).join(', ') : 'part of it has no rate';
      return 'no sum: ' + why + (fig.via_gateway ? '; ran through a gateway' : '');
    }
    return '—';
  }

  // The models a partial figure can name: its entries that have no rate and did not run through a
  // gateway (a gateway's own wording is carried by telUSD).
  function telUnpriced(entries) {
    var names = [];
    (entries || []).forEach(function (e) {
      if (e.rate_state === 'no_rate' && !e.via_gateway && names.indexOf(e.reported_model) < 0) { names.push(e.reported_model); }
    });
    return names;
  }

  function telAsOfTag(fig, rates) {
    if (!fig || fig.after_as_of !== true) { return ''; }
    return '; priced at the rates of ' + (rates && rates.as_of ? rates.as_of : 'an unknown date') + '; made after them';
  }

  function telNum(n) {
    return n === null || n === undefined ? '—' : String(n);
  }

  // One figure's token cells, in the order every cost table uses: In, Out, Cache read, Cache write,
  // Requests. Each pane writes the dollar cell beside them itself. A null figure prints "—" in each,
  // never a zero.
  function telTokenCells(tr, fig) {
    ['in_tokens', 'out_tokens', 'cache_read_tokens', 'cache_write_tokens', 'requests'].forEach(function (k) {
      tr.appendChild(el('td', '', fig === null ? '—' : telNum(fig[k])));
    });
  }

  function telFigText(fig, names) {
    return 'in ' + telNum(fig.in_tokens) + ' · out ' + telNum(fig.out_tokens) + ' · cache read ' + telNum(fig.cache_read_tokens)
      + ' · cache write ' + telNum(fig.cache_write_tokens) + ' · ' + telNum(fig.requests) + ' requests · ' + telUSD(fig, names);
  }

  function telHead(table, headings) {
    var head = el('tr');
    headings.forEach(function (h) { head.appendChild(el('th', '', h)); });
    table.appendChild(head);
  }

  // decisions.md D29 (escalated): the date figures are exact from is each agent's oldest retained
  // cost record — the first settle after the upgrade. No minimum is taken across agents.
  function telExactFrom(cov) {
    var dates = [];
    (cov.retention || []).forEach(function (r) {
      if (r.cost && r.cost.oldest_retained_ts !== null && r.cost.oldest_retained_ts !== undefined) { dates.push(r.agent + ': ' + r.cost.oldest_retained_ts); }
    });
    return dates.length > 0 ? dates.join('; ') : 'no step has been settled since the upgrade yet';
  }

  function telCoverSince(cov) {
    if (cov && cov.oldest_retained_ts) { return 'figures cover records since ' + cov.oldest_retained_ts; }
    return 'figures cover records since — no record is retained yet';
  }

  function telRangeText(vm) {
    if (vm.since === '' && vm.until === '') {
      var cov = vm.report && vm.report.coverage;
      if (!cov) { return 'all retained records'; }
      return cov.oldest_retained_ts ? 'all retained records, since ' + cov.oldest_retained_ts : 'all retained records (none retained yet)';
    }
    return (vm.since || 'the oldest record') + ' to ' + (vm.until || 'now');
  }

  // sev distinguishes a MEASURED failure from a state that was never measured and from a positive
  // verdict. Collapsing the three would put "we looked and it is broken" and "we never looked" in
  // the same visual bucket, which is the whole distinction this panel exists to preserve.
  function telLine(host, text, next, sev) {
    var wrap = el('div', 'tel-line' + (sev ? ' tel-sev-' + sev : ''));
    wrap.appendChild(el('p', 'tel-line-what', text));
    if (next) { wrap.appendChild(el('p', 'tel-line-next', next)); }
    host.appendChild(wrap);
  }

  // renderTelemetryBanner emits the banner STACK: one line per degraded axis, in the fixed order
  // installed -> recording -> backend. n degraded axes produce n lines, so all eight combinations of
  // the axis space render distinctly with no combinatorial UI.
  function renderTelemetryBanner(vm) {
    var host = byId('tel-banner'); if (!host) return;
    host.innerHTML = '';
    var status = vm.status;

    if (vm.statusFail) {
      telLine(host, "The console could not read this factory's telemetry status: " + vm.statusFail,
        'Nothing was measured, so no state below is a verdict. Check the console log.', 'unknown');
      return;
    }
    if (!status) { telLine(host, 'Reading telemetry status…', 'The status probe can take up to 35 seconds when the backend is unreachable.', 'unknown'); return; }

    // The error envelope is a different key set entirely — {v, state, error} with no axes at all.
    // Reading installed/recording/backend off it would silently render "not installed".
    if (status.state === 'error') {
      telLine(host, "The console could not read this factory's telemetry: " + (status.error || 'the factory could not be resolved'),
        'Run the console from inside an agentfactory workspace.', 'unknown');
      return;
    }

    var inst = status.installed || {};
    var degradedInstalled = !inst.present || !inst.valid || inst.endpoint === '';
    if (degradedInstalled) {
      if (!inst.present) {
        // The CLI's clause is a conditional future ("will be recorded"), and it is emitted only from
        // the `af telemetry on` branch. Restating it in the present tense here would assert local
        // recording in the default state, one line above the "Recording is off" line that
        // contradicts it.
        telLine(host, 'Telemetry is not configured: no telemetry.json found — step timing is recorded locally only while recording is on.',
          'Next: run quickstart.sh with telemetry or create .agentfactory/telemetry.json to export.');
      } else if (!inst.valid) {
        telLine(host, 'The telemetry configuration could not be read.',
          'Next: run quickstart.sh with telemetry or create .agentfactory/telemetry.json to export.');
      } else {
        telLine(host, 'No endpoint is configured in .agentfactory/telemetry.json — there is nothing to query.',
          'Next: run quickstart.sh with telemetry or create .agentfactory/telemetry.json to export.');
      }
    }

    var recording = status.recording || {};
    if (recording.enabled === false) {
      telLine(host, 'Recording is off — this is the current recording state, and existing records remain readable below.',
        'Turn it back on with: af telemetry on');
    }

    // Is the configured address one this factory can actually supervise? ensureTelemetryBackend
    // declines any non-loopback endpoint outright (internal/cmd/telemetry_backend.go:29-33), so
    // this predicate decides which recoveries the panel may honestly offer below. Computed here,
    // above the backend axis, because the axis needs it; the external-endpoint leaf further down
    // reads the same two values rather than deriving them a second time.
    //
    // The host test is anchored so a name that merely CONTAINS a loopback spelling —
    // //localhost.evil.com — is not read as loopback, which would restore exactly the false
    // promise this gate exists to remove. It stays narrower than Go's IsLoopbackEndpoint in the
    // other direction (127.0.0.2 is loopback to Go, not to this test): erring toward withholding
    // a promise is the safe direction, erring toward making one is not.
    var ep = inst.endpoint || '';
    var loopback = (function () {
      // Read the AUTHORITY and compare the whole host. Anything looser is a substring match on
      // a URL, and a URL has many places a loopback spelling can appear without being the host:
      // //localhost.evil.com is a different site, and /api?redir=//localhost is a query value.
      // Both would otherwise be told a local backend will be relaunched for them.
      var at = ep.indexOf('//');
      if (at < 0) { return false; }
      var rest = ep.slice(at + 2);
      var end = rest.length;
      ['/', '?', '#'].forEach(function (c) {
        var i = rest.indexOf(c);
        if (i >= 0 && i < end) { end = i; }
      });
      var host = rest.slice(0, end);
      var creds = host.lastIndexOf('@');
      if (creds >= 0) { host = host.slice(creds + 1); }
      if (host.charAt(0) === '[') {
        var close = host.indexOf(']');
        if (close >= 0) { host = host.slice(0, close + 1); }
      } else {
        var port = host.indexOf(':');
        if (port >= 0) { host = host.slice(0, port); }
      }
      // The whole 127/8 block, not just 127.0.0.1: config.IsLoopbackEndpoint defers to Go's
      // net.IP.IsLoopback (internal/config/endpoint.go:23-35), so the guard DOES supervise
      // 127.0.0.2. Reading that as remote would make the other arm's sentence — "this factory
      // does not start or supervise a backend at the address you configured" — positively
      // false, which is worse than the withheld promise it replaced.
      if (host === 'localhost' || host === '[::1]' || host === '127.0.0.1') { return true; }
      var v4 = host.split('.');
      return v4.length === 4 && v4[0] === '127' && v4.every(function (part) {
        return part !== '' && String(Number(part)) === part && Number(part) >= 0 && Number(part) <= 255;
      });
    })();

    // Backend axis, three-valued. probed:false means no measurement was taken — rendering that as
    // healthy would assert a measurement that never happened.
    var backend = status.backend || {};
    if (backend.probed === true) {
      // The recovery on offer depends on whether anything in this factory owns this address.
      // Promising an automatic relaunch for a company collector would tell the operator to wait
      // ~30s for an attempt the guard returns from on every af up and every watchdog tick,
      // forever — and the bash -l fallback would start a LOCAL backend that is not the endpoint
      // they configured. The loopback arm still cannot promise the relaunch script EXISTS (a
      // --no-telemetry install never wrote one, and no field in the status payload carries that
      // fact), so it states its condition rather than asserting the outcome.
      var backendDownNext = loopback
        ? 'Next: af up (or the next watchdog tick, within ~30s) relaunches it automatically, '
          + 'provided the recording gate is on and this factory installed the bundled backend. '
          + 'If it is still down after that, start a login shell (bash -l) as a manual fallback '
          + '— the same guard runs there too. If the session is alive but unresponsive, '
          + 'tmux attach -t telemetry, but only if tmux has-session -t telemetry succeeds.'
        : 'Next: this factory does not start or supervise a backend at the address you '
          + 'configured — af up and the watchdog only tend the bundled one on this machine, and '
          + 'bash -l would start that local backend instead of reaching yours. Check that the '
          + 'configured address is up and reachable from here.';
      // Correlated-failure dedup (contributing gap #7): connection-refused on every signal is ONE
      // upstream fact (the backend is down), not three independent ones — collapsing it to one line
      // keeps one remedy on screen instead of N copies of it.
      // Per-signal lines stay for any MIXED combination, which is the case the per-signal design
      // was built for and the only shape where each line still carries distinct information.
      var allRefused = (backend.signals || []).length > 0
        && (backend.signals || []).every(function (sig) { return sig.status === 0; });
      if (allRefused) {
        // One remedy instead of N — but the CAUSES stay. status === 0 is what probeOne leaves
        // whenever the request never completed, which covers DNS failure, i/o timeout and TLS
        // rejection as well as connection refused; naming any one of them here would assert a
        // cause the panel never measured. Each Summary() already says what actually happened,
        // and the count and labels come from the payload — Probe returns one entry per address
        // (1 + len(nativeSignalPaths)), so a fourth would make a hardcoded "three" a lie.
        telLine(host, 'The backend is unreachable — every address failed: '
          + (backend.signals || [])
            .map(function (sig) { return sig.summary; })
            // The payload always carries a summary (Summary() is never empty and the DTO has
            // no omitempty), so this only guards the degenerate case — but a dangling "; ; "
            // in the middle of the one line an operator gets is worse than a shorter list.
            .filter(function (summary) { return summary; })
            .join('; ') + '.',
          backendDownNext);
      } else {
        (backend.signals || []).forEach(function (sig) {
          if (sig.ok) { return; }
          var next;
          if (sig.status === 401 || sig.status === 403) {
            next = 'Check .agentfactory/secrets/telemetry.root, or re-run the quickstart credential step.';
          } else if (sig.status === 404) {
            next = 'Check that the configured endpoint ends in /api/default.';
          } else if (sig.status === 0) {
            next = backendDownNext;
          } else {
            next = 'The backend refused the data; read the backend\'s own log.';
          }
          telLine(host, sig.summary, next);
        });
      }
    } else if (status.unprobed_cause) {
      telLine(host, 'The backend was not probed: ' + status.unprobed_cause,
        'Check .agentfactory/secrets/telemetry.root, or re-run the quickstart credential step.', 'unknown');
    }

    // External endpoint: non-loopback AND the usage query failed. The AND is load-bearing — a
    // working remote backend must render as healthy, not as unsupported. The test is on the ADDRESS
    // only, which is all the panel knows; it makes no claim about what is running there. The port is
    // not compared (the seed's port is a variable) and no path is required (an external OTLP stack
    // legitimately uses a different one). Nothing here fingerprints the backend.
    var usage = vm.usage;
    var usageBroken = usage && usage.state !== 'ok' && usage.state !== 'not_installed';
    if (ep !== '' && !loopback && usageBroken) {
      telLine(host, "The console's telemetry views expect the bundled backend; your endpoint is external, which may be why this query failed.",
        "Next: Token usage and session metrics are read from local records; use that backend's own UI for its dashboards.", 'unknown');
    }

    // Healthy-empty is a banner-level verdict, and "healthy" means NO axis emitted a line — not
    // merely that a probe ran. Reading it off backend.probed would print "everything is wired"
    // directly beneath a 404. Counting what the axes above actually emitted is the only reading that
    // cannot drift from them.
    var axisLines = host.children.length;
    var rep = vm.report;
    var st = (rep && rep.stats) || {};
    // DroppedUnexported is a SUBSET of Dropped (internal/telemetry/store.go:56-64), so testing it
    // separately would be redundant; it is carried in the sentence, not in the predicate.
    var lossy = st.malformed > 0 || st.dropped > 0;
    // Truthiness, not !== '': a view model without the newer filter fields must not read as filtered.
    var filtered = !!(vm.agent || vm.instance || vm.model || vm.step || vm.since || vm.until);
    if (axisLines === 0 && rep && (rep.rows || []).length === 0 && !lossy && !filtered) {
      telLine(host, "No step records yet. Enable telemetry with 'af telemetry on' and run a formula.",
        'Everything is wired — this factory simply has not recorded a step yet.', 'ok');
    }
    if (lossy) {
      // The integers, never a stand-in. A fabricated "some" here would contradict the exact counts
      // the steps pane prints from the same payload, on the same screen.
      telLine(host, st.malformed + ' unreadable lines skipped; ' + st.dropped + ' records dropped (' + st.dropped_unexported + ' never reached a backend).',
        'Records exist that could not be read — this is not an empty factory.');
    }

    if (!host.firstChild) {
      telLine(host, 'Telemetry is installed, recording, and every backend signal answered.',
        'Nothing to act on.', 'ok');
    }
  }

  // renderTelemetrySteps renders one row per step, each with its own settled cost and cost state.
  // Its figures are the row's cost — never the flat at-close keys, which are taken inside af done
  // and are not the settled figure.
  function renderTelemetrySteps(vm) {
    var host = byId('tel-steps'); if (!host) return;
    var note = byId('tel-steps-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }

    if (vm.reportFail) {
      host.appendChild(el('p', 'tel-empty', 'The console could not read the step timings: ' + vm.reportFail));
      if (note) { note.textContent = 'The last reading, if any, is unchanged. Nothing was re-measured.'; }
      return;
    }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Step timings still loading…')); return; }
    if (rep.state === 'error') {
      host.appendChild(el('p', 'tel-empty', 'The console could not read this factory\'s telemetry: ' + (rep.error || 'the factory could not be resolved')));
      return;
    }

    // A row with no kind is an older af's step row. Only kind step is listed: the run_line row's
    // cost is its run line's, which Token usage lists.
    var rows = (rep.rows || []).filter(function (r) { return !('kind' in r) || r.kind === 'step'; });
    var rst = rep.stats || {};
    var cov = rep.coverage || {};
    // Loss is reported BEFORE the empty check, never after it — a log whose every line is corrupt
    // renders no rows, and "no records yet" is exactly the wrong thing to tell an operator whose
    // records exist and cannot be read. DroppedUnexported is a SUBSET of Dropped
    // (internal/telemetry/store.go:56-64), so it is reported in the sentence, not tested separately.
    var lost = rst.malformed > 0 || rst.dropped > 0;
    if (lost) {
      host.appendChild(el('p', 'tel-empty', rst.malformed + ' unreadable lines skipped; ' + rst.dropped + ' records dropped (' + rst.dropped_unexported + ' never reached a backend).'));
    }
    if (rep.state === 'degraded' && cov.read_finished === false && cov.roster_read === true) {
      host.appendChild(el('p', 'tel-note', 'This read was cut short by its time or size budget; the figures below cover part of the records.'));
    }
    var filtered = !!(vm.agent || vm.instance || vm.model || vm.step || vm.since || vm.until);
    if (rows.length === 0) {
      if (lost) {
        host.appendChild(el('p', 'tel-empty', 'No readable step records — this is not an empty factory. The records above could not be read.'));
      } else if (filtered) {
        host.appendChild(el('p', 'tel-empty', 'No step records match the filters you applied (agent "' + (vm.agent || 'any') + '", model "' + (vm.model || 'any') + '", run "' + (vm.instance || 'any') + '", step "' + (vm.step || 'any') + '", range ' + telRangeText(vm) + ').'));
      } else {
        host.appendChild(el('p', 'tel-empty', "No step records yet. Enable telemetry with 'af telemetry on' and run a formula."));
      }
      return;
    }

    var table = el('table', 'tel-table');
    telHead(table, ['Agent', 'Step', 'Status', 'Duration', 'Model', 'Configured profile', 'In', 'Out', 'Cache read', 'Cache write', 'Requests', 'List-price equivalent (USD)', 'Cost state']);
    rows.forEach(function (r) {
      var tr = el('tr', 'tel-step-row');
      tr.appendChild(el('td', '', r.agent));
      tr.appendChild(el('td', '', r.step));
      tr.appendChild(el('td', '', r.status));
      // INTERRUPTED is an OPEN row that the recovery funnel explained, not a closed one: the join
      // says why the step stopped being worked on, it never records an end. So it carries
      // elapsed-so-far exactly as 'open' does, and dropping the qualifier here would present a
      // figure nothing measured as a recorded duration.
      tr.appendChild(el('td', '', r.status === 'open' || r.status === 'INTERRUPTED'
        ? formatMs(r.duration_ms) + ' so far'
        : formatMs(r.duration_ms)));
      tr.appendChild(el('td', '', (r.models || []).length > 0 ? r.models.join(', ') : '—'));
      // An older af's row has no profile key; its model key is the same datum under the old name.
      tr.appendChild(el('td', '', 'profile' in r ? (r.profile === null ? '—' : r.profile) : (r.model ? r.model : '—')));
      if (!r.cost) {
        var none = el('td', 'tel-state tel-unknown', 'this af reports no cost');
        none.colSpan = 7;
        tr.appendChild(none);
        table.appendChild(tr);
        return;
      }
      var t = r.cost.total;
      telTokenCells(tr, t);
      tr.appendChild(el('td', 'tel-usd', t === null ? '—' : telUSD(t, telUnpriced(r.cost.parts))));
      var label = telStateLabel(r.cost) + telAsOfTag(t, rep.rates);
      var cell = el('td', 'tel-state');
      if (r.cost.parts.length > 0) {
        var det = el('details');
        det.appendChild(el('summary', '', label));
        r.cost.parts.forEach(function (p) {
          det.appendChild(el('div', 'tel-part', TEL_PART_WORDS[p.part] + ' · ' + p.reported_model + ' · ' + telFigText(p, [])));
        });
        cell.appendChild(det);
      } else {
        cell.textContent = label;
      }
      tr.appendChild(cell);
      table.appendChild(tr);
    });
    host.appendChild(table);
    if (note) { note.textContent = "list-price equivalent at the provider's published rates as of " + (rep.rates && rep.rates.as_of ? rep.rates.as_of : 'an unknown date') + '; not your bill'; }
  }

  // renderTelemetryBreakdowns renders the report's four breakdowns side by side. Every figure is
  // the payload's own: the browser sums nothing.
  function renderTelemetryBreakdowns(vm) {
    var host = byId('tel-breakdowns'); if (!host) return;
    var note = byId('tel-breakdowns-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }
    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read the breakdowns: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Breakdowns still loading…')); return; }
    if (rep.state === 'error') {
      host.appendChild(el('p', 'tel-empty', "The console could not read this factory's telemetry: " + (rep.error || 'the factory could not be resolved')));
      return;
    }
    if (telOlderAf(vm) || !rep.breakdowns) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost — see the note under the filters above.')); return; }

    var bd = rep.breakdowns;
    var cov = rep.coverage || {};
    if (rep.state === 'degraded' && cov.read_finished === false && cov.roster_read === true) {
      host.appendChild(el('p', 'tel-note', 'This read was cut short by its time or size budget; the figures below cover part of the records.'));
    }
    if (cov.before_upgrade_steps > 0) {
      host.appendChild(el('p', 'tel-meta', String(cov.before_upgrade_steps) + ' steps recorded before the upgrade are left out; figures are exact from ' + telExactFrom(cov)));
    }
    if (rep.totals) {
      host.appendChild(el('p', 'tel-meta', 'Total (' + telStateLabel(rep.totals) + telAsOfTag(rep.totals.total, rep.rates) + '): '
        + (rep.totals.total === null ? 'no figure' : telFigText(rep.totals.total, (rep.rates && rep.rates.no_rate_models) || [])) + '; ' + telCoverSince(cov)));
    } else {
      host.appendChild(el('p', 'tel-meta', telCoverSince(cov)));
    }
    if (bd.by_agent.length === 0) { host.appendChild(el('p', 'tel-empty', 'No cost figure in the selected range.')); return; }

    var figHeads = ['In', 'Out', 'Cache read', 'Cache write', 'Requests', 'List-price equivalent (USD)'];
    var grid = el('div', 'tel-bd-grid');

    var byAgent = el('table', 'tel-table tel-bd-agent');
    telHead(byAgent, ['Agent'].concat(figHeads, ['Active time', 'Sessions']));
    bd.by_agent.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.agent));
      telTokenCells(tr, e);
      tr.appendChild(el('td', 'tel-usd', telUSD(e, telUnpriced(e.models))));
      tr.appendChild(el('td', '', formatMs(e.active_ms)));
      tr.appendChild(el('td', '', telNum(e.pane_sessions)));
      byAgent.appendChild(tr);
    });

    var byModel = el('table', 'tel-table tel-bd-model');
    telHead(byModel, ['Model'].concat(figHeads, ['Active time']));
    bd.by_model.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.reported_model));
      telTokenCells(tr, e);
      tr.appendChild(el('td', 'tel-usd', telUSD(e, [])));
      tr.appendChild(el('td', '', formatMs(e.active_ms)));
      byModel.appendChild(tr);
    });

    // A run's lines are listed beneath it and are not summed into anything here: its total is the
    // payload's own.
    var byRun = el('table', 'tel-table tel-bd-run');
    telHead(byRun, ['Run'].concat(figHeads));
    bd.by_run.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.instance_id + ' (' + e.agent + ')'));
      telTokenCells(tr, e);
      tr.appendChild(el('td', 'tel-usd', telUSD(e, telUnpriced(e.models))));
      byRun.appendChild(tr);
      if (e.steps) {
        var st = el('tr', 'tel-bd-line');
        st.appendChild(el('td', '', 'steps'));
        telTokenCells(st, e.steps);
        st.appendChild(el('td', 'tel-usd', telUSD(e.steps, [])));
        byRun.appendChild(st);
      }
      (e.lines || []).forEach(function (l) {
        var ln = el('tr', 'tel-bd-line');
        ln.appendChild(el('td', '', TEL_RUNLINE_WORDS.hasOwnProperty(l.scope) ? TEL_RUNLINE_WORDS[l.scope] : l.scope));
        telTokenCells(ln, l);
        ln.appendChild(el('td', 'tel-usd', telUSD(l, [])));
        byRun.appendChild(ln);
      });
      if (e.grading) {
        var gr = el('tr', 'tel-bd-grading');
        gr.appendChild(el('td', '', 'grading'));
        telTokenCells(gr, e.grading);
        gr.appendChild(el('td', 'tel-usd', telUSD(e.grading, [])));
        byRun.appendChild(gr);
      }
    });

    var byStep = el('table', 'tel-table tel-bd-step');
    telHead(byStep, ['Step'].concat(figHeads, ['Wall clock']));
    bd.by_step.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.formula + '/' + e.step_label));
      telTokenCells(tr, e);
      tr.appendChild(el('td', 'tel-usd', telUSD(e, [])));
      tr.appendChild(el('td', '', formatMs(e.duration_ms) + ' (sum over ' + telNum(e.count) + ' closed steps)'));
      byStep.appendChild(tr);
    });

    grid.appendChild(byAgent);
    grid.appendChild(byModel);
    grid.appendChild(byRun);
    grid.appendChild(byStep);
    host.appendChild(grid);
    host.appendChild(el('p', 'tel-note', "Active time: working time summed over the agent's sessions, sub-agents, nested sessions and graders; idle excluded; can exceed elapsed time when sub-agents run in parallel"));
    if (note) { note.textContent = "list-price equivalent at the provider's published rates as of " + (rep.rates && rep.rates.as_of ? rep.rates.as_of : 'an unknown date') + '; not your bill'; }
  }

  // renderTelemetryTokens lists tokens and requests per part and reported model of every step row,
  // run line and unattributed worktree, then the report's own total.
  function renderTelemetryTokens(vm) {
    var host = byId('tel-tokens'); if (!host) return;
    var note = byId('tel-tokens-note');
    var win = byId('tel-window');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }
    if (win) { win.textContent = telRangeText(vm); }

    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read token usage: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Token usage still loading…')); return; }
    if (rep.state === 'error') {
      host.appendChild(el('p', 'tel-empty', "The console could not read this factory's telemetry: " + (rep.error || 'the factory could not be resolved')));
      return;
    }
    if (telOlderAf(vm) || !rep.totals) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost — see the note under the filters above.')); return; }
    if (note) { note.textContent = 'steps and run lines that closed in this range'; }

    var table = el('table', 'tel-table');
    telHead(table, ['Run', 'Agent', 'Step or run line', 'Part', 'Model', 'Configured profile', 'In', 'Out', 'Cache read', 'Cache write', 'Requests', 'List-price equivalent (USD)']);
    var lines = 0;
    var list = function (run, agent, scope, profile, cost) {
      if (!cost || cost.parts.length === 0) {
        var tr = el('tr', 'tel-tok-row');
        [run, agent, scope, cost ? telStateLabel(cost) : 'this af reports no cost', '—', profile].forEach(function (c) { tr.appendChild(el('td', '', c)); });
        telTokenCells(tr, null);
        tr.appendChild(el('td', 'tel-usd', '—'));
        table.appendChild(tr);
        lines += 1;
        return;
      }
      cost.parts.forEach(function (p) {
        var tr = el('tr', 'tel-tok-row');
        [run, agent, scope, TEL_PART_WORDS[p.part], p.reported_model, profile].forEach(function (c) { tr.appendChild(el('td', '', c)); });
        telTokenCells(tr, p);
        tr.appendChild(el('td', 'tel-usd', telUSD(p, [])));
        table.appendChild(tr);
        lines += 1;
      });
    };
    (rep.rows || []).filter(function (r) { return !('kind' in r) || r.kind === 'step'; }).forEach(function (r) {
      list(r.instance_id || '—', r.agent, r.step, r.profile === null || r.profile === undefined ? '—' : r.profile, r.cost);
    });
    (rep.run_lines || []).forEach(function (l) {
      list(l.instance_id || '—', l.agent, TEL_RUNLINE_WORDS.hasOwnProperty(l.scope) ? TEL_RUNLINE_WORDS[l.scope] : l.scope, '—', l.cost);
    });
    (rep.unattributed || []).forEach(function (u) {
      list('unattributed: ' + u.worktree, '—', '—', '—', u.cost);
    });
    if (lines === 0) { host.appendChild(el('p', 'tel-empty', 'No step or run line closed in the selected range.')); return; }

    var tot = el('tr', 'tel-total');
    var label = el('td', '', 'Total — ' + telStateLabel(rep.totals) + telAsOfTag(rep.totals.total, rep.rates) + '; ' + telCoverSince(rep.coverage));
    label.colSpan = 6;
    tot.appendChild(label);
    telTokenCells(tot, rep.totals.total);
    tot.appendChild(el('td', 'tel-usd', rep.totals.total === null ? '—' : telUSD(rep.totals.total, (rep.rates && rep.rates.no_rate_models) || [])));
    table.appendChild(tot);
    host.appendChild(table);
    host.appendChild(el('p', 'tel-note', "list-price equivalent at the provider's published rates as of " + (rep.rates && rep.rates.as_of ? rep.rates.as_of : 'an unknown date') + '; not your bill'));
  }

  // renderTelemetryMetrics renders the session metrics per agent and per run from the report's
  // breakdowns.
  function renderTelemetryMetrics(vm) {
    var host = byId('tel-metrics'); if (!host) return;
    var note = byId('tel-metrics-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }

    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read session metrics: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Session metrics still loading…')); return; }
    if (rep.state === 'error') {
      host.appendChild(el('p', 'tel-empty', "The console could not read this factory's telemetry: " + (rep.error || 'the factory could not be resolved')));
      return;
    }
    if (telOlderAf(vm) || !rep.breakdowns) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost — see the note under the filters above.')); return; }

    var bd = rep.breakdowns;
    var cov = rep.coverage || {};
    host.appendChild(el('p', 'tel-meta', telCoverSince(cov)));
    if (bd.by_agent.length === 0) {
      // "Nothing closed" and "everything closed before the upgrade" are different facts, and
      // neither is an idle factory.
      var sbs = cov.scopes_by_state || {};
      var closed = ['exact', 'settling', 'before_upgrade', 'partial', 'unverified', 'unmeasured'].filter(function (k) { return sbs[k] > 0; });
      if (closed.length === 0) {
        host.appendChild(el('p', 'tel-empty', 'No step closed in the selected range'));
      } else if (closed.length === 1 && closed[0] === 'before_upgrade') {
        host.appendChild(el('p', 'tel-empty', 'Every step in this range was recorded before the upgrade; figures are exact from ' + telExactFrom(cov)));
      } else {
        var nf = cov.no_figure_by_reason || {};
        var why = Object.keys(nf).filter(function (k) { return nf[k] > 0; }).map(function (k) {
          return (TEL_REASON_LABELS.hasOwnProperty(k) ? TEL_REASON_LABELS[k] : k) + ' (' + String(nf[k]) + ')';
        });
        host.appendChild(el('p', 'tel-empty', 'No step in this range has a figure yet' + (why.length > 0 ? ': ' + why.join('; ') : '.')));
      }
      return;
    }

    [['Agent', bd.by_agent], ['Run', bd.by_run]].forEach(function (group) {
      var table = el('table', 'tel-table');
      telHead(table, [group[0], 'Pane sessions', 'Nested sessions', 'Grader runs', 'Active time', 'In', 'Out', 'Cache read', 'Cache write', 'Requests', 'List-price equivalent (USD)']);
      group[1].forEach(function (e) {
        var tr = el('tr', 'tel-met-row');
        tr.appendChild(el('td', '', e.instance_id ? e.instance_id + ' (' + e.agent + ')' : e.agent));
        tr.appendChild(el('td', '', telNum(e.pane_sessions)));
        tr.appendChild(el('td', '', telNum(e.nested_sessions)));
        tr.appendChild(el('td', '', e.grader_runs === null ? 'unknown' : telNum(e.grader_runs)));
        tr.appendChild(el('td', '', formatMs(e.active_ms)));
        telTokenCells(tr, e);
        tr.appendChild(el('td', 'tel-usd', telUSD(e, telUnpriced(e.models))));
        table.appendChild(tr);
        (e.models || []).forEach(function (m) {
          var mr = el('tr', 'tel-model-row');
          mr.appendChild(el('td', '', 'Model'));
          var name = el('td', '', m.reported_model);
          name.colSpan = 4;
          mr.appendChild(name);
          telTokenCells(mr, m);
          mr.appendChild(el('td', 'tel-usd', telUSD(m, [])));
          table.appendChild(mr);
        });
      });
      host.appendChild(table);
    });
    host.appendChild(el('p', 'tel-note', "Active time: working time summed over the agent's sessions, sub-agents, nested sessions and graders; idle excluded; can exceed elapsed time when sub-agents run in parallel"));
    if (note) { note.textContent = "list-price equivalent at the provider's published rates as of " + (rep.rates && rep.rates.as_of ? rep.rates.as_of : 'an unknown date') + '; not your bill'; }
  }

  function formatMs(ms) {
    if (typeof ms !== 'number') { return 'unknown'; }
    if (ms < 1000) { return ms + 'ms'; }
    return (ms / 1000).toFixed(1) + 's';
  }

  function renderTelemetryChrome(vm) {
    var fresh = byId('tel-fresh');
    if (fresh) {
      // An ABSOLUTE stamp. A relative one ("12s ago") would need a timer to stay true, and this
      // panel registers none — it would freeze at its first value and quietly lie from then on.
      fresh.textContent = vm.receivedAt ? ('updated at ' + new Date(vm.receivedAt).toLocaleTimeString()) : 'not loaded yet';
    }
    var ep = byId('tel-endpoint');
    if (ep) {
      var inst = (vm.status && vm.status.installed) || null;
      ep.textContent = inst && inst.endpoint ? inst.endpoint : 'none configured';
    }
    var gate = byId('tel-gate');
    if (gate) {
      var rec = vm.status && vm.status.recording;
      var state = !rec ? 'not read yet' : (rec.enabled ? 'on' : 'off');
      gate.textContent = 'Current recording state (the gate): ' + state
        + '. The startup default is a separate artifact — the telemetry key in startup.json — and the two can legitimately differ.';
    }
    var err = byId('tel-filter-err');
    if (err) {
      err.textContent = vm.filterFail;
      err.hidden = !vm.filterFail;
    }
    // The new controls stay off until a report has offered filter options: a flag sent to an older
    // af is refused, and the refusal would hide the very report that says the af is older. A later
    // 400, relay failure or error envelope does not turn them off again.
    var older = telOlderAf(vm);
    var live = !vm.olderAf && !!(vm.options && vm.options.steps);
    ['tel-model', 'tel-step', 'tel-since', 'tel-until', 'tel-range-24h', 'tel-range-7d', 'tel-range-30d', 'tel-range-all'].forEach(function (id) {
      var c = byId(id);
      if (c) { c.disabled = !live; }
    });
    var compat = byId('tel-compat');
    if (compat) {
      compat.hidden = !older;
      compat.textContent = older ? 'This af is older than the console: it reports no filter options or cost figures, so the model, step and time-range filters are turned off. Upgrade af to use them.' : '';
    }
    var mn = byId('tel-model-note');
    if (mn) { mn.textContent = vm.model ? "A step matches when any of its requests reported this model; its figures then count only that model's requests, so a row shows less than the step's full total." : ''; }
    // A response that lands while the operator is typing a time must not overwrite the entry.
    var since = byId('tel-since');
    if (since && document.activeElement !== since) { since.value = telLocalInput(vm.since); }
    var until = byId('tel-until');
    if (until && document.activeElement !== until) { until.value = telLocalInput(vm.until); }
    telSyncOptions(vm);
  }

  function telSyncOptions(vm) {
    var opts = vm.options;
    if (!opts) { return; }
    telFillSelect(byId('tel-agent'), opts.agents, vm.agent, 'All agents');
    telFillSelect(byId('tel-instance'), opts.runs, vm.instance, 'All runs');
    if (opts.models) { telFillSelect(byId('tel-model'), opts.models, vm.model, 'All models'); }
    if (opts.steps) { telFillStepSelect(byId('tel-step'), opts.steps, opts.run_lines || [], vm.step); }
  }

  function telFillSelect(sel, values, current, allLabel) {
    if (!sel) { return; }
    sel.innerHTML = '';
    sel.appendChild(el('option', '', allLabel));
    sel.firstChild.value = '';
    var seen = false;
    values.forEach(function (v) {
      var o = el('option', '', v);
      o.value = v;
      if (v === current) { o.selected = true; seen = true; }
      sel.appendChild(o);
    });
    if (current && !seen) {
      var o = el('option', '', current + ' (unknown)');
      o.value = current;
      o.selected = true;
      sel.appendChild(o);
    }
  }

  // A step is selected by its formula/label value and shown by its title, with the value beside it
  // because two formulas can share a title.
  function telFillStepSelect(sel, steps, runLines, current) {
    if (!sel) { return; }
    sel.innerHTML = '';
    sel.appendChild(el('option', '', 'All steps'));
    sel.firstChild.value = '';
    var seen = false;
    steps.forEach(function (s) {
      var o = el('option', '', (s.title !== '' ? s.title : s.label) + ' (' + s.value + ')');
      o.value = s.value;
      if (s.value === current) { o.selected = true; seen = true; }
      sel.appendChild(o);
    });
    runLines.forEach(function (n) {
      var o = el('option', '', TEL_RUNLINE_WORDS.hasOwnProperty(n) ? TEL_RUNLINE_WORDS[n] : n);
      o.value = n;
      if (n === current) { o.selected = true; seen = true; }
      sel.appendChild(o);
    });
    if (current && !seen) {
      var u = el('option', '', current + ' (unknown)');
      u.value = current;
      u.selected = true;
      sel.appendChild(u);
    }
  }

  function renderTelemetry() {
    var vm = TelemetryViewModel;
    renderTelemetryChrome(vm);
    renderTelemetryBanner(vm);
    renderTelemetrySteps(vm);
    renderTelemetryBreakdowns(vm);
    renderTelemetryTokens(vm);
    renderTelemetryMetrics(vm);
  }

  // =========================================================================
  // DecisionsViewModel / DecisionViewModel — the Decisions tab (#822): the ledger that
  // `af decision list --json` reads, its sign wall, and the counter dialog that answers one decision.
  // =========================================================================
  var DECISION_VIEW_KEY = 'af-decisions-view';
  var DECISION_HORIZON_MIN = 480;
  var DECISION_SOURCES = ['MAIL', 'DOC', 'GATE', 'REVIEW'];
  var DECISION_SEGMENTS = ['open', 'rephrasing', 'decided'];
  var DECISION_LANDED = ['delivered', 'written', 'posted', 'acknowledged'];
  var DECISION_FOCUS_KEYS = [{ host: 'd-bands', attr: 'data-id' }, { host: 'd-tally', attr: 'data-tally' }];
  var dcTicks = 0;
  var dcSwept = false;

  var DecisionsViewModel = {
    ledgerState: 'loading',
    supervisor: null,
    decisions: [],
    decided: [],
    segment: 'open',
    filters: { halted: false, sources: [], location: '' },
    counts: { open: 0, halted: 0, rephrasing: 0, decided: 0, oldestMin: 0 },
    bands: [],
    navLabel: 'Decisions, loading',
    list: null,
    now: 0,
    offline: null,
    failure: '',
    inflight: null,
    superseded: false,
    // One read at a time: a slower af than the tick would otherwise pile reads up, each one
    // overtaken before it lands. An operator's read outranks the one out, which may predate their
    // Send, so that one is discarded and a fresh read follows it. The console's read budget
    // (server.go decisionsListBudget) is what keeps the one out from waiting forever.
    load: function (background) {
      var vm = this;
      if (!background && vm.ledgerState === 'unreadable') {
        vm.ledgerState = 'loading';
        vm.navLabel = dcNavLabel(vm);
        dcRender(false);
      }
      if (vm.inflight) {
        if (!background) vm.superseded = true;
        return vm.inflight;
      }
      vm.superseded = false;
      var settle = function () {
        vm.inflight = null;
        if (vm.superseded) return vm.load(false);
      };
      vm.inflight = API.get('/api/decisions', { background: background }).then(function (env) {
        if (!vm.superseded) dcApplyRead(env);
      }, function (err) {
        if (!vm.superseded) dcSetUnreadable('The console did not answer: ' + dcErrorText(err));
      }).catch(function (err) {
        dcSetUnreadable('This page could not show the decision list: ' + dcErrorText(err));
      }).then(settle, settle);
      return vm.inflight;
    },
    setSegment: function (segment) {
      if (DECISION_SEGMENTS.indexOf(segment) < 0) return;
      this.segment = segment;
      dcViewChanged();
    },
    toggleHalted: function () {
      this.filters.halted = !this.filters.halted;
      dcViewChanged();
    },
    toggleSource: function (kind) {
      if (DECISION_SOURCES.indexOf(kind) < 0) return;
      var at = this.filters.sources.indexOf(kind);
      if (at < 0) this.filters.sources.push(kind); else this.filters.sources.splice(at, 1);
      dcViewChanged();
    },
    setLocation: function (location) {
      if (location !== 'pr' && location !== 'branch') return;
      this.filters.location = this.filters.location === location ? '' : location;
      dcViewChanged();
    },
    clearFilters: function () {
      this.filters = { halted: false, sources: [], location: '' };
      dcViewChanged();
    },
    applyTally: function (key) {
      this.filters = { halted: key === 'halted', sources: [], location: '' };
      this.segment = key === 'decided' ? 'decided' : 'open';
      dcViewChanged();
    },
    open: function (id) { AppViewModel.navigate('decisions/' + id); }
  };

  var DecisionViewModel = {
    decision: null,
    mode: 'answer',
    choice: null,
    note: '',
    error: null,
    destination: '',
    rephrase: { asked: '', guidance: '' },
    lifecycle: [],
    pendingId: '',
    sending: false,
    reloadOnRead: false,
    activate: function (id) {
      this.pendingId = id;
      dcResolvePending();
    },
    choose: function (key) {
      this.choice = key;
      this.error = null;
      dcShowError();
    },
    send: function () {
      var vm = this, d = vm.decision;
      if (!d || vm.mode !== 'answer' || vm.sending) return Promise.resolve();
      vm.note = dcFieldValue('dc-note');
      var note = vm.note.trim();
      if (dcOptions(d).length && !vm.choice && !note) return dcRefuse('Pick an option, or write your answer in the note.', 'dc-note');
      if (!dcOptions(d).length && !note) return dcRefuse('Write your answer. This decision has no options to pick from.', 'dc-note');
      vm.error = null;
      dcShowError();
      vm.sending = true;
      return API.post('/api/decisions/' + encodeURIComponent(d.id) + '/answer', { choice: vm.choice || '', note: note }).then(function (env) {
        vm.sending = false;
        if (env && env.ok) {
          vm.mode = 'sent';
          dcRenderDialog();
          toast(dcQueued() ? 'Answer queued. It goes out when the supervisor starts.' : 'Answer sent to the supervisor.');
          dcFocus('dc-life-h');
          DecisionsViewModel.load(false);
          return;
        }
        dcWriteFailed(env);
      }, function (err) {
        vm.sending = false;
        vm.error = 'The console did not answer: ' + dcErrorText(err);
        dcShowError();
      });
    },
    openRephrase: function () {
      this.mode = 'rephrase';
      this.error = null;
      dcRenderDialog();
      dcFocus('dc-confuse');
    },
    cancelRephrase: function () {
      this.rephrase = { asked: dcFieldValue('dc-confuse'), guidance: dcFieldValue('dc-guide') };
      this.mode = 'answer';
      this.error = null;
      dcRenderDialog();
      dcFocus('dc-reph-open');
    },
    sendRephrase: function () {
      var vm = this, d = vm.decision;
      if (!d || vm.mode !== 'rephrase' || vm.sending) return Promise.resolve();
      vm.rephrase = { asked: dcFieldValue('dc-confuse'), guidance: dcFieldValue('dc-guide') };
      var asked = vm.rephrase.asked.trim(), guidance = vm.rephrase.guidance.trim();
      if (!asked) return dcRefuse('Say what is confusing, so the supervisor knows what to ask.', 'dc-confuse');
      vm.error = null;
      dcShowError();
      vm.sending = true;
      return API.post('/api/decisions/' + encodeURIComponent(d.id) + '/rephrase', { asked: asked, guidance: guidance }).then(function (env) {
        vm.sending = false;
        if (env && env.ok) {
          vm.rephrase = { asked: '', guidance: '' };
          vm.mode = 'answer';
          vm.reloadOnRead = true;
          dcRenderDialog();
          toast('Rephrase requested. The decision stays open until the supervisor brings it back restated.');
          DecisionsViewModel.load(false);
          return;
        }
        dcWriteFailed(env);
      }, function (err) {
        vm.sending = false;
        vm.error = 'The console did not answer: ' + dcErrorText(err);
        dcShowError();
      });
    },
    close: function () {
      var dlg = byId('dc');
      if (dlg && dlg.open && typeof dlg.close === 'function') { dlg.close(); return; }
      dcDialogClosed();
    }
  };

  // ---- reading the ledger ----
  function dcErrorText(err) {
    return String((err && err.message) || err || 'no reason given');
  }
  function dcIsObject(v) {
    return v !== null && typeof v === 'object' && !Array.isArray(v);
  }
  function dcObject(v) { return dcIsObject(v) ? v : {}; }
  function dcMinutes(base, iso) {
    var at = Date.parse(iso);
    if (base === null || isNaN(at)) return 0;
    return Math.max(0, Math.floor((base - at) / 60000));
  }
  function dcUnreadSources(sources) {
    var order = ['mail', 'branches', 'prs', 'agents'];
    var keys = Object.keys(dcObject(sources));
    return order.filter(function (k) { return keys.indexOf(k) >= 0; })
      .concat(keys.filter(function (k) { return order.indexOf(k) < 0; }))
      .filter(function (k) { return sources[k] !== 'ok'; });
  }
  function dcBacklogCount(backlog) {
    return (Number(backlog.mail) || 0) + (Number(backlog.branches) || 0) + (Number(backlog.bytes) || 0);
  }
  function dcApplyRead(env) {
    var vm = DecisionsViewModel;
    if (!env || env.ok !== true) {
      dcSetUnreadable(env && env.message ? String(env.message) : 'The console could not read the decision list.');
      return;
    }
    var data = env.data;
    if (!dcIsObject(data) || typeof data.state !== 'string') { dcSetUnreadable('The console’s answer is not a decision list.'); return; }
    if (data.state === 'error') { dcSetUnreadable(data.error ? String(data.error) : 'af decision list failed without saying why.'); return; }
    if (data.state !== 'ok') { dcSetUnreadable('The decision list’s state "' + data.state + '" is not one this page understands.'); return; }
    if (data.v !== 1) { dcSetUnreadable('The decision list’s version ' + JSON.stringify(data.v) + ' is not one this page understands.'); return; }
    if (!Array.isArray(data.open) || !Array.isArray(data.decided)) { dcSetUnreadable('The console’s answer is not a decision list.'); return; }
    var now = Date.parse(data.generated_at);
    if (isNaN(now)) { dcSetUnreadable('The decision list’s generated_at could not be read.'); return; }

    var sup = dcObject(data.supervisor), sweep = dcObject(sup.sweep);
    var sweepAt = sweep.at == null ? NaN : Date.parse(sweep.at);
    var swept = !isNaN(sweepAt);
    var integrity = Array.isArray(data.integrity) ? data.integrity : [];
    var unread = dcUnreadSources(sweep.sources);
    var backlog = dcObject(sweep.backlog);
    var cause = !sup.running ? 'stopped'
      : sup.recovery === 'halted' ? 'halted'
      : !swept ? 'never'
      : sweep.stale ? 'stale'
      : unread.length ? 'sources'
      : integrity.length ? 'integrity'
      : !data.open.length && dcBacklogCount(backlog) > 0 ? 'backlog'
      : '';
    vm.list = data;
    vm.now = now;
    vm.decisions = data.open;
    vm.decided = data.decided;
    vm.ledgerState = cause ? 'offline' : data.open.length ? 'ok' : 'empty';
    vm.offline = { cause: cause, unread: unread, integrity: integrity.length, backlog: backlog };
    // The supervisor's records stop at its last sweep, so an offline wall ages decisions to that sweep.
    var base = vm.ledgerState === 'offline' ? (swept ? sweepAt : null) : now;
    data.open.concat(data.decided).forEach(function (d) { d.ageMin = dcMinutes(base, d.raised_at); });
    var sinceSweep = swept ? dcMinutes(now, sweep.at) : null;
    vm.supervisor = {
      agent: sup.agent ? String(sup.agent) : 'supervisor',
      running: !!sup.running,
      recovery: sup.recovery ? String(sup.recovery) : 'none',
      liveness: sup.running ? 'online' : 'offline',
      lastSweepAt: swept ? String(sweep.at) : '',
      lastSweepMin: sinceSweep,
      lastSweepStaleMin: sinceSweep
    };
    vm.counts = {
      open: data.open.length,
      halted: data.open.filter(function (d) { return d.blocking === true; }).length,
      rephrasing: data.open.filter(function (d) { return d.status === 'rephrasing'; }).length,
      decided: data.decided.length,
      oldestMin: data.open.reduce(function (m, d) { return Math.max(m, d.ageMin); }, 0)
    };
    vm.failure = '';
    vm.navLabel = dcNavLabel(vm);
    dcCompute();
    dcRender(false);
    dcSyncDialog();
  }
  function dcSetUnreadable(message) {
    var vm = DecisionsViewModel;
    vm.ledgerState = 'unreadable';
    vm.failure = message;
    vm.navLabel = dcNavLabel(vm);
    dcCompute();
    dcRender(false);
  }
  function dcNavLabel(vm) {
    if (vm.ledgerState === 'loading') return 'Decisions, loading';
    if (vm.ledgerState === 'empty') return 'Decisions, none open';
    if (vm.ledgerState === 'ok') return 'Decisions, ' + vm.counts.open + ' open, ' + vm.counts.halted + ' halted';
    return 'Decisions, count unknown';
  }

  // ---- the segment, the filters and the bands they leave ----
  function dcViewChanged() {
    dcSaveView();
    dcCompute();
    dcRender(true);
  }
  function dcSaveView() {
    var vm = DecisionsViewModel;
    var saved = { segment: vm.segment, halted: vm.filters.halted, sources: vm.filters.sources, location: vm.filters.location };
    try { window.sessionStorage.setItem(DECISION_VIEW_KEY, JSON.stringify(saved)); } catch (e) { return; }
  }
  function dcRestoreView() {
    var saved = null;
    try { saved = JSON.parse(window.sessionStorage.getItem(DECISION_VIEW_KEY) || 'null'); } catch (e) { return; }
    if (!dcIsObject(saved)) return;
    var vm = DecisionsViewModel;
    vm.segment = DECISION_SEGMENTS.indexOf(saved.segment) >= 0 ? saved.segment : 'open';
    vm.filters = {
      halted: saved.halted === true,
      sources: (Array.isArray(saved.sources) ? saved.sources : []).filter(function (k) { return DECISION_SOURCES.indexOf(k) >= 0; }),
      location: saved.location === 'pr' || saved.location === 'branch' ? saved.location : ''
    };
  }
  function dcFilterCount(f) { return (f.halted ? 1 : 0) + f.sources.length + (f.location ? 1 : 0); }
  function dcMatches(d, f) {
    if (f.halted && d.blocking !== true) return false;
    if (f.sources.length && f.sources.indexOf(d.kind) < 0) return false;
    if (f.location === 'pr' && !d.pr) return false;
    if (f.location === 'branch' && (!d.branch || d.pr)) return false;
    return true;
  }
  function dcSegmentList(vm) {
    if (vm.segment === 'decided') return vm.decided;
    if (vm.segment === 'rephrasing') return vm.decisions.filter(function (d) { return d.status === 'rephrasing'; });
    return vm.decisions;
  }
  function dcIsOpen(d) {
    var vm = DecisionsViewModel;
    if (vm.decisions.indexOf(d) >= 0) return true;
    if (vm.decided.indexOf(d) >= 0) return false;
    return d.status === 'open' || d.status === 'rephrasing';
  }
  // A blocking decision stays in "Halted on you" even while it is being rephrased: blocking wins.
  function dcReason(d) {
    if (!dcIsOpen(d)) {
      if (d.status === 'failed') return 'fail';
      return DECISION_LANDED.indexOf(d.status) >= 0 || d.status === 'withdrawn' || d.status === 'settled' ? 'done' : 'pending';
    }
    return d.blocking === true ? 'halt' : d.status === 'rephrasing' ? 'rephrase' : 'scan';
  }
  function dcBandMeta(key) {
    return {
      halt: { name: 'Halted on you', mark: '⚑', why: 'An agent or a gate is stopped until you answer.' },
      scan: { name: 'Open', why: 'Nothing is halted. Answer when it suits you.' },
      rephrase: { name: 'Waiting on the supervisor', why: 'You asked for a rephrase. It comes back here restated.' },
      pending: { name: 'Not confirmed yet', why: 'Answered, but no commit or mail id has been seen.' },
      done: { name: 'Confirmed', why: 'Each answer here landed, the question was settled on its pull request, or the decision was withdrawn.' }
    }[key];
  }
  function dcStallsOf(items) {
    var out = [], byKey = {};
    items.forEach(function (d) {
      var k = (d.issue ? d.issue.num : '') + '|' + (d.pr ? d.pr.num : '') + '|' + (d.branch || '');
      if (!byKey[k]) { byKey[k] = { key: k, items: [] }; out.push(byKey[k]); }
      byKey[k].items.push(d);
    });
    return out;
  }
  function dcCompute() {
    var vm = DecisionsViewModel;
    if (vm.ledgerState !== 'ok' && vm.ledgerState !== 'offline') { vm.bands = []; return; }
    var shown = dcSegmentList(vm).filter(function (d) { return dcMatches(d, vm.filters); });
    var order = vm.segment === 'decided' ? ['pending', 'done'] : ['halt', 'scan', 'rephrase'];
    vm.bands = order.map(function (key) {
      var items = shown.filter(function (d) {
        var r = dcReason(d);
        return (r === 'fail' ? 'pending' : r) === key;
      });
      var meta = dcBandMeta(key);
      return { key: key, name: meta.name, items: items, stalls: dcStallsOf(items) };
    }).filter(function (b) { return b.items.length; });
  }

  // ---- words for ages, sources and sizes ----
  function dcAge(min) {
    if (min < 60) return min + 'm';
    if (min < 1440) return Math.round(min / 60) + 'h';
    return Math.round(min / 1440) + 'd';
  }
  function dcSpoken(min) {
    function unit(n, w) { return n + ' ' + w + (n === 1 ? '' : 's'); }
    if (min < 60) return unit(min, 'minute');
    if (min < 1440) return unit(Math.round(min / 60), 'hour');
    return unit(Math.round(min / 1440), 'day');
  }
  function dcAgo(iso) {
    var vm = DecisionsViewModel;
    if (iso == null || isNaN(Date.parse(iso))) return '';
    return dcAge(dcMinutes(vm.now, iso)) + ' ago';
  }
  function dcJoin(words) {
    if (words.length < 2) return words.join('');
    return words.slice(0, -1).join(', ') + ' and ' + words[words.length - 1];
  }
  function dcPlural(n, one, many) { return n + ' ' + (n === 1 ? one : many); }
  function dcSize(bytes) {
    if (bytes < 1024) return dcPlural(bytes, 'byte', 'bytes');
    if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
    return (bytes / (1024 * 1024)).toFixed(1) + ' MB';
  }
  function dcVia(via) { return via === 'chat' ? 'supervisor chat' : String(via || 'an unknown door'); }
  function dcKindTitle(kind) {
    return {
      MAIL: 'An agent raised this by mail',
      DOC: 'An open question found in a design document or plan',
      GATE: 'A formula gate waiting on your feedback',
      REVIEW: 'A question raised in a pull-request review'
    }[kind] || String(kind);
  }
  function dcOfflineSentence(vm) {
    var o = vm.offline, sup = vm.supervisor, ago = sup.lastSweepMin === null ? '' : dcAge(sup.lastSweepMin);
    if (o.cause === 'stopped') {
      return 'Meters are frozen at the last sweep (' + (ago ? ago + ' ago' : 'no sweep yet') + '). The supervisor isn’t running, and answers will wait in its mailbox.';
    }
    if (o.cause === 'halted') return 'The supervisor’s recovery breaker is latched, so its sweeps have stopped. Check its mail, then run af recovery reset supervisor.';
    if (o.cause === 'never') return 'The supervisor has not finished a sweep yet, so this list may be incomplete.';
    if (o.cause === 'stale') return 'The last sweep finished ' + ago + ' ago, so newer decisions may be missing.';
    if (o.cause === 'sources') {
      var names = { mail: 'mail', branches: 'branches', prs: 'pull requests', agents: 'agents' };
      return 'The last sweep could not read ' + dcJoin(o.unread.map(function (k) { return names[k] || k; })) + ', so this list may be incomplete.';
    }
    if (o.cause === 'integrity') {
      return o.integrity === 1
        ? '1 decision record was closed outside af decision, so this list may be missing it.'
        : o.integrity + ' decision records were closed outside af decision, so this list may be missing them.';
    }
    var b = o.backlog;
    return 'The supervisor is still reading a backlog: ' + dcPlural(Number(b.mail) || 0, 'mail', 'mails') + ' and ' +
      dcPlural(Number(b.branches) || 0, 'branch', 'branches') + ' (' + dcSize(Number(b.bytes) || 0) + ' of changed documents) not yet checked.';
  }

  // ---- rendering the view ----
  function dcClear(node) { if (node) node.textContent = ''; }
  function dcText(parent, text) { parent.appendChild(document.createTextNode(text)); }
  function dcShow(id, on) { var n = byId(id); if (n) n.hidden = !on; }
  function dcRender(announce) {
    var vm = DecisionsViewModel;
    dcRenderNav(vm);
    var view = byId('view-decisions');
    if (!view) return;
    var listed = vm.ledgerState === 'ok' || vm.ledgerState === 'offline';
    dcShow('d-loading', vm.ledgerState === 'loading');
    dcShow('d-fail', vm.ledgerState === 'unreadable');
    dcShow('d-empty', vm.ledgerState === 'empty');
    dcShow('d-offline', vm.ledgerState === 'offline');
    if (vm.ledgerState === 'unreadable') {
      var msg = byId('d-fail-msg');
      if (msg) msg.textContent = vm.failure;
    }
    if (vm.ledgerState === 'offline') {
      var what = byId('d-banner-what');
      if (what) what.textContent = dcOfflineSentence(vm);
      dcShow('d-banner-next', vm.offline.cause === 'stopped');
    }
    if (vm.ledgerState === 'empty') dcRenderQuiet(vm);
    dcRenderControls(vm);
    var focused = dcFocusedControl();
    dcRenderTally(vm, listed);
    dcRenderLegend(vm);
    dcRenderBands(vm, listed, !view.hidden);
    dcRefocus(focused);
    dcRenderPendingNote(vm, listed);
    if (announce) {
      var result = byId('d-result');
      var shown = vm.bands.reduce(function (n, b) { return n + b.items.length; }, 0);
      if (result) result.textContent = 'Showing ' + shown + ' in ' + dcSegmentName(vm.segment) + '.';
    }
  }
  // The tally and the wall are rebuilt on every read, which would drop a keyboard user's focus to the page.
  function dcFocusedControl() {
    var active = document.activeElement;
    if (!active || typeof active.getAttribute !== 'function') return null;
    for (var i = 0; i < DECISION_FOCUS_KEYS.length; i++) {
      var k = DECISION_FOCUS_KEYS[i], host = byId(k.host), value = active.getAttribute(k.attr);
      if (host && value !== null && host.contains(active)) return { host: k.host, attr: k.attr, value: value };
    }
    return null;
  }
  function dcRefocus(focused) {
    var host = focused ? byId(focused.host) : null;
    if (!host) return;
    var nodes = host.querySelectorAll('[' + focused.attr + ']');
    for (var i = 0; i < nodes.length; i++) {
      if (nodes[i].getAttribute(focused.attr) === focused.value) { nodes[i].focus({ preventScroll: true }); return; }
    }
  }
  function dcSegmentName(segment) { return { open: 'Open', rephrasing: 'Rephrasing', decided: 'Decided' }[segment]; }
  function dcRenderNav(vm) {
    var nav = byId('nav-decisions');
    if (!nav) return;
    nav.setAttribute('aria-label', vm.navLabel);
    var old = nav.querySelector('.nav-count');
    if (old) nav.removeChild(old);
    if (vm.ledgerState === 'empty') return;
    var count = el('span', 'nav-count');
    count.setAttribute('aria-hidden', 'true');
    if (vm.ledgerState === 'ok') {
      count.textContent = String(vm.counts.open);
      count.appendChild(el('b', null, '⚑' + vm.counts.halted));
    } else {
      count.className = 'nav-count unknown';
      count.textContent = vm.ledgerState === 'loading' ? '…' : '?';
    }
    nav.appendChild(count);
  }
  function dcRenderControls(vm) {
    var counts = { open: vm.counts.open, rephrasing: vm.counts.rephrasing, decided: vm.counts.decided };
    var known = vm.ledgerState !== 'loading' && vm.ledgerState !== 'unreadable';
    document.querySelectorAll('#view-decisions [data-seg]').forEach(function (b) {
      b.setAttribute('aria-pressed', String(b.getAttribute('data-seg') === vm.segment));
    });
    document.querySelectorAll('#view-decisions [data-count]').forEach(function (n) {
      n.textContent = known ? String(counts[n.getAttribute('data-count')]) : '';
    });
    document.querySelectorAll('#view-decisions [data-src]').forEach(function (b) {
      b.setAttribute('aria-pressed', String(vm.filters.sources.indexOf(b.getAttribute('data-src')) >= 0));
    });
    document.querySelectorAll('#view-decisions [data-loc]').forEach(function (b) {
      b.setAttribute('aria-pressed', String(b.getAttribute('data-loc') === vm.filters.location));
    });
    var halted = byId('d-halted');
    if (halted) halted.setAttribute('aria-pressed', String(vm.filters.halted));
    var n = dcFilterCount(vm.filters);
    dcShow('d-clear-all', n > 0);
    var nf = byId('d-nf');
    if (nf) nf.textContent = n + ' filter' + (n === 1 ? '' : 's');
  }
  function dcRenderTally(vm, listed) {
    var host = byId('d-tally');
    if (!host) return;
    dcClear(host);
    if (!listed && vm.ledgerState !== 'empty') return;
    var c = vm.counts;
    function entry(key, label, cls, count, word) {
      var wrap = el('span', cls);
      var b = el('button', 'd-tally-b');
      b.type = 'button';
      b.setAttribute('data-tally', key);
      b.setAttribute('aria-label', label);
      var num = el('b');
      if (key === 'halted') num.appendChild(dcHidden('⚑ '));
      dcText(num, String(count));
      b.appendChild(num);
      dcText(b, ' ' + word);
      b.addEventListener('click', function () { DecisionsViewModel.applyTally(key); });
      wrap.appendChild(b);
      host.appendChild(wrap);
    }
    if (vm.ledgerState === 'offline' && vm.supervisor.lastSweepMin !== null) {
      host.appendChild(el('span', null, 'as of ' + dcAge(vm.supervisor.lastSweepMin) + ' ago'));
    }
    entry('open', 'Show all ' + c.open + ' open', null, c.open, 'open');
    entry('halted', 'Show only the ' + c.halted + ' halted', 'd-tally-halt', c.halted, 'halted');
    if (c.open) {
      var oldest = el('span', null, 'oldest ');
      oldest.appendChild(el('b', null, dcAge(c.oldestMin)));
      host.appendChild(oldest);
    }
    entry('decided', 'Show the ' + c.decided + ' decided', null, c.decided, 'decided');
  }
  function dcHidden(text) {
    var s = el('span', null, text);
    s.setAttribute('aria-hidden', 'true');
    return s;
  }
  function dcSwatch(reason) {
    var i = el('i', 'd-sw' + (reason ? ' d-m-' + reason : ''));
    i.setAttribute('aria-hidden', 'true');
    return i;
  }
  function dcRenderLegend(vm) {
    var host = byId('d-legend');
    if (!host) return;
    dcClear(host);
    function key(reason, text) {
      var k = el('span', 'd-key');
      k.appendChild(dcSwatch(reason));
      dcText(k, text);
      host.appendChild(k);
    }
    if (vm.segment === 'decided') {
      host.appendChild(el('span', 'd-legend-k', 'Bar = outcome'));
      key('done', 'lit cyan: confirmed by a commit or mail id');
      key('pending', 'dashed cyan: pending, nothing confirmed yet');
      return;
    }
    host.appendChild(el('span', 'd-legend-k', 'Meter = time waiting · full at 8h'));
    key('halt', 'amber halted');
    key('scan', 'cyan found in a doc or review');
    key('rephrase', 'violet waiting on the supervisor');
    host.appendChild(el('span', 'd-legend-k', 'Halted first, oldest first in each band'));
  }
  function dcRenderQuiet(vm) {
    var sup = vm.supervisor, ago = sup.lastSweepMin === null ? '' : dcAge(sup.lastSweepMin) + ' ago';
    var agent = byId('d-quiet-agent');
    if (agent) agent.textContent = sup.agent;
    var live = byId('d-quiet-live');
    if (live) live.textContent = 'online · swept ' + ago;
    var when = byId('d-quiet-when');
    if (when) when.textContent = 'all clear · checked ' + ago;
    var n = byId('d-review-n');
    if (n) n.textContent = String(vm.counts.decided);
  }
  function dcRenderPendingNote(vm, listed) {
    var unconfirmed = listed ? vm.decided.filter(function (d) { return d.status === 'answered'; }).length : 0;
    dcShow('d-note', vm.segment === 'open' && unconfirmed > 0);
    var text = byId('d-note-text');
    if (text) text.textContent = unconfirmed === 1 ? '1 answer not confirmed yet.' : unconfirmed + ' answers not confirmed yet.';
  }
  function dcRenderBands(vm, listed, visible) {
    var host = byId('d-bands');
    if (!host) return;
    dcClear(host);
    if (!listed) return;
    if (!vm.bands.length) { host.appendChild(dcNothing(vm)); return; }
    var frozen = vm.ledgerState === 'offline', n = 0, stalls = 0;
    vm.bands.forEach(function (band, bi) {
      var hid = 'd-band-' + bi, meta = dcBandMeta(band.key);
      var section = el('section', 'd-band d-m-' + band.key);
      section.setAttribute('aria-labelledby', hid + '-name ' + hid + '-n');
      var h = el('h2', 'd-band-h');
      h.id = hid;
      h.appendChild(dcSwatch(''));
      if (meta.mark) h.appendChild(dcHidden(meta.mark + ' '));
      var name = el('span', null, meta.name);
      name.id = hid + '-name';
      var count = el('span', 'd-band-n', String(band.items.length));
      count.id = hid + '-n';
      h.appendChild(name);
      h.appendChild(count);
      h.appendChild(el('span', 'd-band-why', meta.why));
      section.appendChild(h);
      var wall = el('div', 'd-wall');
      band.stalls.forEach(function (stall) {
        var pid = 'd-st-' + (stalls++), first = stall.items[0];
        var box = el('section', 'd-stall');
        box.setAttribute('aria-labelledby', [pid + '-i', pid + '-p'].concat(first.branch ? [pid + '-b'] : []).join(' '));
        box.appendChild(dcPlate(first, 'h3', pid));
        var signs = el('ul', 'd-signs');
        stall.items.forEach(function (d) {
          var li = el('li');
          li.appendChild(dcIsOpen(d) ? dcOpenSign(d, n++, frozen) : dcDecidedSign(d, n++, frozen));
          signs.appendChild(li);
        });
        box.appendChild(signs);
        wall.appendChild(box);
      });
      section.appendChild(wall);
      host.appendChild(section);
    });
    if (visible) dcSweepOnce(host, frozen);
  }
  // The page's one orchestrated motion: meters fill from empty once, on the first wall the operator sees.
  function dcSweepOnce(host, frozen) {
    if (dcSwept) return;
    dcSwept = true;
    if (frozen) return;
    if (typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    host.classList.add('d-sweeping');
  }
  function dcNothing(vm) {
    var all = dcSegmentList(vm).length, n = dcFilterCount(vm.filters);
    var box = el('section', 'empty');
    box.setAttribute('aria-labelledby', 'd-none-h');
    var h = el('h3', null, n ? 'Nothing matches' : 'Nothing here');
    h.id = 'd-none-h';
    box.appendChild(h);
    if (!n) {
      box.appendChild(el('p', null, 'Nothing in ' + dcSegmentName(vm.segment) + ' right now.'));
      return box;
    }
    var why = vm.filters.halted && vm.segment === 'decided'
      ? 'A decided item no longer holds any agent.'
      : 'Nothing in ' + dcSegmentName(vm.segment) + ' matches these filters.';
    box.appendChild(el('p', null, why + ' ' + dcPlural(all, 'decision is', 'decisions are') + ' hidden by the filters.'));
    var act = el('p', 'd-none-act');
    var clear = el('button', 'btn', 'Show all ' + all);
    clear.type = 'button';
    clear.addEventListener('click', function () { DecisionsViewModel.clearFilters(); });
    act.appendChild(clear);
    box.appendChild(act);
    return box;
  }
  function dcMeter(fill, i) {
    var m = el('span', 'd-meter');
    m.setAttribute('aria-hidden', 'true');
    m.setAttribute('style', '--fill:' + fill.toFixed(3) + ';--i:' + i);
    m.appendChild(el('i'));
    return m;
  }
  function dcFill(d) { return Math.max(0.03, Math.min(1, d.ageMin / DECISION_HORIZON_MIN)); }
  function dcKindBadge(d, id) {
    var b = el('span', 'badge neutral d-kind', String(d.kind));
    if (id) b.id = id;
    b.setAttribute('title', dcKindTitle(d.kind));
    if (d.detected) b.appendChild(el('span', 'd-det', '· ' + d.detected));
    return b;
  }
  function dcRephraseBadge() {
    var b = el('span', 'badge warn');
    var pip = el('span', 'pip');
    pip.setAttribute('aria-hidden', 'true');
    b.appendChild(pip);
    dcText(b, 'Rephrase requested');
    return b;
  }
  // DD:750-752: an agent is "waiting on this" only while its run still holds the step that asked.
  function dcLiveness(d) {
    var r = dcObject(d.raised_by);
    if (r.running && r.holding && d.blocking === true) return { key: 'waiting', label: 'waiting on this' };
    if (r.running) return { key: 'online', label: 'online' };
    return { key: 'offline', label: 'offline' };
  }
  function dcLivenessNodes(parent, d) {
    var live = dcLiveness(d);
    var who = el('span', 'online' + (live.key === 'offline' ? ' off' : ''));
    var pip = el('span', 'pip');
    pip.setAttribute('aria-hidden', 'true');
    who.appendChild(pip);
    dcText(who, String(dcObject(d.raised_by).agent || 'an agent'));
    parent.appendChild(who);
    parent.appendChild(el('span', 'd-live-l', live.label));
  }
  function dcHaltLine(d) {
    if (d.blocking !== true) return '';
    return String(dcObject(d.raised_by).agent || 'An agent') + (d.kind === 'GATE' ? ' is parked at a gate' : ' is halted on this');
  }
  function dcWhy(reason) {
    return {
      halt: 'an agent is halted on it',
      scan: 'nothing is halted on it',
      rephrase: 'it is waiting on the supervisor to rephrase it'
    }[reason];
  }
  function dcVerb(reason) { return { halt: 'halted', scan: 'open', rephrase: 'rephrasing' }[reason]; }
  function dcSignLink(d, cls) {
    var a = el('a', 'sign d-sign ' + cls);
    a.setAttribute('href', '#decisions/' + encodeURIComponent(d.id));
    a.setAttribute('data-id', d.id);
    a.addEventListener('click', function (e) { e.preventDefault(); DecisionsViewModel.open(d.id); });
    return a;
  }
  function dcOpenSign(d, i, frozen) {
    var r = dcReason(d), id = 'd-' + d.id, hl = dcHaltLine(d), sup = DecisionsViewModel.supervisor;
    var a = dcSignLink(d, 'd-m-' + r + (frozen ? ' d-frozen' : ''));
    a.setAttribute('aria-labelledby', id + '-n ' + id + '-m');
    a.setAttribute('aria-describedby', id + '-k ' + (hl ? id + '-h ' : '') + id + '-q ' + id + '-b');
    a.appendChild(dcMeter(dcFill(d), i));
    var badges = el('span', 'badges');
    badges.appendChild(dcKindBadge(d, id + '-k'));
    if (d.status === 'rephrasing') badges.appendChild(dcRephraseBadge());
    badges.appendChild(el('span', 'd-id', d.id));
    a.appendChild(badges);
    if (hl) { var line = el('span', 'gate-line', hl); line.id = id + '-h'; a.appendChild(line); }
    var name = el('span', 'name', d.title); name.id = id + '-n'; a.appendChild(name);
    var q = el('span', 'input d-q', d.question); q.id = id + '-q'; a.appendChild(q);
    var by = el('span', 'd-by'); by.id = id + '-b'; dcLivenessNodes(by, d); a.appendChild(by);
    var stale = !frozen ? '' : sup.lastSweepMin === null ? ', with no sweep yet' : ' as of the last sweep, ' + dcSpoken(sup.lastSweepMin) + ' ago';
    var said = 'Waiting ' + dcSpoken(d.ageMin) + stale + '; ' + dcWhy(r) + '.';
    a.appendChild(dcSignFoot(dcVerb(r) + ' ' + dcAge(d.ageMin) + (frozen ? ' · frozen' : ''), said, id + '-m', 'Answer ›'));
    return a;
  }
  function dcSignFoot(label, said, saidId, go) {
    var foot = el('span', 'step d-mlabel');
    foot.appendChild(el('span', 'd-mtext', label));
    var sr = el('span', 'sr-only', said);
    sr.id = saidId;
    foot.appendChild(sr);
    var more = dcHidden(go);
    more.className = 'd-go';
    foot.appendChild(more);
    return foot;
  }
  // DD:261 rule 5: with the raiser's run no longer current, an empty target means nothing can receive
  // the answer now, or that it cannot be told yet, which delivery refuses all the same. A review answer
  // goes to its thread whatever the run, and a decision found by scan never had a run. A failure or a
  // withdrawal on record says what happened instead, so callers skip those.
  function dcRuleFiveNote(d) {
    var dest = dcObject(d.destination);
    if (dcObject(d.raised_by).run_current !== false || dest.target !== '' || dest.method === 'review') return '';
    return (d.detected === 'scan' ? '' : 'the run that asked has ended and ') + 'nothing is waiting for this answer';
  }
  // D19: an outcome is claimed only with the reference that proves it; a withdrawn decision claims none.
  function dcOutcome(d) {
    var v = dcObject(d.delivery), method = v.method || dcObject(d.destination).method, ref = v.ref ? String(v.ref) : '';
    if (d.status === 'withdrawn') return { main: 'Withdrawn', ref: '', said: 'Withdrawn.' };
    if (d.status === 'settled' && dcObject(d.settlement).ref) return { main: 'Settled on the pull request', ref: '', said: 'Settled on the pull request.' };
    if (d.status === 'failed') { var why = v.note || 'delivery failed'; return { main: 'Failed', note: why, said: 'Failed: ' + why + '.' }; }
    if (d.status === 'written' && ref) return { main: 'Written', ref: ref, said: 'Written, commit ' + ref + '.' };
    if (d.status === 'delivered' && ref) return { main: 'Delivered', ref: ref, said: 'Delivered, mail ' + ref + '.' };
    if (d.status === 'posted' && ref) return { main: 'Posted', ref: ref, said: 'Posted on the review thread.' };
    if (d.status === 'acknowledged' && ref) {
      var chat = dcObject(d.answer).via === 'chat';
      var agent = v.target || dcObject(d.raised_by).agent || 'the agent';
      return { main: (chat ? 'Answered in supervisor chat · ' : '') + 'Acknowledged', said: 'Acknowledged by ' + agent + '.' };
    }
    var tail = v.note || (d.status === 'answered' && dcRuleFiveNote(d)) ||
      (method === 'doc' || method === 'gate' ? 'no commit seen yet' : method === 'review' ? 'no reply seen yet' : 'no mail id seen yet');
    return { pending: true, main: 'Pending', ref: tail, said: 'Pending: ' + tail + '.' };
  }
  function dcStamp(parent, d) {
    var oc = dcOutcome(d);
    var s = el('span', 'd-stamp' + (oc.pending ? ' d-pending' : ''), oc.main);
    if (oc.ref) { dcText(s, ' '); s.appendChild(el('span', 'd-stamp-ref', oc.ref)); }
    parent.appendChild(s);
    if (oc.note) parent.appendChild(el('span', 'd-stamp-note', oc.note));
  }
  function dcWhereTo(d) {
    if (d.status === 'answered' && dcRuleFiveNote(d)) return '';
    var v = dcObject(d.delivery), dest = dcObject(d.destination);
    var method = v.method || dest.method, target = v.target || dest.file || dest.target || '';
    if (!target) return '';
    if (method === 'mail') return 'mailed to ' + target;
    if (method === 'review') return 'on PR #' + target + '’s review thread';
    return 'into ' + target;
  }
  // A recorded answer reads as the approved prototype shows it (DD:68 C-5): the chosen option's label,
  // then the note. A key no option lists is the recorded fact, so it is shown as it is.
  function dcRecordedAnswer(d) {
    var a = dcObject(d.answer), note = String(a.text || '');
    var opt = dcOptions(d).filter(function (o) { return o.key === a.choice; })[0];
    var choice = opt ? String(opt.label) : String(a.choice || '');
    if (!choice) return note;
    return choice + (note ? ' (' + note + ')' : '');
  }
  function dcMatchedLabel(d) {
    var key = String(dcObject(d.settlement).matched || '');
    var opt = dcOptions(d).filter(function (o) { return o.key === key; })[0];
    return opt ? String(opt.label) : key;
  }
  function dcDecidedSign(d, i, frozen) {
    var r = dcReason(d), id = 'd-' + d.id, a = d.answer ? dcObject(d.answer) : null, oc = dcOutcome(d);
    var st = d.status === 'settled' ? dcObject(d.settlement) : null;
    var look = d.status === 'withdrawn' ? 'd-m-quiet' : 'd-m-' + r;
    var link = dcSignLink(d, look + (frozen ? ' d-frozen' : ''));
    link.setAttribute('aria-labelledby', id + '-n ' + id + '-m');
    link.setAttribute('aria-describedby', id + '-q' + (a ? ' ' + id + '-a' : '') + (st ? ' ' + id + '-r' : ''));
    link.appendChild(dcMeter(1, i));
    var badges = el('span', 'badges');
    badges.appendChild(dcKindBadge(d));
    badges.appendChild(el('span', 'd-id', d.id));
    link.appendChild(badges);
    var name = el('span', 'name', d.title); name.id = id + '-n'; link.appendChild(name);
    var q = el('span', 'input d-q', d.question); q.id = id + '-q'; link.appendChild(q);
    if (a) {
      var ans = el('span', 'd-ans');
      ans.id = id + '-a';
      ans.appendChild(el('span', 'd-ans-k', 'Answer'));
      dcText(ans, dcRecordedAnswer(d));
      var to = dcWhereTo(d);
      if (to) ans.appendChild(el('span', 'd-ans-to', to));
      link.appendChild(ans);
    } else if (st) {
      var rep = el('span', 'd-ans');
      rep.id = id + '-r';
      rep.appendChild(el('span', 'd-ans-k', 'Reply'));
      dcText(rep, String(st.text || ''));
      if (st.matched) rep.appendChild(el('span', 'd-ans-to', 'Read as: ' + dcMatchedLabel(d)));
      link.appendChild(rep);
    }
    dcStamp(link, d);
    var when = a ? dcAgo(a.at) : st ? dcAgo(st.at) : '';
    var label = a ? 'answered ' + (when || 'at an unknown time') + ' · ' + dcVia(a.via) : st ? 'settled on the pull request' + (when ? ' · ' + when : '') : 'withdrawn';
    var said = (a ? 'Answered ' + (when || 'at an unknown time') + ' via ' + dcVia(a.via) + '. ' : '') + oc.said;
    link.appendChild(dcSignFoot(label, said, id + '-m', 'View ›'));
    return link;
  }
  // Every chip names itself the way the stall's label reads ("Issue 812", "PR #830", "Branch af/x"),
  // so the stall is labelled by its chips. Every link is built from repo, never taken from a record's field.
  function dcPlate(d, tag, id) {
    var repo = DecisionsViewModel.list && DecisionsViewModel.list.repo ? String(DecisionsViewModel.list.repo) : '';
    var plate = el(tag, 'd-plate');
    if (id) plate.id = id;
    function chip(cls, href, key) {
      var c = el(href ? 'a' : 'span', 'd-loc ' + cls);
      if (id) c.id = id + '-' + key;
      if (href) { c.setAttribute('href', href); c.setAttribute('target', '_blank'); c.setAttribute('rel', 'noopener'); }
      return c;
    }
    var row1 = el('span', 'd-plate-r');
    if (d.issue) {
      var issue = chip('d-loc-issue', repo ? 'https://github.com/' + repo + '/issues/' + d.issue.num : '', 'i');
      issue.appendChild(el('span', 'sr-only', 'Issue '));
      issue.appendChild(dcHidden('#'));
      dcText(issue, String(d.issue.num));
      row1.appendChild(issue);
      if (d.issue.title) {
        var t = el('span', 'd-plate-t', d.issue.title);
        t.setAttribute('title', d.issue.title);
        row1.appendChild(t);
      }
    } else {
      var none = chip('d-loc-none', '', 'i');
      none.textContent = 'No issue';
      row1.appendChild(none);
    }
    var row2 = el('span', 'd-plate-r');
    if (d.pr) {
      var pr = chip('d-loc-pr', repo ? 'https://github.com/' + repo + '/pull/' + d.pr.num : '', 'p');
      pr.textContent = 'PR #' + d.pr.num;
      row2.appendChild(pr);
    } else {
      var nopr = chip('d-loc-nopr', '', 'p');
      nopr.textContent = 'No PR';
      nopr.setAttribute('title', 'This branch has no pull request yet, so nobody can review it');
      row2.appendChild(nopr);
    }
    if (d.branch) {
      var path = String(d.branch).split('/').map(encodeURIComponent).join('/');
      var br = chip('d-loc-branch', repo ? 'https://github.com/' + repo + '/tree/' + path : '', 'b');
      br.setAttribute('title', d.branch);
      br.appendChild(el('span', 'sr-only', 'Branch '));
      dcText(br, String(d.branch));
      row2.appendChild(br);
    }
    plate.appendChild(row1);
    plate.appendChild(row2);
    return plate;
  }
  // settlement.ref is list data, so only its fragment is kept, and only under this repo's own PR URL.
  function dcSettledHref(d) {
    var list = DecisionsViewModel.list, repo = list && list.repo ? String(list.repo) : '';
    var ref = String(dcObject(d.settlement).ref || ''), base = repo && d.pr ? 'https://github.com/' + repo + '/pull/' + d.pr.num : '';
    if (!base || ref.indexOf(base + '#') !== 0) return '';
    var frag = ref.slice(base.length + 1);
    return /^(discussion_r|issuecomment-)\d+$/.test(frag) ? base + '#' + frag : '';
  }

  // ---- the counter dialog ----
  function dcFind(id) {
    var list = DecisionsViewModel.list;
    if (!list) return null;
    return list.open.concat(list.decided).filter(function (d) { return d.id === id; })[0] || null;
  }
  function dcOptions(d) { return Array.isArray(d.options) ? d.options : []; }
  function dcQueued() {
    var sup = DecisionsViewModel.supervisor;
    return !!(sup && !sup.running);
  }
  function dcFieldValue(id) {
    var box = byId(id);
    return box ? String(box.value || '') : '';
  }
  function dcFocus(id) {
    var n = byId(id);
    if (n && typeof n.focus === 'function') n.focus();
  }
  function dcLaunchSentence(caller) {
    return caller.session
      ? 'This console was started inside agent session ' + caller.session + ' and cannot record your answer. Restart it from an operator shell.'
      : 'This console was started inside an agent session and cannot record your answer. Restart it from an operator shell.';
  }
  function dcAgentCaller() {
    var caller = DecisionsViewModel.list ? dcObject(DecisionsViewModel.list.caller) : {};
    return caller.authority === 'agent' ? caller : null;
  }
  function dcMethodSentence(d) {
    var dest = dcObject(d.destination), file = dest.file || dest.target || '';
    var nothing = d.status === 'failed' || d.status === 'withdrawn' ? '' : dcRuleFiveNote(d);
    var branch = d.branch ? ' on ' + d.branch : '';
    if (nothing) return cap(nothing) + '.';
    if (dest.method === 'mail') {
      var target = dest.target || dcObject(d.raised_by).agent;
      if (!target) return 'The supervisor delivers it.';
      var live = dcLiveness(d);
      return 'Will be mailed to ' + target + ', which is ' +
        (live.key === 'offline' ? 'offline' : 'online') + (live.key === 'waiting' ? ' and waiting on this answer' : '') + '.';
    }
    if (dest.method === 'doc' && file) return 'The supervisor will write it into ' + file + (dest.section ? ' › ' + dest.section : '') + branch + '.';
    if (dest.method === 'gate' && dest.target) return 'Written into ' + file + branch + ' by the supervisor';
    if (dest.method === 'review' && dest.target) return 'The supervisor will reply on PR #' + dest.target + (d.pr && d.pr.comment ? '’s review thread.' : '.');
    return 'The supervisor delivers it.';
  }
  // D18: a console that af reads as an agent can record nothing, so that is said before anything else.
  function dcDestination(d) {
    var caller = dcAgentCaller();
    if (caller) return dcLaunchSentence(caller);
    var method = dcMethodSentence(d), sup = DecisionsViewModel.supervisor || {}, r = dcObject(d.raised_by);
    if (!sup.running) return 'The supervisor isn’t running, so your answer waits in its mailbox. Once it starts: ' + method;
    if (sup.recovery === 'halted') return 'The supervisor’s recovery breaker is latched, so your answer waits in its mailbox. Once it is reset: ' + method;
    if (r.running && r.run_current && !r.holding && dcObject(d.destination).method === 'mail') {
      return r.agent + ' continued past the step that asked; your answer reaches it as mail';
    }
    return method;
  }
  function dcStepWords(method) {
    if (method === 'doc' || method === 'gate') return { moving: 'Writing', landed: 'Written', ack: false, proof: 'only once a commit is seen', ref: 'commit ' };
    if (method === 'review') return { moving: 'Posting', landed: 'Posted', ack: false, proof: 'only once a reply is seen', ref: '' };
    return { moving: 'Delivering', landed: 'Delivered', ack: true, proof: 'only once a mail id is seen', ref: 'mail ' };
  }
  function dcAckWait(d) {
    var r = dcObject(d.raised_by), live = dcLiveness(d);
    if (live.key === 'offline') return r.agent + ' is offline; it reads it on its next start';
    return 'waiting for ' + r.agent + ' to read it';
  }
  // D20: no step after Answered is lit unless a read carries the reference that proves it.
  function dcLifecycle(d) {
    var vm = DecisionViewModel, v = d.delivery ? dcObject(d.delivery) : null, a = d.answer ? dcObject(d.answer) : null;
    var words = dcStepWords((v && v.method) || dcObject(d.destination).method);
    var answered = !!a || (vm.mode === 'sent' && vm.decision === d);
    var steps = [{ key: 'raised', label: 'Raised', state: 'done', meta: dcAgo(d.raised_at) }];
    if (d.rephrase && !answered) {
      steps.push({ key: 'reph', label: 'Rephrase requested', state: 'done', meta: dcAgo(d.rephrase.at) });
      steps.push({ key: 'rephd', label: 'Rephrased', state: d.status === 'rephrasing' ? 'pending' : 'done', meta: d.status === 'rephrasing' ? 'waiting on the supervisor' : '' });
    }
    if (d.status === 'settled') {
      steps.push({ key: 'settled', label: 'Settled on the pull request', state: 'done', meta: dcAgo(dcObject(d.settlement).at) });
      return steps;
    }
    if (answered || d.status !== 'withdrawn') {
      steps.push({ key: 'answered', label: 'Answered', state: answered ? 'done' : 'todo', meta: a ? [dcAgo(a.at), dcVia(a.via)].filter(Boolean).join(' · ') : answered ? 'just now · web' : '' });
    }
    if (d.status === 'withdrawn') {
      steps.push({ key: 'landed', label: words.landed, state: 'skip', meta: 'withdrawn' });
      return steps;
    }
    var moving = { key: 'moving', label: words.moving, state: 'todo', meta: '' };
    var landed = { key: 'landed', label: words.landed, state: 'todo', meta: '' };
    var ack = words.ack ? { key: 'ack', label: 'Acknowledged', state: 'todo', meta: '' } : null;
    var ref = v && v.ref ? String(v.ref) : '';
    if (answered) {
      if (v && v.state === 'failed') {
        moving.state = 'pending';
        moving.meta = v.note || 'delivery failed';
      } else if (v && DECISION_LANDED.indexOf(v.state) >= 0 && ref) {
        moving.state = 'done';
        moving.meta = dcAgo(v.at);
        landed.state = 'done';
        landed.meta = words.ref + ref;
        if (ack) {
          ack.state = v.state === 'acknowledged' ? 'done' : 'pending';
          ack.meta = v.state === 'acknowledged' ? dcAgo(v.at) : dcAckWait(d);
        }
      } else if (dcQueued()) {
        moving.state = 'pending';
        moving.meta = 'queued in the supervisor’s mailbox';
        landed.state = 'unknown';
        landed.meta = 'not until the supervisor runs';
      } else {
        moving.state = 'pending';
        moving.meta = (v && v.note) || (d.status === 'answered' && dcRuleFiveNote(d)) || 'not yet confirmed';
        landed.meta = words.proof;
      }
    }
    steps.push(moving, landed);
    if (ack) steps.push(ack);
    return steps;
  }
  function dcIsDecided(d) { return !dcIsOpen(d); }
  function dcOpenDialog(d) {
    var vm = DecisionViewModel;
    vm.decision = d;
    vm.mode = dcIsDecided(d) ? 'readonly' : 'answer';
    vm.choice = null;
    vm.note = '';
    vm.error = null;
    vm.rephrase = { asked: '', guidance: '' };
    vm.reloadOnRead = false;
    dcRenderDialog();
    var dlg = byId('dc');
    if (!dlg) return;
    if (!dlg.open) {
      if (typeof dlg.showModal === 'function') dlg.showModal(); else dlg.setAttribute('open', '');
    }
    dcHostToast(dlg);
    dcFocus('dc-title');
  }
  // An open modal makes <body> inert, so the shell's toast moves into the dialog while it is open.
  function dcHostToast(dlg) {
    var t = byId('toast');
    if (t && t.parentNode !== dlg) dlg.appendChild(t);
  }
  function dcDialogClosed() {
    var t = byId('toast'), dlg = byId('dc');
    if (t && dlg && t.parentNode === dlg) document.body.appendChild(t);
    var vm = DecisionViewModel;
    vm.decision = null;
    vm.mode = 'answer';
    vm.choice = null;
    vm.note = '';
    vm.error = null;
    vm.destination = '';
    vm.rephrase = { asked: '', guidance: '' };
    vm.lifecycle = [];
    vm.reloadOnRead = false;
    // The typed fields go with the dialog; left in place they would hold back every build reload.
    dcClear(byId('dc-body'));
    dcClear(byId('dc-foot'));
    if (AppViewModel.currentRoute.indexOf('decisions/') === 0) AppViewModel.navigate('decisions');
  }
  function dcResolvePending() {
    var vm = DecisionViewModel, Ds = DecisionsViewModel, id = vm.pendingId;
    if (!id) return;
    // The read that resolves a deep link can land after the operator has gone elsewhere; it must not pull them back.
    if (AppViewModel.currentRoute !== 'decisions/' + id) { vm.pendingId = ''; return; }
    if (!Ds.list || Ds.ledgerState === 'loading' || Ds.ledgerState === 'unreadable') return;
    vm.pendingId = '';
    var d = dcFind(id);
    if (!d) {
      AppViewModel.navigate('decisions');
      toast('There is no decision ' + id + '.');
      return;
    }
    dcOpenDialog(d);
  }
  function dcSyncDialog() {
    dcResolvePending();
    var vm = DecisionViewModel, dlg = byId('dc');
    if (!vm.decision || !dlg || !dlg.open) return;
    var fresh = dcFind(vm.decision.id);
    if (!fresh) return;
    if (vm.reloadOnRead) {
      vm.reloadOnRead = false;
      vm.decision = fresh;
      vm.mode = dcIsDecided(fresh) ? 'readonly' : 'answer';
      dcRenderDialog();
      return;
    }
    if (vm.mode === 'sent' || vm.mode === 'readonly') {
      vm.decision = fresh;
      vm.lifecycle = dcLifecycle(fresh);
      dcRenderSteps();
      if (vm.mode === 'sent') {
        vm.destination = dcDestination(fresh);
        dcRenderMeta(fresh, 'pending', false);
        var sent = dcSetDestText(byId('dc-body'), vm.destination);
        if (sent) sent.classList.toggle('d-queued', dcQueued());
      }
      return;
    }
    // The operator may be typing, so the lines are rewritten in place rather than the body rebuilt.
    vm.destination = dcDestination(fresh);
    var line = dcSetDestText(byId('dc-answer'), vm.destination);
    if (line) line.classList.toggle('d-queued', dcQueued());
    dcSetDestText(byId('dc-reph'), dcRephraseDest(fresh));
  }
  function dcSetDestText(area, text) {
    var line = area ? area.querySelector('.d-dest') : null;
    if (line && line.lastChild) line.lastChild.textContent = text;
    return line;
  }
  function dcAwaitingDelivery() {
    var vm = DecisionViewModel, d = vm.decision, dlg = byId('dc');
    if (!d || !dlg || dlg.open !== true || d.status === 'withdrawn') return false;
    if (d.delivery && d.delivery.ref) return false;
    return vm.mode === 'sent' || d.status === 'answered' || d.status === 'failed';
  }
  function dcRefuse(message, focusId) {
    DecisionViewModel.error = message;
    dcShowError();
    dcFocus(focusId);
    return Promise.resolve();
  }
  // Discrepancy 17: a 409 while af reads this console as an agent is the launch-context refusal,
  // whatever English the verb used, so the page says its own sentence instead of relaying the verb's.
  function dcWriteFailed(env) {
    var vm = DecisionViewModel, message = env && env.message ? String(env.message) : 'The console could not send this.';
    if (env && env._status === 409) {
      var caller = dcAgentCaller();
      vm.error = caller ? dcLaunchSentence(caller) : message;
      if (vm.mode === 'rephrase') vm.mode = 'answer';
      vm.reloadOnRead = true;
      dcShowError();
      toast(vm.error);
      DecisionsViewModel.load(false);
      return;
    }
    vm.error = message;
    dcShowError();
  }
  function dcShowError() {
    var vm = DecisionViewModel;
    var box = byId(vm.mode === 'rephrase' ? 'dc-reph-err' : 'dc-err');
    if (!box) return;
    box.textContent = vm.error || '';
    box.hidden = !vm.error;
  }
  function dcRenderDialog() {
    var vm = DecisionViewModel, d = vm.decision, dlg = byId('dc');
    if (!d || !dlg) return;
    var Ds = DecisionsViewModel, open = vm.mode !== 'readonly', frozen = open && Ds.ledgerState === 'offline' && vm.mode !== 'sent';
    var r = vm.mode === 'sent' ? 'pending' : dcReason(d);
    vm.destination = open ? dcDestination(d) : dcWentTo(d);
    vm.lifecycle = dcLifecycle(d);
    dlg.className = 'd-counter d-m-' + (r === 'fail' ? 'fail' : r) + (frozen ? ' d-frozen' : '');
    var meter = byId('dc-meter');
    if (meter) meter.setAttribute('style', '--fill:' + (open && vm.mode !== 'sent' ? dcFill(d) : 1).toFixed(3));
    var badges = byId('dc-badges');
    if (badges) {
      dcClear(badges);
      badges.appendChild(dcKindBadge(d));
      if (d.status === 'rephrasing') badges.appendChild(dcRephraseBadge());
      badges.appendChild(el('span', 'd-id', d.id));
    }
    var title = byId('dc-title');
    if (title) title.textContent = d.title;
    dcRenderMeta(d, r, frozen);
    var body = byId('dc-body');
    if (body) {
      dcClear(body);
      body.appendChild(dcPlate(d, 'p', ''));
      var q = el('p', 'd-dq', d.question);
      q.id = 'dc-q';
      body.appendChild(q);
      if (vm.mode === 'readonly') dcReadonlyBody(body, d);
      else if (vm.mode === 'sent') dcSentBody(body, d);
      else dcOpenBody(body, d);
    }
    dcRenderSteps();
    dcRenderFoot();
    dcShowError();
  }
  function dcRenderMeta(d, r, frozen) {
    var vm = DecisionViewModel, meta = byId('dc-meta');
    if (!meta) return;
    dcClear(meta);
    if (vm.mode === 'readonly') {
      var stamp = el('p');
      dcStamp(stamp, d);
      meta.appendChild(stamp);
      if (d.answer) {
        var when = el('p', 'd-dmeter');
        when.appendChild(el('span', 'd-mtext', 'answered ' + (dcAgo(d.answer.at) || 'at an unknown time')));
        dcText(when, 'via ' + dcVia(d.answer.via));
        meta.appendChild(when);
      }
      return;
    }
    if (vm.mode === 'sent') {
      var queued = dcQueued();
      meta.appendChild(el('p', 'd-sentline' + (queued ? ' d-queued' : ''), queued ? 'Queued · the supervisor isn’t running' : 'Answer sent · ' + vm.destination));
      return;
    }
    var hl = dcHaltLine(d);
    if (hl) meta.appendChild(el('p', 'gate-line', hl));
    var m = el('p', 'd-dmeter');
    m.appendChild(el('span', 'd-mtext', dcVerb(r) + ' ' + dcAge(d.ageMin) + (frozen ? ' · frozen' : '')));
    m.appendChild(dcHidden('meter full at 8h'));
    m.appendChild(el('span', 'sr-only', 'Waiting ' + dcSpoken(d.ageMin) + '; ' + dcWhy(r) + '.'));
    meta.appendChild(m);
    var by = el('p', 'd-by');
    dcLivenessNodes(by, d);
    meta.appendChild(by);
  }
  function dcProvenance(d) {
    var s = dcObject(d.source), p = el('p', 'd-prov'), parts = [];
    if (d.detected === 'scan') parts.push(['Found by scan']);
    else parts.push(['Raised by ', el('b', null, String(dcObject(d.raised_by).agent || 'an agent'))]);
    if (s.label) parts.push([String(s.label) + (s.subject ? ' “' + s.subject + '”' : '')]);
    if (s.file) parts.push([el('b', null, String(s.file)), s.section ? ' § ' + s.section : '']);
    parts.push([dcAge(d.ageMin) + ' ago']);
    parts.forEach(function (part, i) {
      if (i) dcText(p, ' · ');
      part.forEach(function (x) { if (typeof x === 'string') { if (x) dcText(p, x); } else p.appendChild(x); });
    });
    return p;
  }
  function dcFold(summary, open) {
    var f = el('details', 'd-fold');
    if (open) f.setAttribute('open', '');
    var s = el('summary');
    if (typeof summary === 'string') s.textContent = summary; else s.appendChild(summary);
    f.appendChild(s);
    return f;
  }
  function dcContextFold(d) {
    var s = dcObject(d.source), head = el('span');
    if (s.label === 'mail') head.textContent = 'Context · the mail as sent';
    else if (s.label === 'gate') head.textContent = 'Context · the gate';
    else if (s.label === 'review') head.textContent = 'Context · the review thread';
    else if (s.file) { dcText(head, 'Context · '); head.appendChild(el('span', 'd-src', String(s.file))); }
    else head.textContent = 'Context';
    var f = dcFold(head, true);
    f.appendChild(el('pre', null, String(d.excerpt || '')));
    return f;
  }
  function dcHistoryFold(d) {
    var thread = Array.isArray(d.thread) ? d.thread : [];
    var original = d.original ? dcObject(d.original) : null;
    var f = dcFold('History · ' + (thread.length + (original ? 1 : 0)), false);
    var ol = el('ol', 'd-hist');
    if (original) {
      var o = el('li');
      o.appendChild(el('span', 'd-h-who', 'original'));
      o.appendChild(el('p', null, [original.title, original.question].filter(Boolean).join(' · ')));
      ol.appendChild(o);
    }
    thread.forEach(function (t) {
      var li = el('li');
      li.appendChild(el('span', 'd-h-who', String(t.who || '')));
      li.appendChild(el('span', 'd-h-at', dcAgo(t.at)));
      li.appendChild(el('p', null, String(t.text || '')));
      ol.appendChild(li);
    });
    f.appendChild(ol);
    return f;
  }
  function dcRephraseAsked(d) {
    var r = dcObject(d.rephrase), box = el('div', 'd-rq');
    box.appendChild(el('p', 'd-rq-h', 'Rephrase requested' + (dcAgo(r.at) ? ' · ' + dcAgo(r.at) : '')));
    var asked = el('p');
    asked.appendChild(el('span', 'd-rq-k', 'You asked'));
    dcText(asked, String(r.asked || ''));
    box.appendChild(asked);
    if (r.guidance) {
      var g = el('p');
      g.appendChild(el('span', 'd-rq-k', 'Your guidance'));
      dcText(g, String(r.guidance));
      box.appendChild(g);
    }
    box.appendChild(el('p', 'd-rq-s', 'Sent to the supervisor. The question comes back here restated, with the original kept.'));
    return box;
  }
  function dcDestLine(key, text, cls) {
    var p = el('p', 'd-dest' + (cls ? ' ' + cls : ''));
    p.appendChild(el('span', 'd-dest-k', key));
    p.appendChild(el('span', null, text));
    return p;
  }
  function dcErrBox() {
    var err = el('p', 'validation');
    err.id = 'dc-err';
    err.setAttribute('role', 'alert');
    err.hidden = true;
    return err;
  }
  function dcOpenBody(body, d) {
    var vm = DecisionViewModel;
    body.appendChild(dcProvenance(d));
    if (d.rephrase && d.status === 'rephrasing') body.appendChild(dcRephraseAsked(d));
    body.appendChild(dcContextFold(d));
    if (d.kind === 'REVIEW' && !(d.pr && d.pr.comment)) body.appendChild(el('p', 'd-ro', 'This question is not tied to a review thread. Answer it here or in the supervisor chat.'));
    var area = el('section', 'd-answer');
    area.id = 'dc-answer';
    area.setAttribute('aria-label', 'Your answer');
    area.hidden = vm.mode === 'rephrase';
    var opts = dcOptions(d);
    if (opts.length) area.appendChild(dcOptionGroup(opts));
    area.appendChild(dcNoteRow(opts.length > 0));
    area.appendChild(dcDestLine('Where it goes', vm.destination, dcQueued() ? 'd-queued' : ''));
    area.appendChild(dcErrBox());
    body.appendChild(area);
    body.appendChild(dcRephraseArea(d));
    body.appendChild(dcLifeSection('What happens to your answer'));
    body.appendChild(dcHistoryFold(d));
  }
  function dcOptionGroup(opts) {
    var vm = DecisionViewModel;
    var group = el('fieldset', 'd-opts');
    group.setAttribute('aria-labelledby', 'dc-opts-h');
    var legend = el('legend', 'd-h3', 'Pick an answer');
    legend.id = 'dc-opts-h';
    group.appendChild(legend);
    var grid = el('div', 'd-opt-grid');
    opts.forEach(function (o, i) {
      var key = String(o.key), label = el('label', 'd-opt');
      var radio = el('input');
      radio.type = 'radio';
      radio.setAttribute('name', 'dc-choice');
      radio.value = key;
      radio.checked = vm.choice === key;
      radio.setAttribute('aria-labelledby', 'dc-o' + i);
      radio.setAttribute('aria-describedby', 'dc-oi' + i);
      radio.addEventListener('change', function () { if (radio.checked) DecisionViewModel.choose(key); });
      label.appendChild(radio);
      var mark = dcHidden(key.length <= 2 ? key : String(i + 1));
      mark.className = 'd-opt-k';
      label.appendChild(mark);
      var name = el('span', 'd-opt-l', String(o.label || key));
      name.id = 'dc-o' + i;
      var implication = el('span', 'd-opt-i', String(o.implication || ''));
      implication.id = 'dc-oi' + i;
      label.appendChild(name);
      label.appendChild(implication);
      grid.appendChild(label);
    });
    group.appendChild(grid);
    return group;
  }
  // gap 25: free text is the answer only when the decision offers no options; otherwise it is a note.
  function dcNoteRow(hasOptions) {
    var row = el('div', 'formrow');
    var label = el('label', 'lbl', hasOptions ? 'Note ' : 'Your answer ');
    label.setAttribute('for', 'dc-note');
    label.appendChild(el('span', hasOptions ? 'opt' : 'req', hasOptions ? 'optional · sent with your answer' : 'required'));
    var box = el('textarea', 'field w');
    box.id = 'dc-note';
    box.setAttribute('rows', '3');
    box.setAttribute('aria-required', String(!hasOptions));
    box.setAttribute('placeholder', hasOptions ? 'Why this one, or anything the agent should know' : 'Answer in your own words. This one has no options to pick from.');
    box.value = DecisionViewModel.note;
    box.addEventListener('input', function () { DecisionViewModel.note = box.value; });
    row.appendChild(label);
    row.appendChild(box);
    return row;
  }
  function dcRephraseArea(d) {
    var vm = DecisionViewModel;
    var area = el('section', 'd-reph');
    area.id = 'dc-reph';
    area.setAttribute('aria-labelledby', 'dc-reph-h');
    area.hidden = vm.mode !== 'rephrase';
    var h = el('h3', 'd-h3', 'Rephrase this');
    h.id = 'dc-reph-h';
    area.appendChild(h);
    area.appendChild(el('p', 'd-reph-lede', 'Say what is unclear. The supervisor gets the question restated and brings it back here with the original kept underneath. Nothing is answered, and the decision stays open.'));
    area.appendChild(dcConfuseRow());
    area.appendChild(dcGuideRow());
    area.appendChild(dcDestLine('Where it goes', dcRephraseDest(d), 'd-to-sup'));
    var err = el('p', 'validation');
    err.id = 'dc-reph-err';
    err.setAttribute('role', 'alert');
    err.hidden = true;
    area.appendChild(err);
    return area;
  }
  function dcRephraseDest(d) {
    return dcQueued()
      ? 'To the supervisor’s mailbox. It isn’t running, so the request waits there.'
      : 'To the supervisor. ' + String(dcObject(d.raised_by).agent || 'The agent') + ' is not answered and keeps waiting.';
  }
  function dcConfuseRow() {
    var row = el('div', 'formrow');
    var label = el('label', 'lbl', 'What’s confusing? ');
    label.setAttribute('for', 'dc-confuse');
    label.appendChild(el('span', 'req', 'required'));
    var box = el('textarea', 'field w');
    box.id = 'dc-confuse';
    box.setAttribute('rows', '3');
    box.setAttribute('aria-required', 'true');
    box.setAttribute('placeholder', 'What would you need to know to answer?');
    box.value = DecisionViewModel.rephrase.asked;
    row.appendChild(label);
    row.appendChild(box);
    return row;
  }
  function dcGuideRow() {
    var row = el('div', 'formrow');
    var label = el('label', 'lbl', 'Guidance for the rephrase ');
    label.setAttribute('for', 'dc-guide');
    label.appendChild(el('span', 'opt', 'optional'));
    var box = el('textarea', 'field w');
    box.id = 'dc-guide';
    box.setAttribute('rows', '2');
    box.setAttribute('placeholder', 'e.g. Put the options side by side, with what each one costs');
    box.value = DecisionViewModel.rephrase.guidance;
    row.appendChild(label);
    row.appendChild(box);
    return row;
  }
  function dcLifeSection(heading) {
    var life = el('section', 'd-life');
    life.setAttribute('aria-labelledby', 'dc-life-h');
    var h = el('h3', 'd-h3', heading);
    h.id = 'dc-life-h';
    h.setAttribute('tabindex', '-1');
    life.appendChild(h);
    var steps = el('ol', 'd-steps');
    steps.id = 'dc-steps';
    life.appendChild(steps);
    return life;
  }
  function dcAnswerText(d) {
    var vm = DecisionViewModel, a = d.answer ? dcObject(d.answer) : null;
    if (a) return dcRecordedAnswer(d);
    var opt = dcOptions(d).filter(function (o) { return o.key === vm.choice; })[0];
    var note = vm.note.trim();
    if (!opt) return note;
    return String(opt.label) + (note ? ' (' + note + ')' : '');
  }
  function dcSentBody(body, d) {
    var answered = el('div', 'd-answered');
    answered.appendChild(el('p', 'd-h3', 'Your answer'));
    answered.appendChild(el('p', 'd-answered-t', dcAnswerText(d)));
    answered.appendChild(el('p', 'd-prov', 'Answered here, on the web · just now'));
    body.appendChild(answered);
    body.appendChild(dcDestLine('Where it goes', DecisionViewModel.destination, dcQueued() ? 'd-queued' : ''));
    body.appendChild(dcErrBox());
    body.appendChild(dcLifeSection('What happens to your answer'));
    body.appendChild(dcHistoryFold(d));
  }
  function dcWentTo(d) {
    if (d.status === 'withdrawn') return 'Nothing goes out: the decision was withdrawn.';
    if (d.status === 'settled') return 'Nothing goes out: the answer is on the pull request.';
    var to = dcWhereTo(d);
    return (to ? 'Answer ' + to + '. ' : '') + dcOutcome(d).said;
  }
  function dcReadonlyBody(body, d) {
    var a = d.answer ? dcObject(d.answer) : null, oc = dcOutcome(d);
    if (a) {
      var answered = el('div', 'd-answered');
      answered.appendChild(el('p', 'd-h3', 'The answer'));
      answered.appendChild(el('p', 'd-answered-t', dcRecordedAnswer(d)));
      answered.appendChild(el('p', 'd-prov', (a.via === 'web' ? 'Answered here, on the web' : 'Answered via ' + dcVia(a.via)) +
        (dcAgo(a.at) ? ' · ' + dcAgo(a.at) : '')));
      body.appendChild(answered);
    }
    if (d.status === 'settled') body.appendChild(dcSettledReply(d));
    body.appendChild(dcDestLine(oc.pending || d.status === 'failed' ? 'Where it goes' : 'Where it went', DecisionViewModel.destination, ''));
    body.appendChild(dcErrBox());
    body.appendChild(dcLifeSection('What happened'));
    body.appendChild(dcClosingLine(d));
    body.appendChild(dcHistoryFold(d));
  }
  function dcSettledReply(d) {
    var st = dcObject(d.settlement), reply = el('div', 'd-answered');
    reply.appendChild(el('p', 'd-h3', 'The reply'));
    reply.appendChild(el('p', 'd-answered-t', String(st.text || '')));
    if (st.matched) reply.appendChild(el('p', 'd-prov', 'Read as: ' + dcMatchedLabel(d)));
    if (d.pr) {
      var on = el('p', 'd-prov'), href = dcSettledHref(d), pr = el(href ? 'a' : 'span', null, 'On PR #' + d.pr.num);
      if (href) { pr.setAttribute('href', href); pr.setAttribute('target', '_blank'); pr.setAttribute('rel', 'noopener'); }
      on.appendChild(pr);
      reply.appendChild(on);
    }
    return reply;
  }
  function dcClosingLine(d) {
    if (d.status === 'settled') return el('p', 'd-ro', 'If this reply is not your answer, give your answer in the supervisor chat. It replaces this.');
    var p = el('p', 'd-ro', 'This decision is closed and kept as a record.');
    if (!d.answer || d.status === 'withdrawn') return p;
    dcText(p, ' To reopen it, run ');
    p.appendChild(el('code', null, 'af decision reopen ' + d.id + ' --reason "<why>"'));
    dcText(p, ' in your own shell.');
    return p;
  }
  function dcRenderSteps() {
    var said = { done: 'done', pending: 'pending, not yet confirmed', todo: 'not yet', unknown: 'unknown', skip: 'not needed' };
    var host = byId('dc-steps');
    if (!host) return;
    dcClear(host);
    DecisionViewModel.lifecycle.forEach(function (s) {
      var li = el('li', 'd-step d-s-' + s.state);
      li.appendChild(el('span', 'd-step-l', s.label));
      if (s.meta) li.appendChild(el('span', 'd-step-m', s.meta));
      li.appendChild(el('span', 'sr-only', ', ' + said[s.state]));
      host.appendChild(li);
    });
  }
  function dcRenderFoot() {
    var vm = DecisionViewModel, foot = byId('dc-foot');
    if (!foot) return;
    dcClear(foot);
    if (vm.mode === 'answer') {
      var reph = el('button', 'btn', 'Rephrase this');
      reph.type = 'button';
      reph.id = 'dc-reph-open';
      reph.addEventListener('click', function () { DecisionViewModel.openRephrase(); });
      var send = el('button', 'btn primary', 'Send to supervisor');
      send.type = 'button';
      send.id = 'dc-send';
      send.addEventListener('click', function () { DecisionViewModel.send(); });
      foot.appendChild(reph);
      foot.appendChild(el('span', 'd-grow'));
      foot.appendChild(send);
      return;
    }
    if (vm.mode === 'rephrase') {
      var cancel = el('button', 'btn', 'Cancel');
      cancel.type = 'button';
      cancel.id = 'dc-reph-cancel';
      cancel.addEventListener('click', function () { DecisionViewModel.cancelRephrase(); });
      var ask = el('button', 'btn primary', 'Send rephrase request');
      ask.type = 'button';
      ask.id = 'dc-reph-send';
      ask.addEventListener('click', function () { DecisionViewModel.sendRephrase(); });
      foot.appendChild(cancel);
      foot.appendChild(el('span', 'd-grow'));
      foot.appendChild(ask);
      return;
    }
    foot.appendChild(el('span', 'd-grow'));
    var done = el('button', 'btn primary', 'Back to the wall');
    done.type = 'button';
    done.id = 'dc-done';
    done.addEventListener('click', function () { DecisionViewModel.close(); });
    foot.appendChild(done);
  }
  function dcMeasureTopbar() {
    var bar = document.querySelector('.topbar'), view = byId('view-decisions');
    if (!bar || !view || !view.style || typeof view.style.setProperty !== 'function' || typeof bar.getBoundingClientRect !== 'function') return;
    var h = Math.ceil(bar.getBoundingClientRect().height);
    if (h > 0) view.style.setProperty('--topbar-h', h + 'px');
  }
  function dcWire() {
    document.querySelectorAll('#view-decisions [data-seg]').forEach(function (b) {
      b.addEventListener('click', function () { DecisionsViewModel.setSegment(b.getAttribute('data-seg')); });
    });
    document.querySelectorAll('#view-decisions [data-src]').forEach(function (b) {
      b.addEventListener('click', function () { DecisionsViewModel.toggleSource(b.getAttribute('data-src')); });
    });
    document.querySelectorAll('#view-decisions [data-loc]').forEach(function (b) {
      b.addEventListener('click', function () { DecisionsViewModel.setLocation(b.getAttribute('data-loc')); });
    });
    var halted = byId('d-halted'); if (halted) halted.addEventListener('click', function () { DecisionsViewModel.toggleHalted(); });
    var clear = byId('d-clear-all'); if (clear) clear.addEventListener('click', function () { DecisionsViewModel.clearFilters(); });
    var retry = byId('d-retry'); if (retry) retry.addEventListener('click', function () { DecisionsViewModel.load(false); });
    var see = byId('d-see-decided'); if (see) see.addEventListener('click', function () { DecisionsViewModel.setSegment('decided'); });
    var review = byId('d-review-decided');
    if (review) review.addEventListener('click', function (e) { e.preventDefault(); DecisionsViewModel.setSegment('decided'); });
    var bands = byId('d-bands');
    // The meters start staggered, so the sweep is over only when the last one finishes.
    if (bands) bands.addEventListener('animationend', function (e) {
      if (e.animationName !== 'd-sweep') return;
      var meters = bands.querySelectorAll('.d-meter > i');
      if (e.target === meters[meters.length - 1]) bands.classList.remove('d-sweeping');
    });
    var x = byId('dc-x'); if (x) x.addEventListener('click', function () { DecisionViewModel.close(); });
    var form = byId('dc-form'); if (form) form.addEventListener('submit', function (e) { e.preventDefault(); });
    var dlg = byId('dc'); if (dlg) dlg.addEventListener('close', function () { dcDialogClosed(); });
  }

  // =========================================================================
  // AppViewModel — shell / nav / staleness.
  // =========================================================================
  var AppViewModel = {
    currentRoute: 'floor',
    lastUpdated: '',
    navigate: function (route) {
      // Parameterized detail route ("agent/<name>") is parsed FIRST — BEFORE the syncNav(route)
      // below — because a bare syncNav('agent/x') matches no nav anchor and would clear every
      // highlight. The Floor tab stays lit while a detail view is open.
      if (route.indexOf('agent/') === 0) {
        this.currentRoute = route;
        syncNav('floor');
        AgentDetailViewModel.activate(route.slice(6));
        return;
      }
      if (route.indexOf('decisions/') === 0) {
        this.currentRoute = route;
        syncNav('decisions');
        showDecisions();
        dcRender(false);
        DecisionViewModel.activate(route.slice('decisions/'.length));
        DecisionsViewModel.load(false);
        return;
      }
      // #534: the formulas family lives in the transplanted prototype behind #formulaFrame.
      // Entering a route points the persistent iframe at the approved document; leaving the
      // family never unloads it (the section only hides), so unsaved edits survive tab switches.
      // In-frame navigation and dirty guarding are the prototype's own bytes. The formulas/new and
      // formulas/{name} branches below exist to satisfy the route-contract trace for the three
      // declared routes, but are currently unreachable: nothing in the shipped shell navigates to
      // them (no hash/popstate router; the transplant uses its own cross-document <a href> links and
      // never calls back into AppViewModel). Deep-linking is a declined/future enhancement
      // (design 502, Decision 10).
      if (route === 'formulas' || route === 'formulas/new' || route.indexOf('formulas/') === 0) {
        this.currentRoute = route;
        syncNav('formulas');
        showFormulas();
        var frame = byId('formulaFrame');
        if (!frame) { return; }
        if (route === 'formulas/new') { frame.src = '/formula-editor/screens/wizard.html'; return; }
        if (route === 'formulas') {
          if (!frame.getAttribute('src')) { frame.src = '/formula-editor/screens/roster.html'; }
          return;
        }
        var name = route.slice('formulas/'.length);
        API.get('/api/formulas/' + encodeURIComponent(name)).then(function (env) {
          if (env.ok && env.data && typeof env.data.text === 'string') {
            try {
              window.sessionStorage.setItem('af-open',
                JSON.stringify({ name: env.data.name + '.formula.toml', text: env.data.text, mode: 'demo' }));
            } catch (e) { /* handoff degraded — the editor boots its default */ }
            frame.src = '/formula-editor/screens/editor.html';
          } else {
            frame.src = '/formula-editor/screens/roster.html';
          }
        }, function () { frame.src = '/formula-editor/screens/roster.html'; });
        return;
      }
      this.currentRoute = route;
      syncNav(route);                                               // move the highlight first, for every route
      if (route === 'sling') { SlingViewModel.activate(); return; }
      if (route === 'dispatch') { DispatchViewModel.activate(); return; }
      if (route === 'settings') { SettingsViewModel.activate(); return; }
      if (route === 'prototypes') { PrototypesViewModel.activate(); return; }
      // #580: below syncNav(route) deliberately. Above it the highlight would never move; below
      // goHome() the branch would still run, but after the route had been reset to Floor.
      if (route === 'telemetry') { TelemetryViewModel.activate(); return; }
      if (route === 'decisions') { showDecisions(); dcRender(false); DecisionsViewModel.load(false); return; }
      if (route === 'floor') { showFloor(); return; }
      this.goHome();                                                // unknown route → home, silently
    },
    goHome: function () { this.currentRoute = 'floor'; syncNav('floor'); showFloor(); },
    refresh: function () { return FloorViewModel.refresh(); }
  };

  // ---- response handlers ----
  function report(okMsg) {
    return function (env) {
      if (env && env.ok) { toast(okMsg); }
      else if (env) {
        // 409 ⇒ busy/orchestrated; surface the friendly server message.
        toast(env.message || 'action failed');
      }
      return env;
    };
  }
  function done(vm) { return function (env) { vm.transitioning = false; FloorViewModel.refresh(); return env; }; }
  function showError(msg) {
    var box = byId('errbox'); var m = byId('errmsg');
    if (m) m.textContent = msg;
    if (box) box.hidden = false;
    byId('grid').innerHTML = '';
    byId('empty').hidden = true;
  }
  function cap(s) { return s ? s.charAt(0).toUpperCase() + s.slice(1) : s; }

  // ---- rendering ----
  function render() {
    var grid = byId('grid'); if (!grid) return;
    var lit = FloorViewModel.agents.filter(function (a) { return a.running; });
    var allowed = FILTERS[FloorViewModel.statusFilter];
    var q = FloorViewModel.query;
    // The "Stopped" segment shows ONLY dark cards: the lit grid is emptied for it (no FILTERS['stopped']
    // entry — that would wrongly run against the running grid).
    var stoppedOnly = FloorViewModel.statusFilter === 'stopped';
    var shown = stoppedOnly ? [] : lit.filter(function (a) {
      if (allowed && allowed.indexOf(a.status) === -1) return false;
      if (q && a.name.toLowerCase().indexOf(q) === -1) return false;
      return true;
    });

    grid.innerHTML = '';
    shown.forEach(function (a) { grid.appendChild(card(a)); });

    byId('lit-count').textContent = String(lit.length);
    byId('lit-label').textContent = String(lit.length);
    // #empty stays keyed on lit.length: "No agents running" remains
    // literally true even when dark cards are visible — stopped agents are, by definition, not running.
    byId('empty').hidden = lit.length !== 0;

    renderDarkGroup(q); // additive pass, AFTER the untouched lit pipeline above
  }

  // The dimmed "Dark" group: stopped agents as dimmed cards, appended AFTER the
  // lit pipeline. Keyed on !a.running — NEVER status === "stopped", which diverges on the
  // liveness-probe-failure path. It honors the "Stopped" segment itself: visible only under the All
  // or Stopped filters.
  function renderDarkGroup(q) {
    var darkGrid = byId('dark-grid'); if (!darkGrid) return;
    var f = FloorViewModel.statusFilter;
    var show = (f === 'all' || f === 'stopped');
    var dark = show ? FloorViewModel.agents.filter(function (a) { return !a.running; }) : [];
    if (q) { dark = dark.filter(function (a) { return a.name.toLowerCase().indexOf(q) > -1; }); }

    darkGrid.innerHTML = '';
    dark.forEach(function (a) { darkGrid.appendChild(darkCard(a)); });

    var label = byId('dark-label');
    if (label) label.hidden = dark.length === 0;
    var dc = byId('dark-count'); if (dc) dc.textContent = String(dark.length);
    darkGrid.hidden = dark.length === 0;
  }

  // openStepOf is the one test of "does the row name an open step" for both the line and Up. It
  // never falls back to step_id: a ready step can belong to another agent.
  function openStepOf(a) {
    if (!a || !a.open_step_id) return null;
    return { id: a.open_step_id, title: a.open_step_title };
  }

  // af sling prefixes every step bead's title with "Step: "; the strip is display only.
  function openStepLabel(s) {
    var t = s.title || '';
    if (t.indexOf('Step: ') === 0) t = t.slice('Step: '.length);
    return t || s.id;
  }

  // darkCard is the stopped-agent card variant: dimmed, name + "Stopped" badge + last-known formula
  // and View, plus the open step and Up when the row names one. It never has a Down/Reset menu,
  // since a stopped agent has nothing to stop.
  function darkCard(a) {
    var li = el('li', 'sign s-idle dark');
    li.setAttribute('data-name', a.name);
    li.setAttribute('data-status', 'stopped');

    var badges = el('div', 'badges');
    var badge = el('span', 'badge neutral');
    badge.appendChild(document.createTextNode('Stopped'));
    badges.appendChild(badge);
    // A latched breaker outlives the session it halted, so a stopped card is exactly where an
    // operator needs to see that this agent will not be recycled until `af recovery reset`.
    appendHealthBadges(badges, a);
    li.appendChild(badges);

    li.appendChild(el('div', 'name', a.name));

    var step = el('div', 'step');
    step.appendChild(el('span', 'tt', a.formula ? ('last: ' + a.formula) : 'no recorded formula'));
    li.appendChild(step);

    // A step and a button taken from data the Floor could not refresh would be presented as current fact.
    var open = FloorViewModel.readFailed || a.step_state === 'error' ? null : openStepOf(a);
    if (!FloorViewModel.readFailed && a.step_state === 'error') {
      var unknown = el('div', 'step');
      unknown.appendChild(el('span', 'tt', 'step unknown: the issue store could not be read'));
      li.appendChild(unknown);
    }
    if (open) {
      var current = el('div', 'step');
      current.appendChild(el('span', 'nm', 'Current Step:'));
      current.appendChild(el('span', 'tt', openStepLabel(open)));
      li.appendChild(current);
    }

    var acts = el('div', 'acts');
    var view = el('button', 'btn primary', 'View');
    view.type = 'button';
    view.addEventListener('click', function () { FloorViewModel.viewAgent(a.name); });
    acts.appendChild(view);
    if (open) {
      var up = el('button', 'btn', 'Up');
      up.type = 'button';
      // The group is rebuilt on every poll, so the in-flight state lives in the view-model.
      var st = FloorViewModel.starting[a.name];
      if (st) { up.disabled = true; up.textContent = st === 'queued' ? 'Queued' : 'Starting…'; }
      up.addEventListener('click', function () { FloorViewModel.upAgent(a.name); });
      acts.appendChild(up);
    }
    li.appendChild(acts);
    return li;
  }

  // showStartReport is read after the refresh. No title says this click started the agent: exit 0
  // also covers one that was already running, and a request with no reply may still have started it.
  function showStartReport(name, reply) {
    var box = byId('start-report'); if (!box) return;
    var title, text;
    if (reply.error) {
      title = 'Up ' + name + ': no reply from the console';
      text = String(reply.error);
    } else {
      text = (reply.env && reply.env.message) || '';
      if (!reply.env || !reply.env.ok) title = 'Up ' + name + ': the start did not complete';
      else if (FloorViewModel.readFailed) title = 'Up ' + name + ': af up exited 0; the Floor could not be re-read';
      else if (FloorViewModel.agents.some(function (a) { return a.name === name && a.running; })) {
        title = 'Up ' + name + ': af up exited 0, and ' + name + ' is running';
      } else title = 'Up ' + name + ': af up exited 0, and ' + name + ' is not running';
    }
    byId('start-report-title').textContent = title;
    byId('start-report-text').textContent = text;
    box.hidden = false;
    box.scrollIntoView({ block: 'nearest' });
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  function card(a) {
    var s = STATUS[a.status] || STATUS.idle;
    var li = el('li', 'sign ' + s.cls);
    li.setAttribute('data-name', a.name);
    li.setAttribute('data-status', a.status);

    // badges
    var badges = el('div', 'badges');
    var badge = el('span', s.neutral ? 'badge neutral' : 'badge');
    if (!s.neutral) badge.appendChild(el('span', 'pip'));
    badge.appendChild(document.createTextNode(s.label));
    badges.appendChild(badge);
    if (s.gate) {
      var g = el('span', 'badge gate'); g.appendChild(el('span', 'pip'));
      g.appendChild(document.createTextNode('Gate')); badges.appendChild(g);
    }
    appendHealthBadges(badges, a);
    li.appendChild(badges);

    if (s.gate) li.appendChild(el('div', 'gate-line', 'Gate · your input needed'));

    li.appendChild(el('div', 'name', a.name));

    var step = el('div', 'step');
    step.appendChild(el('span', 'nm', a.step_id || '—'));
    step.appendChild(el('span', 'tt', a.step_title || s.label));
    li.appendChild(step);

    var input = el('p', 'input');
    input.appendChild(document.createTextNode('Input: '));
    input.appendChild(el('b', null, summarizeInputs(a)));
    li.appendChild(input);

    // actions
    var acts = el('div', 'acts');
    var view = el('button', 'btn primary', 'View');
    view.type = 'button';
    view.addEventListener('click', function () { FloorViewModel.viewAgent(a.name); });
    acts.appendChild(view);

    var menu = el('details', 'menu');
    var summary = document.createElement('summary');
    summary.textContent = 'Down ▾';
    menu.appendChild(summary);
    var pop = el('div', 'menu-pop');
    var down = el('button', null, 'Down'); down.type = 'button';
    down.addEventListener('click', function () { menu.open = false; FloorViewModel.downAgent(a.name); });
    var reset = el('button', 'danger', 'Down & Reset'); reset.type = 'button';
    reset.addEventListener('click', function () { menu.open = false; FloorViewModel.resetAgent(a.name); });
    pop.appendChild(down); pop.appendChild(reset);
    menu.appendChild(pop);
    acts.appendChild(menu);

    li.appendChild(acts);
    return li;
  }

  function summarizeInputs(a) {
    if (a.inputs && Object.keys(a.inputs).length) {
      return Object.keys(a.inputs).map(function (k) { return k + '=' + a.inputs[k]; }).join(' · ');
    }
    if (a.formula) return a.formula;
    return '—';
  }

  // ---- staleness clock (fed by AssembledAt) ----
  function tickStale() {
    var el2 = byId('stale'); if (!el2) return;
    // The strip's "updated Ns ago" follows whichever view last refreshed (Floor or Dispatch).
    var src = AppViewModel.lastUpdated || FloorViewModel.lastUpdated;
    if (!src) { el2.textContent = 'just now'; return; }
    var ageMs = Date.now() - new Date(src).getTime();
    if (isNaN(ageMs)) { el2.textContent = 'just now'; return; }
    var s = Math.max(0, Math.round(ageMs / 1000));
    if (s < 2) el2.textContent = 'just now';
    else if (s < 60) el2.textContent = s + 's ago';
    else el2.textContent = Math.round(s / 60) + 'm ago';
  }

  function syncFilterButtons() {
    var seg = document.querySelectorAll('.seg button');
    seg.forEach(function (b) {
      b.setAttribute('aria-pressed', b.getAttribute('data-filter') === FloorViewModel.statusFilter ? 'true' : 'false');
    });
  }

  // Single source of truth for the active-nav highlight: set aria-current="page" on the nav
  // anchor whose data-route matches the active route, clear it from all others. The CSS rule
  // `.app .nav a[aria-current="page"]` (main.css) renders from this — JS owns the attribute.
  function syncNav(route) {
    document.querySelectorAll('.nav a').forEach(function (a) {
      if (a.getAttribute('data-route') === route) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
  }

  // ---- wire DOM → view-models ----
  function wire() {
    byId('pwr-start').addEventListener('click', function () { PowerBarViewModel.startFactory(); });
    byId('pwr-shutdown').addEventListener('click', function () { PowerBarViewModel.shutDown(); });
    byId('pwr-shutdown-reset').addEventListener('click', function () { PowerBarViewModel.shutDownReset(); });
    var es = byId('empty-start'); if (es) es.addEventListener('click', function () { PowerBarViewModel.startFactory(); });
    var srd = byId('start-report-dismiss'); if (srd) srd.addEventListener('click', function () { FloorViewModel.dismissStartReport(); });
    byId('refresh').addEventListener('click', function () { AppViewModel.refresh(); toast('Floor refreshed'); });

    byId('floor-search').addEventListener('input', function (e) { FloorViewModel.search(e.target.value); });
    var ss = byId('sling-search'); if (ss) ss.addEventListener('input', function (e) { SlingViewModel.search(e.target.value); });

    var dr = byId('dispatch-refresh'); if (dr) dr.addEventListener('click', function () { DispatchViewModel.refresh(); toast('Dispatch refreshed'); });
    var sar = byId('set-add-row'); if (sar) sar.addEventListener('click', function () { SettingsViewModel.addRow(); });
    var srl = byId('set-reload'); if (srl) srl.addEventListener('click', function () { reloadSettings(); });
    // Each settings panel owns its own Save. There is deliberately no factory-wide settings save to
    // bind here: one button that wrote four files is what made a partial write possible (AC-5).
    wireSettingsPanels();
    var pf = byId('proto-fb-form'); if (pf) pf.addEventListener('submit', function (e) { e.preventDefault(); PrototypesViewModel.send(); });
    var amf = byId('agent-mail-form'); if (amf) amf.addEventListener('submit', function (e) { e.preventDefault(); AgentDetailViewModel.send(); });
    var aback = byId('agent-back'); if (aback) aback.addEventListener('click', function () { AppViewModel.goHome(); });

    // #580: the telemetry section owns its refresh and filters. The shared chrome strip is not
    // route-aware — its #refresh is hardcoded to the Floor — so reusing it here would refresh the
    // wrong view.
    var tr = byId('tel-refresh'); if (tr) tr.addEventListener('click', function () { TelemetryViewModel.refresh().then(function () { toast('Telemetry refreshed'); }); });
    var ta = byId('tel-agent'); if (ta) ta.addEventListener('change', function () { TelemetryViewModel.setFilter({ agent: ta.value }); });
    var ti = byId('tel-instance'); if (ti) ti.addEventListener('change', function () { TelemetryViewModel.setFilter({ instance: ti.value }); });
    var tm = byId('tel-model'); if (tm) tm.addEventListener('change', function () { TelemetryViewModel.setFilter({ model: tm.value }); });
    var tsp = byId('tel-step'); if (tsp) tsp.addEventListener('change', function () { TelemetryViewModel.setFilter({ step: tsp.value }); });
    var tsi = byId('tel-since'); if (tsi) tsi.addEventListener('change', function () { TelemetryViewModel.setFilter(telInstantPatch('since', tsi.value)); });
    var tun = byId('tel-until'); if (tun) tun.addEventListener('change', function () { TelemetryViewModel.setFilter(telInstantPatch('until', tun.value)); });
    var r24 = byId('tel-range-24h'); if (r24) r24.addEventListener('click', function () { TelemetryViewModel.choosePreset('24h'); });
    var r7 = byId('tel-range-7d'); if (r7) r7.addEventListener('click', function () { TelemetryViewModel.choosePreset('7d'); });
    var r30 = byId('tel-range-30d'); if (r30) r30.addEventListener('click', function () { TelemetryViewModel.choosePreset('30d'); });
    var rall = byId('tel-range-all'); if (rall) rall.addEventListener('click', function () { TelemetryViewModel.choosePreset('all'); });
    document.querySelectorAll('.seg button').forEach(function (b) {
      b.addEventListener('click', function () { FloorViewModel.filterByStatus(b.getAttribute('data-filter')); });
    });
    document.querySelectorAll('.nav a[data-route]').forEach(function (a) {
      a.addEventListener('click', function (e) { e.preventDefault(); AppViewModel.navigate(a.getAttribute('data-route')); });
    });
    byId('brand-home').addEventListener('click', function () { AppViewModel.goHome(); });
    dcWire();
  }

  // ---- boot ----
  function boot() {
    wire();
    syncNav(AppViewModel.currentRoute);                            // JS owns the initial highlight (not the frozen HTML attr)
    // The first refresh is no operator request either, and the page's build was minted moments ago.
    FloorViewModel.refresh(true);
    // The nav count is the Decisions tab's only presence on other views, so the ledger is read at boot.
    dcRestoreView();
    DecisionsViewModel.load(true);
    // A build reload lands the operator on the route they asked for; the key is consumed so a later
    // manual reload starts at the Floor as before.
    var route = '';
    try {
      route = window.sessionStorage.getItem(BUILD_ROUTE_KEY) || '';
      window.sessionStorage.removeItem(BUILD_ROUTE_KEY);
    } catch (e) { /* no sessionStorage — no build reload stored a route */ }
    if (route) { AppViewModel.navigate(route); }
    setInterval(function () {
      FloorViewModel.refresh(true);
      // Poll the dispatch feed too while its view is active (same 5s cadence).
      if (AppViewModel.currentRoute === 'dispatch') { DispatchViewModel.refresh(true); }
      // Poll the open agent-detail view too (poll-ONLY-while-open) — keyed on the
      // parameterized "agent/" route so the snapshot refreshes every 5s exactly while it is visible.
      if (AppViewModel.currentRoute.indexOf('agent/') === 0) { AgentDetailViewModel.refresh(true); }
      // The nav count every sixth tick, and every tick while the open dialog waits on a delivery proof.
      dcTicks++;
      if (dcTicks % 6 === 0 || dcAwaitingDelivery()) { DecisionsViewModel.load(true); }
    }, 5000);
    setInterval(tickStale, 1000);                                  // honest staleness clock
    window.setTimeout(function () { document.body.classList.remove('boot'); }, 1400);
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot);
  else boot();

  // expose for verification / debugging (the logical view-model contract)
  window.setAuthToken = setAuthToken;
  // window.API stays exposed for verification and for shell-level consumers; the transplanted
  // formula editor (#534) talks to the server through its own live-store module instead.
  window.API = API;
  window.AppViewModel = AppViewModel;
  window.PowerBarViewModel = PowerBarViewModel;
  window.ConfirmViewModel = ConfirmViewModel;
  window.FloorViewModel = FloorViewModel;
  window.SlingViewModel = SlingViewModel;
  window.DispatchViewModel = DispatchViewModel;
  window.SettingsViewModel = SettingsViewModel;
  window.PrototypesViewModel = PrototypesViewModel;
  window.AgentDetailViewModel = AgentDetailViewModel;
  window.TelemetryViewModel = TelemetryViewModel;
  window.DecisionsViewModel = DecisionsViewModel;
  window.DecisionViewModel = DecisionViewModel;
})();
