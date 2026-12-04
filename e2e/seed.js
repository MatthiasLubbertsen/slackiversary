// Seeds a running app with the demo post (as user "matthias") so screenshots have content.
const fs = require('fs');
const path = require('path');
const base = process.env.BASE || 'http://localhost:8080';
const refs = { '@mira': 'U0MIRA001', '@euan': 'U0EUAN001', '@pixelsmith': 'U0PIXEL01', '@jolly junya': 'U0JOLLY01', '@pat (skydust)': 'U0PAT0001', '@kate (凯特)': 'U0KATE001', '@(jolly) jqseph': 'U0JQ00001', '@alex': 'U0ALEX002' };
(async () => {
  const text = fs.readFileSync(path.join(__dirname, 'demo-post.md'), 'utf8').trim();
  const h = { 'Content-Type': 'application/json', 'Remote-User': 'matthias', 'Remote-Name': 'Matthias' };
  const cur = await (await fetch(base + '/api/draft', { headers: h })).json();
  const r = await fetch(base + '/api/draft', { method: 'PUT', headers: h, body: JSON.stringify({ text, mode: 'line', baseRev: cur.rev, refs }) });
  console.log('seeded', r.status, await r.text());
})();
