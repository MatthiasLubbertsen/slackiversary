/* Slack mrkdwn: parser, preview renderer, clipboard serializers.
 * Plain ES2019, no dependencies; runs in the browser (window.Mrkdwn) and in
 * Node (module.exports) so the test-suite can exercise it directly.
 *
 * Pipeline:  text --parse--> AST (blocks + inline nodes with source offsets)
 *            AST --render--> preview HTML | clipboard HTML | mrkdwn text
 * Resolution (emoji URLs, channel/user lookups) is injected via `ctx`, so the
 * parser itself never needs the network.
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) module.exports = factory();
  else root.Mrkdwn = factory();
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  const isAlnum = (c) => !!c && /[\p{L}\p{N}]/u.test(c);
  const isSpace = (c) => !c || /\s/.test(c);
  // characters that may precede a mention / channel / emphasis marker
  const opensAfter = (c) => !c || /[\s(\[{"'>\-—–:;,!?\/|]/.test(c);

  const BROADCAST = { channel: 1, here: 1, everyone: 1 };

  /* ------------------------------------------------------------------ */
  /* inline parser                                                       */
  /* ------------------------------------------------------------------ */

  function newRefs() {
    return { emoji: new Set(), channels: new Set(), userIds: new Set(), userNames: new Set(), usedPins: new Set() };
  }

  // pins: array of [lowercaseNameWithoutAt, userId], longest first
  function parseAngle(inner) {
    let m;
    if ((m = /^@([UW][A-Z0-9]+)(?:\|(.*))?$/.exec(inner))) return { t: 'user', id: m[1], label: m[2] || '' };
    if ((m = /^#([CG][A-Z0-9]+)(?:\|(.*))?$/.exec(inner))) return { t: 'chanid', id: m[1], label: m[2] || '' };
    if ((m = /^!(here|channel|everyone)(?:\|.*)?$/.exec(inner))) return { t: 'special', kind: m[1] };
    if ((m = /^!subteam\^([A-Z0-9]+)(?:\|(.*))?$/.exec(inner))) return { t: 'group', id: m[1], label: m[2] || '@group' };
    if ((m = /^!date\^(\d+)\^([^|^]*)(?:\^([^|]*))?(?:\|(.*))?$/.exec(inner)))
      return { t: 'date', ts: +m[1], fmt: m[2], fallback: m[4] || '' };
    if ((m = /^((?:https?|mailto|tel):[^|\s]+)(?:\|(.*))?$/.exec(inner)))
      return { t: 'link', href: m[1], c: [{ t: 'text', v: m[2] || m[1].replace(/^mailto:/, '') }] };
    return null;
  }

  function findClose(s, i, ch) {
    for (let j = i + 1; j < s.length; j++) {
      const c = s[j];
      if (c === '`') { const k = s.indexOf('`', j + 1); if (k > 0) { j = k; continue; } }
      if (c === '<') { const k = s.indexOf('>', j + 1); if (k > 0) { j = k; continue; } }
      if (c === ch && j > i + 1 && !isSpace(s[j - 1]) && !isAlnum(s[j + 1]) && s[j + 1] !== ch) return j;
    }
    return -1;
  }

  const RE_EMOJI = /:([a-z0-9_+'\-]{1,100}):/y;
  const RE_URL = /https?:\/\/[^\s<>]+/y;
  const RE_MDLINK = /\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/y;
  const RE_AT = /@([\p{L}\p{N}][\p{L}\p{N}._\-]*)/uy;
  const RE_CHAN = /#([\p{L}\p{N}_\-]+)/uy;

  function parseInline(s, base, refs, pins) {
    const nodes = [];
    let buf = '', bufStart = 0, i = 0;
    const n = s.length;
    const flush = (end) => { if (buf) { nodes.push({ t: 'text', v: buf, s: base + bufStart, e: base + end }); buf = ''; } };
    const push = (node, from, to) => { flush(from); node.s = base + from; node.e = base + to; nodes.push(node); i = to; bufStart = i; };

    while (i < n) {
      const ch = s[i], prev = i > 0 ? s[i - 1] : '';
      let handled = false;

      if (ch === '`') {
        const j = s.indexOf('`', i + 1);
        if (j > i + 1) { push({ t: 'code', v: s.slice(i + 1, j) }, i, j + 1); handled = true; }
      } else if (ch === '<') {
        const j = s.indexOf('>', i + 1);
        if (j > 0) {
          const tok = parseAngle(s.slice(i + 1, j));
          if (tok) {
            if (tok.t === 'user') refs.userIds.add(tok.id);
            push(tok, i, j + 1); handled = true;
          }
        }
      } else if (ch === ':') {
        RE_EMOJI.lastIndex = i;
        const m = RE_EMOJI.exec(s);
        if (m) { refs.emoji.add(m[1].toLowerCase()); push({ t: 'emoji', name: m[1].toLowerCase(), raw: m[0] }, i, i + m[0].length); handled = true; }
      } else if (ch === '@' && opensAfter(prev)) {
        // 1) names pinned by autocomplete (may contain spaces)
        const rest = s.slice(i + 1).toLowerCase();
        for (const [name, id] of pins) {
          if (rest.startsWith(name) && !isAlnum(s[i + 1 + name.length]) && s[i + 1 + name.length] !== '_') {
            push({ t: 'at', name, pinned: id, raw: s.slice(i, i + 1 + name.length) }, i, i + 1 + name.length);
            refs.userIds.add(id); refs.usedPins.add('@' + name); handled = true; break;
          }
        }
        // 2) @channel / @here / @everyone and plain @handles
        if (!handled) {
          RE_AT.lastIndex = i;
          const m = RE_AT.exec(s);
          if (m) {
            let name = m[1].replace(/[._\-]+$/, '');
            if (name) {
              const low = name.toLowerCase();
              if (BROADCAST[low]) push({ t: 'special', kind: low, typed: true }, i, i + 1 + name.length);
              else { refs.userNames.add(low); push({ t: 'at', name: low, raw: '@' + name }, i, i + 1 + name.length); }
              handled = true;
            }
          }
        }
      } else if (ch === '#' && opensAfter(prev)) {
        RE_CHAN.lastIndex = i;
        const m = RE_CHAN.exec(s);
        if (m) {
          const name = m[1].replace(/[_\-]+$/, '');
          if (name) { refs.channels.add(name.toLowerCase()); push({ t: 'chan', name: name.toLowerCase(), raw: '#' + name }, i, i + 1 + name.length); handled = true; }
        }
      } else if (ch === 'h' && !isAlnum(prev)) {
        RE_URL.lastIndex = i;
        const m = RE_URL.exec(s);
        if (m) {
          let u = m[0];
          for (;;) { // trim trailing sentence punctuation / unbalanced closers
            const last = u[u.length - 1];
            if (/[.,;:!?'"*_~]/.test(last) || (last === ')' && (u.match(/\(/g) || []).length < (u.match(/\)/g) || []).length)) u = u.slice(0, -1);
            else break;
          }
          push({ t: 'link', href: u, bare: true, c: [{ t: 'text', v: u }] }, i, i + u.length); handled = true;
        }
      } else if (ch === '[') {
        RE_MDLINK.lastIndex = i;
        const m = RE_MDLINK.exec(s);
        if (m) { push({ t: 'link', href: m[2], c: parseInline(m[1], base + i + 1, refs, pins) }, i, i + m[0].length); handled = true; }
      } else if ((ch === '*' || ch === '_' || ch === '~') && !isAlnum(prev) && prev !== ch && !isSpace(s[i + 1]) && s[i + 1] !== ch) {
        const j = findClose(s, i, ch);
        if (j > 0) {
          const t = ch === '*' ? 'b' : ch === '_' ? 'i' : 's';
          push({ t, c: parseInline(s.slice(i + 1, j), base + i + 1, refs, pins) }, i, j + 1); handled = true;
        }
      }

      if (!handled) { if (!buf) bufStart = i; buf += ch; i++; }
    }
    flush(n);
    return mergeTones(nodes);
  }

  // ":wave::skin-tone-3:" => one emoji node carrying tone 3
  function mergeTones(nodes) {
    const out = [];
    for (const nd of nodes) {
      const p = out[out.length - 1];
      if (nd.t === 'emoji' && /^skin-tone-[2-6]$/.test(nd.name) && p && p.t === 'emoji' && !/^skin-tone/.test(p.name) && p.e === nd.s && !p.tone) {
        p.tone = +nd.name.slice(-1); p.e = nd.e; p.raw += nd.raw; continue;
      }
      out.push(nd);
    }
    return out;
  }

  /* ------------------------------------------------------------------ */
  /* block parser                                                        */
  /* ------------------------------------------------------------------ */

  const RE_LIST = /^([ \t]*)([-*•◦▪]|\d{1,3}[.)])[ \t]+(.*)$/;

  function pinList(pins) {
    return Object.entries(pins || {}).map(([k, v]) => [k.replace(/^@/, '').toLowerCase(), v]).sort((a, b) => b[0].length - a[0].length);
  }

  function parse(text, pinsObj) {
    const pins = pinList(pinsObj);
    const refs = newRefs();
    const lines = text.split('\n');
    const starts = [];
    for (let i = 0, o = 0; i < lines.length; i++) { starts.push(o); o += lines[i].length + 1; }
    const blocks = [];
    let i = 0;
    const inl = (s, base) => parseInline(s, base, refs, pins);

    while (i < lines.length) {
      const line = lines[i];
      const trimmed = line.trimStart();

      // fenced code ```
      if (trimmed.startsWith('```')) {
        const lead = line.length - trimmed.length;
        const first = trimmed.slice(3);
        const same = first.indexOf('```');
        if (same >= 0) {
          blocks.push({ t: 'pre', text: first.slice(0, same), l0: i, l1: i, s: starts[i], e: starts[i] + line.length, cs: starts[i] + lead + 3, ce: starts[i] + lead + 3 + same });
          i++; continue;
        }
        let j = i + 1;
        while (j < lines.length && !lines[j].includes('```')) j++;
        if (j < lines.length) {
          const body = [first, ...lines.slice(i + 1, j), lines[j].slice(0, lines[j].indexOf('```'))];
          blocks.push({ t: 'pre', text: body.join('\n').replace(/^\n/, '').replace(/\n$/, ''), l0: i, l1: j, s: starts[i], e: starts[j] + lines[j].length, cs: starts[i] + lead + 3, ce: starts[j] + lines[j].indexOf('```') });
          i = j + 1; continue;
        }
        // unterminated: fall through and treat as ordinary text
      }

      // block quote: ">>>" quotes the rest of the message, ">" quotes a line
      if (/^>>>/.test(trimmed)) {
        const qs = [];
        const lead = line.length - trimmed.length;
        qs.push({ text: trimmed.slice(3).replace(/^ /, ''), off: starts[i] + lead + (trimmed.slice(3).startsWith(' ') ? 4 : 3) });
        for (let j = i + 1; j < lines.length; j++) qs.push({ text: lines[j], off: starts[j] });
        blocks.push({ t: 'quote', lines: qs.map((q) => inl(q.text, q.off)), l0: i, l1: lines.length - 1 });
        i = lines.length; continue;
      }
      if (/^>/.test(trimmed)) {
        const qs = []; let j = i;
        for (; j < lines.length; j++) {
          const lt = lines[j].trimStart();
          if (!/^>(?!>>)/.test(lt)) break;
          const lead = lines[j].length - lt.length;
          const body = lt.slice(1);
          qs.push(inl(body.replace(/^ /, ''), starts[j] + lead + (body.startsWith(' ') ? 2 : 1)));
        }
        blocks.push({ t: 'quote', lines: qs, l0: i, l1: j - 1 });
        i = j; continue;
      }

      // lists
      let m = RE_LIST.exec(line);
      if (m) {
        const items = []; let j = i;
        for (; j < lines.length; j++) {
          const mm = RE_LIST.exec(lines[j]);
          if (!mm) break;
          const indent = mm[1].replace(/\t/g, '    ').length;
          const mark = mm[2];
          const off = starts[j] + lines[j].length - mm[3].length;
          items.push({ depth: Math.min(3, Math.floor(indent / 2)), ordered: /\d/.test(mark), mark, nodes: inl(mm[3], off) });
        }
        blocks.push({ t: 'list', items, l0: i, l1: j - 1 });
        i = j; continue;
      }

      if (line.trim() === '') { blocks.push({ t: 'blank', l0: i, l1: i }); i++; continue; }

      // paragraph: consecutive plain lines
      // (the first line is always consumed: an unterminated ``` fence lands here and must not stall)
      const pl = [inl(line, starts[i])]; let j = i + 1;
      for (; j < lines.length; j++) {
        const l = lines[j], lt = l.trimStart();
        if (l.trim() === '' || lt.startsWith('```') || /^>/.test(lt) || RE_LIST.test(l)) break;
        pl.push(inl(l, starts[j]));
      }
      blocks.push({ t: 'p', lines: pl, l0: i, l1: j - 1 });
      i = j;
    }
    return { blocks, refs, lines: lines.length };
  }

  /* ------------------------------------------------------------------ */
  /* resolution helpers (ctx)                                            */
  /* ------------------------------------------------------------------ */
  // ctx = { emoji:{name:{c,u,s}}, channels:{name:{id,name}}, usersById:{id:{id,name,...}},
  //         usersByName:{lower:[user...]}, teamUrl, tone }

  function emojiFor(nd, ctx) {
    const r = ctx.emoji && ctx.emoji[nd.name];
    if (!r) return null;
    if (r.u) return { url: r.u };
    if (r.c) {
      if (nd.tone && r.s && r.s.length === 5) return { char: r.s[nd.tone - 2] };
      return { char: r.c };
    }
    return null;
  }

  function userFor(nd, ctx) {
    if (nd.t === 'user') return { user: (ctx.usersById || {})[nd.id], id: nd.id };
    if (nd.pinned) return { user: (ctx.usersById || {})[nd.pinned], id: nd.pinned };
    const l = (ctx.usersByName || {})[nd.name];
    if (!l || !l.length) return { user: null };
    if (l.length === 1) return { user: l[0], id: l[0].id };
    return { user: l[0], id: l[0].id, ambiguous: l };
  }

  /* ------------------------------------------------------------------ */
  /* preview renderer                                                    */
  /* ------------------------------------------------------------------ */

  function safeHref(h) { return /^(https?:|mailto:|tel:)/i.test(h) ? h : '#'; }

  function dateText(nd) {
    // Render the fallback text; real Slack localises, we can't know the reader's tz.
    return nd.fallback || new Date(nd.ts * 1000).toLocaleString();
  }

  function inlineHTML(nodes, ctx) {
    let out = '';
    for (const nd of nodes) {
      switch (nd.t) {
        case 'text': out += esc(nd.v); break;
        case 'b': out += '<b>' + inlineHTML(nd.c, ctx) + '</b>'; break;
        case 'i': out += '<i>' + inlineHTML(nd.c, ctx) + '</i>'; break;
        case 's': out += '<s>' + inlineHTML(nd.c, ctx) + '</s>'; break;
        case 'code': out += '<code>' + esc(nd.v) + '</code>'; break;
        case 'link': out += '<a href="' + esc(safeHref(nd.href)) + '" target="_blank" rel="noopener noreferrer">' + inlineHTML(nd.c, ctx) + '</a>'; break;
        case 'emoji': {
          const e = emojiFor(nd, ctx);
          if (!e) { out += esc(nd.raw); break; }
          if (e.url) out += '<img class="emoji" src="' + esc(e.url) + '" alt=":' + esc(nd.name) + ':" title=":' + esc(nd.name) + ':" draggable="false">';
          else out += '<span class="emoji-char" title=":' + esc(nd.name) + ':">' + esc(e.char) + '</span>';
          break;
        }
        case 'special': out += '<span class="mention broadcast">@' + nd.kind + '</span>'; break;
        case 'group': out += '<span class="mention">' + esc(nd.label) + '</span>'; break;
        case 'date': out += '<span class="date">' + esc(dateText(nd)) + '</span>'; break;
        case 'chanid': {
          out += '<span class="mention chan">#' + esc(nd.label || nd.id) + '</span>'; break;
        }
        case 'chan': {
          const c = (ctx.channels || {})[nd.name];
          if (!c) { out += esc(nd.raw); break; }
          const href = ctx.teamUrl ? ctx.teamUrl.replace(/\/$/, '') + '/archives/' + c.id : '#';
          out += '<a class="mention chan" href="' + esc(href) + '" target="_blank" rel="noopener noreferrer" title="' + esc(c.topic || '') + '">#' + esc(c.name) + '</a>';
          break;
        }
        case 'user':
        case 'at': {
          const r = userFor(nd, ctx);
          if (!r.user) {
            if (nd.t === 'user') out += '<span class="mention unknown" title="' + esc(nd.id) + '">@' + esc(nd.label || nd.id) + '</span>';
            else out += esc(nd.raw); // plain "@" text that isn't a known user stays plain, like Slack
            break;
          }
          const warn = r.ambiguous ? ' ambiguous" title="' + esc(r.ambiguous.length + ' people are called @' + nd.name + ' — pick one from the @ menu to pin it') : '';
          out += '<span class="mention' + warn + '">@' + esc(r.user.name) + '</span>';
          break;
        }
        default: out += esc(nd.v || '');
      }
    }
    return out;
  }

  function renderHTML(doc, ctx) {
    let out = '';
    for (const b of doc.blocks) {
      const dl = ' data-l="' + b.l0 + '-' + b.l1 + '"';
      switch (b.t) {
        case 'blank': out += '<div class="blk blank"' + dl + '></div>'; break;
        case 'p': out += '<div class="blk p"' + dl + '>' + b.lines.map((l) => inlineHTML(l, ctx)).join('<br>') + '</div>'; break;
        case 'quote': out += '<div class="blk quote"' + dl + '>' + b.lines.map((l) => inlineHTML(l, ctx)).join('<br>') + '</div>'; break;
        case 'pre': out += '<pre class="blk"' + dl + '>' + esc(b.text) + '</pre>'; break;
        case 'list': {
          out += '<div class="blk list"' + dl + '>';
          for (const it of b.items) {
            // typed numbers are kept as typed: blocks render one at a time while editing
            const bullet = it.ordered ? it.mark.replace(')', '.') : ['•', '◦', '▪', '▪'][it.depth];
            out += '<div class="li d' + it.depth + '"><span class="bul">' + bullet + '</span><span class="lic">' + inlineHTML(it.nodes, ctx) + '</span></div>';
          }
          out += '</div>';
          break;
        }
      }
    }
    return out;
  }

  /* ------------------------------------------------------------------ */
  /* clipboard HTML (rich paste)                                         */
  /* ------------------------------------------------------------------ */

  function inlineClip(nodes, ctx) {
    let out = '';
    for (const nd of nodes) {
      switch (nd.t) {
        case 'b': out += '<b>' + inlineClip(nd.c, ctx) + '</b>'; break;
        case 'i': out += '<i>' + inlineClip(nd.c, ctx) + '</i>'; break;
        case 's': out += '<s>' + inlineClip(nd.c, ctx) + '</s>'; break;
        case 'code': out += '<code>' + esc(nd.v) + '</code>'; break;
        case 'link': out += '<a href="' + esc(safeHref(nd.href)) + '">' + inlineClip(nd.c, ctx) + '</a>'; break;
        case 'emoji': {
          const e = emojiFor(nd, ctx);
          if (e && e.char) out += esc(e.char); // unicode survives any paste target
          else out += esc(nd.raw);               // custom emoji stay :shortcodes:, Slack renders those on send
          break;
        }
        case 'special': out += '@' + nd.kind; break;
        case 'group': out += esc(nd.label); break;
        case 'date': out += esc(dateText(nd)); break;
        case 'chanid': out += '#' + esc(nd.label || nd.id); break;
        case 'user': case 'at': {
          const r = userFor(nd, ctx);
          out += r.user ? '@' + esc(r.user.name) : esc(nd.raw || ('@' + (nd.label || nd.id)));
          break;
        }
        case 'chan': { const c = (ctx.channels || {})[nd.name]; out += c ? '#' + esc(c.name) : esc(nd.raw); break; }
        default: out += esc(nd.v || '');
      }
    }
    return out;
  }

  function renderClipHTML(doc, ctx) {
    let out = '', needBr = false;
    for (const b of doc.blocks) {
      switch (b.t) {
        case 'blank': out += '<br>'; needBr = true; break;
        case 'p': for (const l of b.lines) { out += (needBr ? '<br>' : '') + inlineClip(l, ctx); needBr = true; } break;
        case 'quote': out += '<blockquote>' + b.lines.map((l) => inlineClip(l, ctx)).join('<br>') + '</blockquote>'; needBr = false; break;
        case 'pre': out += '<pre>' + esc(b.text) + '</pre>'; needBr = false; break;
        case 'list': {
          // nested lists collapse to depth via nested <ul>/<ol>
          let html = '', stack = [];
          const close = (to) => { while (stack.length > to) html += '</li></' + stack.pop() + '>'; };
          let lastDepth = -1;
          for (const it of b.items) {
            const tag = it.ordered ? 'ol' : 'ul';
            if (it.depth > lastDepth) { for (let d = lastDepth + 1; d <= it.depth; d++) { html += '<' + tag + '><li>'; stack.push(tag); } }
            else { close(it.depth + 1); html += '</li><li>'; }
            html += inlineClip(it.nodes, ctx);
            lastDepth = it.depth;
          }
          close(0);
          out += html; needBr = false;
          break;
        }
      }
    }
    return out;
  }

  /* ------------------------------------------------------------------ */
  /* mrkdwn text serializers                                             */
  /* ------------------------------------------------------------------ */

  const escSlack = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

  function* walk(nodes) {
    for (const nd of nodes) { yield nd; if (nd.c) yield* walk(nd.c); }
  }

  function blockInlines(b) {
    if (b.t === 'p' || b.t === 'quote') return b.lines.flat();
    if (b.t === 'list') return b.items.flatMap((i) => i.nodes);
    return [];
  }

  /**
   * opts.ids === true  -> API-ready mrkdwn: <@U..>, <#C..>, <!channel>, & < > escaped.
   * opts.ids === false -> readable mrkdwn for pasting into the composer:
   *                       @name, #channel, links as-is; nothing escaped.
   */
  function toMrkdwn(text, ctx, opts) {
    const ids = !!(opts && opts.ids);
    const doc = parse(text, ctx.pins);
    const reps = [];
    for (const b of doc.blocks) {
      if (b.t === 'pre') {
        if (ids) reps.push({ s: b.cs, e: b.ce, r: escSlack(text.slice(b.cs, b.ce)) });
        continue;
      }
      for (const nd of walk(blockInlines(b))) {
        switch (nd.t) {
          case 'text': if (ids) { const r = escSlack(nd.v); if (r !== nd.v) reps.push({ s: nd.s, e: nd.e, r }); } break;
          case 'code': if (ids) { const r = '`' + escSlack(nd.v) + '`'; reps.push({ s: nd.s, e: nd.e, r }); } break;
          case 'special': reps.push({ s: nd.s, e: nd.e, r: ids ? '<!' + nd.kind + '>' : '@' + nd.kind }); break;
          case 'user': { const u = (ctx.usersById || {})[nd.id]; if (!ids) reps.push({ s: nd.s, e: nd.e, r: '@' + (u ? u.name : nd.label || nd.id) }); break; }
          case 'chanid': if (!ids) reps.push({ s: nd.s, e: nd.e, r: '#' + (nd.label || nd.id) }); break;
          case 'at': {
            const r = userFor(nd, ctx);
            if (r.user && ids) reps.push({ s: nd.s, e: nd.e, r: '<@' + r.id + '>' });
            else if (r.user) reps.push({ s: nd.s, e: nd.e, r: '@' + r.user.name });
            break;
          }
          case 'chan': { const c = (ctx.channels || {})[nd.name]; if (c && ids) reps.push({ s: nd.s, e: nd.e, r: '<#' + c.id + '|' + c.name + '>' }); break; }
          case 'link': if (!ids && !nd.bare && nd.c && nd.c[0] && nd.href && nd.c[0].v !== nd.href && /^<|^\[/.test(text.slice(nd.s, nd.s + 1))) {
            reps.push({ s: nd.s, e: nd.e, r: nd.c.map((x) => x.v || '').join('') + ' (' + nd.href + ')' });
          } break;
        }
      }
    }
    reps.sort((a, b) => b.s - a.s);
    let out = text;
    let lastS = Infinity;
    for (const r of reps) { if (r.e > lastS) continue; out = out.slice(0, r.s) + r.r + out.slice(r.e); lastS = r.s; }
    return out;
  }

  /* ------------------------------------------------------------------ */
  /* document utilities used by the editor                               */
  /* ------------------------------------------------------------------ */

  // Split into paragraph blocks (blank-line separated); ``` fences stay in one block.
  function splitParagraphs(text) {
    const lines = text.split('\n');
    const out = [];
    let cur = [], fence = false, sawBlank = false;
    for (const l of lines) {
      const ticks = (l.match(/```/g) || []).length;
      if (!fence && l.trim() === '') {
        if (cur.length) { out.push(cur.join('\n')); cur = []; }
        sawBlank = true;
        continue;
      }
      if (sawBlank && out.length === 0 && cur.length === 0) { /* leading blanks dropped */ }
      cur.push(l);
      sawBlank = false;
      if (ticks % 2 === 1) fence = !fence;
    }
    if (cur.length) out.push(cur.join('\n'));
    if (/\n[ \t]*\n[ \t]*$/.test(text) && out.length) out.push(''); // trailing blank line => new empty block
    return out.length ? out : [''];
  }
  const joinParagraphs = (blocks) => blocks.filter((b) => b.trim() !== '').join('\n\n');
  // One block per line, except a ``` fenced region which stays together.
  function splitLines(text) {
    if (text === '') return [''];
    const out = [];
    let fence = null;
    for (const l of text.split('\n')) {
      if (fence !== null) {
        fence.push(l);
        if (l.includes('```')) { out.push(fence.join('\n')); fence = null; }
        continue;
      }
      if ((l.match(/```/g) || []).length % 2 === 1) { fence = [l]; continue; }
      out.push(l);
    }
    if (fence !== null) out.push(...fence); // unterminated: plain lines
    return out;
  }
  const joinLines = (blocks) => blocks.join('\n');

  function countStats(text) {
    const chars = [...text].length;
    const words = (text.match(/\S+/g) || []).length;
    return { chars, words, minutes: Math.max(1, Math.round(words / 230)) };
  }

  return { parse, renderHTML, renderClipHTML, toMrkdwn, splitParagraphs, joinParagraphs, splitLines, joinLines, countStats, esc, newRefs };
});
