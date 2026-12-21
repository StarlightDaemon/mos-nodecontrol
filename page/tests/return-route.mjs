import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, findAll, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const inventory = { status: 'ok', items: [] };
const prior = { id: 'workload-id', kind: 'lxc', name: 'return-private', phase: 'transferred', destination: 'b', peers: ['b'], owner: false, transaction: 'tx' };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: 'a', public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers: ['b','c','d'].map(id => ({ peer: { node_id: id, fingerprint: pin(id), endpoint: 'node-' + id }, reachable: true, node: { hostname: 'nas-' + id, status: 'ok', resources: {}, workloads: inventory } })),
  workloads: inventory, control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: true, profiles: [prior, { ...prior, id: 'other', name: 'unfinished', phase: 'fenced' }] },
  alerts: { settings: {}, active: [] },
};
const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' };
const facts = { workload: prior.id, name: prior.name, kind: prior.kind, via: 'b', owner: 'c', fingerprint: pin('c'), epoch: 3 };
const until = new Date(Date.now() + 300000).toISOString();
let review = { ...facts, review: { review_id: 'ticket', review_until: until } };
const host = await openPage({ replies, stored, onAdmin: req => {
  if (req.action === 'return-check') return review;
  if (req.action === 'return-approve') return { ...facts, pending: { review_id: 'unused', review_until: until } };
  if (req.action === 'return-cancel') return true;
  return {};
} });
try {
  const panel = find(host.root, n => n.class === 'nc-return-route');
  assert.ok(panel);
  panel.open = true;
  const button = async label => { await clicks(panel, label)[0](); await host.settle(); };
  const selects = () => findAll(panel, n => n.tagName === 'SELECT');
  const choose = async (index, value) => { selects()[index].onChange({ target: { value } }); await host.settle(); };
  const check = async () => { find(panel, n => n.type === 'checkbox').onChange({ target: { checked: true } }); await host.settle(); };
  const changes = () => host.sent.filter(q => q.action.startsWith('return-') && q.action !== 'return-check');
  assert.equal(host.sent.filter(q => q.action.startsWith('return-')).length, 0);
  assert.doesNotMatch(text(panel), /unfinished/);
  await choose(0, prior.id);
  assert.doesNotMatch(text(selects()[1]), /nas-b/);
  await choose(1, 'c');
  await button('Check return route');
  assert.match(text(panel), /nas-a to nas-b and then to nas-c/);
  assert.doesNotMatch(textOf(panel), /return-private|nas-b|nas-c/);
  await button('Allow direct return');
  assert.equal(changes().length, 0);
  await check();
  await choose(1, 'd');
  assert.equal(clicks(panel,'Allow direct return').length, 0);
  await button('Check return route');
  assert.match(text(panel), /Could not confirm this route/);
  await choose(1, 'c');
  await button('Check return route');
  await check();
  await button('Allow direct return');
  assert.deepEqual(changes(), [{ action: 'return-approve', return: { workload: prior.id, owner: 'c', review_id: 'ticket', confirm: true } }]);
  assert.match(text(panel), /Plan the move again/);
  assert.equal(clicks(panel, 'Allow direct return').length, 0);
  await button('Cancel unused permission');
  assert.deepEqual(changes().at(-1), { action: 'return-cancel', return: { workload: prior.id, owner: 'c', review_id: 'unused', confirm: true } });
  assert.match(text(panel), /permission cancelled/);
  review = { ...review, fingerprint: pin('d') };
  await button('Check return route');
  assert.match(text(panel), /Could not confirm/);
  assert.equal(clicks(panel,'Allow direct return').length, 0);
  review = { ...facts, review: { review_id: 'expired', review_until: new Date(0).toISOString() } };
  await button('Check return route');
  await check();
  await button('Allow direct return');
  assert.match(text(panel), /Review expired/);
  assert.equal(changes().length, 2);
  await button('Clear results');
  assert.doesNotMatch(text(panel), /Review expired/);
} finally { host.close(); }
const plain = await openPage({ replies, stored, http: true });
try { assert.ok(!find(plain.root, n => n.class === 'nc-return-route')); } finally { plain.close(); }
console.log('PASS local direct returns, review binding, private copy, cancellation, expiry and HTTPS');
