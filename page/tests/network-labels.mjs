// Exercise the sealed local administrator form without a real MOS host.
import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const inventory = { status: 'ok', items: [] };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: inventory, control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' };
const home = { name: 'br-private', uplink: 'uplink-a', revision: 'initial', vlan: 42, mtu: 1500, verified: false, profiles: 1 };
const away = { name: 'br-second', uplink: 'uplink-b', revision: 'other', vlan: 0, mtu: 1500, approved: { label: 'occupied' }, verified: true };
let fail = false;
let items = [home, away];
const host = await openPage({ replies, stored, onAdmin: req => {
  if (req.action === 'bridge-list') return items;
  if (req.action === 'bridge-set') {
    if (fail) throw new Error('fixture private detail');
    const approved = req.bridge.remove ? null : { label: req.bridge.label, mtu: home.mtu, vlan: home.vlan };
    items = [{ ...home, approved, verified: Boolean(approved), revision: 'updated' }, away];
    return true;
  }
  return {};
} });
try {
  const panel = find(host.root, n => n.class === 'nc-network-labels');
  assert.ok(panel);
  panel.open = true;
  const button = async label => { await clicks(panel, label)[0](); await host.settle(); };
  const select = async value => { find(panel, n => n.tagName === 'SELECT').onChange({ target: { value } }); await host.settle(); };
  const input = type => find(panel, n => n.tagName === 'INPUT' && n.type === type);
  const edit = async value => { input('text').onInput({ target: { value } }); await host.settle(); };
  const confirm = async () => { input('checkbox').onChange({ target: { checked: true } }); await host.settle(); };
  const sets = () => host.sent.filter(q => q.action === 'bridge-set');
  assert.equal(host.sent.filter(q => q.action.startsWith('bridge-')).length, 0);
  await button('Check local bridges');
  await select(home.name);
  assert.match(text(panel), /uplink-a · VLAN 42 · MTU 1500/);
  await edit('occupied');
  assert.match(text(panel), /Another bridge/);
  await button('Confirm local mapping');
  await edit('office');
  await confirm();
  await edit('office-2');
  await button('Confirm local mapping');
  assert.equal(sets().length, 0);
  await confirm();
  await button('Confirm local mapping');
  assert.deepEqual(sets(), [{ action: 'bridge-set', bridge: { name: home.name, label: 'office-2', revision: 'initial', confirm: true, remove: false } }]);
  assert.match(text(panel), /local wiring unchanged/);
  assert.doesNotMatch(textOf(panel), /br-private|uplink-a|office-2|occupied/);
  await confirm();
  await button('Remove label');
  await button('Confirm removal');
  assert.equal(sets().length, 1);
  await confirm();
  await button('Confirm removal');
  assert.deepEqual(sets().at(-1).bridge, { name: home.name, label: '', revision: 'updated', confirm: true, remove: true });
  await edit('office');
  await confirm();
  fail = true;
  await button('Confirm local mapping');
  assert.match(text(panel), /change was not confirmed/);
  assert.doesNotMatch(text(panel), /fixture private detail/);
  items = [{ ...home, approved: { label: 'office', vlan: 42, mtu: 1500 }, pinned: true, blocked: 'Uplink down' }];
  await button('Refresh bridges');
  await select(home.name);
  assert.match(text(panel), /Uplink down/);
  assert.match(text(panel), /mapping paused/);
  assert.equal(clicks(panel, 'Remove label').length, 0);
  assert.equal(clicks(panel, 'Confirm local mapping').length, 0);
  await button('Clear results');
  assert.doesNotMatch(text(panel), /br-private|office-2|uplink-a/);
} finally { host.close(); }
const plain = await openPage({ replies, stored, http: true });
try {
  assert.ok(!find(plain.root, n => n.class === 'nc-network-labels'));
} finally { plain.close(); }
console.log('PASS local bridge labels, distinct confirmations, topology changes, privacy and HTTPS');
