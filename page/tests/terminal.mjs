// The cluster terminal (OL-056, D-074): named read-only commands, off by
// default on each server; each server's answer under its name.
import assert from 'node:assert/strict';
import { describe } from '../src/activity.js';
import { allowText, resultText, runTitle } from '../src/terminal.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

assert.equal(allowText(false), 'Linked servers cannot run commands here.');
assert.equal(runTitle('uptime', 'all linked servers'), 'uptime on all linked servers');
assert.equal(resultText({ error: 'peer refused: off' }), 'no answer: peer refused: off');
assert.deepEqual(describe({ kind: 'terminal-received', actor: 'peer', subject: 'id-b', detail: 'disks' }, { 'id-b': 'nas-b' }), { title: 'Read-only command from nas-b', note: 'disks' });
console.log('PASS terminal: wording');

const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', plugin_version: '0.9.20', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
let allowed = false;
const commands = [{ name: 'status', shows: 'host name' }, { name: 'uptime', shows: 'time since boot and load' }];
const replies = {
  status: { status: 'ok', hostname: 'nas-a', plugin_version: '0.9.20', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6), peer('nas-c', 7)],
  workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
  remote: { update: false, restart: false, shutdown: false },
  terminal: () => ({ allowed, commands }),
};
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' }, onAdmin: request => {
  if (request.action === 'terminal-allow') { allowed = request.on; return true; }
  if (request.action === 'terminal') return [{ node: 'id-nas-b', output: 'up 1d 2h 3m' }, { node: 'id-nas-c', error: 'peer refused: read-only commands from linked servers are off on this server' }];
  return true;
} });
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];
const block = (root, cls) => find(root, n => typeof n.class === 'string' && n.class.split(' ').includes(cls));
try {
  const { root } = host;
  const allow = block(root, 'nc-terminal-allow');
  assert.match(text(allow), /Linked servers cannot run commands here\./);
  const box = find(allow, n => n.type === 'checkbox');
  assert.equal(box.checked, false, 'off by default');
  box.onChange({ target: { checked: true } }); await host.settle();
  await button(allow, 'Save').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'terminal-allow', on: true });
  assert.match(text(root), /Saved\. Linked servers may run the read-only commands here/);
  console.log('PASS terminal: allowed on this server');

  await findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Linked servers')[0].onClick(); await host.settle();
  const panel = block(root, 'nc-terminal');
  assert.equal(findAll(panel, n => n.tagName === 'INPUT' || n.tagName === 'TEXTAREA').length, 0, 'no free-text field');
  const [command] = findAll(panel, n => n.tagName === 'SELECT');
  command.onChange({ target: { value: 'uptime' } }); await host.settle();
  await button(block(root, 'nc-terminal'), 'Run').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'terminal', terminal: 'uptime', nodes: [] });
  const shown = text(block(root, 'nc-terminal'));
  assert.match(shown, /uptime on all linked servers/);
  assert.match(shown, /nas-b\s*up 1d 2h 3m/);
  assert.match(shown, /nas-c\s*no answer: peer refused: read-only commands from linked servers are off on this server/);
  console.log('PASS terminal: one command on all linked servers, answers under each name');
} finally { host.close(); }
