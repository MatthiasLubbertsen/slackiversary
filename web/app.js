/* Slackiversary front-end. Vanilla JS, no build step.
 * One view: the post is shown as the Slack message it will become. Click a
 * line to edit its source in place; everything else stays rendered. */
(() => {
  'use strict';
  const M = window.Mrkdwn;
  const $ = (s, el = document) => el.querySelector(s);
  const $$ = (s, el = document) => [...el.querySelectorAll(s)];
  const JSONH = { 'Content-Type': 'application/json' };
  const fmt = (n) => n.toLocaleString('en-US');

  const S = {
    blocks: [''], layout: 'line', active: -1, refs: {},
    rev: 0, dirty: false, saving: false, editSeq: 0, saveTimer: null, retry: 0, lastSaved: 0, conflict: null,
    me: {}, team: '', teamUrl: '', anniv: null, status: null, limits: { soft: 4000, hard: 40000 }, doc: null,
  };
  const R = { emoji: {}, channels: {}, usersById: {}, usersByName: {}, asked: { emoji: new Set(), channels: new Set(), ids: new Set(), names: new Set() }, timer: null };
  const els = { blocks: $('#blocks'), scroll: $('#scroll'), save: $('#saveState'), counter: $('#counter'), popup: $('#popup'), toast: $('#toast'), banner: $('#banner'), issues: $('#issues') };

  const text = () => (S.layout === 'line' ? M.joinLines(S.blocks) : M.joinParagraphs(S.blocks));
  const split = (t) => (S.layout === 'line' ? M.splitLines(t) : M.splitParagraphs(t));
  const ctx = () => ({ emoji: R.emoji, channels: R.channels, usersById: R.usersById, usersByName: R.usersByName, pins: S.refs, teamUrl: S.teamUrl });

  let toastTimer;
  function toast(msg, ms = 3200) { els.toast.textContent = msg; els.toast.hidden = false; clearTimeout(toastTimer); toastTimer = setTimeout(() => (els.toast.hidden = true), ms); }

  /* ------------------------------------------------------------- resolve */
  function queueResolve(refs) {
    const miss = (set, asked) => [...set].some((n) => !asked.has(n));
    const emoji = new Set([...refs.emoji].filter((n) => !/^skin-tone-/.test(n)));
    if (!miss(emoji, R.asked.emoji) && !miss(refs.channels, R.asked.channels) && !miss(refs.userIds, R.asked.ids) && !miss(refs.userNames, R.asked.names)) return;
    clearTimeout(R.timer);
    R.timer = setTimeout(() => doResolve(refs), 200);
  }

  async function doResolve(refs) {
    const take = (set, asked, max) => { const out = []; for (const n of set) if (!asked.has(n) && out.length < max) out.push(n); out.forEach((n) => asked.add(n)); return out; };
    const body = {
      emoji: take(new Set([...refs.emoji].filter((n) => !/^skin-tone-/.test(n))), R.asked.emoji, 400), channels: take(refs.channels, R.asked.channels, 300),
      userIds: take(refs.userIds, R.asked.ids, 200), userNames: take(refs.userNames, R.asked.names, 300),
    };
    if (!body.emoji.length && !body.channels.length && !body.userIds.length && !body.userNames.length) return;
    try {
      const r = await fetch('/api/resolve', { method: 'POST', headers: JSONH, body: JSON.stringify(body) });
      if (!r.ok) throw new Error('resolve ' + r.status);
      const j = await r.json();
      Object.assign(R.emoji, j.emoji); Object.assign(R.channels, j.channels); Object.assign(R.usersById, j.usersById); Object.assign(R.usersByName, j.usersByName);
      if (j.pending && j.pending.length) { j.pending.forEach((id) => R.asked.ids.delete(id)); setTimeout(() => S.doc && queueResolve(S.doc.refs), 2500); }
      renderViews(); renderIssues(S.doc);
    } catch (e) {
      body.emoji.forEach((n) => R.asked.emoji.delete(n)); body.channels.forEach((n) => R.asked.channels.delete(n));
      body.userIds.forEach((n) => R.asked.ids.delete(n)); body.userNames.forEach((n) => R.asked.names.delete(n));
      setTimeout(() => S.doc && queueResolve(S.doc.refs), 4000);
    }
  }
  function forgetMisses() {
    for (const [set, hit] of [[R.asked.emoji, R.emoji], [R.asked.channels, R.channels], [R.asked.names, R.usersByName], [R.asked.ids, R.usersById]]) for (const k of [...set]) if (!(k in hit)) set.delete(k);
    if (S.doc) queueResolve(S.doc.refs);
  }

  /* ------------------------------------------------------- doc-level info */
  function refreshDoc() {
    const t = text();
    S.doc = M.parse(t, S.refs);
    queueResolve(S.doc.refs);
    const st = M.countStats(M.toMrkdwn(t, ctx(), { ids: true }));
    els.counter.textContent = `${fmt(st.chars)} / ${fmt(S.limits.hard)}`;
    els.counter.className = 'counter' + (st.chars > S.limits.hard ? ' hard' : st.chars > S.limits.soft ? ' soft' : '');
    els.counter.title = `${fmt(st.words)} words, about ${st.minutes} min to read. ` + (st.chars > S.limits.hard ? 'Over Slack\'s 40,000 character cap: it will be cut off.' : st.chars > S.limits.soft ? 'Slack recommends staying under ~4,000 characters; the hard cap is 40,000.' : 'Slack cuts messages off at 40,000 characters.');
    renderIssues(S.doc);
  }
  let docQueued = false;
  function scheduleDoc() { if (docQueued) return; docQueued = true; requestAnimationFrame(() => { docQueued = false; refreshDoc(); }); }

  // Only things worth your attention are shown; a clean post shows nothing.
  function renderIssues(doc) {
    if (!doc) return;
    const st = S.status || {}, tags = [], seenU = new Set(), seenC = new Set(), unknownEmoji = new Set();
    let broadcast = false;
    const walk = (nodes) => {
      for (const nd of nodes) {
        if (nd.t === 'at' || nd.t === 'user') {
          const key = nd.t === 'user' ? nd.id : nd.pinned || nd.name;
          if (!seenU.has(key)) {
            seenU.add(key);
            const l = nd.pinned ? [R.usersById[nd.pinned]].filter(Boolean) : nd.t === 'user' ? [R.usersById[nd.id]].filter(Boolean) : R.usersByName[nd.name] || [];
            if (l.length > 1) tags.push({ cls: 'warn', txt: `${nd.raw || '@' + nd.name} matches ${l.length} people`, title: 'Pick the right one from the @ menu to pin it.' });
            else if (!l.length && st.users && st.users.complete) tags.push({ cls: 'bad', txt: `${nd.raw || '@' + nd.id}: nobody by that name`, title: 'It stays plain text.' });
          }
        } else if (nd.t === 'special') broadcast = true;
        else if (nd.t === 'chan') {
          if (!seenC.has(nd.name) && !R.channels[nd.name] && (st.directory || (st.channels && st.channels.complete)) && R.asked.channels.has(nd.name)) { seenC.add(nd.name); tags.push({ cls: 'bad', txt: `#${nd.name}: no such channel`, title: 'It stays plain text.' }); }
        } else if (nd.t === 'emoji' && !/^skin-tone/.test(nd.name) && !R.emoji[nd.name] && nd.name.length > 2 && !/^[\d_+-]+$/.test(nd.name) && R.asked.emoji.has(nd.name) && ((st.emoji && st.emoji.complete) || !st.configured)) unknownEmoji.add(nd.name);
        if (nd.c) walk(nd.c);
      }
    };
    for (const b of doc.blocks) { if (b.lines) b.lines.forEach(walk); if (b.items) b.items.forEach((i) => walk(i.nodes)); }
    for (const n of [...unknownEmoji].slice(0, 6)) tags.push({ cls: 'bad', txt: `:${n}: isn't an emoji here`, title: 'Slack would show it as plain text.' });
    if (broadcast) tags.push({ cls: 'warn', txt: '@channel / @here / @everyone will ping people', title: 'Everyone in the channel you post in.' });
    els.issues.hidden = !tags.length;
    els.issues.innerHTML = tags.map((t) => `<span class="tag ${t.cls}" title="${M.esc(t.title || '')}">${M.esc(t.txt)}</span>`).join('');
  }

  /* --------------------------------------------------------------- blocks */
  function viewHTML(i) {
    const t = S.blocks[i];
    if (t === '') return '';
    return M.renderHTML(M.parse(t, S.refs), ctx());
  }
  function renderViews() { $$('.sb:not(.active) .view', els.blocks).forEach((v) => { v.innerHTML = viewHTML(+v.closest('.sb').dataset.i); }); }
  const autosize = (ta) => { ta.style.height = 'auto'; ta.style.height = ta.scrollHeight + 'px'; };
  const blockTA = (i) => { const b = els.blocks.children[i]; return b && $('textarea', b); };

  function renderBlocks(focus) {
    if (focus) S.active = focus.i;
    els.blocks.className = 'msg-body blocks layout-' + S.layout;
    els.blocks.innerHTML = '';
    S.blocks.forEach((val, i) => {
      const b = document.createElement('div');
      b.className = 'sb' + (i === S.active ? ' active' : '');
      b.dataset.i = i;
      b.innerHTML = '<div class="grip" title="Drag to reorder (or Alt+↑/↓ while editing)" role="button" aria-label="Drag to reorder">⋮⋮</div>';
      if (i === S.active) {
        const ta = document.createElement('textarea'); ta.rows = 1; ta.value = val; ta.spellcheck = true;
        ta.placeholder = S.blocks.length === 1 ? 'Write your Slackiversary post…  (: emoji   # channel   @ person)' : '';
        b.appendChild(ta);
      } else {
        const v = document.createElement('div'); v.className = 'view' + (S.blocks.length === 1 ? ' ph' : '');
        v.dataset.ph = 'Write your Slackiversary post…  (: emoji   # channel   @ person)';
        v.innerHTML = viewHTML(i); b.appendChild(v);
      }
      els.blocks.appendChild(b);
    });
    const ta = focus && blockTA(focus.i);
    if (ta) { autosize(ta); ta.focus(); const p = focus.pos == null ? ta.value.length : Math.max(0, Math.min(focus.pos, ta.value.length)); ta.setSelectionRange(p, p); }
    $$('.layout, .seg button').forEach(() => {});
    $$('.seg button').forEach((b) => b.classList.toggle('on', b.dataset.layout === S.layout));
  }

  function activate(i, pos) { closeAC(); renderBlocks({ i, pos }); }
  function deactivate() {
    if (S.active < 0) return;
    S.active = -1;
    if (S.layout === 'para') { const kept = S.blocks.filter((b) => b.trim() !== ''); S.blocks = kept.length ? kept : ['']; }
    renderBlocks();
  }

  function edited() {
    S.editSeq++; S.dirty = true; setSave('dirty'); backup();
    clearTimeout(S.saveTimer); S.saveTimer = setTimeout(() => save(), 700);
    scheduleDoc();
  }

  // After picking a mention/channel we add a space; typing punctuation right away ("#hack-night!") swallows it.
  let autoSpace = null;
  function eatAutoSpace(ta) {
    const a = autoSpace; autoSpace = null;
    if (!a || a.ta !== ta) return;
    const v = ta.value, c = ta.selectionStart;
    if (c === a.idx + 2 && v[a.idx] === ' ' && /[.,;!?)\]]/.test(v[a.idx + 1])) {
      ta.value = v.slice(0, a.idx) + v.slice(a.idx + 1); ta.setSelectionRange(c - 1, c - 1);
    }
  }
  function onBlockInput(ta, fromPick) {
    if (!fromPick) eatAutoSpace(ta);
    const i = +ta.closest('.sb').dataset.i, v = ta.value;
    const parts = S.layout === 'line' ? (v.includes('\n') ? M.splitLines(v) : [v]) : M.splitParagraphs(v);
    if (parts.length > 1) {
      const caret = ta.selectionStart;
      const before = S.layout === 'line' ? M.splitLines(v.slice(0, caret)) : M.splitParagraphs(v.slice(0, caret));
      const k = before.length - 1;
      S.blocks.splice(i, 1, ...parts);
      renderBlocks({ i: i + k, pos: before[k].length });
    } else { S.blocks[i] = v; autosize(ta); }
    edited();
  }

  function onBlockKey(e, ta) {
    const i = +ta.closest('.sb').dataset.i;
    if (e.isComposing) return;
    if (e.key === 'Escape') { ta.blur(); return; }
    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      const j = i + (e.key === 'ArrowUp' ? -1 : 1);
      if (j < 0 || j >= S.blocks.length) return;
      const pos = ta.selectionStart;
      [S.blocks[i], S.blocks[j]] = [S.blocks[j], S.blocks[i]];
      renderBlocks({ i: j, pos }); edited(); return;
    }
    if (S.layout === 'line' && e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      const p = ta.selectionStart, v = ta.value;
      S.blocks.splice(i, 1, v.slice(0, p), v.slice(ta.selectionEnd));
      renderBlocks({ i: i + 1, pos: 0 }); edited(); return;
    }
    if (e.key === 'Backspace' && ta.selectionStart === 0 && ta.selectionEnd === 0 && i > 0) {
      e.preventDefault();
      const prev = S.blocks[i - 1], cur = ta.value;
      const sep = S.layout === 'line' || prev === '' || cur === '' ? '' : '\n';
      S.blocks.splice(i - 1, 2, prev + sep + cur);
      renderBlocks({ i: i - 1, pos: prev.length + sep.length }); edited(); return;
    }
    if (e.key === 'Delete' && ta.selectionStart === ta.value.length && ta.selectionEnd === ta.value.length && i < S.blocks.length - 1) {
      e.preventDefault();
      const next = S.blocks[i + 1], cur = ta.value;
      const sep = S.layout === 'line' || next === '' || cur === '' ? '' : '\n';
      S.blocks.splice(i, 2, cur + sep + next);
      renderBlocks({ i, pos: cur.length }); edited(); return;
    }
    if (e.key === 'ArrowUp' && !e.shiftKey && !e.altKey && !ta.value.slice(0, ta.selectionStart).includes('\n') && i > 0) {
      e.preventDefault(); activate(i - 1, S.blocks[i - 1].length);
    } else if (e.key === 'ArrowDown' && !e.shiftKey && !e.altKey && !ta.value.slice(ta.selectionEnd).includes('\n') && i < S.blocks.length - 1) {
      e.preventDefault(); activate(i + 1, 0);
    }
  }

  els.blocks.addEventListener('input', (e) => { if (e.target.tagName === 'TEXTAREA') { onBlockInput(e.target); onACInput(e.target); } });
  els.blocks.addEventListener('keydown', (e) => { if (e.target.tagName === 'TEXTAREA') onBlockKey(e, e.target); });
  els.blocks.addEventListener('click', (e) => { if (e.target.tagName === 'TEXTAREA') onACInput(e.target); });
  els.blocks.addEventListener('mousedown', (e) => {
    if (e.target.closest('.grip') || e.button !== 0) return;
    const v = e.target.closest('.view');
    if (!v) return;
    e.preventDefault();
    if (e.target.closest('a') && (e.ctrlKey || e.metaKey)) { window.open(e.target.closest('a').href, '_blank', 'noopener'); return; }
    activate(+v.closest('.sb').dataset.i);
  });
  els.blocks.addEventListener('click', (e) => { if (e.target.closest('.view a')) e.preventDefault(); });
  els.blocks.addEventListener('focusout', () => setTimeout(() => {
    const a = document.activeElement;
    if ((a && a.closest && a.closest('#blocks textarea')) || els.popup.matches(':hover')) return;
    closeAC(); deactivate();
  }, 0));
  $('#tail').addEventListener('mousedown', (e) => {
    e.preventDefault();
    const last = S.blocks.length - 1;
    if (S.blocks[last] !== '') S.blocks.push('');
    activate(S.blocks.length - 1);
  });

  $('.seg').addEventListener('click', (e) => {
    const b = e.target.closest('button'); if (!b || b.dataset.layout === S.layout) return;
    const t = text(); S.layout = b.dataset.layout; S.blocks = split(t); S.active = -1;
    renderBlocks(); edited();
  });

  /* ----------------------------------------------------- drag to reorder */
  els.blocks.addEventListener('pointerdown', (e) => {
    const grip = e.target.closest('.grip');
    if (!grip || e.button !== 0) return;
    e.preventDefault();
    const blockEl = grip.closest('.sb'), from = +blockEl.dataset.i;
    const startX = e.clientX, startY = e.clientY, rect = blockEl.getBoundingClientRect(), offY = e.clientY - rect.top;
    let ghost = null, moved = false, drop = from, raf = 0, lastY = e.clientY;
    const line = document.createElement('div'); line.className = 'drop-line';
    const compute = () => {
      const kids = [...els.blocks.children].filter((c) => c.classList.contains('sb') && !c.classList.contains('ghost'));
      let idx = kids.length;
      for (let k = 0; k < kids.length; k++) { const r = kids[k].getBoundingClientRect(); if (lastY < r.top + r.height / 2) { idx = k; break; } }
      drop = idx;
      if (kids[idx]) els.blocks.insertBefore(line, kids[idx]); else els.blocks.appendChild(line);
    };
    const autoscroll = () => {
      const sr = els.scroll.getBoundingClientRect();
      if (lastY < sr.top + 60) els.scroll.scrollTop -= 14; else if (lastY > sr.bottom - 60) els.scroll.scrollTop += 14;
      if (ghost) { compute(); raf = requestAnimationFrame(autoscroll); }
    };
    const move = (ev) => {
      lastY = ev.clientY;
      if (!moved && Math.hypot(ev.clientX - startX, ev.clientY - startY) < 5) return;
      if (!moved) {
        moved = true;
        ghost = blockEl.cloneNode(true); ghost.classList.add('ghost'); ghost.classList.remove('active');
        ghost.style.width = rect.width + 'px'; ghost.style.left = rect.left + 'px'; document.body.appendChild(ghost);
        blockEl.classList.add('dragging'); document.body.style.cursor = 'grabbing'; raf = requestAnimationFrame(autoscroll);
      }
      ghost.style.top = ev.clientY - offY + 'px'; compute();
    };
    const up = () => {
      window.removeEventListener('pointermove', move); window.removeEventListener('pointerup', up); window.removeEventListener('pointercancel', up);
      cancelAnimationFrame(raf); document.body.style.cursor = '';
      if (ghost) ghost.remove(); line.remove(); blockEl.classList.remove('dragging');
      if (!moved) { activate(from); return; }
      let to = drop; if (to > from) to--;
      if (to !== from) {
        const [b] = S.blocks.splice(from, 1); S.blocks.splice(to, 0, b);
        S.active = -1; renderBlocks(); edited();
        const m = els.blocks.children[to]; if (m) m.animate([{ background: 'rgba(124,48,133,.5)' }, { background: 'rgba(124,48,133,0)' }], { duration: 800 });
      }
    };
    window.addEventListener('pointermove', move); window.addEventListener('pointerup', up); window.addEventListener('pointercancel', up);
  });

  /* ---------------------------------------------------------- autocomplete */
  const AC = { ta: null, trig: null, items: [], sel: 0, seq: 0, ctl: null, cache: new Map(), timer: null };
  const BROADCASTS = [
    { kind: 'special', name: 'channel', sub: 'Notify everyone in this channel' },
    { kind: 'special', name: 'here', sub: 'Notify active members in this channel' },
    { kind: 'special', name: 'everyone', sub: 'Notify everyone in the workspace' },
  ];

  function detect(ta) {
    if (ta.selectionStart !== ta.selectionEnd) return null;
    const pos = ta.selectionStart, before = ta.value.slice(0, pos);
    let m;
    if ((m = /(?:^|[\s(\[{>"'*_~.,;!?-])(:)([a-z0-9_+'-]{2,})$/i.exec(before))) return { type: 'emoji', q: m[2], start: pos - m[2].length - 1, pos };
    if ((m = /(?:^|[\s(\[{>"'])#([\p{L}\p{N}_-]*)$/u.exec(before))) return { type: 'channel', q: m[1], start: pos - m[1].length - 1, pos };
    // people may have spaces/brackets in their display name ("Kate (凯特)"), so the query may too
    if ((m = /(?:^|[\s(\[{>"'])@([^\n@#:<>]{0,32})$/u.exec(before))) return { type: 'user', q: m[1], start: pos - m[1].length - 1, pos };
    return null;
  }

  function caretXY(ta, pos) {
    const d = document.createElement('div'), cs = getComputedStyle(ta);
    for (const p of ['boxSizing', 'width', 'fontFamily', 'fontSize', 'fontWeight', 'lineHeight', 'letterSpacing', 'paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft', 'borderTopWidth', 'borderRightWidth', 'borderBottomWidth', 'borderLeftWidth']) d.style[p] = cs[p];
    Object.assign(d.style, { position: 'absolute', visibility: 'hidden', whiteSpace: 'pre-wrap', wordWrap: 'break-word', top: '0', left: '-9999px' });
    d.textContent = ta.value.slice(0, pos);
    const sp = document.createElement('span'); sp.textContent = ta.value.slice(pos) || '.'; d.appendChild(sp); document.body.appendChild(d);
    const r = ta.getBoundingClientRect();
    const out = { x: r.left + sp.offsetLeft, y: r.top + sp.offsetTop - ta.scrollTop, lh: parseFloat(cs.lineHeight) || 22 };
    d.remove(); return out;
  }

  function closeAC() { AC.trig = null; AC.ta = null; AC.items = []; els.popup.hidden = true; if (AC.ctl) AC.ctl.abort(); clearTimeout(AC.timer); }

  function onACInput(ta) {
    const t = detect(ta);
    if (!t) return closeAC();
    AC.ta = ta; AC.trig = t; clearTimeout(AC.timer);
    const cached = AC.cache.get(t.type + '|' + t.q.toLowerCase());
    if (cached && Date.now() - cached.at < 60000) return setItems(cached.items);
    if (t.type === 'user' && t.q === '') return setItems(BROADCASTS.map((b) => ({ ...b })));
    AC.timer = setTimeout(() => fetchSuggest(t), 70);
  }

  async function fetchSuggest(t) {
    const mySeq = ++AC.seq;
    if (AC.ctl) AC.ctl.abort();
    AC.ctl = new AbortController();
    try {
      const r = await fetch(`/api/suggest?type=${t.type}&limit=${t.type === 'emoji' ? 9 : 8}&q=${encodeURIComponent(t.q)}`, { signal: AC.ctl.signal });
      if (!r.ok) return;
      const j = await r.json();
      if (mySeq !== AC.seq || !AC.trig) return;
      let items = j.items || [];
      if (t.type === 'user') items = BROADCASTS.filter((x) => x.name.startsWith(t.q.toLowerCase())).map((x) => ({ ...x })).concat(items);
      AC.cache.set(t.type + '|' + t.q.toLowerCase(), { at: Date.now(), items });
      setItems(items);
    } catch (e) { /* aborted or offline */ }
  }

  function setItems(items) {
    AC.items = items; AC.sel = 0;
    // while typing a sentence after a mention the query grows into free text: stay quiet instead of nagging
    if (!items.length && AC.trig.type === 'user' && (/\s/.test(AC.trig.q) || AC.trig.q.length < 2)) return closeAC();
    renderPopup();
  }

  function renderPopup() {
    const t = AC.trig; if (!t || !AC.ta) return;
    const head = { emoji: 'Emoji matching :' + t.q, channel: t.q ? 'Channels matching #' + t.q : 'Start typing a channel name', user: t.q ? 'People matching @' + t.q : 'Mention' }[t.type];
    let h = `<div class="hd">${M.esc(head)}</div>`;
    if (!AC.items.length) h += '<div class="empty">No matches' + (S.status && !S.status.configured && !S.status.directory ? ' (Slack isn\'t connected)' : '') + '</div>';
    AC.items.forEach((it, i) => {
      let ic, nm, sub = '';
      if (t.type === 'emoji') { ic = it.url ? `<img src="${M.esc(it.url)}" alt="">` : M.esc(it.char); nm = ':' + it.name + ':'; sub = it.custom ? 'custom' : ''; }
      else if (t.type === 'channel') { ic = '#'; nm = it.name; sub = it.members ? fmt(it.members) + ' members' : ''; }
      else if (it.kind === 'special') { ic = '📣'; nm = '@' + it.name; sub = it.sub; }
      else { ic = it.avatar ? `<img src="${M.esc(it.avatar)}" alt="">` : '👤'; nm = it.name; sub = it.real && it.real !== it.name ? it.real : it.handle ? '@' + it.handle : ''; }
      h += `<div class="it${i === AC.sel ? ' sel' : ''}" data-i="${i}" role="option"><span class="ic">${ic}</span><span class="nm">${M.esc(nm)}</span><span class="sub">${M.esc(sub)}</span></div>`;
    });
    els.popup.innerHTML = h; els.popup.hidden = false;
    const c = caretXY(AC.ta, t.pos), pw = els.popup.offsetWidth, ph = els.popup.offsetHeight;
    let y = c.y + c.lh + 4; if (y + ph > window.innerHeight - 8) y = Math.max(8, c.y - ph - 4);
    els.popup.style.left = Math.max(8, Math.min(c.x, window.innerWidth - pw - 12)) + 'px'; els.popup.style.top = y + 'px';
    const sel = $('.it.sel', els.popup); if (sel) sel.scrollIntoView({ block: 'nearest' });
  }

  function pick(i) {
    const it = AC.items[i], t = AC.trig, ta = AC.ta;
    if (!it || !t || !ta) return;
    let ins, after = ' ';
    if (t.type === 'emoji') { ins = ':' + it.name + ':'; after = ''; }
    else if (t.type === 'channel') ins = '#' + it.name;
    else if (it.kind === 'special') ins = '@' + it.name;
    else {
      let name = it.name;
      if (S.refs['@' + name.toLowerCase()] && S.refs['@' + name.toLowerCase()] !== it.id && it.real) name = it.real; // two people share a display name
      S.refs['@' + name.toLowerCase()] = it.id; // pinned: the preview and the copy use this exact person, whatever the name looks like
      R.usersById[it.id] = { id: it.id, name: it.name, real: it.real, avatar: it.avatar };
      ins = '@' + name;
    }
    const v = ta.value;
    if (after && /^\s/.test(v.slice(t.pos))) after = '';
    ta.value = v.slice(0, t.start) + ins + after + v.slice(t.pos);
    const np = t.start + ins.length + after.length;
    ta.setSelectionRange(np, np);
    closeAC(); onBlockInput(ta, true);
    autoSpace = after ? { ta, idx: np - 1 } : null;
  }

  els.popup.addEventListener('mousedown', (e) => { e.preventDefault(); const it = e.target.closest('.it'); if (it) pick(+it.dataset.i); });
  els.popup.addEventListener('mousemove', (e) => { const it = e.target.closest('.it'); if (it && +it.dataset.i !== AC.sel) { AC.sel = +it.dataset.i; $$('.it', els.popup).forEach((x, i) => x.classList.toggle('sel', i === AC.sel)); } });
  els.scroll.addEventListener('scroll', () => { if (AC.trig) renderPopup(); });
  document.addEventListener('keydown', (e) => {
    if (els.popup.hidden || !AC.trig || !AC.items.length) return;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { if (e.altKey) return; e.preventDefault(); e.stopPropagation(); AC.sel = (AC.sel + (e.key === 'ArrowDown' ? 1 : -1) + AC.items.length) % AC.items.length; renderPopup(); }
    else if (e.key === 'Enter' || e.key === 'Tab') { e.preventDefault(); e.stopPropagation(); pick(AC.sel); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closeAC(); }
  }, true);

  /* -------------------------------------------------------------- autosave */
  function setSave(state) {
    const el = els.save; el.className = 'save ' + state;
    if (state === 'dirty') el.textContent = 'Unsaved changes…';
    else if (state === 'saving') el.textContent = 'Saving…';
    else if (state === 'err') el.textContent = 'Save failed, retrying…';
    else if (state === 'conflict') { el.textContent = 'Not saved (edited elsewhere)'; el.className = 'save err'; }
    else updateSavedAgo();
  }
  function updateSavedAgo() {
    if (!els.save.classList.contains('ok')) return;
    const s = Math.round((Date.now() - S.lastSaved) / 1000);
    els.save.textContent = s < 4 ? 'Saved just now' : s < 90 ? `Saved ${s}s ago` : `Saved ${Math.round(s / 60)} min ago`;
  }
  setInterval(updateSavedAgo, 4000);

  function currentDraft() {
    const t = text(), used = M.parse(t, S.refs).refs.usedPins, refs = {};
    for (const k of Object.keys(S.refs)) if (used.has(k)) refs[k] = S.refs[k];
    return { text: t, refs, mode: S.layout };
  }
  const backupKey = () => 'slackiversary:backup:' + S.id; // crash backup, one per draft
  const dq = () => '?d=' + encodeURIComponent(S.id);
  function backup() { try { localStorage.setItem(backupKey(), JSON.stringify({ ...currentDraft(), baseRev: S.rev, at: Date.now() })); } catch (e) { /* quota */ } }

  async function save(force) {
    clearTimeout(S.saveTimer);
    if (S.conflict && !force) return;
    if (S.saving) { S.again = true; return; }
    if (!S.dirty && !force) return;
    S.saving = true; const seq = S.editSeq, d = currentDraft();
    setSave('saving');
    try {
      const r = await fetch('/api/draft' + dq(), { method: 'PUT', headers: JSONH, body: JSON.stringify({ ...d, baseRev: S.rev, force: !!force }) });
      if (r.status === 409) { showConflict((await r.json()).current); return; }
      if (!r.ok) throw new Error('HTTP ' + r.status);
      const j = await r.json();
      S.rev = j.rev; S.retry = 0; S.lastSaved = Date.now(); S.conflict = null; hideBanner();
      if (S.editSeq === seq) { S.dirty = false; setSave('ok'); backup(); } else S.again = true;
    } catch (e) { S.retry++; setSave('err'); S.saveTimer = setTimeout(() => save(), Math.min(15000, 1000 * 2 ** S.retry)); }
    finally { S.saving = false; if (S.again) { S.again = false; if (S.dirty) S.saveTimer = setTimeout(() => save(), 150); } }
  }
  function flushOnLeave() {
    if (!S.dirty || S.conflict) return;
    try { fetch('/api/draft' + dq(), { method: 'PUT', headers: JSONH, keepalive: true, body: JSON.stringify({ ...currentDraft(), baseRev: S.rev }) }); } catch (e) { /* localStorage has it */ }
  }
  window.addEventListener('pagehide', flushOnLeave);
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') { clearTimeout(S.saveTimer); save(); } });
  document.addEventListener('keydown', (e) => { if ((e.ctrlKey || e.metaKey) && e.key === 's') { e.preventDefault(); save(true); toast('Saved'); } });

  function showBanner(html, cls) { els.banner.className = 'banner ' + (cls || ''); els.banner.innerHTML = html; els.banner.hidden = false; }
  function hideBanner() { if (!S.conflict) els.banner.hidden = true; }
  function showConflict(cur) {
    S.conflict = cur; setSave('conflict');
    showBanner(`<span><b>This draft changed in another tab or device.</b> Your edits here are not saved yet.</span><button class="btn" id="cfTheirs">Load the other version</button><button class="btn" id="cfMine">Keep mine (overwrite)</button>`, 'err');
    $('#cfTheirs').onclick = () => { const c = S.conflict; S.conflict = null; els.banner.hidden = true; loadDraft(c); toast('Loaded the other version'); };
    $('#cfMine').onclick = () => { S.rev = S.conflict.rev; S.conflict = null; els.banner.hidden = true; save(true); };
  }

  function loadDraft(d) {
    S.rev = d.rev || 0; S.refs = d.refs || {}; S.layout = d.mode === 'para' ? 'para' : 'line';
    S.blocks = split(d.text || ''); S.active = -1; S.dirty = false;
    S.lastSaved = d.updatedAt ? Date.parse(d.updatedAt) || Date.now() : Date.now();
    renderBlocks(); refreshDoc(); setSave('ok');
    if (!d.text) activate(0);
  }

  /* ----------------------------------------------------------------- copy */
  async function writeClipboard(parts) {
    try {
      if (window.ClipboardItem && navigator.clipboard && navigator.clipboard.write) {
        const item = {}; for (const [type, val] of Object.entries(parts)) item[type] = new Blob([val], { type });
        await navigator.clipboard.write([new ClipboardItem(item)]); return true;
      }
    } catch (e) { /* older routes below */ }
    try { await navigator.clipboard.writeText(parts['text/plain']); return true; } catch (e) { /* below */ }
    const ta = document.createElement('textarea'); ta.value = parts['text/plain']; document.body.appendChild(ta); ta.select();
    const ok = document.execCommand('copy'); ta.remove(); return ok;
  }
  async function doCopy(kind) {
    $('#copyMenu').hidden = true;
    const t = text(), c = ctx(), doc = M.parse(t, S.refs);
    if (!t.trim()) return toast('Nothing to copy yet');
    let parts, label;
    if (kind === 'plain') { parts = { 'text/plain': t }; label = 'plain text'; }
    else if (kind === 'mrkdwn') { parts = { 'text/plain': M.toMrkdwn(t, c, { ids: true }) }; label = 'mrkdwn with IDs'; }
    else { parts = { 'text/plain': M.toMrkdwn(t, c, { ids: false }), 'text/html': '<meta charset="utf-8">' + M.renderClipHTML(doc, c) }; label = 'rich text + plain fallback'; }
    const ok = await writeClipboard(parts);
    let extra = '';
    if (kind === 'mrkdwn') { const un = [...doc.refs.userNames].filter((x) => !(R.usersByName[x] || []).length).length; if (un) extra = ` · ${un} @name${un > 1 ? 's' : ''} couldn't be resolved to an ID`; }
    toast(ok ? `Copied ${fmt([...parts['text/plain']].length)} characters as ${label}${extra}` : 'Copy was blocked by the browser.', 4200);
  }
  $('#btnCopy').addEventListener('click', () => doCopy('composer'));
  $('#btnCopyMenu').addEventListener('click', (e) => { e.stopPropagation(); const m = $('#copyMenu'); m.hidden = !m.hidden; });
  $('#copyMenu').addEventListener('click', (e) => { const b = e.target.closest('button'); if (b) doCopy(b.dataset.copy); });
  document.addEventListener('click', (e) => { if (!e.target.closest('.split-btn')) $('#copyMenu').hidden = true; });

  /* -------------------------------------------------------------- history */
  $('#btnHistory').addEventListener('click', async () => {
    const dlg = $('#historyDlg'), ul = $('#historyList');
    ul.innerHTML = '<li><span class="hint">Loading…</span></li>'; dlg.showModal();
    try {
      const j = await (await fetch('/api/draft/versions' + dq())).json();
      if (!j.versions.length) { ul.innerHTML = '<li><span class="hint">No earlier versions yet. A snapshot is kept at most every couple of minutes while you write.</span></li>'; return; }
      ul.innerHTML = j.versions.map((v) => `<li><div class="meta"><b>${new Date(v.updatedAt).toLocaleString()}</b> <span class="hint">· ${fmt(v.chars)} chars</span><small>${M.esc(v.preview || '(empty)')}</small></div><button class="btn" data-restore="${M.esc(v.id)}">Restore</button></li>`).join('');
    } catch (e) { ul.innerHTML = '<li><span class="hint">Could not load history.</span></li>'; }
  });
  $('#historyList').addEventListener('click', async (e) => {
    const b = e.target.closest('[data-restore]'); if (!b) return;
    const r = await fetch('/api/draft/restore' + dq(), { method: 'POST', headers: JSONH, body: JSON.stringify({ id: b.dataset.restore }) });
    if (!r.ok) return toast('Restore failed');
    $('#historyDlg').close(); loadDraft(await r.json()); toast('Restored. Your previous text is in History too.');
  });

  /* --------------------------------------------------------------- drafts */
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  // get every pending edit onto the server before leaving this draft
  async function settle() {
    for (let i = 0; i < 50 && (S.dirty || S.saving) && !S.conflict; i++) { if (S.saving) await sleep(100); else { clearTimeout(S.saveTimer); await save(); } }
    return !S.dirty;
  }
  async function openDraft(id) {
    if (!(await settle()) && !S.conflict) return toast('Could not save this draft yet, so staying here.');
    location.href = '/?d=' + encodeURIComponent(id);
  }
  async function renderDrafts() {
    const ul = $('#draftList');
    try {
      await settle();
      const j = await (await fetch('/api/drafts')).json();
      const rows = j.drafts.slice();
      if (!rows.some((x) => x.id === S.id)) rows.unshift({ id: S.id, chars: 0, preview: '', fresh: true });
      ul.innerHTML = rows.map((x) => {
        const cur = x.id === S.id;
        return `<li class="${cur ? 'cur' : ''}"><div class="meta"><b>${x.fresh ? 'New draft' : ago(x.updatedAt)}</b> <span class="hint">· ${fmt(x.chars)} chars${cur ? ' · open now' : ''}</span><small>${M.esc(x.preview || '(empty)')}</small></div>`
          + (cur ? '' : `<button class="btn" data-open="${M.esc(x.id)}">Open</button>`)
          + (x.fresh ? '' : `<button class="btn ghost danger" data-del="${M.esc(x.id)}">Delete</button>`) + '</li>';
      }).join('');
    } catch (e) { ul.innerHTML = '<li><span class="hint">Could not load your drafts.</span></li>'; }
  }
  $('#btnDrafts').addEventListener('click', () => { $('#draftList').innerHTML = '<li><span class="hint">Loading…</span></li>'; $('#draftsDlg').showModal(); renderDrafts(); });
  $('#btnNewDraft').addEventListener('click', async () => {
    try { const r = await fetch('/api/drafts', { method: 'POST', headers: JSONH, body: '{}' }); if (!r.ok) throw 0; openDraft((await r.json()).id); } catch (e) { toast('Could not start a new draft'); }
  });
  $('#draftList').addEventListener('click', async (e) => {
    const o = e.target.closest('[data-open]'); if (o) return openDraft(o.dataset.open);
    const b = e.target.closest('[data-del]'); if (!b) return;
    if (!b.dataset.sure) { b.dataset.sure = '1'; b.textContent = 'Really delete?'; setTimeout(() => { if (b.isConnected) { delete b.dataset.sure; b.textContent = 'Delete'; } }, 4000); return; }
    const id = b.dataset.del;
    if (id === S.id) { clearTimeout(S.saveTimer); S.dirty = false; S.conflict = null; }
    const r = await fetch('/api/drafts/' + encodeURIComponent(id), { method: 'DELETE', headers: JSONH, body: '{}' });
    if (!r.ok) return toast('Delete failed');
    if (id === S.id) { try { localStorage.removeItem(backupKey()); } catch (e2) { /* ignore */ } location.href = '/'; return; }
    toast('Draft deleted'); renderDrafts();
  });

  /* ------------------------------------------------ header + footer status */
  function tzOffsetMs(date, tz) {
    const p = Object.fromEntries(new Intl.DateTimeFormat('en-US', { timeZone: tz, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' }).formatToParts(date).map((x) => [x.type, x.value]));
    return Date.UTC(+p.year, +p.month - 1, +p.day, +p.hour, +p.minute, +p.second) - Math.floor(date.getTime() / 1000) * 1000;
  }
  function zonedToUtc(y, mo, d, h, mi, tz) { const g = Date.UTC(y, mo - 1, d, h, mi); let t = g - tzOffsetMs(new Date(g), tz); t = g - tzOffsetMs(new Date(t), tz); return t; }
  function renderAnniv() {
    const a = S.anniv, chip = $('#annivChip'), m = /^(\d\d)-(\d\d)T(\d\d):(\d\d)$/.exec(a && a.at || '');
    if (!m) { chip.hidden = true; return; }
    const now = Date.now(), y = new Date().getUTCFullYear(), at = (yy) => zonedToUtc(yy, +m[1], +m[2], +m[3], +m[4], a.tz), thisYear = at(y);
    const label = `${new Date(thisYear).toLocaleDateString('en-US', { month: 'short', day: 'numeric', timeZone: a.tz })}, ${m[3]}:${m[4]} ${a.tz}`;
    chip.title = 'Joined ' + label;
    if (now >= thisYear && now < thisYear + 864e5) { chip.textContent = '🎉 It\'s your Slackiversary!'; return; }
    const next = now < thisYear ? thisYear : at(y + 1), mins = Math.floor((next - now) / 6e4), d = Math.floor(mins / 1440), h = Math.floor((mins % 1440) / 60);
    chip.textContent = `🎂 in ${d ? d + 'd ' : ''}${h}h${d ? '' : ' ' + (mins % 60) + 'm'}`;
  }

  const ago = (iso) => { const s = Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 1000)); return s < 90 ? 'just now' : s < 5400 ? Math.round(s / 60) + ' min ago' : s < 129600 ? Math.round(s / 3600) + ' h ago' : Math.round(s / 86400) + ' d ago'; };
  function renderStatus() {
    const st = S.status; if (!st) return;
    const dot = (r) => `<span class="dot ${r.state === 'loading' ? 'load' : r.state === 'error' ? 'err' : ''}"></span>`;
    let h;
    if (!st.configured && !st.directory) h = `<span><span class="dot err"></span>Slack not connected: set SLACK_TOKEN for custom emoji, channels and people</span>`;
    else {
      const bad = st.authError ? ` <span style="color:var(--bad)">(${M.esc(st.authError)})</span>` : '';
      h = `<span>${dot(st.emoji)}${M.esc(st.team || S.team || 'Slack')}${bad} · ${fmt(st.emoji.count)} custom emoji${st.emoji.state === 'loading' ? ' loading…' : ''}</span>`;
      if (st.directory) h += `<span title="${M.esc(st.directory.error || '')}"><span class="dot ${st.directory.circuitOpen || st.directory.error ? 'err' : ''}"></span>channels &amp; people: live lookup via ${M.esc(st.directory.host)}${st.directory.error ? ' (' + M.esc(st.directory.error) + ')' : ''}</span>`;
      else h += `<span>${dot(st.channels)}${fmt(st.channels.count)} channels${st.channels.state === 'loading' ? ' loading… (page ' + st.channels.pages + ')' : ''}</span><span>${dot(st.users)}${fmt(st.users.count)} people${st.users.state === 'loading' && !st.users.complete ? ' loading… (page ' + st.users.pages + ')' : ''}</span>`;
      h += `<a href="#" id="refreshAll" title="Re-read emoji${st.directory ? '' : ', channels and people'} from Slack">↻ refresh</a>`;
    }
    $('#foot').innerHTML = h;
    if (!st.configured && !st.directory) showBanner('Running <b>offline</b>: formatting and standard emoji work. Custom emoji, #channels and @people need <code>SLACK_TOKEN</code> (scopes <code>emoji:read</code>, <code>channels:read</code>, <code>users:read</code>) or a <code>DIRECTORY_URL</code>.', '');
    else if (st.authError) showBanner('Slack rejected the token: <b>' + M.esc(st.authError) + '</b>', 'err');
    else if (!S.conflict) els.banner.hidden = true;
  }
  $('#foot').addEventListener('click', async (e) => {
    if (e.target.id !== 'refreshAll') return;
    e.preventDefault();
    const what = S.status && S.status.directory ? ['emoji'] : ['emoji', 'channels', 'users'];
    const res = await Promise.all(what.map((w) => fetch('/api/refresh?what=' + w, { method: 'POST', headers: JSONH })));
    toast(res.every((r) => r.status === 202) ? 'Refreshing from Slack in the background' : 'Refresh was requested recently; try again in a minute');
    pollStatus();
  });

  let lastSig = '';
  async function pollStatus() {
    try {
      const st = await (await fetch('/api/status')).json();
      S.status = st;
      const sig = [st.emoji.updatedAt, st.channels.updatedAt, st.users.count, st.users.complete].join('|');
      if (sig !== lastSig) { if (lastSig) forgetMisses(); lastSig = sig; }
      renderStatus();
      setTimeout(pollStatus, [st.emoji, st.channels, st.users].some((r) => r.state === 'loading') ? 3000 : 30000);
    } catch (e) { setTimeout(pollStatus, 10000); }
  }

  /* ----------------------------------------------------------------- boot */
  async function boot() {
    let init = {};
    try { init = await (await fetch('/api/init')).json(); } catch (e) { showBanner('Cannot reach the server.', 'err'); }
    S.me = { name: init.name || '' }; S.team = init.team || ''; S.anniv = init.anniversary; S.status = init.status;
    if (init.limits) S.limits = init.limits;
    S.teamUrl = (init.status && init.status.teamUrl) || '';
    const who = S.me.name || 'You';
    $('#msgName').textContent = who; $('#msgAvatar').textContent = who.trim()[0].toUpperCase();
    $('#msgTime').textContent = new Date().toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' });
    renderAnniv(); setInterval(renderAnniv, 30000); renderStatus();
    let d = { text: '', rev: 0 };
    // which draft: ?d=<id> in the address, else the server picks the most recently edited one
    const want = new URLSearchParams(location.search).get('d');
    try {
      const r = await fetch('/api/draft' + (want ? '?d=' + encodeURIComponent(want) : ''));
      if (!r.ok) throw new Error('HTTP ' + r.status);
      d = await r.json();
    } catch (e) { showBanner('Could not load your draft from the server.', 'err'); }
    S.id = d.id || want || '';
    if (S.id && want !== S.id) history.replaceState(null, '', '/?d=' + encodeURIComponent(S.id));
    loadDraft(d);
    // crash / closed-tab recovery: a local copy made on top of the same server revision but never saved
    try {
      const b = JSON.parse(localStorage.getItem(backupKey()) || 'null');
      if (b && b.baseRev === S.rev && b.text !== d.text && b.at > S.lastSaved) {
        loadDraft({ ...d, text: b.text, refs: b.refs, mode: b.mode, rev: S.rev });
        S.dirty = true; S.editSeq++; setSave('dirty'); toast('Recovered edits that hadn\'t reached the server', 5000); save();
      }
    } catch (e) { /* ignore */ }
    pollStatus();
    document.body.dataset.ready = '1';
  }
  boot();
})();
