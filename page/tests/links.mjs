// Link hints and removal suggestions (OL-027, D-066): a hint fills in the
// normal Pair; a suggestion offers the normal Remove link; neither adds or
// removes anything by itself.
import assert from 'node:assert/strict';
import { hintsNote, removedText, suggestionText } from '../src/links.js';
import { describe } from '../src/activity.js';
import { clicks, find, findAll, text } from './host.mjs';
import { openPage, pin, removalFacts, removalRequests } from './pagehost.mjs';

const label = id => ({ 'id-nas-b': 'nas-b', 'id-nas-c': 'nas-c', 'id-nas-d': 'nas-d' })[id] || id;
assert.equal(hintsNote({ hints: [], unanswered: [] }, label), 'Your linked servers know no server that is not linked here.');
assert.equal(hintsNote({ hints: [{}], unanswered: ['id-nas-d'] }, label),
  '1 server linked to your linked servers is not linked here. Pair asks it for a code to compare, as always. No list from nas-d (not answering, or MOS NodeControl there is older).');
assert.equal(suggestionText({ from: 'id-nas-b', node_id: 'id-nas-c' }, label), 'nas-b removed its link to nas-c. Remove it here too?');
assert.equal(removedText({ remote: true, told: 2 }, 'nas-a', 'nas-c', true), 'nas-a and nas-c both removed their link. 2 other linked servers were told. Each administrator reviews the suggestion separately.');
assert.match(removedText({ remote: false, pending: ['id-nas-b'] }, 'nas-a', 'nas-c', true, label), /Confirmation from nas-c is pending.*Check pending notices on nas-b/);
assert.equal(removedText({ remote: true }, 'nas-a', 'nas-c', false), 'nas-a and nas-c both removed their link.');
const names = { [pin('b')]: 'nas-b', [pin('c')]: 'nas-c' };
assert.deepEqual(describe({ kind: 'removal-suggested', actor: 'peer', subject: pin('c'), detail: pin('b') }, names),
  { title: 'nas-b removed its link to nas-c', note: 'a suggestion to remove it here too; nothing was removed here' });
assert.deepEqual(describe({ kind: 'removal-dismissed', actor: 'administrator', subject: pin('c') }, names), { title: 'Suggestion to remove nas-c dismissed', note: 'the link stays' });
console.log('PASS link hints and suggestions: wording');

const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
let waiting = [{ id: '0123456789abcdef', from: 'id-nas-b', from_fingerprint: pin('b'), node_id: 'id-nas-c', fingerprint: pin('c'), time: 1 }];
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6), peer('nas-c', 7)],
  workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
  suggestions: () => ({ suggestions: waiting }),
};
const hint = { node_id: 'id-nas-d', hostname: 'nas-d', fingerprint: pin('d'), endpoint: '10.0.0.8:9443', via: ['id-nas-b'] };
const emptyAccess = { inventory: false, workloads: false, maintenance: false, deploy: false, terminal: false };
let inbound = { node_id: 'id-nas-b', fingerprint: pin('b'), review: pin('e'), allow: emptyAccess };
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'pairing' }, onAdmin: request => {
  if (request.action === 'access-list') return [inbound];
  if (request.action === 'access-set') {
    inbound = { ...request.access, review: pin('f') };
    return [inbound];
  }
  if (request.action === 'access-suspend') return [{ ...inbound, review: pin('d'), allow: { ...emptyAccess, inventory: true } }];
  if (request.action === 'link-hints') return { hints: [hint], unanswered: [] };
  if (request.action === 'removal-review') return removalFacts(request, {
    allow: { inventory: true, terminal: true }, profiles: [
      { id: 'a', kind: 'lxc', name: 'local-owner', phase: 'owner' },
      { id: 'b', kind: 'compose', name: 'unfinished-project', phase: 'fenced', unfinished: true },
    ], tasks: [{ id: 'active', state: 'running', move: true, workload: 'lxc/guest' }], profiles_incomplete: true,
  });
  if (request.action === 'remove') return { local: true, remote: true, ...(request.tell ? { told: 1 } : {}) };
  if (request.action === 'suggestion-dismiss') { waiting = []; return true; }
  return {};
} });
try {
  const { root } = host;
  // Hints: asked on demand, Pair is the normal pairing.
  await clicks(root, 'Ask linked servers')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'link-hints' });
  assert.ok(text(root).includes('1 server linked to your linked servers is not linked here.'));
  const table = find(root, n => typeof n.class === 'string' && n.class.includes('nc-hinted'));
  assert.ok(text(table).includes('nas-d') && text(table).includes('10.0.0.8:9443') && text(table).includes('nas-b'));
  await clicks(table, 'Pair')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'pair', pin: pin('d'), endpoint: '10.0.0.8:9443' }, 'the normal pairing request, with the key to compare');
  console.log('PASS link hints on the page');

  // Suggestions under Linked servers.
  await clicks(root, 'Linked servers')[0](); await host.settle();
  assert.equal(host.sent.filter(r => r.action.startsWith('access-')).length, 0);
  await clicks(root, 'Review permissions')[0](); await host.settle();
  assert.ok(text(root).includes('Health summary only'));
  await clicks(root, 'Edit access')[0](); await host.settle();
  const fields = () => findAll(find(root, n => n.class === 'nc-access-options'), n => n.type === 'checkbox');
  const check = async (index, checked) => { fields()[index].onChange({ target: { checked } }); await host.settle(); };
  assert.equal(fields().length, 5);
  assert.ok(fields().slice(1).every(n => n.disabled));
  await check(0, true);
  await check(1, true);
  assert.ok(fields().every(n => !n.disabled));
  await check(0, false);
  assert.ok(fields().every(n => !n.checked), 'removing inventory also clears remote controls');
  await check(0, true);
  await check(1, true);
  const saved = { ...inbound, allow: { ...emptyAccess, inventory: true, workloads: true } };
  await clicks(root, 'Save permissions')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'access-set', access: saved });
  assert.ok(host.confirms.at(-1).includes(pin('b')));
  assert.ok(text(root).includes('Inventory, Workloads'));
  await clicks(root, 'Suspend remote control')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'access-suspend' });
  assert.ok(text(root).includes('Remote control suspended.'));
  assert.ok(!text(root).includes('Inventory, Workloads'));
  console.log('PASS explicit inbound access by link, independent controls, confirmation and suspension');
  assert.ok(text(root).includes('nas-b removed its link to nas-c. Remove it here too?'));
  await clicks(root, 'Remove link')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), removalRequests('c')[0], 'suggestion requires a review of that server');
  await clicks(root, 'Keep link')[0](); await host.settle();
  assert.equal(clicks(root, 'Confirm removal').length, 0);
  await clicks(root, 'Dismiss')[0](); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'suggestion-dismiss', id: '0123456789abcdef' });
  assert.ok(text(root).includes('Suggestion dismissed. nas-c stays linked to nas-a.'));
  assert.ok(!text(root).includes('Remove it here too?'));
  // The box is off by default. Confirm only the reviewed link and recipient list.
  const tell = find(root, n => typeof n.class === 'string' && n.class.includes('nc-tell'));
  const box = tell && find(tell, n => n.type === 'checkbox');
  assert.ok(box, 'the box is there with two or more links');
  await clicks(root, 'Remove link')[0](); await host.settle();
  const panel = find(root, n => n['aria-labelledby'] === 'nc-remove-heading');
  assert.ok(panel && 'data-nc-nocopy' in panel);
  for (const word of ['Inventory, Terminal', 'owned here', 'unfinished move', 'could not be checked', 'Running move', 'lxc/guest', 'Other links are unaffected']) assert.ok(text(panel).includes(word), word);
  assert.ok(!text(root).includes('sample-local-review'));
  await clicks(root, 'Confirm removal')[0](); await host.settle();
  assert.deepEqual(host.sent.slice(-2), removalRequests('b'));
  box.checked = true; box.onChange({ target: box });
  await host.settle();
  await clicks(root, 'Remove link')[0](); await host.settle();
  assert.match(text(root), /Send a suggestion to nas-c.*Each administrator decides/);
  await clicks(root, 'Confirm removal')[0](); await host.settle();
  assert.deepEqual(host.sent.slice(-2), removalRequests('b', true));
  assert.ok(text(root).includes('1 other linked server was told'));
  console.log('PASS removal suggestions and the tell box on the page');
} finally { host.close(); }
