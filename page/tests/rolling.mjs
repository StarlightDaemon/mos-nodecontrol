// Guided rolling update (F-03 phases 2 and 3, D-070): one server at a time,
// the next step closed until the current server answers with the target
// version and reports healthy; the checklist lives in this browser only.
import assert from 'node:assert/strict';
import { KEY, back, load as loadState, next, notAnswering, plan, view, waitText } from '../src/rolling.js';
import { findAll, load, mount, settle, text } from './host.mjs';

const n = (id, hostname, pluginVersion, more = {}) => ({ id, hostname, pluginVersion, reachable: true, status: 'ok', ...more });
let nodes = [n('a', 'nas-a', '0.9.20', { local: true }), n('c', 'nas-c', '0.9.19'), n('b', 'nas-b', '0.9.18'), n('d', 'nas-d', '0.9.20')];
const p = plan(nodes, '0.9.20');
assert.deepEqual(p, { target: '0.9.20', order: ['b', 'c'], done: [] }, 'servers behind, in name order; this server and those up to date are left out');
// A server that does not answer is left out and named (candidate review M-09).
const off = [...nodes, n('e', 'nas-e', '', { reachable: false }), n('f', 'nas-f', '0.9.17', { reachable: false })];
assert.deepEqual(plan(off, '0.9.20').order, ['b', 'c'], 'servers that do not answer are not in the checklist');
assert.deepEqual(notAnswering(off), ['nas-e', 'nas-f']);
assert.equal(back(n('b', 'nas-b', '0.9.20'), '0.9.20'), true);
assert.equal(back(n('b', 'nas-b', '0.9.20', { status: 'degraded' }), '0.9.20'), false, 'healthy too');
assert.equal(back(n('b', 'nas-b', '0.9.20', { reachable: false }), '0.9.20'), false);
let v = view(p, nodes);
assert.equal(v.current.name, 'nas-b');
assert.deepEqual(v.rows.map(r => r.state), ['current', 'waiting']);
assert.equal(waitText(v.current, '0.9.20'), 'Waiting for nas-b to run 0.9.20; it runs 0.9.18 now.');
assert.equal(waitText({ ...v.current, reachable: false }, '0.9.20'), 'Waiting for nas-b to answer again (it may be restarting MOS NodeControl).');
assert.deepEqual(next(next(p)).done, ['b', 'c']);
assert.equal(view(next(next(p)), nodes).finished, true);
const store = new Map();
const storage = { getItem: k => store.get(k) ?? null, setItem: (k, val) => store.set(k, String(val)) };
assert.equal(loadState(storage), null);
store.set(KEY, '{"target":1}');
assert.equal(loadState(storage), null, 'a damaged checklist is dropped');
store.delete(KEY);
console.log('PASS rolling update: checklist');

globalThis.localStorage = storage;
const { component: RollingCard } = await load('RollingCard.vue');
const asked = [];
let card = mount(RollingCard, { props: { nodes, remote: async (id, version) => { asked.push([id, version]); return { text: 'nas-b accepted: accepted.', accepted: true }; } } });
const button = label => findAll(card.root, x => x.type === 'div' && text(x).trim() === label)[0] || findAll(card.root, x => typeof x.onClick === 'function' && text(x).trim().startsWith(label))[0];
assert.match(text(card.root), /Bring every server to MOS NodeControl 0\.9\.20, the version this server runs/);
await button('Start a rolling update of 2 servers to 0.9.20').onClick(); await settle();
assert.deepEqual(JSON.parse(store.get(KEY)), { target: '0.9.20', order: ['b', 'c'], done: [] }, 'kept in this browser');
assert.match(text(card.root), /Now: nas-b/);
const nextButton = () => findAll(card.root, x => typeof x.onClick === 'function' && text(x).trim() === 'Next server')[0];
assert.ok(nextButton().disabled, 'the next server waits until this one is back');
await button('Ask nas-b to update to 0.9.20').onClick(); await settle();
assert.deepEqual(asked, [['b', '0.9.20']]);
assert.match(text(card.root), /nas-b accepted: accepted\./);
assert.ok(button('Ask nas-b to update to 0.9.20').disabled, 'a server that accepted is not asked twice');
card.app.unmount();
// nas-b is back on 0.9.20: a fresh page (same browser) picks up the checklist.
nodes = nodes.map(x => x.id === 'b' ? { ...x, pluginVersion: '0.9.20' } : x);
card = mount(RollingCard, { props: { nodes, remote: async () => '' } });
assert.match(text(card.root), /nas-b answers with MOS NodeControl 0\.9\.20 and reports healthy/);
assert.equal(nextButton().disabled, false);
await nextButton().onClick(); await settle();
assert.match(text(card.root), /Now: nas-c/);
assert.deepEqual(JSON.parse(store.get(KEY)).done, ['b']);
await findAll(card.root, x => typeof x.onClick === 'function' && text(x).trim() === 'Stop the rolling update')[0].onClick(); await settle();
assert.equal(store.get(KEY), '');
assert.match(text(card.root), /Start a rolling update of 1 server to 0\.9\.20/);
card.app.unmount();
// A server that does not answer is named on the card (CANDFIX round 2, R-12).
card = mount(RollingCard, { props: { nodes: [...nodes, n('e', 'nas-e', '0.9.17', { reachable: false })], remote: async () => '' } });
assert.match(text(card.root), /Not answering, so not in the checklist: nas-e\. Update it when it answers, or start again then\./);
assert.match(text(card.root), /Start a rolling update of 1 server to 0\.9\.20/, 'the server that does not answer is not counted');
card.app.unmount();
console.log('PASS rolling update on the Cluster view');
