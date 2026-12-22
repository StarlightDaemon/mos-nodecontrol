// Discovery and pairing on the real page, mounted with a small MOS host
// double: the list of servers, one-click Pair with its code, Approve and
// Decline for incoming requests, the outcome messages, and no pop-up window.
import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { readFile, readdir } from 'node:fs/promises';
import { createRenderer, h, nextTick } from 'vue';
import { load } from './host.mjs';
import { comparisonLifetime, pairingProgress, trackComparisons } from '../src/pairing.js';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url)));
// The page opens on its Cluster view; these tests cover the Manage view, so
// the saved choice says Manage (tests/views.mjs covers the switch itself).
const { component: Page } = await load('Plugin.vue');
const saved = key => key === 'nodecontrol.view' ? 'manage' : key.startsWith('nodecontrol.') ? null : token;

function element(type, text = '') { return { type, text, children: [], parent: null, addEventListener() {}, options: [], getRootNode: () => ({ activeElement: null }) }; }
function remove(child) {
  if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
  child.parent = null;
}
const renderer = createRenderer({
  createElement: element, createText: text => element('#text', text),
  createComment: () => element('#comment'), patchProp(node, key, _previous, value) { node[key] = value; },
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1],
  setText: (node, text) => { node.text = text; },
  setElementText: (node, text) => { node.text = text; node.children = []; },
  remove,
  insert(node, parent, anchor) {
    remove(node);
    node.parent = parent;
    if (anchor) parent.children.splice(parent.children.indexOf(anchor), 0, node);
    else parent.children.push(node);
  },
});
const text = node => [node.text, ...node.children.map(text)].join(' ').replace(/\s+/g, ' ');
function clicks(node, label, found = []) {
  if (node.onClick && text(node).trim() === label) found.push(node.onClick);
  node.children.forEach(child => clicks(child, label, found));
  return found;
}
const click = (root, label, index = 0) => {
  const handlers = clicks(root, label);
  assert.ok(handlers[index], 'no button ' + label);
  return handlers[index]();
};
function find(node, test) { return test(node) ? node : node.children.map(child => find(child, test)).find(Boolean); }
// The text field's v-model stores its setter on the element under a symbol.
const type = (node, value) => { for (const key of Object.getOwnPropertySymbols(node)) if (typeof node[key] === 'function') node[key](value); };

const pin = letter => letter.repeat(64);
const server = (hostname, last, state, extra = {}) => ({ node_id: 'id-' + hostname, hostname, endpoint: `10.0.0.${last}:9443`,
  fingerprint: pin(hostname.at(-1)), plugin_version: '0.9.9', scan: false, clock_differs: false, state, ...extra });
const network = {
  cluster_address: '10.0.0.5:9443', choices: ['10.0.0.5:9443'], discovery: { state: 'on', peers_seen: 4 }, scan: { running: false, found: 0 },
  servers: [server('nas-b', 6, 'not_paired'), server('nas-c', 7, 'not_paired', { scan: true }), server('nas-d', 8, 'key_changed'),
    server('nas-e', 9, 'clock'), server('nas-f', 10, 'paired'), server('nas-g', 11, 'incompatible')],
  requests: [], outgoing: [], events: [], accept_introductions: true,
};
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
};
const sent = [];       // sealed administrator actions, decrypted by the host double
const queries = [];    // plain CLI queries
let refuse = '';
const key = await webcrypto.subtle.generateKey({name:'ECDH',namedCurve:'P-256'},false,['deriveBits']);
const serverPublic = Buffer.from(await webcrypto.subtle.exportKey('raw',key.publicKey)).toString('base64url');
if (!globalThis.crypto) globalThis.crypto = webcrypto;
// Vue's text-field binding asks whether the field has focus.
globalThis.Document = class {}; globalThis.ShadowRoot = class {};
let visibility;
globalThis.document = {
  visibilityState: 'visible',
  addEventListener(type, fn) { if (type === 'visibilitychange') visibility = fn; },
  removeEventListener(type, fn) { if (visibility === fn) visibility = null; },
};
let readNetwork = () => network;
globalThis.confirm = () => true;
const token = 'fixture.' + Buffer.from(JSON.stringify({id:7,username:'fixture-admin'})).toString('base64url') + '.fixture';
globalThis.localStorage = { getItem: saved };
let refresh;
const polls = [];
const realTimeout = globalThis.setTimeout;
globalThis.setInterval = callback => { refresh = callback; return 1; };
globalThis.clearInterval = () => {};
let expire;
globalThis.setTimeout = (fn, ms) => {
  if (ms === 2000) { polls.push(fn); return polls.length; }
  if (ms > 2000) { expire = fn; return 'expiry'; }
  return realTimeout(fn, 0);
};
globalThis.clearTimeout = id => { if (polls[id - 1]) polls[id - 1] = null; };
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  let result = replies[args[0]];
  if (args[0] === 'discovered') { queries.push(args.join(' ')); result = await readNetwork(); }
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  if (args[0] === 'challenge') result = serverPublic;
  if (args[0] === 'desktop') {
    assert.ok(!args.join(' ').includes(token), 'the MOS session must stay inside the sealed request');
    const client = await webcrypto.subtle.importKey('raw',Buffer.from(args[2],'base64url'),{name:'ECDH',namedCurve:'P-256'},false,[]);
    const shared = await webcrypto.subtle.deriveBits({name:'ECDH',public:client},key.privateKey,256);
    const aes = await webcrypto.subtle.importKey('raw',await webcrypto.subtle.digest('SHA-256',shared),'AES-GCM',false,['decrypt']);
    const request = JSON.parse(new TextDecoder().decode(await webcrypto.subtle.decrypt({name:'AES-GCM',iv:Buffer.from(args[3],'base64url')},aes,Buffer.from(args[4],'base64url'))));
    assert.equal(request.token, token);
    sent.push(request);
    if (refuse) return { ok: true, json: async () => ({ success: false, output: refuse }) };
    result = true;
    if (request.action === 'pair-lock' || request.action === 'pair-unlock') network.pairing_locked = request.action === 'pair-lock';
    if (request.action === 'pair-selected') {
      const targets = request.targets.map(target => network.servers.find(s => s.fingerprint === target.fingerprint && s.endpoint === target.endpoint && s.hostname === target.hostname));
      network.outgoing = targets.map((s, i) => ({ id: 'all-' + i, hostname: s.hostname, endpoint: s.endpoint, fingerprint: s.fingerprint, code: `11${i} 22${i}`, state: 'waiting', seconds_left: 600 }));
      targets.forEach((s, i) => Object.assign(s, { state: 'waiting', code: `11${i} 22${i}`, request_id: 'all-' + i }));
      result = { requested: network.outgoing, failed: [] };
    }
    if (request.action === 'pair') {
      const target = request.pin ? network.servers.find(s => s.fingerprint === request.pin) : server('nas-h', 12, 'not_paired');
      result = { id: 'request-1', hostname: target.hostname, endpoint: target.endpoint, fingerprint: target.fingerprint, code: '123 456', state: 'waiting', seconds_left: 600 };
      network.outgoing = [result];
      if (request.pin) Object.assign(target, { state: 'waiting', code: '123 456', request_id: 'request-1' });
    }
  }
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
const app = renderer.createApp(Page);
app.config.globalProperties.$t = (id, params = {}) => messages.plugin_nodecontrol[id.split('.')[1]].replace(/\{(\w+)\}/g, (_, field) => params[field]);
for (const name of ['VCard','VCardTitle','VCardText','VChip','VSpacer','VBtn','VIcon','VAlert','VTable']) {
  app.component(name, { setup: (_, { slots }) => () => h('div', slots.default?.()) });
}
const root = element('root');
app.mount(root);
const settle = async () => { for (let i = 0; i < 6; i++) { await new Promise(resolve => setImmediate(resolve)); await nextTick(); } };
try {
  await settle();
  // Opening the page loads the address and the server list with no click and no administrator action.
  assert.deepEqual(sent, []);
  assert.deepEqual(queries, ['discovered']);
  const page = () => text(root);
  const stage = () => text(find(root,n => n['aria-current']==='step'));
  assert.match(stage(),/Choose servers/);
  assert.ok(page().includes('This server’s cluster address · 10.0.0.5:9443'));
  for (const shown of ['Servers on this network', 'nas-b', '10.0.0.6:9443', '0.9.9', 'nas-c · found by scan', 'Key changed: do not pair',
    'Clock differs from nas-e', 'Linked', 'Incompatible version', 'Change address', 'Pair by address']) {
    assert.ok(page().includes(shown), 'missing: ' + shown);
  }
  assert.equal(clicks(root, 'Pair').length, 3, 'Pair is offered only for the two unpaired servers and Pair by address');
  assert.ok(!page().includes('Add node') && !page().includes('Approve connection') && !page().includes('Other MOS server'));
  assert.equal(polls.filter(Boolean).length, 0, 'nothing is polled while nothing is waiting');

  // Lock pairing hides every way to start a pairing; Unlock brings them back.
  assert.ok(page().includes('Pairing is unlocked'));
  await click(root, 'Lock pairing'); await settle();
  assert.equal(sent[0].action, 'pair-lock');
  assert.ok(page().includes('Pairing is locked on nas-a: it refuses pairing requests'));
  assert.equal(clicks(root, 'Pair').length + clicks(root, 'Pair selected (0)').length, 0, 'nothing can be paired while locked');
  assert.ok(!page().includes('Pair by address'));
  assert.ok(page().includes('Public announcements and scans are paused'));
  assert.equal(clicks(root,'Scan network').length + clicks(root,'Refresh servers').length,0);
  await click(root, 'Unlock pairing'); await settle();
  assert.equal(sent[1].action, 'pair-unlock');
  assert.equal(clicks(root, 'Pair').length, 3);
  sent.length = 0;

  // Only reviewed names, addresses and fingerprints go into the sealed batch.
  const select = (name, last, checked=true) => {
    const node = find(root, n => n['aria-label'] === `Select ${name} at 10.0.0.${last}:9443`);
    assert.ok(node);
    node.onChange({target:{checked}});
  };
  assert.ok(page().includes('These names are unverified') && page().includes('accepts links introduced'));
  await click(root, 'Pair selected (0)'); await settle();
  assert.deepEqual(sent, []);
  select('nas-b',6); select('nas-c',7); await settle();
  assert.ok(page().includes('Send requests to nas-b (10.0.0.6:9443), nas-c (10.0.0.7:9443)'));
  // Replacement at the same address invalidates the whole selection.
  network.servers[0].fingerprint = pin('z');
  await refresh(); await settle();
  assert.equal(clicks(root,'Pair selected (0)').length,1);
  network.servers[0].fingerprint = pin('b');
  await refresh(); await settle();
  select('nas-b',6); select('nas-c',7); await settle();
  select('nas-c',7,false); await settle();
  assert.equal(clicks(root,'Pair selected (1)').length,1);
  select('nas-c',7); await settle();
  network.servers.push(server('nas-h',12,'not_paired'));
  await refresh(); await settle();
  await click(root, 'Pair selected (2)'); await settle();
  assert.equal(sent[0].action, 'pair-selected');
  assert.deepEqual(sent[0].targets, network.servers.slice(0,2).map(({fingerprint,endpoint,hostname})=>({fingerprint,endpoint,hostname})));
  assert.equal(network.servers.pop().state,'not_paired');
  await refresh(); await settle();
  for (const shown of ['Waiting for approval', 'Each server has its own code', '110 220', '111 221']) assert.ok(page().includes(shown), 'missing: ' + shown);
  assert.match(stage(),/Compare codes/);
  assert.ok(page().indexOf('Waiting for approval') < page().indexOf('Servers on this network'));
  assert.ok(page().includes('Grant inventory or control separately in Linked servers'));
  const tracked = trackComparisons([],network,1);
  for (const item of tracked) assert.deepEqual(Object.keys(item).sort(),['endpoint','fingerprint','hostname','reading']);
  const linked = { peer:{node_id:'id-nas-b', fingerprint:pin('b'), endpoint:'10.0.0.6:9443'}, reachable:true, node:{hostname:'nas-b',status:'ok'} };
  assert.ok(pairingProgress(tracked,null,[linked],1,false).outcomes.every(item=>item.status==='Checking the local link'));
  assert.ok(pairingProgress(tracked,null,[linked],2,true).outcomes.every(item=>item.status==='Linked server list unavailable'));
  assert.equal(clicks(root, 'Cancel').length, 2, 'each request can be cancelled');
  assert.equal(clicks(root, 'Pair selected (2)').length + clicks(root, 'Pair selected (0)').length, 0, 'Pair selected hides when nothing is left to ask');
  // One link finishes while the other request waits. Seeing a different
  // fingerprint at the second address must not count as a completed link.
  replies.peers = [linked, {peer:{node_id:'id-nas-c',fingerprint:pin('e'),endpoint:'10.0.0.7:9443'},reachable:true,node:{hostname:'nas-c',status:'ok'}}];
  network.outgoing.shift();
  network.servers[0].state = 'paired';
  await refresh(); await settle();
  assert.match(stage(),/Compare codes/);
  assert.match(page(),/Linked here and reachable/);
  assert.ok(!page().includes('110 220') && page().includes('111 221'));
  network.outgoing = [];
  network.servers[1].state = 'paired';
  await refresh(); await settle();
  assert.match(stage(),/Check links/);
  assert.equal(page().split('Linked here and reachable').length-1,1);
  assert.ok(page().includes('No local link confirmed'));
  const sentBeforeCheck = sent.length;
  linked.reachable = false;
  await click(root,'Check links again'); await settle();
  assert.ok(page().includes('Linked here, reachability unconfirmed'));
  assert.equal(sent.length,sentBeforeCheck,'a link check must not send another pairing action');
  replies.peers = [];
  for (const s of network.servers.slice(0, 2)) Object.assign(s, { state: 'not_paired', code: undefined, request_id: undefined });
  sent.length = 0; polls.length = 0;
  await refresh(); await settle();

  // One click on Pair sends the server's key and address, then shows the code and polls.
  await click(root, 'Pair'); await settle();
  assert.deepEqual({ action: sent[0].action, pin: sent[0].pin, endpoint: sent[0].endpoint }, { action: 'pair', pin: pin('b'), endpoint: '10.0.0.6:9443' });
  assert.ok(page().includes('Waiting for approval') && page().includes('Each server has its own code'));
  assert.ok(page().includes('check that it shows code 123 456 , then choose Approve there') || page().includes('code 123 456'));
  assert.equal(page().split('123 456').length-1, 1, 'the code appears once, on its private comparison row');
  assert.ok(page().includes('10 min left'));
  const waiting = polls.filter(Boolean);
  assert.equal(waiting.length, 1, 'a poll is scheduled while a request waits');
  const beforePoll = queries.length;
  await waiting[0](); await settle();
  assert.equal(queries.length, beforePoll + 1, 'the poll reads the state again');

  // The other server declined: the page says so and what to do next, and stops polling.
  network.outgoing = [];
  network.servers[0].state = 'not_paired';
  network.events = [{ time: '2026-01-01T00:00:00Z', kind: 'declined', message: 'nas-b declined the pairing request. Nothing was changed. If that was a mistake, choose Pair again.' }];
  polls.length = 0;
  await refresh(); await settle();
  assert.ok(page().includes('nas-b declined the pairing request'));
  assert.ok(!page().includes('Each server has its own code'));
  assert.equal(polls.filter(Boolean).length, 0);
  // Expiry is reported the same way.
  network.events.push({ time: '2026-01-01T00:10:00Z', kind: 'expired', message: 'The pairing request to nas-b expired. If it was already approved there, remove the one-sided link there. Unlock pairing on both servers and choose Pair again.' });
  await refresh(); await settle();
  assert.ok(page().includes('remove the one-sided link there. Unlock pairing on both servers and choose Pair again'));

  // An incoming request shows who asks, the code, and Approve and Decline.
  network.requests = [{ id: 'request-2', hostname: 'nas-c', endpoint: '10.0.0.7:9443', fingerprint: pin('c'), code: '654 321', state: 'pending', seconds_left: 45 }];
  network.servers[1].state = 'requested';
  await refresh(); await settle();
  for (const shown of ['Pairing requests', 'nas-c (10.0.0.7:9443) wants to pair', '654 321', '45 s left', 'Approve only if the page on nas-c shows the same code', 'Wants to pair. See Pairing requests.']) {
    assert.ok(page().includes(shown), 'missing: ' + shown);
  }
  const approve = 'Codes match · Approve';
  const waitingItem = network.requests[0];
  const before = sent.length;
  assert.equal(comparisonLifetime(network),44000);
  assert.equal(comparisonLifetime({...network,pairing_seconds_left:9}),9000);
  for (const patch of [{seconds_left:0},{seconds_left:601},{seconds_left:undefined},{code:'not a code'},{code_digits:10}]) {
    assert.equal(comparisonLifetime({...network, requests:[{...waitingItem,...patch}]}),0);
  }
  assert.equal(comparisonLifetime({...network, pairing_locked:true}),0);
  assert.equal(comparisonLifetime({...network, requests:[waitingItem,waitingItem]}),0);
  for (const patch of [{fingerprint:pin('d')},{endpoint:'10.0.0.11:9443'},{code:'111 222'},{hostname:'nas-d'},{id:'replaced'}]) {
    network.requests[0] = {...waitingItem,...patch};
    await click(root, approve); await settle();
    assert.equal(sent.length,before,'a changed request must not be approved');
    assert.ok(page().includes('Approval was not sent'));
    network.requests[0] = waitingItem;
    await refresh(); await settle();
  }
  const stale = clicks(root,approve)[0];
  readNetwork = () => { throw Error('private diagnostic'); };
  await refresh(); await settle();
  assert.doesNotMatch(page(),/654 321|private diagnostic/);
  assert.ok(page().includes('Pairing status is unavailable'));
  assert.equal(clicks(root,approve).length,0);
  await stale(); await settle();
  assert.equal(sent.length,before);
  readNetwork = () => network;
  await click(root,'Check pairing again'); await settle();
  assert.ok(page().includes('654 321'));
  // A late poll cannot put back a code after expiry.
  let release;
  readNetwork = () => new Promise(resolve => { release = resolve; });
  const delayed = polls.filter(Boolean).at(-1)(); await settle();
  assert.equal(typeof release,'function');
  expire(); await settle();
  assert.ok(page().includes('comparison time ended'));
  release(network); await delayed; await settle();
  assert.ok(!page().includes('654 321'));
  readNetwork = () => network;
  await click(root,'Check pairing again'); await settle();
  assert.ok(page().includes('654 321'));
  globalThis.document.visibilityState = 'hidden'; visibility(); await settle();
  assert.ok(!page().includes('654 321'));
  assert.equal(clicks(root,approve).length,0);
  globalThis.document.visibilityState = 'visible'; visibility(); await settle();
  assert.ok(page().includes('654 321'));
  assert.equal(sent.length,before);
  // An approval waiting for fresh data belongs to the open comparison.
  // Leaving and returning before the reply must still cancel that click.
  let finishApproval;
  readNetwork = () => new Promise(resolve => { finishApproval = resolve; });
  const delayedApproval = click(root,approve); await settle();
  assert.equal(typeof finishApproval,'function');
  const switchTo = label => find(root,n => n.onClick && n['aria-pressed'] != null && text(n).trim().startsWith(label)).onClick();
  switchTo('This server'); await settle();
  switchTo('Pairing'); await settle();
  readNetwork = () => network;
  finishApproval(network); await delayedApproval; await settle();
  assert.equal(sent.length,before,'leaving the comparison cancels the delayed approval');
  assert.ok(page().includes('Approval was not sent'));
  await click(root, 'Codes match · Approve'); await settle();
  assert.deepEqual({ action: sent.at(-1).action, id: sent.at(-1).id }, { action: 'pair-approve', id: 'request-2' });
  assert.ok(page().includes('Approved nas-c'));
  network.requests[0].state = 'approved';
  await refresh(); await settle();
  assert.ok(page().includes('Approved, waiting for nas-c to finish'));
  assert.equal(clicks(root, 'Codes match · Approve').length, 0);
  network.requests[0].state = 'one-sided';
  await refresh(); await settle();
  assert.ok(page().includes('One-sided pairing: nas-c never finished. Remove nas-c under Linked servers, then pair again.'));
  network.requests[0].state = 'pending';
  await refresh(); await settle();
  await click(root, 'Decline'); await settle();
  assert.deepEqual({ action: sent.at(-1).action, id: sent.at(-1).id }, { action: 'pair-decline', id: 'request-2' });
  assert.ok(page().includes('Declined nas-c. Nothing was changed.'));
  network.requests = [];

  // An agent refusal is shown as it is: the agent's messages say what to do next.
  refuse = "Couldn't reach nas-c on port 9443. Check that it runs MOS NodeControl 0.9.9 or later and that nothing blocks TCP port 9443 between the servers, then choose Pair again.";
  network.servers[1].state = 'not_paired';
  await refresh(); await settle();
  await click(root, 'Pair'); await settle();
  assert.ok(page().includes("Couldn't reach nas-c on port 9443"));
  refuse = '';

  // Pair by address uses the same action, with the address alone.
  type(find(root, node => node.placeholder === 'LAN address'), '10.0.0.12'); await settle();
  await click(root, 'Pair', clicks(root, 'Pair').length - 1); await settle();
  assert.deepEqual({ action: sent.at(-1).action, address: sent.at(-1).address, pin: sent.at(-1).pin }, { action: 'pair', address: '10.0.0.12', pin: undefined });
  assert.ok(page().includes('Each server has its own code') && page().includes('nas-h'));
  await click(root, 'Cancel'); await settle();
  assert.deepEqual({ action: sent.at(-1).action, id: sent.at(-1).id }, { action: 'pair-cancel', id: 'request-1' });
  network.outgoing = [];

  // Refresh asks the other servers to announce; Scan network is an administrator action.
  await click(root, 'Refresh servers'); await settle(); await settle();
  assert.ok(queries.includes('discovered refresh'));
  await click(root, 'Scan network'); await settle();
  assert.equal(sent.at(-1).action, 'scan');
  network.scan.running = true;
  await refresh(); await settle();
  assert.ok(page().includes('Scanning this network…'));
  network.scan.running = false;

  // Nothing heard: the page explains the fallbacks.
  network.servers = [];
  await refresh(); await settle();
  assert.ok(page().includes('No other servers found yet') && page().includes('choose Scan network, or use Pair by address'));
  network.discovery = { state: 'disabled', peers_seen: 0 };
  await refresh(); await settle();
  assert.ok(page().includes('Automatic discovery is turned off'));

  // No address yet and two candidates: the page asks, offering only what the agent lists.
  replies.status.cluster_address = '';
  Object.assign(network, { cluster_address: '', choices: ['10.0.0.5:9443', '10.0.0.15:9443'] });
  await refresh(); await settle();
  assert.ok(page().includes('This server has more than one LAN address'));
  assert.ok(!page().includes('Servers on this network'));
  const options = find(root, node => node.type === 'select' && text(node).includes('10.0.0.15:9443'));
  assert.ok(options && !text(options).includes('172.'));
  type(options, '10.0.0.15:9443'); await settle();
  await click(root, 'Use address'); await settle();
  assert.deepEqual({ action: sent.at(-1).action, address: sent.at(-1).address }, { action: 'address', address: '10.0.0.15:9443' });

  // An introduced peer says who vouched for it.
  replies.status.cluster_address = '10.0.0.5:9443';
  Object.assign(network, { cluster_address: '10.0.0.5:9443', choices: [] });
  replies.peers = [
    { peer: { node_id: 'id-nas-b', fingerprint: pin('b'), endpoint: '10.0.0.6:9443' }, reachable: true, node: { hostname: 'nas-b', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } },
    { peer: { node_id: 'id-nas-c', fingerprint: pin('c'), endpoint: '10.0.0.7:9443', introduced_by: pin('b') }, reachable: true, node: { hostname: 'nas-c', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } },
  ];
  await refresh(); await settle();
  assert.ok(page().includes('added via nas-b'));
  assert.ok(!page().includes('Change address'), 'the address is fixed once a server is paired');

  // The pop-up flow is gone from the page's source.
  const dir = new URL('../src/', import.meta.url);
  for (const file of (await readdir(dir, { recursive: true })).filter(name => /\.(vue|js)$/.test(name))) {
    const body = await readFile(new URL(file, dir), 'utf8');
    for (const gone of ['window.open', '.open(', 'postMessage', 'opener']) assert.ok(!body.includes(gone), `${file} still uses ${gone}`);
  }
  console.log('PASS discovery list, one-click pairing with a code, approve and decline, outcome messages, pair by address, scan, address choice and no pop-up');
} finally { app.unmount(); globalThis.setTimeout = realTimeout; }
