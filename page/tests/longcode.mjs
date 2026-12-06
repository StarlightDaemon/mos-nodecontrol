// The pairing code on the page: the length in use is said next to a
// 10-digit code, on both the asking and the approving side, and a server
// that asks for long codes says so. A 6-digit code looks as it always did.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { describe } from '../src/activity.js';
import { find, load, mount, settle, text } from './host.mjs';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : null, setItem: () => {} };
globalThis.confirm = () => true;
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
globalThis.setTimeout = (fn, ms) => (ms >= 2000 ? 1 : realTimeout(fn, 0));
globalThis.clearTimeout = () => {};
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };

const pin = c => c.repeat(64);
let network;
globalThis.fetch = async (_path, opts) => {
  const { args } = JSON.parse(opts.body);
  let result = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [], workloads: { status: 'ok', items: [] }, metrics: { nodes: [] }, discovered: network,
  }[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
const base = () => ({ cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, servers: [], events: [], accept_introductions: true, pairing_locked: false });
const show = async net => {
  network = net;
  const { app, root } = mount(Page, { messages });
  try {
    await settle();
    const manage = find(root, n => n.role === 'tab' && text(n).trim() === 'Manage');
    if (manage['aria-selected'] !== true) { manage.onClick(); await settle(); }
    return { page: text(root), codes: [] };
  } finally { app.unmount(); }
};

// Long codes on both lists, and the server's own setting.
let { page } = await show({ ...base(), long_code: true,
  outgoing: [{ id: 'o1', hostname: 'nas-b', endpoint: '10.0.0.6:9443', fingerprint: pin('b'), code: '123 456 7890', code_digits: 10, state: 'waiting', seconds_left: 600 }],
  requests: [{ id: 'r1', hostname: 'nas-c', endpoint: '10.0.0.7:9443', fingerprint: pin('c'), code: '098 765 4321', code_digits: 10, state: 'pending', seconds_left: 500 }] });
assert.match(page, /nas-b · code 123 456 7890 · 10-digit code ·/, 'the asking side says which length is in use');
assert.match(page, /nas-c \(10\.0\.0\.7:9443\) wants to pair · code 098 765 4321 · 10-digit code ·/, 'the approving side says it too');
assert.ok(page.includes('This server asks for 10-digit pairing codes'), 'the setting is visible');
assert.ok(page.includes('Approve only if the page on nas-c shows the same code.'));

// Short codes: nothing new on the page.
({ page } = await show({ ...base(), long_code: false,
  outgoing: [{ id: 'o1', hostname: 'nas-b', endpoint: '10.0.0.6:9443', fingerprint: pin('b'), code: '123 456', code_digits: 6, state: 'waiting', seconds_left: 600 }],
  requests: [{ id: 'r1', hostname: 'nas-c', endpoint: '10.0.0.7:9443', fingerprint: pin('c'), code: '654 321', code_digits: 6, state: 'pending', seconds_left: 500 }] }));
assert.match(page, /nas-b · code 123 456 · /);
assert.match(page, /wants to pair · code 654 321 · /);
assert.ok(!page.includes('10-digit'), 'a short code is shown as before');
// An answer from an agent without the field (older agent, newer page) is a short code.
({ page } = await show({ ...base(), outgoing: [{ id: 'o1', hostname: 'nas-b', endpoint: '10.0.0.6:9443', fingerprint: pin('b'), code: '123 456', state: 'waiting', seconds_left: 600 }], requests: [] }));
assert.ok(page.includes('code 123 456') && !page.includes('10-digit'));

// The code is styled to be read on a phone: one line, even digits.
const source = await readFile(new URL('../src/Plugin.vue', import.meta.url), 'utf8');
assert.match(source, /\.nc-code \{[^}]*white-space: nowrap/);
assert.equal((source.match(/class="nc-code"/g) || []).length, 2);

// The activity record says when the long code was used.
assert.deepEqual(describe({ kind: 'pairing-approved', subject: pin('b'), detail: '10-digit code' }, { [pin('b')]: 'nas-b' }), { title: 'Approved pairing with nas-b', note: 'with a 10-digit code' });
console.log('PASS pairing code length: 10-digit note on both lists, the setting, short codes unchanged, activity wording');
