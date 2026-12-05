// End-to-end proof run: drives the real UI in Chromium against a running app,
// asserts behaviour, writes screenshots + a video.
//   BASE=http://localhost:8081 MOCK=http://localhost:9100 OUT=docs node e2e/e2e.js
const { chromium } = require('playwright');
const assert = require('assert');
const fs = require('fs');
const BASE = process.env.BASE || 'http://localhost:8081';
const MOCK = process.env.MOCK || 'http://localhost:9100';
const OUT = process.env.OUT || 'docs';
const user = 'demo-' + Date.now().toString(36);
const hdr = { 'Remote-User': user, 'Remote-Name': 'Matthias' };
const log = (...a) => console.log('•', ...a);
const shot = (p, n, o = {}) => p.screenshot({ path: `${OUT}/${n}.png`, ...o });

(async () => {
  fs.mkdirSync(OUT + '/video-tmp', { recursive: true });
  const browser = await chromium.launch();
  const ctx = await browser.newContext({
    viewport: { width: 1280, height: 860 }, deviceScaleFactor: 2, extraHTTPHeaders: hdr,
    recordVideo: { dir: OUT + '/video-tmp', size: { width: 1280, height: 860 } }, permissions: ['clipboard-read', 'clipboard-write'],
  });
  const p = await ctx.newPage();
  const errors = [];
  p.on('pageerror', (e) => errors.push(e.message));
  p.on('console', (m) => m.type() === 'error' && !/status of 409/.test(m.text()) && errors.push(m.text()));
  const type = (t, d = 26) => p.keyboard.type(t, { delay: d });
  const popup = async (re) => { await p.waitForSelector('#popup:not([hidden]) .it'); await p.waitForTimeout(450); if (re) assert.match(await p.locator('#popup').innerText(), re); };
  const enter = () => p.keyboard.press('Enter');
  const serverLines = async () => (await (await fetch(BASE + '/api/draft', { headers: hdr })).json()).text.split('\n');

  await p.goto(BASE + '/');
  await p.waitForSelector('body[data-ready]');
  const st = await (await fetch(BASE + '/api/status')).json();
  assert.ok(st.directory, 'running in remote-directory mode');
  assert.equal(st.channels.count, 0, 'no channels mirrored locally');
  assert.equal(st.users.count, 0, 'no people mirrored locally');
  log('status: channels & people are looked up live via', st.directory.host, '- local channels:', st.channels.count, 'people:', st.users.count);
  await p.waitForFunction(async () => (await (await fetch('/api/status')).json()).emoji.complete);
  await shot(p, '01-empty');

  /* ---------- write a post, using autocomplete ---------- */
  await type('happy slackiversary to me ');
  await type(':tad'); await popup(/:tada:/); await shot(p, '02-autocomplete-emoji'); await enter();
  await type(' :par'); await popup(/:parrot:/); await enter();
  await enter(); await enter();
  assert.ok(await p.locator('#blocks .sb').count() >= 3, 'Enter starts a new line block');
  await type('thank you @mir'); await popup(/mira/); await enter();
  await type('for answering my first question in #co'); await popup(/code/); await enter();
  await enter();
  await type('thank you @euan'); await popup(/euan/); await enter();
  await type('@pixels'); await popup(/pixelsmith/); await enter();
  await type('for the jokes'); await enter();
  await type('thank you @jolly j'); await popup(/jolly junya/); await shot(p, '03-autocomplete-name-with-space'); await enter();
  await type('for the opportunity'); await enter();
  await type('thank you @Pat (S'); await popup(/Pat \(Skydust\)/); await enter();
  await type('for staying amazing'); await enter();
  await type('thank you @Kate'); await popup(/Kate \(凯特\)/); await enter();
  await type('and @alex'); await popup(/Alex Rivera[\s\S]*Alex Nakamura/); await shot(p, '04-autocomplete-two-alexes');
  await p.keyboard.press('ArrowDown'); await enter();
  await type(':wave::skin-tone-3:'); await enter(); await enter();
  await type('> "build something slightly too hard"'); await enter();
  await type('> someone in #lounge'); await enter(); await enter();
  await type('see you in #hack-n'); await popup(/hack-night/); await shot(p, '05-autocomplete-channel-of-100k'); await enter();
  await type('! cc @he'); await popup(/@here/); await enter();
  await type(':ultrafast'); await popup(/ultrafastparrot/); await enter();
  await p.keyboard.press('Escape');
  await p.waitForTimeout(900);

  const body = p.locator('#blocks');
  for (const [sel, txt, what] of [['.mention', '@mira', 'mira pill'], ['.mention', '@euan', 'euan pill'], ['.mention', '@jolly junya', 'name with a space'], ['.mention', '@Pat (Skydust)', 'name with brackets'], ['.mention', '@Kate (凯特)', 'unicode name'], ['a.mention.chan', '#hack-night', 'channel link'], ['a.mention.chan', '#code', 'channel link'], ['.mention.broadcast', '@here', '@here pill'], ['b, i, .quote', '', 'quote']]) {
    if (!txt) { assert.ok(await body.locator('.quote').count(), what); continue; }
    assert.ok(await body.locator(sel, { hasText: txt }).count(), what + ' (' + txt + ')');
  }
  assert.ok(await body.locator('img.emoji').count() >= 2, 'custom emoji render as images');
  assert.equal(await body.locator('.mention.ambiguous').count(), 0, 'second @alex was pinned, so it is not ambiguous');
  assert.equal(await p.locator('textarea').count(), 0, 'nothing is in edit mode: the whole post is just the rendered Slack message');
  log('the editor IS the preview: pills, custom emoji images, channel links, quote, all rendered in place');
  await shot(p, '06-the-post');

  /* ---------- click a line to edit it in place ---------- */
  await body.locator('.view', { hasText: 'for staying amazing' }).click();
  await p.waitForSelector('#blocks textarea');
  assert.match(await p.locator('#blocks textarea').inputValue(), /^thank you @Pat \(Skydust\) for staying amazing$/);
  await shot(p, '07-editing-one-line-in-place');
  await p.keyboard.press('End'); await type(' :)'); await p.keyboard.press('Escape'); await p.waitForTimeout(300);

  /* ---------- drag a line ---------- */
  await p.waitForFunction(() => document.querySelector('#saveState').classList.contains('ok'));
  const before = await serverLines();
  const idx = (re) => before.findIndex((l) => re.test(l));
  const iFrom = idx(/staying amazing/), iTo = idx(/thank you @mira/);
  log('lines before:', JSON.stringify(before.map((l) => l.slice(0, 26))));
  const rows = p.locator('#blocks .sb');
  await rows.nth(iFrom).hover();
  const g = await rows.nth(iFrom).locator('.grip').boundingBox();
  const target = await rows.nth(iTo).boundingBox();
  await p.mouse.move(g.x + g.width / 2, g.y + g.height / 2);
  await p.mouse.down();
  await p.mouse.move(g.x + 30, g.y - 40, { steps: 8 });
  await p.mouse.move(g.x + 30, target.y + 3, { steps: 14 });
  await p.waitForTimeout(500);
  assert.ok(await p.locator('.drop-line').count(), 'drop indicator is visible');
  await shot(p, '08-dragging-a-line');
  await p.mouse.up();
  await p.waitForFunction(() => document.querySelector('#saveState').classList.contains('ok'));
  const after = await serverLines();
  log('lines after: ', JSON.stringify(after.map((l) => l.slice(0, 26))));
  assert.match(after[iTo], /staying amazing/, 'dragged line landed where dropped');
  assert.deepEqual([...after].sort(), [...before].sort(), 'no line lost or changed');
  await rows.nth(iTo).locator('.view').click();
  await p.keyboard.press('Alt+ArrowDown');
  await p.keyboard.press('Escape');
  await p.waitForFunction(() => document.querySelector('#saveState').classList.contains('ok'));
  assert.match((await serverLines())[iTo + 1], /staying amazing/, 'Alt+Down moves a line');
  await rows.nth(iTo + 1).locator('.view').click(); await p.keyboard.press('Alt+ArrowUp'); await p.keyboard.press('Escape');

  /* ---------- autosave + reload ---------- */
  await p.waitForFunction(() => document.querySelector('#saveState').classList.contains('ok'));
  const saved = await (await fetch(BASE + '/api/draft', { headers: hdr })).json();
  for (const k of ['@mira', '@euan', '@pixelsmith', '@jolly junya', '@pat (skydust)', '@kate (凯特)', '@alex']) assert.ok(saved.refs[k], 'pinned ' + k);
  assert.equal(saved.refs['@alex'], 'U0ALEX002');
  log('server draft rev', saved.rev, '| chars', saved.text.length, '| pinned people', Object.keys(saved.refs).length);
  await p.reload(); await p.waitForSelector('body[data-ready]'); await p.waitForTimeout(900);
  assert.ok(await p.locator('#blocks .mention', { hasText: '@Kate (凯特)' }).count(), 'restored and re-resolved after reload');
  assert.equal((await serverLines()).length, saved.text.split('\n').length);
  log('closed/reloaded the tab: draft restored from the server, mentions re-resolved');

  /* ---------- two tabs: conflict detection ---------- */
  const ctx2 = await browser.newContext({ extraHTTPHeaders: hdr });
  const p2 = await ctx2.newPage();
  await p2.goto(BASE + '/'); await p2.waitForSelector('body[data-ready]');
  await p2.locator('#blocks .view').first().click(); await p2.keyboard.press('End'); await p2.keyboard.type(' (other tab)');
  await p2.waitForFunction(() => document.querySelector('#saveState').classList.contains('ok'));
  await p.locator('#blocks .view').first().click(); await p.keyboard.press('End'); await p.keyboard.type(' [stale]');
  await p.waitForSelector('#banner:not([hidden]) #cfTheirs');
  await shot(p, '09-conflict-detected');
  log('edit from a second tab detected; the stale tab refused to overwrite');
  await p.click('#cfTheirs'); await p.waitForTimeout(500);
  const l0 = (await serverLines())[0];
  assert.match(l0, /\(other tab\)/); assert.doesNotMatch(l0, /stale/);
  await ctx2.close();

  /* ---------- copy: read the real clipboard back ---------- */
  const readClip = () => p.evaluate(async () => { const o = {}; for (const it of await navigator.clipboard.read()) for (const t of it.types) o[t] = await (await it.getType(t)).text(); return o; });
  await p.click('#btnCopy');
  await p.waitForFunction(() => /Copied \d+ characters as rich/.test(document.querySelector('#toast').textContent));
  const c1 = await readClip();
  log('--- clipboard: "For the Slack composer"  text/plain ---\n' + c1['text/plain']);
  log('--- clipboard: "For the Slack composer"  text/html ---\n' + c1['text/html']);
  assert.ok(c1['text/html'].includes('<blockquote>') && c1['text/html'].includes('@Kate (凯特)'));
  assert.ok(c1['text/plain'].includes('@mira') && !c1['text/plain'].includes('<@'));
  await shot(p, '10-copied');
  await p.click('#btnCopyMenu'); await shot(p, '11-copy-menu');
  await p.click('[data-copy=mrkdwn]');
  await p.waitForFunction(() => /as mrkdwn with IDs/.test(document.querySelector('#toast').textContent));
  const c2 = (await readClip())['text/plain'];
  log('--- clipboard: "mrkdwn with IDs" ---\n' + c2);
  for (const need of ['<@U0MIRA001>', '<@U0EUAN001>', '<@U0PIXEL01>', '<@U0JOLLY01>', '<@U0PAT0001>', '<@U0KATE001>', '<@U0ALEX002>', '<!here>', ':tada:', ':ultrafastparrot:']) assert.ok(c2.includes(need), 'mrkdwn has ' + need);
  assert.match(c2, /<#C\w+\|hack-night>/); assert.match(c2, /<#C\w+\|code>/);
  assert.ok(!c2.includes('<@U0ALEX001>'), 'the second Alex was pinned, not the first');

  /* ---------- history + paragraph layout ---------- */
  await p.click('#btnHistory');
  await p.waitForSelector('#historyList [data-restore]'); await shot(p, '12-history');
  const nv = await p.locator('#historyList [data-restore]').count();
  await p.locator('#historyList [data-restore]').last().click(); await p.waitForTimeout(600);
  log('restored the oldest of', nv, 'versions from History');
  await p.click('.seg [data-layout=para]'); await p.waitForTimeout(300);
  assert.equal(await p.locator('.seg button.on').getAttribute('data-layout'), 'para');
  await p.click('.seg [data-layout=line]');

  const stats = await (await fetch(MOCK + '/_stats')).json();
  log('mock Slack call counts:', JSON.stringify(stats));
  assert.ok(!stats['users.list'] && !stats['conversations.list'], 'never crawled users.list / conversations.list');
  assert.deepEqual(errors, [], 'no console/page errors: ' + errors.join(' | '));
  log('no console errors. ALL ASSERTIONS PASSED');
  const vid = await p.video().path();
  await ctx.close(); await browser.close();
  fs.renameSync(vid, OUT + '/slackiversary-demo.webm');
  fs.rmSync(OUT + '/video-tmp', { recursive: true, force: true });
})().catch((e) => { console.error('FAILED:', e); process.exit(1); });
