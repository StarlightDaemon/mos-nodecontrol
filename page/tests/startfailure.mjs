// OL-064: a workload whose last start failed on the chosen server is listed
// in Moves with the reason in plain words and where to look on that server.
// The page shows only words it knows and a checked path, never log text.
import assert from 'node:assert/strict';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';
import { startFailure } from '../src/moveplan.js';

// The words for each fixed class; anything else reads as unknown.
assert.equal(startFailure({ kind: 'lxc', start_failure: 'network', start_log: '/mnt/tank/.mos-nodecontrol/identity/startlogs/x.log' }).words, 'its network device could not be set up');
assert.equal(startFailure({ kind: 'lxc', start_failure: '<img src=x onerror=alert(1)>' }).words, 'the reason is not one MOS NodeControl recognises');
assert.equal(startFailure({ kind: 'lxc', start_failure: 'gate', start_log: '/a/../etc/shadow' }).where, '', 'a path with .. is not shown');
assert.equal(startFailure({ kind: 'lxc', start_failure: 'gate', start_log: '/a b; rm' }).where, '', 'a path with other characters is not shown');
assert.equal(startFailure({ kind: 'compose', name: 'site', start_failure: 'unhealthy' }).where, "Docker's record: docker compose -p compose_site ps -a");
assert.equal(startFailure({ kind: 'compose', name: 'site', start_failure: 'port' }).words, 'a port it publishes is already in use on this server');
assert.equal(startFailure({ kind: 'lxc', name: 'web' }), null);

const world = profiles => ({
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  alerts: { settings: {}, active: [] },
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: true, profiles },
});
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];

{
  const log = '/mnt/tank/.mos-nodecontrol/identity/startlogs/11111111-1111-4111-8111-111111111111.log';
  const host = await openPage({ replies: world([
    { id: 'p1', name: 'web', kind: 'lxc', phase: 'owner', owner: true, peers: [], start_failure: 'network', start_log: log },
    { id: 'p2', name: 'site', kind: 'compose', phase: 'owner', owner: true, peers: [], start_failure: 'exited' },
    { id: 'p3', name: 'fine', kind: 'lxc', phase: 'owner', owner: true, peers: [] },
  ]), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' } });
  try {
    const moves = find(host.root, n => n.id === 'nc-controls');
    const page = text(moves);
    assert.match(page, /Workloads that did not start on nas-a The last start by MOS NodeControl failed\. Look on nas-a for the details\./);
    const rows = findAll(moves, n => cls(n).includes('nc-start-failure'));
    assert.equal(rows.length, 2, 'only the workloads whose start failed');
    assert.equal(text(rows[0]).trim(), `web (LXC container) · its network device could not be set up LXC's log: ${log}`);
    assert.equal(text(rows[1]).trim(), "site (Compose project) · a container stopped right after it started Docker's record: docker compose -p compose_site ps -a");
  } finally { host.close(); }
}
{
  const host = await openPage({ replies: world([{ id: 'p3', name: 'fine', kind: 'lxc', phase: 'owner', owner: true, peers: [] }]),
    stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' } });
  try {
    assert.ok(!text(host.root).includes('did not start'), 'nothing is said when every start worked');
  } finally { host.close(); }
}
console.log('PASS startfailure: the reason in plain words and where to look, never log text');
