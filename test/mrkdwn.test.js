const test = require('node:test');
const assert = require('node:assert');
const M = require('../web/mrkdwn.js');

const ctx = {
  emoji: { tada: { c: '🎉' }, wave: { c: '👋', s: ['2', '3', '4', '5', '6'].map((x) => '👋' + x) }, parrot: { u: 'http://x/p.svg' } },
  channels: { ship: { id: 'C1', name: 'ship' } },
  usersById: { U1: { id: 'U1', name: 'mira' }, U2: { id: 'U2', name: 'alex' }, U3: { id: 'U3', name: 'alex' } },
  usersByName: { mira: [{ id: 'U1', name: 'mira' }], alex: [{ id: 'U2', name: 'alex' }, { id: 'U3', name: 'alex' }] },
  pins: {},
};
const html = (t, c = ctx) => M.renderHTML(M.parse(t, c.pins), c);

test('bold/italic/strike/code', () => {
  assert.match(html('*b* _i_ ~s~ `c`'), /<b>b<\/b> <i>i<\/i> <s>s<\/s> <code>c<\/code>/);
});
test('no formatting inside code, none for snake_case or 2*3*4', () => {
  assert.match(html('`*x*`'), /<code>\*x\*<\/code>/);
  assert.doesNotMatch(html('snake_case_word 2*3*4'), /<i>|<b>/);
});
test('emphasis nests', () => assert.match(html('*bold _and italic_*'), /<b>bold <i>and italic<\/i><\/b>/));
test('html is escaped', () => assert.match(html('<script>alert(1)</script> a & b'), /&lt;script&gt;.*a &amp; b/));
test('emoji: standard, custom, unknown stays literal, skin tone', () => {
  const h = html(':tada: :parrot: :nope: :wave::skin-tone-3:');
  assert.match(h, /emoji-char" title=":tada:">🎉/);
  assert.match(h, /<img class="emoji" src="http:\/\/x\/p.svg"/);
  assert.match(h, /:nope:/);
  assert.match(h, /👋3/);
});
test('times like 12:30:45 are not emoji', () => assert.doesNotMatch(html('at 12:30:45 sharp'), /emoji/));
test('mentions, channels, broadcasts', () => {
  const h = html('hi @mira in #ship @here @nobody #nochan');
  assert.match(h, /mention">@mira/);
  assert.match(h, /mention chan[^>]*>#ship/);
  assert.match(h, /broadcast">@here/);
  assert.match(h, /@nobody #nochan/); // unresolved stays plain
  assert.doesNotMatch(h, /mention[^>]*>@nobody/);
});
test('email addresses are not mentions', () => assert.doesNotMatch(html('mail me@mira.com'), /mention/));
test('trailing punctuation after mention', () => assert.match(html('thanks @mira.'), /@mira<\/span>\./));
test('ambiguous names get flagged, pins disambiguate', () => {
  assert.match(html('@alex'), /ambiguous/);
  const c = { ...ctx, pins: { '@alex': 'U3' } };
  const h = html('@alex', c);
  assert.doesNotMatch(h, /ambiguous/);
  assert.equal(M.toMrkdwn('@alex', c, { ids: true }), '<@U3>');
});
test('pins support names with spaces', () => {
  const c = { ...ctx, usersById: { U9: { id: 'U9', name: 'Jo Smith' } }, pins: { '@jo smith': 'U9' } };
  assert.match(html('hey @Jo Smith!', c), />@Jo Smith</);
});
test('angle-bracket Slack syntax', () => {
  const h = html('<@U1> <#C9|general> <!channel> <https://a.b|label>');
  assert.match(h, /@mira/); assert.match(h, /#general/); assert.match(h, /@channel/); assert.match(h, /href="https:\/\/a.b"[^>]*>label/);
});
test('links: bare url trims punctuation; markdown links', () => {
  assert.match(html('see https://a.b/c).'), /href="https:\/\/a.b\/c"/);
  assert.match(html('[hi](https://a.b)'), /href="https:\/\/a.b"[^>]*>hi/);
  assert.doesNotMatch(html('<javascript:alert(1)|x>'), /href="javascript/);
});
test('blocks: quote, >>>, list, fence', () => {
  assert.match(html('> a\n> b'), /class="blk quote"[^>]*>a<br>b/);
  assert.match(html('>>> a\n\nb'), /quote/);
  assert.match(html('- a\n  - b\n1. c'), /bul">•.*bul">◦.*bul">1\./s);
  const h = html('```\n*not bold*\n:tada:\n```');
  assert.match(h, /<pre[^>]*>\*not bold\*\n:tada:<\/pre>/);
});
test('bullet "* x" is a list, "*x*" is bold', () => {
  assert.match(html('* item'), /class="blk list"/);
  assert.match(html('*item*'), /<b>item<\/b>/);
});
test('toMrkdwn API form resolves ids and escapes', () => {
  const out = M.toMrkdwn('Hi @mira #ship @channel :tada: a<b & `x<y`', ctx, { ids: true });
  assert.equal(out, 'Hi <@U1> <#C1|ship> <!channel> :tada: a&lt;b &amp; `x&lt;y`');
});
test('toMrkdwn does not touch code blocks mentions', () => {
  assert.equal(M.toMrkdwn('```\n@mira\n```', ctx, { ids: true }), '```\n@mira\n```');
});
test('clipboard html', () => {
  const h = M.renderClipHTML(M.parse('*b* @mira :tada: :parrot:\n\n- x\n- y\n\n> q', {}), ctx);
  assert.match(h, /<b>b<\/b> @mira 🎉 :parrot:/);
  assert.match(h, /<ul><li>x<\/li><li>y<\/li><\/ul>/);
  assert.match(h, /<blockquote>q<\/blockquote>/);
});
test('splitParagraphs keeps fences whole and a trailing blank makes a new block', () => {
  assert.deepEqual(M.splitParagraphs('a\n\nb\nc'), ['a', 'b\nc']);
  assert.deepEqual(M.splitParagraphs('```\nx\n\ny\n```\n\nz'), ['```\nx\n\ny\n```', 'z']);
  assert.deepEqual(M.splitParagraphs('abc\n\n'), ['abc', '']);
  assert.deepEqual(M.splitParagraphs(''), ['']);
});
test('reordering paragraphs round-trips', () => {
  const b = M.splitParagraphs('one\n\ntwo\n\nthree');
  [b[0], b[2]] = [b[2], b[0]];
  assert.equal(M.joinParagraphs(b), 'three\n\ntwo\n\none');
});
test('unterminated code fence terminates (regression: used to loop forever) and stays literal', () => {
  const h = html('```\ngit commit');
  assert.match(h, /```/); assert.match(h, /git commit/);
  assert.doesNotThrow(() => M.parse('```', {}));
  assert.doesNotThrow(() => M.parse('a\n```\n```x', {}));
});
test('splitLines keeps fenced code together, one block per other line', () => {
  assert.deepEqual(M.splitLines('a\n\nb\n```\nx\ny\n```\nc'), ['a', '', 'b', '```\nx\ny\n```', 'c']);
  assert.deepEqual(M.splitLines('```\nunclosed\nx'), ['```', 'unclosed', 'x']);
  assert.equal(M.joinLines(M.splitLines('a\n\nb')), 'a\n\nb');
});
test('ordered list keeps typed numbers (so line-by-line rendering stays right)', () => {
  assert.match(html('3. three'), /bul">3\./);
});
test('real-world display names: spaces, brackets, unicode, pinned by id', () => {
  const c = { usersById: { U7: { id: 'U7', name: 'Kate (凯特)' }, U8: { id: 'U8', name: '(Jolly) Jqseph' } },
    pins: { '@kate (凯特)': 'U7', '@(jolly) jqseph': 'U8' } };
  const h = html('thank you @Kate (凯特) and @(Jolly) Jqseph for staying amazing', c);
  assert.match(h, /mention">@Kate \(凯特\)<\/span> and <span class="mention">@\(Jolly\) Jqseph/);
  assert.equal(M.toMrkdwn('thank you @Kate (凯特), @(Jolly) Jqseph!', c, { ids: true }), 'thank you <@U7>, <@U8>!');
});
