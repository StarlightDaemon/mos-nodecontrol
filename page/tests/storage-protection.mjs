// An observation belongs to one local administrator screen. Native
// details and old answers must never reach reports or the next screen.
import assert from 'node:assert/strict';
import { click, find, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';
import { textOf } from '../src/copytext.js';

const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' };
const base = {
  status: 'ok', node_id: 'local-node', hostname: 'nas-a', public_key_fingerprint: pin('a'),
  resources: {}, pool: { name: 'tank', state: 'mounted' },
};
const replies = {
  status: base, peers: [], workloads: { status: 'ok', items: [] },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const panel = host => find(host.root, n => n.class === 'nc-storage-protection');
const press = async (host, label) => { await click(host.root, label); await host.settle(); };
const sample = { identity: 'luks2', tasks: 'direct', transfers: 'unknown', logs: 'fallback', lxc: 'private-value' };
let result = sample;
const host = await openPage({ replies, stored, onAdmin(q) {
  if (q.action === 'storage-protection') {
    if (result === false) throw new Error('private-native-failure');
    return result;
  }
  return {};
} });
try {
  assert.ok(panel(host));
  assert.ok(!host.sent.some(q => q.action === 'storage-protection'));
  await press(host, 'Check encryption');
  assert.deepEqual(host.sent.at(-1), { action: 'storage-protection' });
  assert.match(text(panel(host)), /LUKS2 active in MOS/);
  assert.match(text(panel(host)), /no MOS disk encryption detected/);
  assert.match(text(panel(host)), /Fallback log/);
  assert.match(text(panel(host)), /LXC storage folder Unknown/);
  assert.doesNotMatch(text(host.root), /private-value/);
  assert.doesNotMatch(textOf(host.root), /LUKS2|disk encryption detected|Fallback log/);
  assert.ok(!JSON.stringify([...host.store]).includes('luks2'));
  result = { identity: 'luks2' };
  await press(host, 'Check encryption again');
  assert.match(text(panel(host)), /Could not verify/);
  assert.doesNotMatch(text(panel(host)), /LUKS2/);
  result = false;
  await press(host, 'Check encryption');
  assert.doesNotMatch(text(host.root), /private-native-failure/);
  result = sample;
  await press(host, 'Check encryption');
  await press(host, 'Hide results');
  assert.doesNotMatch(text(panel(host)), /LUKS2/);
  await press(host, 'Check encryption');
  replies.status = { ...base, pool: { name: 'another', state: 'mounted' } };
  await host.refresh();
  assert.ok(panel(host));
  assert.doesNotMatch(text(panel(host)), /LUKS2/);
  await press(host, 'Check encryption');
  replies.status = { ...base, node_id: 'replacement' };
  await host.refresh();
  assert.doesNotMatch(text(panel(host)), /LUKS2/);
} finally { host.close(); }

const http = await openPage({ replies, stored, http: true });
try { assert.equal(panel(http), undefined); } finally { http.close(); }

const setupReplies = { status: { status: 'starting', needs_pool_setup: true, resources: {} } };
const first = await openPage({ replies: setupReplies, stored, onAdmin(q) {
  if (q.action === 'pools') return ['candidate'];
  if (q.action === 'pool-protection') return { pool: 'direct' };
  throw new Error('unexpected action');
} });
try {
  assert.equal(panel(first), undefined);
  await press(first, 'Choose storage');
  assert.ok(panel(first));
  await press(first, 'Check encryption');
  assert.match(text(panel(first)), /Selected pool Direct disk/);
  assert.deepEqual(first.sent, [{ action: 'pools' }, { action: 'pool-protection', address: 'candidate' }]);
  assert.doesNotMatch(textOf(first.root), /disk encryption detected/);
} finally { first.close(); }

let finish, started;
const reading = new Promise(resolve => { started = resolve; });
const change = await openPage({ replies: setupReplies, stored, onAdmin(q) {
  if (q.action === 'pools') return ['original', 'replacement'];
  if (q.action === 'pool-protection' && q.address === 'original') {
    started();
    return new Promise(resolve => { finish = resolve; });
  }
  if (q.action === 'pool-protection' && q.address === 'replacement') return { pool: 'direct' };
  throw new Error('unexpected action');
} });
try {
  await press(change, 'Choose storage');
  const select = find(change.root, n => n.tagName === 'SELECT' && text(n).includes('original'));
  assert.ok(select);
  select.onChange({ target: { value: 'original' } });
  await change.settle();
  const pending = click(change.root, 'Check encryption');
  await reading;
  select.onChange({ target: { value: 'replacement' } });
  await change.settle();
  finish({ pool: 'luks2' });
  await pending;
  await change.settle();
  assert.doesNotMatch(text(panel(change)), /LUKS2 active/);
  await press(change, 'Check encryption');
  assert.match(text(panel(change)), /no MOS disk encryption detected/);
  select.onChange({ target: { value: 'original' } });
  await change.settle();
  assert.doesNotMatch(text(panel(change)), /no MOS disk encryption detected/);
} finally { change.close(); }
console.log('PASS local storage protection, selection, changed storage, private results, limited replies and HTTPS');
