// Workload controls come back by themselves (D-081): when an administrator
// opens the page and the agent holds no MOS session, the page connects again
// and, if the saved choice is on, enables workload controls without a click.
import assert from 'node:assert/strict';
import { describe } from '../src/activity.js';
import { findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

// The agent as the page sees it: the status answer, and the sealed actions
// that change it the way the agent does.
const agent = (state = {}) => {
  const a = { started: '2026-12-10T08:00:00Z', wanted: false, session: false, unlocked: false, setup: false, refuse: '', ...state };
  a.status = () => ({
    status: a.setup ? 'starting' : 'ok', hostname: 'nas-a', plugin_version: '0.9.21', started_at: a.started, node_id: a.setup ? null : 'local-node',
    public_key_fingerprint: a.setup ? null : pin('a'), resources: { logical_cpus: 4 }, needs_pool_setup: a.setup || undefined,
    pool: a.setup ? { state: 'unconfigured' } : { name: 'tank', state: 'mounted' }, cluster_address: '10.0.0.5:9443',
    ...(a.setup ? {} : { workload_controls: { wanted: a.wanted, session: a.session, unlocked: a.unlocked } }),
  });
  a.onAdmin = request => {
    if (a.refuse && ['discover', 'enable'].includes(request.action)) throw a.refuse;
    if (request.action === 'discover') a.session = true;
    if (request.action === 'enable') {
      if (request.auto && !a.wanted) throw 'workload controls were locked on this server';
      a.unlocked = a.wanted = true;
    }
    if (request.action === 'lock') { a.unlocked = false; a.wanted = false; }
    if (request.action === 'pools') return ['tank'];
    return true;
  };
  a.replies = {
    status: () => a.status(),
    peers: [],
    workloads: () => ({ status: a.session ? 'ok' : 'locked', items: [] }),
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: a.unlocked, controls_wanted: a.wanted, session: a.session, profiles: [] },
    alerts: { settings: {}, active: [] },
    remote: { update: false, restart: false, shutdown: false },
    deploy: { allowed: false, running: false, waiting: [], results: [] },
    terminal: { allowed: false, commands: [] },
    suggestions: [], placement: { tags: [], rules: [] },
  };
  return a;
};
const actions = host => host.sent.map(r => r.auto ? r.action + ' (auto)' : r.action);
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];
const visible = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };
// The page's refresh asks many things in turn; let every answer arrive.
// Web Crypto answers off the event loop, so wait until nothing new has been
// asked for a while.
const calm = async host => {
  let seen = -1, quiet = 0;
  for (let i = 0; i < 400 && quiet < 8; i++) {
    await host.settle();
    await new Promise(resolve => setTimeout(resolve, 2));
    const now = host.queries.length + host.sent.length;
    quiet = now === seen ? quiet + 1 : 0;
    seen = now;
  }
};
const open = async (a, extra = {}) => { const host = await openPage({ replies: a.replies, onAdmin: a.onAdmin, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' }, ...extra }); await calm(host); return host; };
globalThis.document = visible;

// Activity: an automatic enable is told apart; older records read as before.
assert.equal(describe({ kind: 'controls-enabled', actor: 'administrator', detail: 'automatic' }).title, 'Workload controls enabled');
assert.equal(describe({ kind: 'controls-enabled', actor: 'administrator', detail: 'automatic' }).note, 'by itself, when an administrator opened the page');
assert.equal(describe({ kind: 'controls-enabled', actor: 'administrator' }).note, '');
console.log('PASS keepon: activity wording');

// Saved on, no session (an agent restart): connect and enable on load, no dialog.
{
  const a = agent({ wanted: true });
  const host = await open(a);
  try {
    assert.deepEqual(actions(host), ['discover', 'enable (auto)']);
    assert.equal(host.confirms.length, 0, 'no confirm dialog for the automatic enable');
    assert.match(text(host.root), /Workload controls on nas-a came back on by themselves when this page opened\./);
    for (let i = 0; i < 4; i++) { await host.refresh(); await calm(host); }
    assert.deepEqual(actions(host), ['discover', 'enable (auto)'], 'nothing more on later polls');
    // The agent restarts while the page is open: one more try.
    Object.assign(a, { started: '2026-12-10T09:00:00Z', session: false, unlocked: false });
    await host.refresh(); await calm(host);
    assert.deepEqual(actions(host), ['discover', 'enable (auto)', 'discover', 'enable (auto)']);
    // MOS's login expires without a restart: the session is gone, one more try.
    Object.assign(a, { session: false, unlocked: false });
    await host.refresh(); await calm(host);
    await host.refresh(); await calm(host);
    assert.equal(actions(host).length, 6);
  } finally { host.close(); }
  console.log('PASS keepon: connects and enables by itself on load and after a restart, once each');
}

// Saved off: connect only, never enable.
{
  const a = agent();
  const host = await open(a);
  try {
    assert.deepEqual(actions(host), ['discover']);
    await host.refresh(); await calm(host);
    assert.deepEqual(actions(host), ['discover']);
    assert.equal(a.unlocked, false);
    assert.match(text(host.root), /Connected to MOS by itself when this page opened\./);
  } finally { host.close(); }
  console.log('PASS keepon: no automatic enable when the choice is off');
}

// First setup: nothing automatic, the first connect stays a click.
{
  const a = agent({ setup: true, wanted: true });
  const host = await open(a);
  try {
    for (let i = 0; i < 3; i++) { await host.refresh(); await calm(host); }
    assert.deepEqual(actions(host), []);
  } finally { host.close(); }
  console.log('PASS keepon: nothing automatic during pool setup');
}

// A failure (not an administrator) is tried once, not in a loop, and says
// that controls wait for an administrator.
{
  const a = agent({ wanted: true, refuse: 'administrator session required' });
  const host = await open(a);
  try {
    assert.deepEqual(actions(host), ['discover']);
    for (let i = 0; i < 5; i++) { await host.refresh(); await calm(host); }
    assert.deepEqual(actions(host), ['discover'], 'no retry loop');
    assert.match(text(host.root), /Workload controls are on for nas-a, but they wait for an administrator to open this page\./);
    assert.doesNotMatch(text(host.root), /administrator session required/, 'the failure is silent apart from the hint');
    // The manual button still works.
    a.refuse = '';
    await button(host.root, 'Connect MOS session').onClick(); await calm(host);
    assert.deepEqual(actions(host), ['discover', 'discover']);
  } finally { host.close(); }
  console.log('PASS keepon: a failure is tried once and leaves a plain line');
}

// Lock holds: after Lock the page never enables by itself, not even after a restart.
{
  const a = agent({ wanted: true, session: true, unlocked: true });
  const host = await open(a);
  try {
    assert.deepEqual(actions(host), []);
    await button(host.root, 'Lock workload controls').onClick(); await calm(host);
    assert.deepEqual(actions(host), ['lock']);
    for (let i = 0; i < 3; i++) { await host.refresh(); await calm(host); }
    Object.assign(a, { started: '2026-12-10T10:00:00Z', session: false });
    await host.refresh(); await calm(host);
    await host.refresh(); await calm(host);
    assert.deepEqual(actions(host), ['lock', 'discover'], 'connects again, never enables');
    assert.equal(a.unlocked, false);
    // The manual enable asks, and says the choice is remembered.
    await button(host.root, 'Enable workload controls').onClick(); await calm(host);
    assert.equal(host.confirms.length, 1);
    assert.match(host.confirms[0], /nas-a remembers this choice until you choose Lock workload controls/);
    assert.deepEqual(actions(host), ['lock', 'discover', 'enable']);
  } finally { host.close(); }
  console.log('PASS keepon: no enable after Lock; the manual enable asks and says it is remembered');
}

// A hidden tab does nothing; it tries once it is shown.
{
  let shown = null;
  globalThis.document = { visibilityState: 'hidden', addEventListener: (_, fn) => { shown = fn; }, removeEventListener() {} };
  const a = agent({ wanted: true });
  const host = await open(a);
  try {
    assert.deepEqual(actions(host), [], 'nothing in a hidden tab');
    globalThis.document.visibilityState = 'visible';
    shown(); await calm(host);
    assert.deepEqual(actions(host), ['discover', 'enable (auto)']);
  } finally { host.close(); globalThis.document = visible; }
  console.log('PASS keepon: a hidden tab does nothing until it is shown');
}

// Over plain HTTP nothing is tried; the page says the controls wait.
{
  const a = agent({ wanted: true });
  const host = await open(a, { http: true });
  try {
    assert.deepEqual(actions(host), []);
    assert.match(text(host.root), /Workload controls are on for nas-a, but they wait for an administrator to open this page\./);
  } finally { host.close(); }
  console.log('PASS keepon: nothing automatic over plain HTTP');
}
