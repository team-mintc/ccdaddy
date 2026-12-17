// ccdad's desktop screen. It draws the `screen` document /v1/view serves and
// decides nothing of its own: every sentence and cell is worded by package
// view, and every colour is named there as a role (the tone fields). What this
// file owns is the session hand-off, staying current, and layout.
//
// Data reaches the page through textContent only, never as markup.
'use strict';

(function () {
  const REFRESH_MS = 30000;   // countdowns and ages are worded by the server; re-read to move them
  const RETRY_MS = 5000;      // after losing the daemon
  const DEBOUNCE_MS = 200;    // a switch arrives as tick + switch; read once
  const GIVE_UP_MS = 60000;   // unreachable this long: the daemon is gone or moved port
  const READ_MS = 30000;      // one /v1/view read; the server's own wait is bounded below this
  const SILENT_MS = 45000;    // three missed heartbeats: the stream is dead even if its socket is not

  // REOPEN_TITLE is the page's one signal to its shell. A session that died,
  // or a daemon that stopped answering (a restarted daemon listens on a new
  // port, which this page can never find), leaves the page unable to recover
  // by itself; it sets this title, and a shell that watches the title opens a
  // fresh URL from `ccdad app-url`.
  const REOPEN_TITLE = 'ccdad: reopen';

  const params = new URLSearchParams(location.search);
  const mode = params.get('mode') === 'mini' ? 'mini' : 'full';
  document.documentElement.dataset.mode = mode;
  const root = document.getElementById('app');

  // The Linux window's mini mode has no title bar and no taskbar entry, and
  // moves or closes when the page asks through this handler. No other shell
  // has it (the Windows mini window drags by its background natively, the
  // macOS popover needs neither), so the strip and the Close control below
  // exist only where it does.
  const shell = mode === 'mini' && window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.ccdad;

  let lastDoc = null;
  let lastAt = null;
  let connection = 'connecting'; // connecting | live | lost
  let pending = 0;
  let expired = false;
  let lastOk = Date.now();

  // el builds an element with an optional class and text. Text only.
  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = text;
    return n;
  }

  // stripLabel drops a "Label:   " prefix the terminal aligns columns with.
  function stripLabel(line) {
    const m = /^[A-Za-z][\w ()-]*:\s+/.exec(line);
    return m ? line.slice(m[0].length) : line;
  }

  // splitWhy separates "hover  (an account is left...)" into the name and the
  // parenthesised explanation, so the name can carry the weight.
  function splitWhy(value) {
    const i = value.indexOf('  (');
    if (i < 0) return [value, ''];
    return [value.slice(0, i), value.slice(i + 2)];
  }

  // resetText words a countdown cell for a sentence: "-" (no such window) and
  // "?" (unread) say nothing beside a cell that already says so.
  function resetText(reset, short) {
    if (reset === '-' || reset === '?' || !reset) return '';
    if (reset === 'due') return short ? 'due' : 'reset due';
    return short ? reset : 'resets in ' + reset;
  }

  // spaced turns the terminal's column-aligning runs of spaces into a
  // separator a proportional face can show, without doubling one the line
  // already has.
  function spaced(line) {
    return line.replace(/\s{2,}/g, ' · ').replace(/( · )+(· )?/g, ' · ');
  }

  function message(title, body) {
    root.setAttribute('aria-busy', 'false');
    const box = el('div', 'state-message');
    box.append(el('strong', null, title), el('span', null, body));
    if (shell) {
      // Even with nothing to show, a window without a title bar must still
      // move and close.
      const top = el('header', 'top');
      top.append(el('h1', 'brand', 'ccdad'), el('p', 'daemon', ''));
      root.replaceChildren(withChrome(top), box);
    } else {
      root.replaceChildren(box);
    }
  }

  // ---- session ---------------------------------------------------------

  // The shell opens /app/#t=<token>. The fragment never reaches a server; the
  // page trades it once for a session id, forgets the token, and removes it
  // from the address. The id lives in this variable and nowhere else: no
  // cookie, no storage, nothing the web view could send anywhere by itself
  // (see internal/localapi/session.go).
  let session = '';

  // TOKEN finds the token in the address's fragment.
  const TOKEN = /(?:^#|&)t=([0-9a-f]{16,128})(?:&|$)/;

  // A shell reopens this page by loading a fresh URL. From the same daemon
  // that URL differs from the address only in its fragment, since exchange
  // removed the token, and a web view takes such a load as a jump within this
  // document: nothing loads, and a shell waiting for the fresh page to load
  // waits for good. So a new token reloads the page, at the address as it now
  // stands (token included), and the shell sees that load start and end. This
  // is the one place that handles it, for every shell.
  window.addEventListener('hashchange', function () {
    if (TOKEN.test(location.hash)) location.reload();
  });

  function auth() {
    return { Authorization: 'Session ' + session };
  }

  async function exchange() {
    const m = TOKEN.exec(location.hash);
    history.replaceState(null, '', location.pathname + location.search);
    if (!m) {
      needsReopen();
      message('Open this window from ccdad', 'This page only works at the address ccdad opens it with.');
      return false;
    }
    try {
      const r = await fetch('/v1/session', {
        method: 'POST',
        headers: { Authorization: 'Bearer ' + m[1] },
        cache: 'no-store',
      });
      if (r.status === 401) { sessionLost(); return false; }
      const d = r.ok ? await r.json() : null;
      if (d && typeof d.session === 'string') { session = d.session; return true; }
    } catch (e) {
      // fall through
    }
    needsReopen();
    message('ccdad is not reachable', 'The daemon did not answer. Open this window again once it is running.');
    return false;
  }

  function sessionLost() {
    needsReopen();
    message('This window needs to be reopened',
      'Its session is no longer valid, usually because the daemon restarted. Close it and open it again from ccdad.');
  }

  function needsReopen() {
    expired = true;
    if (stream) { stream.abort(); stream = null; }
    document.title = REOPEN_TITLE;
  }

  // unreachable records a failed read, and gives up once the daemon has been
  // silent for GIVE_UP_MS.
  function unreachable() {
    setConnection('lost');
    if (Date.now() - lastOk < GIVE_UP_MS || expired) return;
    needsReopen();
    message('ccdad stopped answering',
      'The daemon this window was opened from is not running any more. Open the window again from ccdad.');
  }

  // ---- staying current ---------------------------------------------------

  let stream = null;      // the open event stream's AbortController
  let streamOpen = false;
  let requested = 0;      // reads started
  let drawn = 0;          // the newest read drawn; an older answer arriving later is dropped

  async function load() {
    if (expired) return false;
    const mine = ++requested;
    const ctl = new AbortController();
    const timer = setTimeout(function () { ctl.abort(); }, READ_MS);
    let r, doc;
    try {
      r = await fetch('/v1/view', { headers: auth(), cache: 'no-store', signal: ctl.signal });
      if (r.ok) doc = await r.json();
    } catch (e) {
      unreachable();
      return false;
    } finally {
      clearTimeout(timer);
    }
    if (expired) return false;
    if (r.status === 401) { sessionLost(); return false; }
    // 503 is a daemon shutting down or overloaded: on the way to gone. Any
    // other failure is a daemon that answers and could not compute the view;
    // it is alive, so it does not count towards giving up, and the last
    // document stays on screen.
    if (r.status === 503) { unreachable(); return false; }
    if (!r.ok) { lastOk = Date.now(); setConnection('lost'); return false; }
    lastOk = Date.now();
    if (expired || mine < drawn) return true;
    drawn = mine;
    lastDoc = doc;
    lastAt = new Date();
    // Live only while the stream is actually open; a view read during a
    // reconnect is fresh, but the page is not being told about changes yet.
    connection = streamOpen ? 'live' : 'connecting';
    render();
    return true;
  }

  function schedule() {
    clearTimeout(pending);
    pending = setTimeout(load, DEBOUNCE_MS);
  }

  // listen reads /v1/events with fetch, so it can carry the session header
  // EventSource cannot. Every event means "re-read the view"; an event's own
  // fields are not needed to draw anything.
  async function listen() {
    if (expired || stream) return;
    const ctl = new AbortController();
    stream = ctl;
    try {
      const r = await fetch('/v1/events', { headers: auth(), cache: 'no-store', signal: ctl.signal });
      if (r.status === 401) { sessionLost(); return; }
      if (!r.ok || !r.body) throw new Error('the event stream was refused');
      streamOpen = true;
      setConnection('live');
      schedule(); // whatever changed between the last read and this stream
      const reader = r.body.getReader();
      const decoder = new TextDecoder();
      let buf = '';
      let silent = setTimeout(function () { ctl.abort(); }, SILENT_MS);
      for (;;) {
        let chunk;
        try { chunk = await reader.read(); } finally { clearTimeout(silent); }
        const { value, done } = chunk;
        if (done) break;
        silent = setTimeout(function () { ctl.abort(); }, SILENT_MS);
        buf += decoder.decode(value, { stream: true });
        let end;
        while ((end = buf.indexOf('\n\n')) >= 0) {
          const frame = buf.slice(0, end);
          buf = buf.slice(end + 2);
          if (/^event: (tick|switch|warn)$/m.test(frame)) schedule();
        }
      }
    } catch (e) {
      // aborted, refused or dropped: all end the same way below
    } finally {
      if (stream === ctl) stream = null;
      streamOpen = false;
    }
    if (expired) return;
    setConnection('lost');
    setTimeout(retry, RETRY_MS);
  }

  async function retry() {
    if (expired) return;
    if (await load()) listen(); else setTimeout(retry, RETRY_MS);
  }

  function setConnection(state) {
    if (connection === state) return;
    connection = state;
    const n = document.querySelector('.conn');
    if (n) paintConnection(n);
    else if (lastDoc) render();
  }

  function paintConnection(n) {
    n.dataset.state = connection;
    const at = lastAt ? lastAt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '';
    if (connection === 'lost') n.textContent = 'Reconnecting… last read ' + at;
    else n.textContent = (mode === 'mini' ? '' : 'Updated ') + at;
  }

  // ---- drawing -----------------------------------------------------------

  function render() {
    const doc = lastDoc;
    const screen = doc && doc.screen;
    if (!screen) {
      message('Nothing to show', 'This daemon serves no screen document. Update ccdad.');
      return;
    }
    root.setAttribute('aria-busy', 'false');
    root.replaceChildren(...(mode === 'mini' ? drawMini(screen, doc.notices || []) : drawFull(screen, doc.notices || [])));
  }

  function header(screen) {
    const top = el('header', 'top');
    top.append(el('h1', 'brand', 'ccdad'), el('p', 'daemon', spaced(stripLabel(screen.daemon || ''))));
    const conn = el('p', 'conn');
    paintConnection(conn);
    top.append(conn);
    return withChrome(top);
  }

  // withChrome makes a header the window's drag strip and gives it a Close
  // control, for a shell without a title bar; elsewhere it changes nothing.
  function withChrome(top) {
    if (!shell) return top;
    top.addEventListener('mousedown', function (e) {
      if (e.button === 0 && !e.target.closest('button')) shell.postMessage('drag');
    });
    const close = el('button', 'close', 'Close');
    close.type = 'button';
    close.addEventListener('click', function () { shell.postMessage('close'); });
    top.append(close);
    return top;
  }

  function bar(w) {
    const track = el('div', 'bar');
    track.setAttribute('aria-hidden', 'true');
    if (typeof w.pct === 'number') {
      const fill = el('span');
      fill.dataset.tone = w.tone;
      fill.style.width = Math.max(0, Math.min(100, w.pct)) + '%';
      track.append(fill);
    }
    return track;
  }

  function sectionName(s) {
    return s.header.charAt(0) + s.header.slice(1).toLowerCase();
  }

  function drawFull(screen, notices) {
    const out = [header(screen)];

    if (notices.length) {
      const list = el('ul', 'notices');
      list.setAttribute('aria-label', 'Notices');
      for (const n of notices) list.append(el('li', null, n));
      out.push(list);
    }

    const dl = el('dl', 'summary');
    for (const line of screen.summary || []) {
      const [name, why] = splitWhy(line.value || '');
      const dd = el('dd');
      dd.append(el('span', 'name', name));
      if (why) dd.append(' ', el('span', 'why', why));
      dl.append(el('dt', null, (line.label || '').replace(/:\s*$/, '')), dd);
    }
    out.push(dl);

    for (const s of screen.sections || []) out.push(drawLane(s));

    if ((screen.hover || []).length) out.push(drawHover(screen.hover));

    const notes = [].concat(screen.notes || [], screen.legends || []);
    if (notes.length) {
      const f = el('footer', 'notes');
      for (const n of notes) f.append(el('p', null, spaced(n)));
      out.push(f);
    }
    return out;
  }

  function drawLane(s) {
    const sec = el('section', 'lane');
    const h = el('h2', null, sectionName(s));
    const n = s.rows.length;
    h.append(el('span', 'count', n === 1 ? '1 account' : n + ' accounts'));
    sec.append(h);
    if (!n) {
      sec.append(el('p', 'empty-lane', 'No ' + sectionName(s) + ' account on this machine.'));
      return sec;
    }
    const table = el('table');
    const head = el('tr');
    head.append(el('th', 'ref-h', ''), el('th', null, 'Account'));
    for (const c of s.columns) {
      const th = el('th', null, c.header);
      th.title = c.ranked ? c.name : c.name + ' (not ranked)';
      head.append(th);
    }
    head.append(el('th', null, 'State'), el('th', 'age-h', 'Read'));
    const thead = el('thead');
    thead.append(head);
    const tbody = el('tbody');
    for (const r of s.rows) tbody.append(drawRow(r));
    table.append(thead, tbody);
    sec.append(table);
    return sec;
  }

  function drawRow(r) {
    const tr = el('tr');
    if (r.live || r.serving) tr.className = 'marked';
    tr.append(el('td', 'ref', r.ref));

    const acct = el('td', 'acct');
    const label = el('span', 'label', r.label);
    if (r.live) label.append(el('span', 'badge', 'live'));
    if (r.serving) label.append(el('span', 'badge', 'serving'));
    const meta = [r.type];
    if (r.flags) meta.push(r.flags);
    if (r.auto === 'no') meta.push('not rotated to');
    acct.append(label, el('span', 'meta', meta.join(' · ')));
    tr.append(acct);

    for (const w of r.windows) {
      const td = el('td', 'win');
      const pct = el('div', 'pct', w.cell);
      pct.dataset.tone = w.tone;
      td.append(pct, bar(w), el('div', 'reset', resetText(w.reset, false)));
      if (typeof w.pct === 'number') td.title = w.name + ': ' + w.cell + ' used, hands off at ' + w.threshold + '%';
      tr.append(td);
    }
    const st = el('td', 'state', r.status);
    st.dataset.tone = r.tone;
    tr.append(st, el('td', 'age', r.age));
    return tr;
  }

  function drawHover(lines) {
    const d = el('details', 'hover');
    d.open = true;
    d.append(el('summary', null, 'Hover order'));
    const ol = el('ol');
    for (const line of lines) {
      const text = stripLabel(line);
      const m = /^\d+\.\s+/.exec(text);
      if (m) ol.append(el('li', null, spaced(text.slice(m[0].length))));
      else d.append(el('p', null, spaced(text)));
    }
    if (ol.childElementCount) d.append(ol);
    return d;
  }

  // miniWindows is the two windows a glance gets: the binding one first, then
  // those with a reading, in column order.
  function miniWindows(ws) {
    const rank = function (w) { return w.binding ? 0 : typeof w.pct === 'number' ? 1 : 2; };
    return ws.map(function (w, i) { return [rank(w), i, w]; })
      .sort(function (a, b) { return a[0] - b[0] || a[1] - b[1]; })
      .slice(0, 2)
      .map(function (x) { return x[2]; });
  }

  // Mini keeps what a glance is for: on each lane, the account a new session
  // would get, its windows and when they roll over.
  function drawMini(screen, notices) {
    const out = [header(screen)];
    let any = false;
    // liveUnreadable: Claude has no live row because nobody could read which
    // one is. Said in the Claude lane's place, so a served Codex lane beside
    // it cannot hide it, and never as "no account is live".
    let unknown = false;
    for (const s of screen.sections || []) {
      const r = s.rows.find(function (x) { return x.live || x.serving; });
      if (!r) {
        if (s.provider === 'claude' && screen.liveUnreadable && !unknown) {
          unknown = true;
          out.push(el('p', 'state-message', screen.liveUnreadable));
        }
        continue;
      }
      any = true;
      const lane = el('section', 'mlane');
      const head = el('div', 'mlane-head');
      const st = el('span', 'state', r.status);
      st.dataset.tone = r.tone;
      head.append(el('span', 'mlane-name', sectionName(s)), el('span', 'mlane-who', r.label), st);
      lane.append(head);
      for (const w of miniWindows(r.windows)) {
        const row = el('div', 'mwin');
        const pct = el('span', 'pct', w.cell);
        pct.dataset.tone = w.tone;
        row.append(el('span', 'h', w.header), bar(w), pct, el('span', 'reset', resetText(w.reset, true)));
        lane.append(row);
      }
      out.push(lane);
    }
    if (!any && !unknown) out.push(el('p', 'state-message', 'No account is live on this machine.'));

    const foot = el('footer', 'mfoot');
    if (notices.length) {
      const n = el('span', 'mnotice', notices.length === 1 ? notices[0] : notices.length + ' notices: ' + notices[0]);
      n.title = notices.join('\n');
      foot.append(n);
    } else {
      const strat = (screen.summary || []).find(function (l) { return /^Strategy/.test(l.label || ''); });
      if (strat) foot.append(el('span', null, 'Strategy: ' + splitWhy(strat.value)[0]));
    }
    out.push(foot);
    return out;
  }

  // ---- start -------------------------------------------------------------

  if (shell) {
    document.documentElement.classList.add('shell-chrome');
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape') shell.postMessage('close'); });
  }

  async function start() {
    if (!(await exchange())) return;
    if (await load()) listen(); else if (!expired) {
      message('ccdad is not reachable', 'Waiting for the daemon to answer…');
      setTimeout(retry, RETRY_MS);
    }
    setInterval(function () { if (!document.hidden) load(); }, REFRESH_MS);
    document.addEventListener('visibilitychange', function () { if (!document.hidden) load(); });
  }

  start();
})();
