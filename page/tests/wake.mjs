// Wake-on-LAN (F-08, D-071): offered only for a linked server that has not
// answered for a minute; the page says "sent", never "woken".
import assert from 'node:assert/strict';
import { describe } from '../src/activity.js';
import { findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

assert.deepEqual(describe({ kind: 'wake-sent', actor: 'administrator', subject: 'id-nas-c', detail: 'packet sent' }, { 'id-nas-c': 'nas-c' }), { title: 'Wake packet for nas-c', note: 'packet sent' });

const ago = s => new Date(Date.now() - s * 1000).toISOString();
const peer = (hostname, last, reachable, lastSeen) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable, ...(lastSeen ? { last_seen: lastSeen } : {}),
  ...(reachable ? { node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } } : {}) });
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6, true), peer('nas-c', 7, false, ago(300)), peer('nas-d', 8, false, ago(20))],
  workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers' } });
try {
  const { root } = host;
  const wakes = findAll(root, n => n.tagName === 'BUTTON' && text(n).trim().startsWith('Wake '));
  assert.ok(!text(root).includes('Wake nas-b') && !text(root).includes('Wake id-nas-b'), 'not for a server that answers');
  assert.equal(wakes.length, 1, 'not for a server offline less than a minute');
  await wakes[0].onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'wake', id: 'id-nas-c' });
  assert.match(text(root), /Wake packet sent to .+\. It counts as awake only when it answers again/);
  console.log('PASS wake on the page');
} finally { host.close(); }

// Wake addresses are learned when an administrator asks, under Linked
// servers, also while pairing is locked (CANDFIX round 2, R-04).
const locked = await openPage({ replies: { ...replies, discovered: { ...replies.discovered, pairing_locked: true } }, onAdmin: request => request.action === 'link-hints' ? { hints: [] } : true,
  stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers' } });
try {
  const { root } = locked;
  assert.ok(!text(root).includes('Ask linked servers'), 'the pairing hints stay hidden while pairing is locked');
  const learn = findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Learn wake addresses');
  assert.equal(learn.length, 1, 'Learn wake addresses is offered while pairing is locked');
  await learn[0].onClick(); await locked.settle();
  assert.deepEqual(locked.sent.at(-1), { action: 'link-hints' });
  assert.match(text(root), /Wake addresses asked from the linked servers that answer/);
  console.log('PASS wake addresses learned while pairing is locked');
} finally { locked.close(); }
