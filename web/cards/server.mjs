// Draws cards for iods: a json-render spec in, a platform's own message out. It holds no token and
// dials nobody, so an iod in Go can use json-render without giving up its connection.
//   POST /slack    {spec} answers {blocks, plain}: the card, and the same in Slack's older blocks;
//                  422 {error, at} for a spec that is not a card, at being the element where it is not
//   GET  /         sample cards, each a link to Slack's own previewer
//   GET  /prompt   what to tell a model that writes a card
import { createServer } from 'node:http';
import { pathToFileURL } from 'node:url';
import { BadCard, prompt, slack } from './card.mjs';
import { samples } from './samples.mjs';

const MOST = 256 << 10;
const MOST_ANSWER = 1 << 20; // what an iod reads (pkg/io/slack/cards.go)

async function body(req) {
  let size = 0;
  const parts = [];
  for await (const p of req) {
    if ((size += p.length) > MOST) return null;
    parts.push(p);
  }
  return Buffer.concat(parts).toString();
}

// The buttons viff adds to a question, as they look; in the previewer they do nothing.
const asked = [
  { type: 'section', text: { type: 'mrkdwn', text: 'Put v1.2.0 in production?' } },
  { type: 'actions', elements: [['Yes', 'primary'], ['No', 'danger']].map(([text, style]) => ({ type: 'button', action_id: text, style, text: { type: 'plain_text', text } })) },
];

export const links = () => Object.entries(samples).flatMap(([name, spec], i) => {
  const { blocks, plain } = slack(spec);
  const to = (b) => `https://app.slack.com/block-kit-builder/#${encodeURIComponent(JSON.stringify({ blocks: [...b, ...(i === 0 ? asked : [])] }))}`;
  return [{ name, rich: to(blocks), plain: to(plain) }];
});

const page = () => `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>viff cards</title>
<style>body{font:16px/1.5 system-ui;max-width:40rem;margin:3rem auto;padding:0 1rem}li{margin:.75rem 0}</style>
<h1>Sample cards</h1><p>Each opens in Slack's own previewer. You need to be signed in to Slack.</p>
<ul>${links().map((l) => `<li><a target="_blank" rel="noreferrer" href="${l.rich}">${l.name}</a> (<a target="_blank" rel="noreferrer" href="${l.plain}">the simple version</a>)</li>`).join('')}</ul>`;

export const server = () => createServer(async (req, res) => {
  // Written out before the head is sent, so that what goes wrong in it can still be answered.
  const say = (status, v) => {
    const text = JSON.stringify(v);
    if (status === 200 && Buffer.byteLength(text) > MOST_ANSWER) throw new BadCard('the card is too large');
    return res.writeHead(status, { 'content-type': 'application/json' }).end(text);
  };
  try {
    if (req.method === 'GET' && req.url === '/prompt') return res.writeHead(200, { 'content-type': 'text/plain; charset=utf-8' }).end(prompt());
    if (req.method === 'GET' && req.url === '/') return res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' }).end(page());
    if (req.method !== 'POST' || req.url !== '/slack') return say(404, { error: 'not found' });
    const text = await body(req);
    if (text === null) return say(422, { error: 'the card is over 256 KB' });
    let asked;
    try { asked = JSON.parse(text); } catch { return say(400, { error: 'not JSON' }); }
    return say(200, slack(asked?.spec));
  } catch (err) {
    if (err instanceof BadCard) return say(422, { error: err.message, at: err.at });
    if (err instanceof RangeError) return say(422, { error: 'the card is too deep, or too large' });
    console.error(err);
    if (res.headersSent) return res.destroy();
    return say(500, { error: 'the card could not be drawn' });
  }
});

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [host, port] = (process.env.CARDS_ADDR ?? '127.0.0.1:9803').split(/:(?=\d+$)/);
  const s = server().listen(Number(port), host || undefined, () => console.log(`cards: listening on ${s.address().address}:${s.address().port}`));
  for (const sig of ['SIGINT', 'SIGTERM']) process.on(sig, () => s.close(() => process.exit(0)));
}
