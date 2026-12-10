// Compose deploy to several servers (F-12, D-073): off by default on each
// server; the page checks the definition, asks once, and shows each server's
// answer as it arrives.
import assert from 'node:assert/strict';
import { describe } from '../src/activity.js';
import { allowText, confirmText, definitionProblem, resultText } from '../src/deploy.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const nameProblem = 'Choose a project name: 2 to 63 lower-case letters, digits, _ and -, starting with a letter or digit.';
for (const bad of ['../x', 'Web', 'web.app', 'w', 'x'.repeat(64), '-web']) assert.equal(definitionProblem(bad, 'a', ['n']), nameProblem, bad);
assert.equal(definitionProblem('web', 'a', []), 'Choose at least one linked server.');
for (const yaml of ['name: other\nservices: {}\n', 'services: {}\n"name": other\n', "\uFEFFname: x\n"]) {
  assert.equal(definitionProblem('web', yaml, ['n']), 'Remove the top-level name: line: the project name comes from the name above.', yaml);
}
assert.equal(definitionProblem('web', 'services:\n  web:\n    container_name: x\n    labels:\n      name: x\n', ['n']), '', 'an indented name: is not the project name');
// Forms a text search let through (CANDFIX round 2, R-05): the page refuses
// them as the agent does.
for (const yaml of [' name: compose_web\n services: {}\n', '{name: compose_web, services: {}}\n', '{"name": "compose_web"}\n', '? name\n: compose_web\n',
  '!!str name: compose_web\n', '&a name: compose_web\n', '"n\\x61me": compose_web\n', '<<: {name: compose_web}\n', 'services: {}\rname: compose_web\r',
  'services: {}\u0085name: x\n', 'services: {}\u2028name: x\n', 'services: {}\u2029name: x\n', '--- {name: x}\n', 'services: {}\n---\nname: x\n', '\tname: x\n']) {
  assert.match(definitionProblem('web', yaml, ['n']), /top-level name:/, JSON.stringify(yaml));
}
for (const yaml of ['# c\n---\nservices:\n  web:\n    image: x\n', 'services:\r\n  web:\r\n    image: x\r\n', 'x-c: &c\n  restart: always\nservices:\n  web:\n    <<: *c\n']) {
  assert.equal(definitionProblem('web', yaml, ['n']), '', JSON.stringify(yaml));
}
assert.equal(definitionProblem('web', '', ['n']), 'Paste a Compose definition (compose.yaml).');
assert.equal(definitionProblem('web', 'a'.repeat(16 * 1024 + 1), ['n']), 'The Compose definition is too long: at most 16 KiB can be sent.');
assert.equal(definitionProblem('web', 'services: {}', []), 'Choose at least one linked server.');
assert.equal(definitionProblem('web', 'services: {}', ['n']), '');
assert.match(confirmText('web', ['nas-b'], false), /^Create the Compose project web on nas-b\? .*stopped again right after\. .*No \.env file is sent\.$/);
assert.equal(resultText({ created: false, message: 'a Compose project named web exists here' }, 'nas-b'), 'nas-b: refused, a Compose project named web exists here.');
assert.deepEqual(describe({ kind: 'deploy-sent', actor: 'administrator', subject: 'id-b', detail: 'web created' }, { 'id-b': 'nas-b' }), { title: 'Compose project sent to nas-b', note: 'web created' });
assert.deepEqual(describe({ kind: 'deploy-received', actor: 'peer', subject: 'id-b', detail: 'web created, stopped' }, {}), { title: 'Compose project from a linked server', note: 'web created, stopped' });
console.log('PASS deploy: wording and checks');

const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', plugin_version: '0.9.20', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
let state = { allowed: false, running: false, waiting: [], results: [] };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', plugin_version: '0.9.20', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [peer('nas-b', 6), peer('nas-c', 7)],
  workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
  remote: { update: false, restart: false, shutdown: false },
  deploy: () => state,
};
const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' }, onAdmin: request => {
  if (request.action === 'deploy-allow') { state = { ...state, allowed: request.on }; return true; }
  if (request.action === 'deploy-send') { state = { allowed: false, running: true, name: request.deploy.name, waiting: ['id-nas-c'], results: [{ node: 'id-nas-b', created: true, started: false, message: 'created and stopped' }] }; return { sending: true }; }
  return true;
} });
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];
const block = (root, cls) => find(root, n => typeof n.class === 'string' && n.class.split(' ').includes(cls));
try {
  const { root } = host;
  const allow = block(root, 'nc-deploy-allow');
  assert.match(text(allow), /Linked servers cannot create Compose projects on this server\./);
  const box = find(allow, n => n.type === 'checkbox');
  assert.equal(box.checked, false, 'off by default');
  box.onChange({ target: { checked: true } }); await host.settle();
  await button(allow, 'Save').onClick(); await host.settle();
  assert.deepEqual(host.sent.at(-1), { action: 'deploy-allow', on: true });
  assert.match(text(root), /Saved\. Linked servers may create Compose projects on this server through MOS\./);
  console.log('PASS deploy: allowed on this server');

  await findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Linked servers')[0].onClick(); await host.settle();
  const form = block(root, 'nc-deploy');
  const inputs = findAll(form, n => n.tagName === 'INPUT' && n.type !== 'checkbox');
  inputs[0].onInput({ target: { value: 'web' } });
  find(form, n => n.tagName === 'TEXTAREA').onInput({ target: { value: 'services:\n  web:\n    image: example/web:1\n' } });
  await host.settle();
  // No server chosen: refused on the page, nothing sent.
  const sentBefore = host.sent.length;
  await button(block(root, 'nc-deploy'), 'Deploy').onClick(); await host.settle();
  assert.equal(host.sent.length, sentBefore);
  assert.match(text(root), /Choose at least one linked server\./);
  const boxes = findAll(block(root, 'nc-deploy'), n => n.type === 'checkbox');
  assert.equal(boxes.length, 3, 'two servers and Start');
  boxes[0].onChange({ target: { checked: true } });
  boxes[1].onChange({ target: { checked: true } });
  await host.settle();
  globalThis.confirm = q => { host.confirms.push(q); return true; };
  await button(block(root, 'nc-deploy'), 'Deploy').onClick(); await host.settle();
  assert.match(host.confirms.at(-1), /^Create the Compose project web on nas-b, nas-c\?/);
  assert.deepEqual(host.sent.at(-1), { action: 'deploy-send', deploy: { nodes: ['id-nas-b', 'id-nas-c'], name: 'web', yaml: 'services:\n  web:\n    image: example/web:1\n', start: false } });
  const shown = text(block(root, 'nc-deploy'));
  assert.match(shown, /Sending web: 1 server\(s\) still to answer\./);
  assert.match(shown, /nas-b: created and stopped\./);
  console.log('PASS deploy: sent to two servers, answers shown');
} finally { host.close(); }
