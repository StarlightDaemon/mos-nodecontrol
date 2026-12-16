// Remote maintenance (OL-057, D-069): allowed per action on this server;
// sent to one linked server after two confirmations that name it and its
// running workloads; the outcome is the other server's answer.
import assert from 'node:assert/strict';
import { allowWords, confirmTexts, remoteOutcome, runningCount } from '../src/remote.js';
import { describe } from '../src/activity.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

assert.equal(runningCount({ workloads: { items: [{ state: 'RUNNING' }, { state: 'stopped' }, { state: 'running' }] } }), 2);
assert.equal(runningCount(undefined), 0);
assert.equal(allowWords({}), 'Linked servers cannot ask this server for any maintenance action.');
assert.equal(allowWords({ update: true, shutdown: true }), 'Linked servers may ask this server to: update MOS NodeControl, shut down.');
const [first, second] = confirmTexts('restart', 'nas-b', 1);
assert.match(first, /^Restart nas-b\? MOS on nas-b stops its workloads/);
assert.equal(second, 'Second confirmation: restart on nas-b, where 1 workload runs now. nas-b checks again and refuses if anything changed.');
assert.match(confirmTexts('update', 'nas-b', 2, '0.9.20')[0], /to 0\.9\.20\? .*Only that exact version is accepted\./);
assert.equal(remoteOutcome({ accepted: false, message: 'a task is queued or running here' }, 'nas-b'), 'nas-b refused: a task is queued or running here.');
assert.deepEqual(describe({ kind: 'remote-sent', actor: 'administrator', subject: 'id-b', detail: 'restart accepted' }, { 'id-b': 'nas-b' }), { title: 'Maintenance sent to nas-b', note: 'restart accepted' });
assert.deepEqual(describe({ kind: 'remote-received', actor: 'peer', subject: 'id-b', detail: 'update to 0.9.20 accepted' }, {}), { title: 'Maintenance asked by a linked server', note: 'update to 0.9.20 accepted' });
// An action asked of, or by, a linked server from the Workloads view names that server (OL-084).
assert.deepEqual(describe({ kind: 'command-sent', actor: 'administrator', subject: 'id-b', detail: 'restart docker/web accepted' }, { 'id-b': 'nas-b' }), { title: 'Action sent to nas-b', note: 'Restart Docker container web accepted' });
assert.deepEqual(describe({ kind: 'command-sent', actor: 'administrator', subject: 'id-b', detail: 'stop docker/web not confirmed: peer connection interrupted check task history' }, { 'id-b': 'nas-b' }), { title: 'Action sent to nas-b', note: 'Stop Docker container web not confirmed: peer connection interrupted check task history' });
assert.deepEqual(describe({ kind: 'command-received', actor: 'peer', subject: 'id-a', detail: 'maintenance-on task recorded' }, {}), { title: 'Action asked by a linked server', note: 'Enter maintenance task recorded' });
console.log('PASS remote maintenance: wording');

const peer = (hostname, last, version, items) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', plugin_version: version, mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items } } });
let allowed = { update: false, restart: false, shutdown: false };
let remoteFails = false;
const replies = {
  status: { status: 'ok', hostname: 'nas-a', plugin_version: '0.9.20', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6, '0.9.19', [{ kind: 'lxc', name: 'guest', state: 'running' }])],
  workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
  remote: () => remoteFails ? undefined : allowed,
};
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' }, onAdmin: request => {
  if (request.action === 'remote-allow') { allowed = request.allow; return true; }
  if (request.action === 'remote-send') return request.remote.action === 'shutdown' ? { accepted: false, message: 'shut down the server from linked servers is off on this server' } : { accepted: true, message: 'accepted; restart the server starts in 10 seconds' };
  return true;
} });
let kept = null;
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];
try {
  const { root } = host;
  // This server: all off, then restart turned on.
  const allow = find(root, n => typeof n.class === 'string' && n.class.includes('nc-remote-allow'));
  assert.match(text(allow), /Linked servers cannot ask this server for any maintenance action\./);
  const boxes = findAll(allow, n => n.type === 'checkbox');
  assert.equal(boxes.length, 3);
  assert.ok(boxes.every(b => !b.checked), 'every action is off by default');
  boxes[1].onChange({ target: { checked: true } });
  await host.settle();
  // The 10-second refresh does not undo a tick that is not saved yet
  // (candidate review M-09).
  await host.refresh();
  assert.ok(findAll(find(root, n => typeof n.class === 'string' && n.class.includes('nc-remote-allow')), n => n.type === 'checkbox')[1].checked, 'the tick survives a refresh');
  // Nor does a read that fails, nor the good read after it (CANDFIX round 2, R-11).
  remoteFails = true;
  await host.refresh();
  remoteFails = false;
  await host.refresh();
  assert.ok(findAll(find(root, n => typeof n.class === 'string' && n.class.includes('nc-remote-allow')), n => n.type === 'checkbox')[1].checked, 'the tick survives a failed read');
  await button(allow, 'Save').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'remote-allow', allow: { update: false, restart: true, shutdown: false } });
  assert.match(text(root), /Saved\. Linked servers may ask this server to: restart\./);
  console.log('PASS remote maintenance: allowed per action on this server');

  // Linked servers: one server, two confirmations, the other server's answer.
  await findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Linked servers')[0].onClick(); await host.settle();
  const block = find(root, n => typeof n.class === 'string' && n.class.includes('nc-remote') && !n.class.includes('nc-remote-allow'));
  find(block, n => n.tagName === 'SELECT').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  assert.match(text(block), /nas-b: MOS NodeControl 0\.9\.19 \(this server: 0\.9\.20\) · 1 running/);
  // Declining the second question sends nothing.
  let asked = 0;
  globalThis.confirm = q => { host.confirms.push(q); return ++asked === 1; };
  await button(block, 'Restart nas-b').onClick(); await host.settle();
  assert.equal(host.sent.filter(r => r.action === 'remote-send').length, 0);
  globalThis.confirm = q => { host.confirms.push(q); return true; };
  await button(block, 'Shut down nas-b').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'remote-send', remote: { node: 'id-nas-b', action: 'shutdown', version: '', running: 1 } });
  assert.match(text(root), /nas-b refused: shut down the server from linked servers is off on this server\./);
  assert.ok(!button(block, 'Restart nas-b').disabled, 'a refusal leaves the buttons on');
  await button(block, 'Update MOS NodeControl on nas-b to 0.9.20').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'remote-send', remote: { node: 'id-nas-b', action: 'update', version: '0.9.20', running: 1 } });
  assert.match(host.confirms.at(-1), /^Second confirmation: update MOS NodeControl on nas-b, where 1 workload runs now\./);
  // Accepted: nas-b is not asked again from here for two minutes.
  for (const label of ['Update MOS NodeControl on nas-b to 0.9.20', 'Restart nas-b', 'Shut down nas-b']) assert.ok(button(block, label).disabled, label + ' stays off');
  assert.match(text(block), /nas-b accepted an action; these buttons stay off for two minutes/);
  console.log('PASS remote maintenance: sent to one server after two confirmations');
  kept = host.store.get('nodecontrol.remoteAsked');
} finally { host.close(); }

// A reload in the same browser keeps the two minutes (CANDFIX round 2, R-11);
// an old entry is dropped.
assert.ok(kept && JSON.parse(kept)['id-nas-b'], 'the time is kept in this browser');
const again = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers', 'nodecontrol.remoteAsked': kept } });
try {
  const block = find(again.root, n => typeof n.class === 'string' && n.class.includes('nc-remote') && !n.class.includes('nc-remote-allow'));
  find(block, n => n.tagName === 'SELECT').onChange({ target: { value: 'id-nas-b' } });
  await again.settle();
  assert.ok(button(block, 'Restart nas-b').disabled, 'still off after a reload');
} finally { again.close(); }
const later = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers', 'nodecontrol.remoteAsked': JSON.stringify({ 'id-nas-b': Date.now() - 121000 }) } });
try {
  const block = find(later.root, n => typeof n.class === 'string' && n.class.includes('nc-remote') && !n.class.includes('nc-remote-allow'));
  find(block, n => n.tagName === 'SELECT').onChange({ target: { value: 'id-nas-b' } });
  await later.settle();
  assert.ok(!button(block, 'Restart nas-b').disabled, 'on again after two minutes');
  console.log('PASS remote maintenance: the two minutes survive a reload');
} finally { later.close(); }
