// Pool checks are opt-in on the local encrypted administrator connection.
import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' };
const initial = { current: 'tank', plugin: 'tank', candidate: 'private-store', available_bytes: 3 * 2 ** 30, verified: false };
const proposal = id => ({ ...initial, review: { review_id: id, review_until: new Date(Date.now() + 300000).toISOString() } });
let item = proposal('old');
let fail = false;
const host = await openPage({ replies, stored, onAdmin: req => {
  if (req.action === 'lxc-pool-check') return item;
  if (req.action === 'lxc-pool-approve') {
    if (fail) throw new Error('fixture private detail');
    item = { ...initial, current: initial.candidate, verified: true };
    return true;
  }
  return {};
} });
try {
  const panel = find(host.root, n => n.class === 'nc-lxc-storage');
  assert.ok(panel);
  panel.open = true;
  const button = async label => { await clicks(panel, label)[0](); await host.settle(); };
  const check = async () => {
    find(panel, n => n.type === 'checkbox').onChange({ target: { checked: true } });
    await host.settle();
  };
  const saves = () => host.sent.filter(q => q.action === 'lxc-pool-approve');
  assert.equal(host.sent.filter(q => q.action.startsWith('lxc-pool-')).length, 0);
  await button('Check LXC storage');
  assert.match(text(panel), /private-store/);
  assert.match(text(panel), /3 GiB/);
  assert.doesNotMatch(textOf(panel), /private-store/);
  await button('Approve LXC storage');
  await check();
  item = proposal('fresh');
  await button('Refresh storage');
  await button('Approve LXC storage');
  assert.equal(saves().length, 0);
  await check();
  await button('Approve LXC storage');
  assert.deepEqual(saves(), [{ action: 'lxc-pool-approve', storage: { name: 'private-store', review_id: 'fresh', confirm: true } }]);
  assert.match(text(panel), /approved pool and LXC folder match/);
  assert.equal(clicks(panel, 'Approve LXC storage').length, 0);
  for (const blocked of [{ blocked: 'Existing guest data' }, { existing_policy: true }, { review: { review_id: 'invalid' } }]) {
    item = { ...proposal('old'), ...blocked };
    await button('Refresh storage');
    assert.equal(clicks(panel, 'Approve LXC storage').length, 0);
  }
  item = proposal('new');
  fail = true;
  await button('Refresh storage');
  await check();
  await button('Approve LXC storage');
  assert.match(text(panel), /Could not confirm/);
  assert.doesNotMatch(text(panel), /private detail|private-store/);
  assert.equal(clicks(panel, 'Approve LXC storage').length, 0);
  await button('Check LXC storage');
  await button('Clear results');
  assert.doesNotMatch(text(panel), /private-store/);
} finally { host.close(); }
const plain = await openPage({ replies, stored, http: true });
try {
  assert.ok(!find(plain.root, n => n.class === 'nc-lxc-storage'));
} finally { plain.close(); }
console.log('PASS local storage approval, refresh, existing profiles, private data and HTTPS');
