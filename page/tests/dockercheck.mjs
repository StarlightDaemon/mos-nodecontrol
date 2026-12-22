import assert from 'node:assert/strict';
import { openPage, pin } from './pagehost.mjs';
import { clicks, find, text } from './host.mjs';
import { textOf } from '../src/copytext.js';

const local = [
  { kind: 'docker', name: 'local-private', state: 'exited' },
  { kind: 'docker', name: 'other-local', state: 'running' },
  { kind: 'docker', name: 'project-private', state: 'running', compose: 'stack' },
  { kind: 'lxc', name: 'lxc-private', state: 'stopped' },
];
const peers = [{ peer: { node_id: 'other', fingerprint: pin('b'), endpoint: 'example.test:9443' }, reachable: true,
  node: { hostname: 'other', status: 'ok', resources: {}, workloads: { status: 'ok', items: [{ kind: 'docker', name: 'other-private', state: 'exited' }] } } }];
const replies = {
  status: { status: 'ok', hostname: 'a', cluster_address: 'example.test:9443', node_id: 'local-node',
    public_key_fingerprint: pin('a'), resources: {}, pool: { name: 'tank', state: 'mounted' } },
  peers, workloads: { status: 'ok', items: local },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
};
const stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' };
const response = { state: 'stopped', mounts: 1, ports: 0, checks: [
  { subject: 'MOS startup', status: 'observed', detail: 'Automatic startup disabled.' },
  { subject: 'Writable layer', status: 'blocked', detail: 'Changes outside mounted storage.' },
  { subject: 'Start protection', status: 'blocked', detail: 'Must prevent restart.' },
] };
const panelOf = host => find(host.root, n => n.class === 'nc-docker-check');
let next = response;
const host = await openPage({ replies, stored, onAdmin: req => {
  if (req.action !== 'docker-check') return {};
  if (next instanceof Error) throw next;
  return next;
} });
try {
  const panel = panelOf(host);
  assert.ok(panel);
  panel.open = true;
  const calls = () => host.sent.filter(r => r.action === 'docker-check');
  const choose = async value => { find(panel, n => n.tagName === 'SELECT').onChange({ target: { value } }); await host.settle(); };
  const check = async () => { await clicks(panel, 'Check Docker requirements')[0](); await host.settle(); };
  assert.match(text(panel), /local-private/);
  assert.doesNotMatch(text(panel), /project-private|lxc-private|other-private/);
  assert.equal(calls().length, 0);
  await choose('local-private');
  await check();
  assert.deepEqual(calls(), [{ action: 'docker-check', ref: 'docker/local-private' }]);
  assert.match(text(panel), /Standalone Docker moves are unavailable/);
  assert.match(text(panel), /Blockers \(2\).*Changes outside.*Observed \(1\)/s);
  assert.doesNotMatch(textOf(panel), /local-private|Writable layer|mounted storage/);
  await host.refresh();
  assert.equal(calls().length, 1);
  assert.match(text(panel), /Writable layer/);
  replies.workloads = { status: 'ok', items: [{ ...local[0], state: 'running' }, ...local.slice(1)] };
  await host.refresh();
  assert.doesNotMatch(text(panel), /Writable layer|Automatic startup disabled/);
  await check();
  assert.match(text(panel), /Writable layer/);
  replies.workloads = { status: 'ok', items: local.slice(1) };
  await host.refresh();
  assert.doesNotMatch(text(panel), /local-private|Writable layer|Automatic startup disabled/);
  await choose('other-local');
  assert.doesNotMatch(text(panel), /Writable layer|Automatic startup disabled/);
  for (const bad of [null, { ...response, checks: [] }, { ...response, checks: [null] },
    { ...response, mounts: -1 }, { ...response, mounts: 33 }, { ...response, ports: 65 },
    { ...response, checks: [response.checks[0]] }, { ...response, checks: [...response.checks, response.checks[0]] },
    { ...response, checks: [...response.checks, { subject: 'Other', status: 'ready', detail: 'private native text' }] },
    new Error('private native text')]) {
    next = bad;
    await check();
    assert.match(text(panel), /Docker check unavailable/);
    assert.doesNotMatch(text(panel), /private native text|Automatic startup disabled/);
  }
  next = response;
  await check();
  assert.match(text(panel), /Writable layer/);
  await clicks(panel, 'Clear results')[0]();
  await host.settle();
  assert.doesNotMatch(text(panel), /Writable layer|Automatic startup disabled/);
  assert.equal(host.sent.filter(r => r.action === 'command').length, 0);
  assert.doesNotMatch(JSON.stringify(host.store), /local-private|Writable layer|mounted storage/);
  replies.workloads = { status: 'unknown', items: local };
  await host.refresh();
  assert.ok(!panelOf(host));
} finally { host.close(); }

for (const [http, items] of [[true, local], [false, local.slice(2)]]) {
  const page = await openPage({ replies: { ...replies, workloads: { status: 'ok', items } }, stored, http });
  try { assert.ok(!panelOf(page)); } finally { page.close(); }
}
console.log('PASS local standalone Docker selection, private observations, no polling, stale reports and HTTPS');
