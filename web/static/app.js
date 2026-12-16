// Footman settings page. Plain JavaScript, no framework, no build step.
// Everything that comes from outside (plugin descriptions, the action log) is
// put in the page with textContent, never innerHTML.
'use strict';

(function () {
  const SECTIONS = [
    ['status', 'Status'],
    ['plugins', 'Plugins'],
    ['permissions', 'Permissions'],
    ['settings', 'Settings'],
    ['actions', 'Action log'],
  ];

  const state = { csrf: '', canRestart: false, restart: [], stop: null };
  const main = document.getElementById('main');
  const banner = document.getElementById('banner');

  // ---------- small helpers ----------

  // h builds an element. props: class, on* handlers, and plain attributes
  // (value and checked are set as properties). Children are nodes or text.
  function h(tag, props, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(props || {})) {
      if (v === undefined || v === null || v === false) continue;
      if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
      else if (k === 'class') el.className = v;
      else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'hidden') el[k] = v;
      else el.setAttribute(k, v === true ? '' : String(v));
    }
    for (const kid of kids.flat(Infinity)) {
      if (kid === undefined || kid === null || kid === false) continue;
      el.appendChild(typeof kid === 'string' || typeof kid === 'number' ? document.createTextNode(String(kid)) : kid);
    }
    return el;
  }

  // fill replaces el's children with kids, which may be nodes, text, nested
  // lists, or nothing (null and false are skipped, as in h).
  function fill(el, ...kids) {
    el.replaceChildren(...kids.flat(Infinity).filter((k) => k !== null && k !== undefined && k !== false));
  }

  async function api(method, path, body) {
    const opt = { method, credentials: 'same-origin', headers: { Accept: 'application/json' } };
    if (method !== 'GET') {
      opt.headers['Content-Type'] = 'application/json';
      opt.headers['X-CSRF-Token'] = state.csrf;
      opt.body = JSON.stringify(body || {});
    }
    const res = await fetch(path, opt);
    let data = null;
    try { data = await res.json(); } catch (_) { /* not JSON */ }
    if (!res.ok) {
      const err = new Error((data && data.error) || res.statusText || 'request failed');
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  function setBanner() {
    banner.replaceChildren();
    if (!state.restart.length) { banner.hidden = true; return; }
    banner.hidden = false;
    banner.appendChild(h('span', null, 'Restart Footman to apply your changes (' + state.restart.join('; ') + ').'));
    if (state.canRestart) {
      banner.appendChild(h('button', { type: 'button', onclick: restartNow }, 'Restart Footman'));
    } else {
      banner.appendChild(h('span', null, 'Run: ', h('code', null, 'systemctl --user restart footman')));
    }
  }

  function noteRestart(list) {
    if (Array.isArray(list)) { state.restart = list; setBanner(); }
  }

  async function restartNow() {
    const ok = await confirmDialog({
      title: 'Restart Footman?',
      body: [h('p', null, 'Footman stops listening for a few seconds while it restarts. This page keeps working afterwards.')],
      okLabel: 'Restart',
    });
    if (!ok) return;
    try {
      await api('POST', '/api/restart', { confirm: true });
      fill(banner, h('span', null, 'Restarting… this page reconnects by itself.'));
      waitForDaemon();
    } catch (e) {
      fill(banner, h('span', { class: 'bad' }, 'Could not restart: ' + e.message));
    }
  }

  // A plugin change only takes effect when Footman starts, so it restarts
  // straight away when it can, rather than leaving a banner to be missed.
  async function applyPluginChange(list) {
    noteRestart(list);
    if (!state.canRestart || !Array.isArray(list) || !list.length) return;
    try {
      await api('POST', '/api/restart', { confirm: true });
      fill(banner, h('span', null, 'Restarting Footman to load the change… this page reconnects by itself.'));
      banner.hidden = false;
      waitForDaemon();
    } catch (e) {
      fill(banner, h('span', { class: 'bad' }, 'Could not restart: ' + e.message));
    }
  }

  function waitForDaemon() {
    let tries = 0;
    const t = setInterval(async () => {
      tries++;
      try {
        await api('GET', '/api/status');
        clearInterval(t);
        state.restart = [];
        setBanner();
        route();
      } catch (_) {
        if (tries > 60) { clearInterval(t); fill(banner, h('span', null, 'Footman did not come back. Check it with: footman status')); }
      }
    }, 2000);
  }

  // confirmDialog shows a modal and resolves true on OK. body is a list of
  // nodes. danger styles the OK button as destructive.
  // validate, if given, says whether OK may be pressed; it is asked again
  // whenever something in the dialog changes.
  function confirmDialog({ title, body, okLabel, danger, validate }) {
    return new Promise((resolve) => {
      const dlg = document.getElementById('dlg');
      const ok = h('button', { type: 'button', class: danger ? 'danger' : 'primary' }, okLabel || 'OK');
      const cancel = h('button', { type: 'button' }, 'Cancel');
      const refresh = () => { ok.disabled = validate ? !validate() : false; };
      const done = (v) => { dlg.oninput = null; dlg.oncancel = null; dlg.close(); dlg.replaceChildren(); resolve(v); };
      ok.addEventListener('click', () => done(true));
      cancel.addEventListener('click', () => done(false));
      dlg.oncancel = () => { dlg.oninput = null; dlg.oncancel = null; resolve(false); };
      dlg.oninput = refresh;
      fill(dlg, h('h2', null, title), ...body, h('div', { class: 'actions' }, cancel, ok));
      refresh();
      dlg.showModal();
      cancel.focus();
    });
  }

  function badge(text, kind) { return h('span', { class: 'badge ' + (kind || '') }, text); }

  function fmtDuration(sec) {
    sec = Math.round(sec);
    const d = Math.floor(sec / 86400); sec -= d * 86400;
    const hr = Math.floor(sec / 3600); sec -= hr * 3600;
    const m = Math.floor(sec / 60);
    return (d ? d + 'd ' : '') + (hr ? hr + 'h ' : '') + m + 'm';
  }

  function fmtTime(iso) {
    const t = new Date(iso);
    return isNaN(t) ? String(iso) : t.toLocaleString();
  }

  function errorCard(e) {
    return h('div', { class: 'card' }, h('p', { class: 'bad' }, 'Could not load this page: ' + e.message));
  }

  // ---------- routing and login ----------

  let cleanup = null;
  function setPage(name) {
    document.querySelectorAll('#nav a').forEach((a) => {
      if (a.dataset.page === name) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
    });
  }

  function pageName() {
    const name = location.hash.replace(/^#/, '').split('&')[0];
    return SECTIONS.some(([k]) => k === name) ? name : 'status';
  }

  async function route() {
    if (cleanup) { cleanup(); cleanup = null; }
    const name = pageName();
    setPage(name);
    fill(main, h('p', null, 'Loading…'));
    try {
      cleanup = (await pages[name](main)) || null;
    } catch (e) {
      if (e.status === 401) return showSignedOut();
      fill(main, errorCard(e));
    }
  }

  function showSignedOut() {
    fill(main, h('div', { class: 'card' },
      h('h2', null, 'Not signed in'),
      h('p', null, 'This page opens with a one-time link. Say ', h('b', null, '"open settings"'), ' to Footman, or run ', h('code', null, 'footman ui'), ' in a terminal.')));
  }

  async function start() {
    const nav = document.getElementById('nav');
    for (const [k, label] of SECTIONS) nav.appendChild(h('a', { href: '#' + k, 'data-page': k }, label));
    window.addEventListener('hashchange', route);

    const frag = new URLSearchParams(location.hash.replace(/^#/, ''));
    const code = frag.get('login');
    try {
      if (code) {
        // The code travels in the fragment, so it never reaches a server's
        // log or a Referer; it is spent here, and removed from the address.
        await api('POST', '/api/login', { code });
        history.replaceState(null, '', '#' + (frag.get('page') || 'status'));
      }
      const info = await api('GET', '/api/session');
      state.csrf = info.csrf;
      state.canRestart = !!info.restart;
    } catch (e) {
      if (code) history.replaceState(null, '', location.pathname);
      fill(main, h('div', { class: 'card' },
        h('h2', null, e.status === 401 ? 'Not signed in' : 'Cannot reach Footman'),
        h('p', null, e.message)));
      return;
    }
    route();
  }

  // ---------- theme ----------

  // THEMES are the colour themes in app.css. "system" sets no data-theme,
  // so the page follows the system's light or dark mode.
  const THEMES = [
    ['system', 'Match system'],
    ['daylight', 'Daylight'],
    ['midnight', 'Midnight'],
    ['ember', 'Ember'],
    ['purple-fog', 'Purple Fog'],
    ['meadow', 'Meadow'],
  ];
  // OLD_THEMES maps what earlier versions stored to today's names.
  const OLD_THEMES = { light: 'daylight', dark: 'midnight' };

  function savedTheme() {
    let t = null;
    try { t = localStorage.getItem('footman-theme'); } catch (_) { /* storage off */ }
    t = OLD_THEMES[t] || t;
    return THEMES.some(([id]) => id === t) ? t : 'system';
  }
  function applyTheme(t) {
    if (t === 'system') document.documentElement.removeAttribute('data-theme');
    else document.documentElement.setAttribute('data-theme', t);
  }
  applyTheme(savedTheme());

  const themeBtn = document.getElementById('theme');
  const themeMenu = document.getElementById('themes');
  function themeOptions() {
    const current = savedTheme();
    return THEMES.map(([id, name]) => h('button', {
      type: 'button', role: 'menuitemradio', 'aria-checked': id === current ? 'true' : 'false',
      onclick: () => {
        applyTheme(id);
        try { localStorage.setItem('footman-theme', id); } catch (_) { /* storage off */ }
        closeThemes(true);
      },
    }, h('span', { class: 'swatch sw-' + id, 'aria-hidden': 'true' }, h('i'), h('i'), h('i')),
    h('span', { class: 'name' }, name), h('span', { class: 'tick', 'aria-hidden': 'true' }, '\u2713')));
  }
  function openThemes() {
    fill(themeMenu, themeOptions());
    themeMenu.hidden = false;
    themeBtn.setAttribute('aria-expanded', 'true');
    const on = themeMenu.querySelector('[aria-checked="true"]');
    if (on) on.focus();
  }
  function closeThemes(focusButton) {
    if (themeMenu.hidden) return;
    themeMenu.hidden = true;
    themeBtn.setAttribute('aria-expanded', 'false');
    if (focusButton) themeBtn.focus();
  }
  themeBtn.addEventListener('click', () => (themeMenu.hidden ? openThemes() : closeThemes(false)));
  themeMenu.addEventListener('keydown', (ev) => {
    const items = [...themeMenu.querySelectorAll('button')];
    const i = items.indexOf(document.activeElement);
    if (ev.key === 'Escape') { ev.preventDefault(); closeThemes(true); }
    else if (ev.key === 'ArrowDown') { ev.preventDefault(); items[(i + 1) % items.length].focus(); }
    else if (ev.key === 'ArrowUp') { ev.preventDefault(); items[(i - 1 + items.length) % items.length].focus(); }
  });
  document.addEventListener('click', (ev) => {
    if (!themeMenu.hidden && !ev.target.closest('.theme-pick')) closeThemes(false);
  });

  // ---------- Status ----------

  const MIC_TEXT = {
    on: 'listening for the wake word',
    muted: 'muted (after a stop)',
    off: 'not in use',
    stopped: 'stopped',
    push_to_talk: 'closed; opens while a push-to-talk key records',
    recording: 'recording (push-to-talk)',
  };

  async function statusPage(root) {
    let note = ['', ''];
    async function draw() {
      const s = await api('GET', '/api/status');
      noteRestart(s.restart_needed);
      const mic = MIC_TEXT[s.microphone] || s.microphone;
      const msg = h('p', { class: 'status-line ' + note[1], role: 'status' }, note[0]);
      const act = (label, path, body) => async (ev) => {
        ev.target.disabled = true;
        try { await api('POST', path, body); note = [label + ' done.', 'good']; } catch (e) { note = [e.message, 'bad']; }
        await draw();
      };
      const listenBtn = h('button', { type: 'button', class: s.muted || !s.wake_listening ? 'primary' : '', onclick: act('Listening on', '/api/listening', { wake: true }) },
        s.muted ? 'Turn listening on (unmute after the stop)' : 'Turn listening on');
      const offBtn = h('button', { type: 'button', onclick: act('Listening off', '/api/listening', { wake: false }) }, 'Turn listening off');
      const quietBtn = h('button', { type: 'button', onclick: act('Quiet mode', '/api/listening', { quiet: !s.quiet }) }, s.quiet ? 'Turn quiet mode off' : 'Turn quiet mode on');

      const engines = Object.entries(s.engines).sort().map(([k, v]) => h('li', null, h('b', null, k + ': '), v || 'none'));
      const screenOn = s.screen_control.setting && s.screen_control.setting !== 'off';
      fill(root, 
        h('div', { class: 'card' },
          h('div', { class: 'row between' }, h('h2', null, 'Footman ' + s.version), badge('running', 'good')),
          h('dl', { class: 'facts' },
            h('dt', null, 'Up for'), h('dd', null, fmtDuration(s.uptime_seconds)),
            h('dt', null, 'State'), h('dd', null, s.state),
            h('dt', null, 'Microphone'), h('dd', null, mic, s.microphone_error ? ' – ' + s.microphone_error : ''),
            h('dt', null, 'Wake-word listening'), h('dd', null, s.wake_listening ? 'on' : 'off'),
            h('dt', null, 'Quiet mode'), h('dd', null, s.quiet ? 'on (no sounds, replies shown not spoken)' : 'off'),
            h('dt', null, 'Persona'), h('dd', null, s.persona || '–'),
            h('dt', null, 'Background jobs'), h('dd', null, s.jobs.length ? s.jobs.join(', ') : 'none')),
          h('div', { class: 'row' }, listenBtn, offBtn, quietBtn),
          msg,
          s.muted ? h('p', { class: 'warn small' }, 'The microphone is muted because everything was stopped. Turning listening on opens it again.') : null),
        h('div', { class: 'card' },
          h('h3', null, 'Screen control ', badge(screenOn ? 'on' : 'off', screenOn ? 'on' : '')),
          h('p', null, s.screen_control.text || 'No report from the desktop.'),
          h('p', { class: 'small muted' }, 'Setting ', h('code', null, 'handsfree.accessibility'), ' is ', h('code', null, s.screen_control.setting || 'unknown'), '. It lets Footman click and read by name. This page cannot switch it, because it also changes desktop launcher settings. In a terminal run:'),
          h('pre', null, s.screen_control.enable_command + '\nfootman a11y check'),
          h('p', { class: 'small muted' }, 'Then restart Footman. To turn it off: ', h('code', null, s.screen_control.disable_command), '.')),
        h('div', { class: 'card' }, h('h3', null, 'Engines'), h('ul', { class: 'plain' }, engines), s.stt_path ? h('p', { class: 'small muted' }, 'Speech-to-text: ' + s.stt_path) : null,
          s.dev_fakes ? h('p', { class: 'warn' }, 'Started with --dev-fakes (development only).') : null),
        s.hotkeys.length ? h('div', { class: 'card' }, h('h3', null, 'Push-to-talk keys'),
          h('ul', { class: 'plain' }, s.hotkeys.map((k) => h('li', null, k.action + ': ' + k.key + ' (' + k.mode + ')', k.error ? h('span', { class: 'bad' }, ' – not registered: ' + k.error) : null)))) : null);
    }
    await draw();
    const t = setInterval(() => draw().catch(() => {}), 5000);
    return () => clearInterval(t);
  }

  // ---------- Plugins ----------

  function stateBadge(p) {
    if (p.state === 'on') return badge('on', 'on');
    if (p.state === 'needs setup') return badge('needs setup', 'warn');
    if (p.state === 'available') return badge('not installed');
    return badge('off');
  }

  function details(p) {
    const parts = [];
    if (p.permissions && p.permissions.length) parts.push(h('div', null, h('b', null, 'Asks for'), h('ul', { class: 'plain' }, p.permissions.map((x) => h('li', null, x)))));
    if (p.requires && p.requires.length) parts.push(h('div', null, h('b', null, 'Needs these programs'), h('ul', { class: 'plain' }, p.requires.map((x) => h('li', null, x)))));
    if (p.tools && p.tools.length) parts.push(h('div', null, h('b', null, 'Tools (and the level of each)'), h('ul', { class: 'plain' }, p.tools.map((x) => h('li', null, x)))));
    if (p.settings && p.settings.length) parts.push(h('div', null, h('b', null, 'Settings it asks for'), h('ul', { class: 'plain' }, p.settings.map((x) => h('li', null, x.label + (x.type === 'secret' ? ' (kept in your keychain)' : '') + (x.has_value ? ' – stored' : ' – not set'))))));
    return h('details', null, h('summary', null, 'What it can do'), ...parts);
  }

  async function pluginsPage(root) {
    const data = await api('GET', '/api/plugins');
    noteRestart(data.restart_needed);
    const list = data.plugins;
    const msg = h('p', { class: 'status-line', role: 'status' });
    const reload = () => route();

    const change = (label, path, body) => async (ev) => {
      ev.target.disabled = true;
      try {
        const r = await api('POST', path, body || {});
        msg.className = 'status-line good';
        msg.textContent = r.message || label;
        await applyPluginChange(r.restart_needed);
        await reload();
      } catch (e) { msg.className = 'status-line bad'; msg.textContent = e.message; ev.target.disabled = false; }
    };

    const card = (p) => {
      const btns = [];
      if (!p.installed) {
        btns.push(h('button', { type: 'button', class: 'primary', onclick: () => installFlow(p, 'install') }, 'Install…'));
      } else {
        if (p.state === 'needs setup') btns.push(h('button', { type: 'button', class: 'primary', onclick: () => installFlow(p, 'setup') }, 'Set up…'));
        else if (p.state === 'on') btns.push(h('button', { type: 'button', onclick: change(p.name + ' switched off.', '/api/plugins/' + p.id + '/disable') }, 'Switch off'));
        else btns.push(h('button', { type: 'button', onclick: change(p.name + ' switched on.', '/api/plugins/' + p.id + '/enable') }, 'Switch on'));
        if (p.state !== 'needs setup') btns.push(h('button', { type: 'button', class: 'quiet', onclick: () => installFlow(p, 'setup') }, 'Set up again…'));
        btns.push(h('button', { type: 'button', class: 'danger', onclick: () => removeFlow(p) }, 'Remove…'));
      }
      return h('div', { class: 'card' },
        h('div', { class: 'row between' }, h('h3', null, p.name, ' ', h('span', { class: 'muted small' }, p.version)), stateBadge(p)),
        h('p', null, p.description),
        p.missing && p.missing.length && p.installed ? h('p', { class: 'warn small' }, 'Missing settings: ' + p.missing.join(', ')) : null,
        details(p),
        p.installed && data.policies ? policyDetails(p) : null,
        h('div', { class: 'row' }, ...btns));
    };

    // policyDetails is the plugin's own permission policy (ADR-0081),
    // folded away like "What it can do".
    const policyDetails = (p) => {
      const pol = data.policies;
      const own = pol.overrides[p.id] || {};
      const n = Object.keys(own).length;
      return h('details', null,
        h('summary', null, 'Its permissions' + (n ? ' (' + n + ' of its own)' : '')),
        h('p', { class: 'small muted' }, 'What ' + p.name + '’s tools may do without asking, per level. "Follow global" uses your choice on the Permissions page. Its own policy cannot lift the rule for untrusted content, the limits on voices Footman does not know, or the question every call asks while the plugin is not approved.'),
        pluginPolicyGrid(p, { levels: pol.levels, options: pol.options, overrides: own }, msg, reload));
    };

    async function removeFlow(p) {
      const dataBox = h('input', { type: 'checkbox', id: 'rm-data' });
      const ok = await confirmDialog({
        title: 'Remove ' + p.name + '?',
        body: [
          h('p', null, 'This deletes the plugin, the programs it downloaded and the passwords it stored in your keychain. Your settings stay in the config file.'),
          h('p', null, h('label', { class: 'inline', for: 'rm-data' }, dataBox, ' Also delete its data folder (messages and accounts it kept)')),
        ],
        okLabel: 'Remove', danger: true,
      });
      if (!ok) return;
      try {
        const r = await api('POST', '/api/plugins/' + p.id + '/remove', { confirm: true, delete_data: dataBox.checked });
        await applyPluginChange(r.restart_needed);
        reload();
      } catch (e) { msg.className = 'status-line bad'; msg.textContent = e.message; }
    }

    const installed = list.filter((p) => p.installed);
    const available = list.filter((p) => !p.installed);
    fill(root, 
      h('h2', null, 'Plugins'),
      h('p', { class: 'muted' }, 'Plugins add abilities, such as reading and sending Signal messages or email. Each one runs in its own process with only the permissions it declares, and Footman asks before it uses a plugin’s tools (see Permissions).'),
      msg,
      h('h3', null, 'Installed'),
      installed.length ? installed.map(card) : h('p', { class: 'muted' }, 'No plugins are installed.'),
      h('h3', null, 'You can install'),
      available.length ? available.map(card) : h('p', { class: 'muted' }, 'No plugins to install were found. Plugins come in the plugins folder of Footman\'s source; set FOOTMAN_PLUGINS_DIR to that folder for the service, or run ', h('code', null, 'footman plugin install ./path/to/plugin'), ' in a terminal.'));
  }

  // installFlow shows what a plugin will do and asks for its settings, then
  // runs the install (or setup) in the background and follows it.
  async function installFlow(p, kind) {
    let pv;
    try { pv = await api('GET', '/api/plugins/' + p.id + '/preview'); } catch (e) { alert(e.message); return; }
    const settingsBox = h('div');
    const fields = {};
    for (const s of pv.settings) {
      const id = 'f-' + s.key;
      let input;
      if (s.type === 'secret') {
        input = h('input', { type: 'password', id, autocomplete: 'new-password', spellcheck: 'false', placeholder: s.has_value ? 'Already stored. Leave blank to keep it.' : '' });
      } else if (s.type === 'bool') {
        input = h('select', { id }, h('option', { value: '' }, s.has_value ? 'Keep current' : (s.default === undefined ? 'Choose…' : 'Default (' + (s.default ? 'yes' : 'no') + ')')), h('option', { value: 'true' }, 'Yes'), h('option', { value: 'false' }, 'No'));
      } else {
        input = h('input', { type: 'text', id, autocomplete: 'off', spellcheck: 'false', placeholder: s.has_value ? 'Stored. Leave blank to keep it.' : (s.default !== undefined ? String(s.default) : '') });
      }
      fields[s.key] = { spec: s, input };
      settingsBox.append(h('label', { for: id }, s.label + (s.type === 'secret' ? ' (goes to your keychain)' : '') + (s.optional ? ' (optional)' : '') + (s.needs ? ' (only with the name above)' : '')), input);
      if (s.type === 'string-list') settingsBox.append(h('div', { class: 'small muted' }, 'Separate items with commas.'));
    }
    const missing = new Set(pv.missing || []);
    const sure = h('input', { type: 'checkbox', id: 'sure' });
    const ready = () => sure.checked && Object.entries(fields).every(([k, f]) => !missing.has(k) || f.input.value.trim() !== '');
    const body = [
      h('p', null, pv.description),
      h('h3', null, 'What it will do'),
      h('pre', null, pv.summary.join('\n')),
    ];
    if (pv.downloads.length) {
      body.push(h('h3', null, 'What it will download'));
      body.push(h('p', { class: 'small muted' }, 'Only if the program is not already installed. Footman checks the download against the pinned checksum and keeps nothing that does not match.'));
      body.push(h('div', { class: 'scroll' }, h('table', null,
        h('thead', null, h('tr', null, h('th', null, 'Program'), h('th', null, 'From'), h('th', null, 'SHA-256'))),
        h('tbody', null, pv.downloads.map((d) => h('tr', null,
          h('td', null, d.name),
          h('td', { class: 'mono hash' }, d.fetchable ? d.url : 'no download for this computer: it must already be installed'),
          h('td', { class: 'mono hash' }, d.sha256 || '–')))))));
    }
    if (pv.terminal_setup) {
      body.push(h('p', { class: 'small muted' }, 'It then runs a setup step (' + (pv.setup_step || 'its own') + '). The output is shown here as it runs; the step cannot ask you questions in this page.'));
    }
    if (pv.settings.length) { body.push(h('h3', null, 'It needs from you')); body.push(settingsBox); }
    const verb = kind === 'install' ? 'Install ' + pv.name : 'Set up ' + pv.name;
    body.push(h('p', null, h('label', { class: 'inline', for: 'sure' }, sure, ' I have read this and want it to happen')));
    if (missing.size) body.push(h('p', { class: 'small muted' }, 'The button works once you have ticked the box and filled in what it needs.'));
    const ok = await confirmDialog({ title: verb + '?', body, okLabel: verb, validate: ready });
    if (!ok) return;
    const settings = {};
    const secrets = {};
    for (const [k, f] of Object.entries(fields)) {
      if (f.spec.type === 'secret') { if (f.input.value !== '') secrets[k] = f.input.value; }
      else if (f.input.value.trim() !== '') settings[k] = f.input.value.trim();
    }
    // The secrets are only in the request body; clear the fields now.
    for (const f of Object.values(fields)) f.input.value = '';
    try {
      const r = await api('POST', '/api/plugins/' + p.id + '/' + kind, { confirm: true, digest: pv.digest, settings, secrets });
      followJob(r.job, pv.name, kind);
    } catch (e) { alert(e.message); }
  }

  // followJob shows a background install's output until it ends.
  function followJob(jobID, name, kind) {
    const out = h('div');
    const status = h('p', { class: 'status-line', role: 'status' }, 'Working…');
    const cancel = h('button', { type: 'button', class: 'danger' }, 'Cancel');
    const close = h('button', { type: 'button', class: 'primary', disabled: true }, 'Close');
    const dlg = document.getElementById('dlg');
    fill(dlg, h('h2', null, (kind === 'install' ? 'Installing ' : 'Setting up ') + name), status, out, h('div', { class: 'actions' }, cancel, close));
    if (!dlg.open) dlg.showModal();
    let stopped = false;
    const finish = () => { stopped = true; cancel.disabled = true; close.disabled = false; close.focus(); };
    close.addEventListener('click', () => { dlg.oncancel = null; dlg.close(); dlg.replaceChildren(); route(); });
    cancel.addEventListener('click', async () => { cancel.disabled = true; try { await api('POST', '/api/jobs/' + jobID + '/cancel'); } catch (_) { /* already over */ } });
    dlg.oncancel = (ev) => { if (!stopped) ev.preventDefault(); };
    (async function poll() {
      while (!stopped) {
        try {
          const j = await api('GET', '/api/jobs/' + jobID);
          window.FootmanQR.render(out, j.log);
          if (j.state === 'running') {
            status.textContent = 'Working… (this can take a few minutes)';
          } else if (j.state === 'done') {
            status.className = 'status-line good';
            status.textContent = (j.message || 'Done.') + (state.canRestart ? ' Footman restarts now to switch it on.' : '');
            api('GET', '/api/status').then((s) => applyPluginChange(s.restart_needed)).catch(() => {});
            return finish();
          } else {
            status.className = 'status-line bad';
            status.textContent = 'It did not finish: ' + (j.error || 'unknown error');
            return finish();
          }
        } catch (e) {
          status.className = 'status-line bad';
          status.textContent = e.message;
          return finish();
        }
        await new Promise((r) => setTimeout(r, 1000));
      }
    })();
  }

  // ---------- Permissions ----------

  // saveSetting writes a config key, asking first when it is sensitive.
  async function saveSetting(key, value, sensitive, why) {
    let confirmed = false;
    if (sensitive) {
      const body = [h('p', null, why || 'This setting affects your security or privacy.'), h('p', null, h('b', null, 'New value: '), h('code', null, JSON.stringify(value)))];
      if (key === 'commands.shell' && value !== 'off') {
        // ADR-0076: switching commands on gets its own warning.
        body.unshift(h('p', { class: 'bad' }, h('b', null, 'Warning: '),
          'this lets the AI run programs on this computer as you. Every command it wants to run is shown first with its exact command line; read it before you allow it. ',
          value === 'allowlist' ? 'Commands on your allowed list run without asking unless something untrusted (a web page, a message, command output) is in the conversation. ' : 'Each command asks first. ',
          'Commands that delete, install, use sudo or write files always need a click. This is not a sandbox: a command you allow can do anything you can.'));
      }
      confirmed = await confirmDialog({
        title: 'Change ' + key + '?',
        body,
        okLabel: 'Change it', danger: true,
      });
      if (!confirmed) throw Object.assign(new Error('cancelled'), { cancelled: true });
    }
    const r = await api('POST', '/api/settings', { key, value, confirm_sensitive: confirmed });
    noteRestart(r.restart_needed);
    return r;
  }

  // pluginPolicyGrid is one plugin's own policy per level (ADR-0081): a
  // select for each level, "Follow global" or one of the policies. Every
  // change asks for an extra confirm first, as the global policies do.
  // pol is { levels, options, overrides } with overrides for this plugin;
  // saved runs after a change is stored.
  function pluginPolicyGrid(p, pol, msg, saved) {
    const word = (x) => (pol.options.find((o) => o.value === x) || { label: x }).label;
    const own = pol.overrides || {};
    return h('div', { class: 'grid' }, pol.levels.map((l) => {
      const cur = own[l.level] || '';
      const id = 'pp-' + p.id + '-' + l.level;
      const sel = h('select', { id },
        h('option', { value: '' }, 'Follow global (' + word(l.policy) + ')'),
        pol.options.map((o) => h('option', { value: o.value }, o.label)));
      sel.value = cur;
      sel.addEventListener('change', async () => {
        const next = sel.value;
        const becomes = next === '' ? 'the global setting (' + word(l.policy) + ')' : word(next);
        const ok = await confirmDialog({
          title: 'Change ' + p.name + '?',
          body: [h('p', null, l.title + ' for ' + p.name + ' becomes: ' + becomes + '.'),
            h('p', { class: 'small muted' }, 'Footman still asks once something untrusted is in the conversation, and voices it does not know stay limited, whatever this says.')],
          okLabel: 'Change it', danger: true,
        });
        if (!ok) { sel.value = cur; return; }
        try {
          await api('POST', '/api/permissions/override', { plugin: p.id, level: l.level, policy: next, confirm_sensitive: true });
          msg.className = 'status-line good'; msg.textContent = p.name + ': ' + l.title.toLowerCase() + ' saved.';
          if (saved) await saved();
        } catch (e) { sel.value = cur; msg.className = 'status-line bad'; msg.textContent = e.message; }
      });
      return h('div', null, h('label', { for: id }, l.title), sel);
    }));
  }

  async function permissionsPage(root) {
    let pollPending = async () => {};
    async function draw() {
      const v = await api('GET', '/api/permissions');
      const msg = h('p', { class: 'status-line', role: 'status' });
      const levelCard = (l) => {
        const sel = h('select', { id: 'lvl-' + l.level, 'aria-label': l.title }, v.options.map((o) => h('option', { value: o.value, selected: o.value === l.policy }, o.label)));
        sel.value = l.policy;
        sel.addEventListener('change', async () => {
          try {
            await saveSetting(l.key, sel.value, l.sensitive, 'This decides what Footman may do without asking you.');
            msg.className = 'status-line good'; msg.textContent = l.title + ' saved.';
          } catch (e) { sel.value = l.policy; if (!e.cancelled) { msg.className = 'status-line bad'; msg.textContent = e.message; } }
        });
        return h('div', { class: 'card' }, h('h3', null, l.title), h('p', null, l.explain), h('label', { for: 'lvl-' + l.level }, 'Footman should'), sel,
          h('p', { class: 'small muted' }, v.options.map((o) => o.label + ': ' + o.explain).join(' ')));
      };

      const pending = h('div', { class: 'card' });
      const fillPending = (list) => fill(pending, h('h3', null, 'Waiting for your answer'),
        list.length ? list.map((q) => h('div', { class: 'setting' },
          h('p', null, h('b', null, q.title)),
          h('pre', null, q.detail || ''),
          q.reason ? h('p', { class: 'small muted' }, 'Because: ' + q.reason) : null,
          h('div', { class: 'row' },
            h('button', { type: 'button', class: 'primary', onclick: () => answer(q.id, true) }, 'Allow'),
            h('button', { type: 'button', class: 'danger', onclick: () => answer(q.id, false) }, 'Deny')))) : h('p', { class: 'muted' }, 'Nothing is waiting.'));
      async function answer(id, allow) {
        try { await api('POST', '/api/confirm', { id, allow }); msg.className = 'status-line good'; msg.textContent = allow ? 'Allowed.' : 'Denied.'; } catch (e) { msg.className = 'status-line bad'; msg.textContent = e.message; }
        refreshPending().catch(() => {});
      }
      async function refreshPending() { fillPending((await api('GET', '/api/permissions')).pending); }
      fillPending(v.pending);
      pollPending = refreshPending;

      const overrides = v.plugins.length ? h('div', { class: 'card' },
        h('h3', null, 'Per-plugin policy'),
        h('p', { class: 'muted' }, 'A plugin can have its own policy at a level. Without one it follows the settings above. (A plugin’s own policy can never lift the rule for untrusted content, the limits on voices Footman does not know, or the question every call of a plugin you have not approved asks.)'),
        v.plugins.map((p) => h('div', { class: 'setting' }, h('div', { class: 'path' }, p.name),
          pluginPolicyGrid(p, { levels: v.levels, options: v.options, overrides: p.overrides }, msg, () => draw().catch((e) => fill(root, errorCard(e))))))) : null;

      const trusted = v.trusted_opens ? h('div', { class: 'card' }, h('h3', null, 'Trusted opens'), settingRow(v.trusted_opens, msg)) : null;
      const cmds = v.commands && v.commands.length ? h('div', { class: 'card', id: 'running-commands' }, h('h3', null, 'Running commands'),
        h('p', null, 'Footman can run commands on this computer for you, such as "how much disk space do I have" or "run nvidia-smi". It is off until you switch it on here; it can never be switched on by voice.'),
        h('ul', { class: 'small' },
          h('li', null, h('b', null, 'off'), ': the AI cannot run commands, and says how to switch them on.'),
          h('li', null, h('b', null, 'ask'), ': every command asks first and shows the exact command line. A spoken yes is enough for a short command that only reads; anything else needs a click.'),
          h('li', null, h('b', null, 'allowlist'), ': commands on the allowed list run without asking; the rest ask, as in ask.')),
        h('p', { class: 'small muted' }, 'Commands run in your home folder without a shell, with no input, a time limit, and Footman\u2019s own keys removed from their environment. Their output is treated as untrusted, so whatever the AI does next asks first. Commands that delete, install, use sudo, write files or chain with a shell always need a click, whatever the list says. The allowed list takes a program and its arguments exactly ("df -h"), or ending in " *" for any further arguments ("git log *"); no ; | & > < $.'),
        ...v.commands.map((e) => settingRow(e))) : null;
      const voice = v.voice ? voiceCard(v.voice, msg, () => draw().catch((e) => fill(root, errorCard(e)))) : null;
      fill(root, h('h2', null, 'Permissions'),
        h('p', { class: 'muted' }, 'Every action Footman takes has a level. For each level you choose whether it just goes ahead, asks you first, or never happens. Changing these needs an extra confirm, because they decide what happens without you.'),
        msg, pending, ...v.levels.map(levelCard), voice, overrides, trusted, cmds);
    }
    await draw();
    // Only the waiting list changes by itself, so only it is refreshed.
    const t = setInterval(() => pollPending().catch(() => {}), 3000);
    return () => clearInterval(t);
  }

  // voiceCard is the Your voice card (ADR-0077): teach Footman the owner's
  // voice by reading sentences, forget it, end guest access, and the
  // speaker.* settings. redraw reloads the page after a change.
  function voiceCard(v, msg, redraw) {
    const st = v.status;
    const say = (text, kind) => { msg.className = 'status-line ' + (kind || ''); msg.textContent = text; };
    const area = h('div', { class: 'setting', id: 'voice-enroll', 'aria-live': 'polite' });
    const lines = [];
    if (!st) {
      lines.push(h('p', { class: 'muted' }, 'Footman did not say whether it knows your voice.'));
    } else if (!st.available) {
      lines.push(h('p', { class: 'warn' }, 'Speaker recognition is not available: its model is not downloaded. Run ', h('code', null, 'footman models fetch titanet-small-en'), ' and restart Footman.'));
    } else {
      if (st.enrolled) {
        let text = 'Footman knows your voice (' + st.readings + ' readings' + (st.enrolled_at ? ', ' + fmtTime(st.enrolled_at) : '') + ')';
        if (st.adapted) text += ', adapted from ' + st.adapted + ' of your commands';
        lines.push(h('p', null, text + '. Mode in effect: ', h('b', null, st.mode), '.'));
      } else if (st.mismatch) {
        lines.push(h('p', { class: 'warn' }, 'Your voice was learned with another model (' + st.mismatch + '). Teach it again to use it; until then, voices are treated as unknown.'));
      } else if (st.problem) {
        lines.push(h('p', { class: 'warn' }, 'Your voice profile cannot be used: ' + st.problem + '. Until then, voices are treated as unknown.'));
      } else {
        lines.push(h('p', null, 'Footman does not know your voice yet, so every voice is treated as yours.'));
      }
      if (st.enrolled && st.problem) {
        lines.push(h('p', { class: 'warn' }, 'Footman cannot check voices right now: ' + st.problem + '. Until it can, every voice is treated as unknown.'));
      }
      if (st.last) {
        const detail = st.last === 'unverified' ? ' (too short to tell)' : st.last === 'failed' ? ' (could not be checked)' : ' (score ' + Number(st.last_score).toFixed(2) + ', threshold ' + Number(st.threshold).toFixed(2) + ')';
        lines.push(h('p', { class: 'small muted' }, 'Last voice heard: ' + st.last + detail + (st.last_at ? ', ' + fmtTime(st.last_at) : '') + '.'));
      }
      if (st.guests && st.guests.length) {
        lines.push(h('div', { class: 'row' },
          h('p', { class: 'grow' }, st.guests.length + (st.guests.length === 1 ? ' guest' : ' guests') + ' allowed, until ' + fmtTime(st.guests[st.guests.length - 1]) + '.'),
          h('button', { type: 'button', onclick: async () => {
            try { await api('POST', '/api/voice/guests-end'); say('Guest access ended.', 'good'); redraw(); } catch (e) { say(e.message, 'bad'); }
          } }, 'End guest access')));
      }
      const teach = h('button', { type: 'button', class: 'primary', onclick: () => enroll() }, st.enrolled ? 'Teach it again' : 'Teach Footman your voice');
      const forget = (st.enrolled || st.mismatch || st.problem) ? h('button', { type: 'button', class: 'danger', onclick: async () => {
        const ok = await confirmDialog({ title: 'Forget your voice?', body: [h('p', null, 'Footman deletes what it learned about your voice. Until you teach it again, every voice is treated as yours, whatever the speaker mode says.')], okLabel: 'Forget it', danger: true });
        if (!ok) return;
        try { await api('POST', '/api/voice/forget'); say('Your voice is forgotten.', 'good'); redraw(); } catch (e) { say(e.message, 'bad'); }
      } }, 'Forget my voice') : null;
      lines.push(h('div', { class: 'row' }, teach, forget));
    }

    // enroll shows the sentences one at a time and listens for each.
    async function enroll() {
      let s;
      try { s = await api('POST', '/api/voice/enroll-start'); } catch (e) { say(e.message, 'bad'); return; }
      let cancelled = false;
      const sentence = h('p', { class: 'big' });
      const progress = h('p', { class: 'small muted' });
      const note = h('p', { class: 'status-line', role: 'status' });
      const stop = h('button', { type: 'button', onclick: async () => {
        cancelled = true;
        try { await api('POST', '/api/voice/enroll-cancel', { session: s.session }); } catch (_) { /* gone already */ }
        fill(area); say('Cancelled; your voice was not changed.');
      } }, 'Cancel');
      fill(area, h('p', null, 'Read each sentence aloud when it appears, in your normal voice, from where you usually speak. Only a summary of your voice (a list of numbers, never a recording) is kept on this computer.'), progress, sentence, note, stop);
      let next = 0, misses = 0;
      for (;;) {
        progress.textContent = 'Sentence ' + (next + 1) + ' of ' + s.needed;
        sentence.textContent = '\u201c' + s.sentences[next] + '\u201d';
        let step;
        try { step = await api('POST', '/api/voice/enroll-next', { session: s.session }); } catch (e) {
          if (!cancelled) { fill(area); say(e.message, 'bad'); }
          return;
        }
        if (cancelled) return;
        if (!step.heard) {
          if (++misses >= 3) {
            try { await api('POST', '/api/voice/enroll-cancel', { session: s.session }); } catch (_) { /* gone already */ }
            fill(area); say('No speech heard. Check the microphone (footman mic check) and try again.', 'bad');
            return;
          }
          note.className = 'status-line warn'; note.textContent = 'I didn\u2019t hear anything. Please read it aloud.';
          continue;
        }
        misses = 0;
        if (step.accepted) { note.className = 'status-line good'; note.textContent = 'Got it (' + step.seconds.toFixed(1) + ' s).'; } else { note.className = 'status-line warn'; note.textContent = step.problem; }
        if (step.done) break;
        next = step.next;
      }
      try {
        const f = await api('POST', '/api/voice/enroll-finish', { session: s.session });
        fill(area);
        say('Done: Footman knows your voice.' + (f.mode_set ? ' Speaker mode is now limit: a voice it does not know can only ask questions.' : ''), 'good');
        redraw();
      } catch (e) { fill(area); say(e.message, 'bad'); }
    }

    return h('div', { class: 'card', id: 'your-voice' }, h('h3', null, 'Your voice'),
      h('p', null, 'Footman can learn your voice and limit what other voices can do. A voice it does not know can only ask questions and have things read (limit), or is ignored (owner-only). Stop, cancel and quiet work for every voice. When it refuses someone, you can let them in as a guest for a while with a click, never by voice.'),
      ...lines, area,
      h('p', { class: 'small muted' }, 'This is not a defense against recordings or voice clones: a recording of you sounds like you. Confirmations by click still apply to everything that needs them. Push-to-talk keys are never checked.'),
      ...v.settings.map((e) => settingRow(e)));
  }

  // ---------- Settings (generated from the schema) ----------

  // settingRow builds the editor for one schema entry.
  function settingRow(e, sharedMsg) {
    const msg = sharedMsg ? null : h('p', { class: 'status-line', role: 'status' });
    const say = (text, kind) => { const m = sharedMsg || msg; m.className = 'status-line ' + (kind || ''); m.textContent = text; };
    const id = 'set-' + e.path.replace(/[^a-z0-9]/gi, '-');
    let input;
    let read;
    const hint = [];
    if (e.min !== undefined || e.max !== undefined) hint.push('from ' + (e.min ?? '…') + ' to ' + (e.max ?? '…'));
    if (e.format) hint.push('format: ' + e.format);
    if (e.type === 'bool') {
      input = h('input', { type: 'checkbox', id, checked: e.value === true });
      read = () => input.checked;
    } else if (e.enum && e.type !== 'string-list') {
      input = h('select', { id }, e.enum.map((o) => h('option', { value: o }, o)));
      input.value = String(e.value);
      read = () => input.value;
    } else if (e.type === 'int' || e.type === 'float') {
      input = h('input', { type: 'number', id, step: e.type === 'int' ? '1' : 'any', min: e.min, max: e.max, value: e.value === undefined || e.value === null ? '' : String(e.value) });
      read = () => {
        if (input.value.trim() === '') throw new Error('Type a number.');
        const n = Number(input.value);
        if (!Number.isFinite(n)) throw new Error('Type a number.');
        if (e.type === 'int' && !Number.isInteger(n)) throw new Error('Type a whole number.');
        return n;
      };
    } else if (e.type === 'string-list') {
      input = h('textarea', { id, rows: 3, spellcheck: 'false' });
      input.value = (Array.isArray(e.value) ? e.value : []).join('\n');
      hint.push('one per line');
      read = () => input.value.split('\n').map((x) => x.trim()).filter(Boolean);
    } else {
      const text = h('input', { type: 'text', id, autocomplete: 'off', spellcheck: 'false', value: e.value === undefined || e.value === null ? '' : String(e.value) });
      read = () => text.value;
      input = text;
      if (e.choices && e.choices.length) {
        // Suggestions (the providers for ai.provider), not a limit.
        text.setAttribute('list', id + '-choices');
        input = h('div', null, text, h('datalist', { id: id + '-choices' }, e.choices.map((c) => h('option', { value: c }))));
        hint.push('for example ' + e.choices.join(', '));
      }
    }
    const save = h('button', { type: 'button', disabled: true }, 'Save');
    const changed = () => { save.disabled = false; say(''); };
    input.addEventListener('input', changed);
    input.addEventListener('change', changed);
    save.addEventListener('click', async () => {
      let val;
      try { val = read(); } catch (err) { say(err.message, 'bad'); return; }
      save.disabled = true;
      try {
        const r = await saveSetting(e.path, val, e.security_sensitive, 'This setting affects your security or privacy.');
        say(r.reload === 'restart' ? 'Saved. Takes effect after Footman restarts.' : 'Saved.', 'good');
      } catch (err) {
        if (err.cancelled) { save.disabled = false; return; }
        say(err.message, 'bad'); save.disabled = false;
      }
    });
    const defText = e.default === undefined || e.default === null ? null : 'Default: ' + (Array.isArray(e.default) ? e.default.join(', ') || '(empty)' : String(e.default));
    return h('div', { class: 'setting' },
      h('div', { class: 'row' },
        h('label', { class: 'path grow', for: id }, e.path),
        e.reload === 'restart' ? badge('restart needed', 'warn') : null,
        e.security_sensitive ? badge('sensitive', 'bad') : null),
      h('p', { class: 'small muted' }, e.description),
      h('div', { class: 'row' }, h('div', { class: 'grow' }, input), save),
      h('p', { class: 'small muted' }, [defText, ...hint].filter(Boolean).join(' · ')),
      msg);
  }

  // ---------- Profiles (ADR-0085) ----------

  // switchProfile posts a profile change (activate or remove) and, when it
  // loosens a sensitive setting, shows what changes and asks first.
  async function switchProfile(path, title) {
    try {
      return await api('POST', path, { confirm_sensitive: false });
    } catch (e) {
      if (e.status !== 409 || !e.data || !e.data.needs_confirm) throw e;
      const show = (v) => (v === undefined || v === null ? '(not set)' : Array.isArray(v) ? v.join(', ') || '(empty)' : String(v));
      const ok = await confirmDialog({
        title,
        body: [h('p', null, 'This loosens a setting that affects your security or privacy. It changes:'),
          h('ul', null, (e.data.changes || []).map((c) => h('li', { class: c.loosens ? 'bad' : '' },
            h('code', null, c.key), ': ', show(c.old), ' → ', show(c.new)))) ],
        okLabel: 'Switch', danger: true,
      });
      if (!ok) throw Object.assign(new Error('cancelled'), { cancelled: true });
      return api('POST', path, { confirm_sensitive: true });
    }
  }

  // profilesCard lists the profiles, each a set of settings laid over the
  // rest of config.toml, and lets them be created, edited, switched to and
  // removed. entries are the form's settings, to pick from.
  async function profilesCard(entries) {
    const card = h('div', { class: 'card' });
    const msg = h('p', { class: 'status-line', role: 'status' });
    const say = (text, kind) => { msg.className = 'status-line ' + (kind || ''); msg.textContent = text; };
    const byPath = new Map(entries.map((e) => [e.path, e]));
    const choices = entries.filter((e) => e.type !== 'secret');
    async function draw(note, kind) {
      const data = await api('GET', '/api/profiles');
      noteRestart(data.restart_needed);
      const act = async (path, title, done) => {
        try {
          const r = await switchProfile(path, title);
          noteRestart(r.restart_needed);
          const later = (r.restart || []).length ? ' ' + r.restart.join(', ') + (r.restart.length === 1 ? ' takes' : ' take') + ' effect after Footman restarts.' : '';
          await draw(done + later, 'good');
        } catch (e) { if (!e.cancelled) say(e.message, 'bad'); }
      };
      const list = data.profiles.map((p) => {
        const on = data.active === p.name;
        const rows = Object.keys(p.settings).sort().map((key) => {
          const base = byPath.get(key) || { path: key, type: 'string', description: '' };
          const row = settingRow(Object.assign({}, base, { path: 'profiles.' + p.name + '.' + key, value: p.settings[key] }), msg);
          const remove = h('button', { type: 'button', class: 'quiet' }, 'Take out');
          remove.addEventListener('click', async () => {
            try {
              let r;
              try { r = await api('POST', '/api/profiles/' + p.name + '/unset', { key }); } catch (e) {
                if (e.status !== 409) throw e;
                if (!await confirmDialog({ title: 'Take ' + key + ' out of ' + p.name + '?', body: [h('p', null, 'This setting affects your security or privacy.')], okLabel: 'Take it out', danger: true })) return;
                r = await api('POST', '/api/profiles/' + p.name + '/unset', { key, confirm_sensitive: true });
              }
              noteRestart(r.restart_needed);
              await draw(key + ' taken out of ' + p.name + '.', 'good');
            } catch (e) { say(e.message, 'bad'); }
          });
          row.appendChild(h('div', { class: 'row' }, remove));
          return row;
        });
        const pick = h('select', { 'aria-label': 'Setting to add to ' + p.name },
          h('option', { value: '' }, 'Add a setting…'),
          choices.filter((e) => !(e.path in p.settings)).map((e) => h('option', { value: e.path }, e.path)));
        const added = h('div');
        pick.addEventListener('change', () => {
          const e = byPath.get(pick.value);
          if (!e) return;
          fill(added, settingRow(Object.assign({}, e, { path: 'profiles.' + p.name + '.' + e.path }), msg));
          pick.value = '';
        });
        const switchBtn = on
          ? h('button', { type: 'button', onclick: () => act('/api/profiles/normal/activate', 'Back to your normal settings?', 'Back to your normal settings.') }, 'Back to normal')
          : h('button', { type: 'button', class: 'primary', onclick: () => act('/api/profiles/' + p.name + '/activate', 'Switch to ' + p.name + '?', p.name + ' is on.') }, 'Switch to it');
        const removeBtn = h('button', { type: 'button', class: 'danger' }, 'Remove');
        removeBtn.addEventListener('click', async () => {
          if (!await confirmDialog({ title: 'Remove ' + p.name + '?', body: [h('p', null, 'The profile and its settings are removed from config.toml.' + (on ? ' It is on, so your normal settings apply again.' : ''))], okLabel: 'Remove', danger: true })) return;
          await act('/api/profiles/' + p.name + '/remove', 'Remove ' + p.name + '?', p.name + ' removed.');
        });
        return h('details', { open: on || undefined },
          h('summary', null, h('b', null, p.name), ' ', on ? badge('on', 'good') : null, ' ',
            h('span', { class: 'muted small' }, rows.length + (rows.length === 1 ? ' setting' : ' settings'))),
          h('div', { class: 'row' }, switchBtn, removeBtn),
          rows.length ? rows : h('p', { class: 'muted small' }, 'No settings yet: switching to it changes nothing.'),
          h('div', { class: 'row' }, pick), added);
      });
      const name = h('input', { type: 'text', id: 'new-profile', autocomplete: 'off', spellcheck: 'false', placeholder: 'work', 'aria-label': 'New profile name' });
      const create = h('button', { type: 'button' }, 'Add profile');
      create.addEventListener('click', async () => {
        const n = name.value.trim().toLowerCase().replace(/\s+/g, '-');
        try { await api('POST', '/api/profiles', { name: n }); await draw(n + ' added. Add the settings it changes below.', 'good'); } catch (e) { say(e.message, 'bad'); }
      });
      fill(card, h('h3', null, 'Profiles'),
        h('p', { class: 'small muted' }, 'A profile is a named set of settings laid over the rest, such as work, home or gaming. Say "Alfred, work mode" or "back to normal", or switch here. ',
          data.active ? ['On now: ', h('b', null, data.active), '. Settings it holds are changed in it.'] : 'None is on: your normal settings apply.',
          ' A switch that loosens a sensitive setting needs a click.'),
        list, h('div', { class: 'row' }, h('div', { class: 'grow' }, name), create), msg);
      if (note) say(note, kind);
    }
    await draw();
    return card;
  }

  // coachingCard is the Speech coaching card (ADR-0086): the last week's
  // dictation numbers with one tip, and a button that deletes them all.
  // Coaching is switched on with its settings below (coaching.*).
  async function coachingCard() {
    const card = h('div', { class: 'card', id: 'coaching' });
    const msg = h('p', { class: 'status-line', role: 'status' });
    const say = (text, kind) => { msg.className = 'status-line ' + (kind || ''); msg.textContent = text; };
    async function draw(note, kind) {
      let data;
      try { data = await api('GET', '/api/coaching'); } catch (e) {
        fill(card, h('h3', null, 'Speech coaching'), h('p', { class: 'muted' }, 'Coaching is not available: ' + e.message));
        return;
      }
      const s = data.summary;
      const lines = [];
      if (s.dictations === 0 && s.exercises === 0) {
        lines.push(h('p', { class: 'muted' }, data.enabled ? 'Nothing measured in the last ' + data.days + ' days yet.' : 'Nothing measured in the last ' + data.days + ' days.'));
      } else {
        const row = (k, v) => h('tr', null, h('th', null, k), h('td', null, v));
        const rows = [
          row('Dictations', String(s.dictations) + (s.exercises ? ' (and ' + s.exercises + (s.exercises === 1 ? ' exercise)' : ' exercises)') : '')),
          row('Words', String(s.words) + ' in ' + (s.speaking_seconds < 60 ? Math.round(s.speaking_seconds) + 's' : fmtDuration(s.speaking_seconds)) + ' of speech'),
          row('Pace', Math.round(s.wpm) + ' words a minute'),
          row('Fillers', s.fillers + ' (' + s.fillers_per_100_words + ' per 100 words)' + (s.top_filler ? ', mostly “' + s.top_filler + '”' : '')),
          row('Corrections', String(s.corrections)),
          s.timed ? row('Long pauses', s.long_pauses + ' in ' + s.timed + (s.timed === 1 ? ' dictation' : ' dictations') + ' that could be timed') : null,
          row('Sentence length', s.sentence_words + ' words on average'),
        ];
        lines.push(h('table', null, h('tbody', null, rows)), h('p', null, h('b', null, 'Tip: '), s.tip));
      }
      const forget = h('button', { type: 'button', class: 'danger' }, 'Delete coaching stats');
      forget.addEventListener('click', async () => {
        if (!await confirmDialog({ title: 'Delete your coaching stats?', body: [h('p', null, 'Footman deletes every number it kept on your dictation. Coaching stays ' + (data.enabled ? 'on and starts again from nothing.' : 'off.'))], okLabel: 'Delete', danger: true })) return;
        try {
          const r = await api('POST', '/api/coaching/forget');
          await draw(r.deleted ? 'Deleted the stats of ' + r.deleted + (r.deleted === 1 ? ' dictation.' : ' dictations.') : 'There were no stats to delete.', 'good');
        } catch (e) { say(e.message, 'bad'); }
      });
      fill(card, h('h3', null, 'Speech coaching'),
        h('p', null, data.enabled ? badge('on', 'good') : badge('off'), ' ',
          'Footman can keep numbers on how you dictate: words, pace, filler words, corrections, long pauses and sentence length. Never the text and never the audio. Ask "Alfred, how was my dictation this week" or "give me a dictation exercise".'),
        h('p', { class: 'small muted' }, (data.enabled ? '' : 'Switch it on with coaching.enabled below; what was measured before is kept until it ages out or you delete it. ') + 'Stats are kept ' + data.retention_days + ' days (coaching.retention_days). When Footman knows your voice, only your dictation counts.'),
        h('p', { class: 'small muted' }, 'Last ' + data.days + ' days:'), lines,
        h('div', { class: 'row' }, forget), msg);
      if (note) say(note, kind);
    }
    await draw();
    return card;
  }

  async function settingsPage(root) {
    const data = await api('GET', '/api/settings');
    noteRestart(data.restart_needed);
    const groups = new Map();
    for (const e of data.settings) {
      const g = e.path.split('.')[0];
      if (!groups.has(g)) groups.set(g, []);
      groups.get(g).push(e);
    }
    const rows = [];
    const sections = h('div');
    for (const [g, list] of groups) {
      const open = h('details', null, h('summary', null, h('b', null, g), ' ', h('span', { class: 'muted small' }, list.length + (list.length === 1 ? ' setting' : ' settings'))));
      // Rows of a section of wildcard keys (ai.providers.<name>.*) go in a
      // box per name, closed, so each provider's settings are together.
      const sub = new Map();
      for (const e of list) {
        const row = settingRow(e);
        const sec = e.pattern && e.pattern.includes('.*.') ? e.pattern.split('.*.')[0] : null;
        const name = sec ? sec + '.' + e.path.slice(sec.length + 1).split('.')[0] : null;
        if (name && !sub.has(name)) {
          const box = h('details', { class: 'sub' }, h('summary', null, h('code', null, name)));
          sub.set(name, box);
          open.appendChild(box);
        }
        const box = name ? sub.get(name) : null;
        rows.push({ row, text: (e.path + ' ' + e.description).toLowerCase(), group: open, box });
        (box || open).appendChild(row);
      }
      sections.appendChild(open);
    }
    const search = h('input', { type: 'search', id: 'find', placeholder: 'Find a setting', 'aria-label': 'Find a setting' });
    search.addEventListener('input', () => {
      const q = search.value.trim().toLowerCase();
      const shown = new Map();
      for (const r of rows) {
        const show = q === '' || r.text.includes(q);
        r.row.hidden = !show;
        if (show) shown.set(r.group, true);
        if (show && r.box) shown.set(r.box, true);
      }
      sections.querySelectorAll('details.sub').forEach((d) => {
        d.hidden = !shown.has(d) && q !== '';
        if (q !== '') d.open = shown.has(d);
      });
      sections.querySelectorAll(':scope > details').forEach((d) => {
        d.hidden = !shown.has(d) && q !== '';
        if (q !== '') d.open = shown.has(d);
      });
    });
    fill(root, h('h2', null, 'Settings'),
      h('p', { class: 'muted' }, 'Every setting Footman has, from its own list. Changes are written to config.toml with your comments kept. Settings marked "restart needed" apply after a restart; the rest apply at once. Settings marked "sensitive" ask you to confirm.'),
      await coachingCard(), await profilesCard(data.settings), h('div', { class: 'card' }, search), sections);
  }

  // ---------- Action log ----------

  async function actionsPage(root) {
    let limit = 100;
    async function draw() {
      const data = await api('GET', '/api/actions?limit=' + limit);
      const sel = h('select', { id: 'lim', 'aria-label': 'How many to show' }, [50, 100, 250, 500, 1000].map((n) => h('option', { value: String(n) }, String(n))));
      sel.value = String(limit);
      sel.addEventListener('change', () => { limit = Number(sel.value); draw().catch((e) => fill(root, errorCard(e))); });
      const rows = data.actions.map((a) => h('tr', null,
        h('td', { class: 'small' }, fmtTime(a.at)),
        h('td', null, a.actor),
        h('td', null, a.action),
        h('td', { class: 'mono' }, a.tool),
        h('td', { class: 'mono hash small' }, a.args),
        h('td', { class: 'small' }, a.result),
        h('td', null, a.confirmation)));
      fill(root, h('h2', null, 'Action log'),
        h('p', { class: 'muted' }, 'What Footman has done, newest first. Secrets were removed before anything was stored. This list is read-only.'),
        h('div', { class: 'row' }, h('label', { class: 'inline', for: 'lim' }, 'Show ', sel), h('button', { type: 'button', onclick: () => draw().catch((e) => fill(root, errorCard(e))) }, 'Refresh')),
        data.actions.length ? h('div', { class: 'card scroll' }, h('table', null,
          h('thead', null, h('tr', null, ['When', 'Who', 'Kind', 'What', 'Details', 'Result', 'Allowed by'].map((x) => h('th', null, x)))),
          h('tbody', null, rows))) : h('p', { class: 'muted' }, 'Nothing has been logged yet.'));
    }
    await draw();
  }

  const pages = { status: statusPage, plugins: pluginsPage, permissions: permissionsPage, settings: settingsPage, actions: actionsPage };

  start();
})();
