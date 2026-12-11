// Lab finding F-2: MOS allows its whole API 20 requests a second from one
// browser, its own pages included. The page's first load once started 20 in
// its first second and showed "Metrics are not updating: HTTP 429". The
// page now starts at most QUERY_PER_SECOND in any second, asks a read again
// when MOS answers 429, and says plainly when an action meets a busy MOS.
// Everything runs through the page's real query layer against a clock of
// this test's own.
import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { answer, local } from './fixtures.mjs';
import { text } from './host.mjs';
import { BUSY, QUERY_PER_SECOND, RETRY_WAITS, createLimiter, query, queryLimiter } from '../src/metrics.js';
import { administer } from '../src/operator.js';
import { openPage, pin } from './pagehost.mjs';

// A clock that moves only when the test says so.
const createClock = () => {
  let n = 0;
  const timers = new Map();
  const clock = {
    now: 0,
    add(fn, ms) { const id = 'c' + ++n; timers.set(id, { fn, at: clock.now + Math.max(0, ms || 0) }); return id; },
    clear(id) { timers.delete(id); },
    pending: () => timers.size,
    // advance moves time forward, firing due timers in time order.
    advance(ms) {
      const end = clock.now + ms;
      for (;;) {
        let next = null;
        for (const [id, t] of timers) if (t.at <= end && (!next || t.at < next[1].at)) next = [id, t];
        if (!next) break;
        timers.delete(next[0]);
        clock.now = next[1].at;
        next[1].fn();
      }
      clock.now = end;
    },
  };
  return clock;
};
const most = (times, window = 1000) => Math.max(0, ...times.map(t => times.filter(u => u >= t && u < t + window).length));
const realTimeout = globalThis.setTimeout;
const breathe = () => new Promise(resolve => realTimeout(resolve, 2));

queryLimiter.perSecond = QUERY_PER_SECOND; // tests/host.mjs lifts it for the other page tests
assert.ok(QUERY_PER_SECOND <= 10, 'the page leaves MOS\'s own pages at least half of the 20 a second');

// The agent as the page sees it on a first load: workload controls were on
// and come back by themselves (D-081), so the load includes sealed actions.
const agent = () => {
  const a = { session: false, unlocked: false };
  a.replies = {
    status: () => ({ status: 'ok', hostname: 'nas-a', plugin_version: '0.9.21', started_at: '2026-12-10T08:00:00Z', node_id: local().node_id,
      public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' }, cluster_address: '10.0.0.5:9443',
      workload_controls: { wanted: true, session: a.session, unlocked: a.unlocked } }),
    peers: [], workloads: () => ({ status: a.session ? 'ok' : 'locked', items: [] }),
    metrics: args => answer([local()], args[args.indexOf('--res') + 1]),
    storage: { nodes: [] }, alerts: { settings: {}, active: [] }, activity: { servers: [] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: a.unlocked, controls_wanted: true, session: a.session, profiles: [] },
    remote: { update: false, restart: false, shutdown: false }, deploy: { allowed: false, running: false, waiting: [], results: [] },
    terminal: { allowed: false, commands: [] }, suggestions: [], placement: { tags: [], rules: [] },
  };
  a.onAdmin = request => {
    if (request.action === 'discover') a.session = true;
    if (request.action === 'enable') a.unlocked = true;
    return true;
  };
  return a;
};
const visible = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };
globalThis.document = visible;
// load opens the page and lets its first load run to the end: time moves
// 50 ms at a step until nothing new has been asked for 3 seconds.
const load = async (view, refuse) => {
  const clock = createClock(), a = agent();
  const host = await openPage({ replies: a.replies, onAdmin: a.onAdmin, stored: { 'nodecontrol.view': view, 'nodecontrol.manage': 'node' }, clock, refuse });
  let seen = -1, quiet = 0;
  for (let i = 0; i < 2000 && quiet < 60; i++) {
    await host.settle(); await breathe();
    clock.advance(50);
    quiet = host.queries.length === seen ? quiet + 1 : 0;
    seen = host.queries.length;
  }
  return { host, clock };
};

// 1. A first load never starts more than the limit in any one second, on
// either view, and what the user sees first is asked first.
for (const view of ['cluster', 'manage']) {
  const { host } = await load(view);
  try {
    assert.ok(host.queries.length > QUERY_PER_SECOND, `${view}: the first load asks more than one second's share (${host.queries.length})`);
    assert.ok(most(host.times) <= QUERY_PER_SECOND, `${view}: ${most(host.times)} requests in one second:\n${host.queries.map((q, i) => host.times[i] + ' ' + q).join('\n')}`);
    assert.equal(host.queries[0], 'status', `${view}: status is asked first`);
    assert.ok(!text(host.root).includes('HTTP'), `${view}: no error line`);
    console.log(`${view}: first load ${host.queries.length} requests, the last started at ${host.times.at(-1)} ms`);
  } finally { host.close(); }
}

// 2. The limiter lets the more urgent request go first when the page waits.
{
  const clock = createClock();
  globalThis.setTimeout = (fn, ms) => clock.add(fn, ms);
  try {
    const limiter = createLimiter({ perSecond: 2 });
    const started = [];
    assert.equal(limiter.take(0), null); assert.equal(limiter.take(1), null); // free slots: no wait
    const later = ['history', 'status', 'activity', 'workloads'].map((name, i) => limiter.take(i % 2 ? 0 : 1).then(() => started.push(name)));
    await breathe();
    assert.deepEqual(started, [], 'no third start inside the second');
    clock.advance(1000); await breathe();
    assert.deepEqual(started, ['status', 'workloads'], 'the urgent ones go first');
    clock.advance(1000); await Promise.all(later);
    assert.deepEqual(started, ['status', 'workloads', 'history', 'activity']);
  } finally { globalThis.setTimeout = realTimeout; }
}

// 3. A read MOS answers with 429 is asked again and its error line does not
// appear; after the bound (RETRY_WAITS.length more tries) the existing
// error is shown, and the page stops asking.
assert.deepEqual(RETRY_WAITS, [1000, 1500]);
{
  let refused = 0;
  const { host } = await load('cluster', args => args[0] === 'metrics' && args.includes('fine') && refused++ < 2 ? 429 : 0);
  try {
    assert.equal(refused, 3, 'two refusals and one answer');
    assert.ok(!text(host.root).includes('HTTP 429'), 'no error line for a request asked again');
    assert.ok(text(host.root).includes('nas-a'), 'the servers are shown');
  } finally { host.close(); }
}
{
  const { host } = await load('cluster', args => args[0] === 'metrics' ? 429 : 0);
  try {
    const metrics = host.queries.filter(q => q.startsWith('metrics'));
    assert.equal(metrics.length, 1 + RETRY_WAITS.length, `bounded: ${metrics}`);
    assert.ok(text(host.root).includes('Metrics are not updating: HTTP 429'), 'the existing error is shown after the last try');
  } finally { host.close(); }
}

// 4. An administrator's action answered with 429 never reached the agent
// (MOS's limit stands in front of every route), and its sealed request is
// still unused: it is sent again, unchanged. After the bound the page says
// MOS is busy, and the agent has received nothing.
{
  if (!globalThis.crypto) globalThis.crypto = webcrypto;
  const clock = createClock();
  globalThis.setTimeout = (fn, ms) => clock.add(fn, ms);
  const store = new Map([['authToken', 'fixture-token']]);
  globalThis.localStorage = { getItem: k => store.get(k) ?? null };
  const key = await webcrypto.subtle.generateKey({ name: 'ECDH', namedCurve: 'P-256' }, false, ['deriveBits']);
  const server = Buffer.from(await webcrypto.subtle.exportKey('raw', key.publicKey)).toString('base64url');
  let busy = 0, sealed = [], received = 0;
  globalThis.fetch = async (_, opts) => {
    const { args } = JSON.parse(opts.body);
    if (args[0] === 'challenge') return { ok: true, status: 200, json: async () => ({ success: true, output: JSON.stringify(server) }) };
    sealed.push(args.join(' '));
    if (busy-- > 0) return { ok: false, status: 429, json: async () => ({}) };
    received++;
    return { ok: true, status: 200, json: async () => ({ success: true, output: 'true' }) };
  };
  const run = async () => {
    const result = administer(query, 'discover').then(v => ({ v }), e => ({ e }));
    for (let i = 0; i < 100; i++) { await breathe(); clock.advance(100); }
    return result;
  };
  try {
    busy = 1;
    const once = await run();
    assert.equal(once.v, true, 'the action went through on its second try');
    assert.equal(sealed.length, 2);
    assert.equal(sealed[0], sealed[1], 'the same sealed request was sent again');
    assert.equal(received, 1, 'the agent received it once');
    busy = 99; sealed = []; received = 0;
    const never = await run();
    assert.equal(never.e?.message, BUSY);
    assert.equal(sealed.length, 1 + RETRY_WAITS.length, 'bounded');
    assert.equal(received, 0);
  } finally { globalThis.setTimeout = realTimeout; }
}
console.log('ratelimit: ok');
