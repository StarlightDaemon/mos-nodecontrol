// OL-065 notes 1 to 3: what a person reads names servers and workloads by
// name, with the ID as hover text; the two states of a server read as two
// different facts, each explained; the per-server workload tables do not
// repeat the server in a visible column. Desktop layout; no request field,
// record or report changes.
import assert from 'node:assert/strict';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';
import { namedParts, namedText, serverStates } from '../src/moveplan.js';
import { describe } from '../src/activity.js';

const SERVER_B = '00000000-0000-4000-8000-00000000000b';
const WORKLOAD = '00000000-0000-5000-8000-0000000000aa';
const UNKNOWN = '11111111-2222-4333-8444-555555555555';

// --- names for IDs, the ID kept as the part's title ---
{
  const names = { [SERVER_B]: 'nas-b', [WORKLOAD]: 'web' };
  const parts = namedParts(`web can move to ${SERVER_B} with 256 MiB memory`, id => names[id]);
  assert.deepEqual(parts, [{ text: 'web can move to ' }, { text: 'nas-b', title: SERVER_B }, { text: ' with 256 MiB memory' }]);
  assert.equal(namedText(`Move preparation approved for ${WORKLOAD}; ${UNKNOWN} stays`, id => names[id]), `Move preparation approved for web; ${UNKNOWN} stays`,
    'an ID this page has no name for is shown as it is');
  assert.deepEqual(namedParts('no IDs here', () => 'x'), [{ text: 'no IDs here' }]);
  assert.deepEqual(namedParts('', () => 'x'), [{ text: '' }]);
  assert.equal(namedText(SERVER_B, id => id), SERVER_B, 'a lookup that gives the ID back changes nothing');
}

// --- Activity: a workload ID in an entry is shown by the name the page knows ---
{
  assert.equal(describe({ kind: 'profile-approved', subject: WORKLOAD }, { [WORKLOAD]: 'web' }).title, 'Move preparation approved for workload web');
  assert.equal(describe({ kind: 'profile-approved', subject: WORKLOAD }, {}).title, 'Move preparation approved for workload ' + WORKLOAD);
}

// --- two states, two lines, each explained (D-047 words) ---
{
  const [incoming, controls] = serverStates({ maintenance: false, unlocked: false }, 'nas-a');
  assert.equal(incoming.title, 'Takes incoming moves on nas-a');
  assert.match(incoming.note, /Authorized linked servers/);
  const [,observer] = serverStates({ maintenance: false, unlocked: false, workload_access: false }, 'nas-b');
  assert.equal(observer.title, 'Read-only access to nas-b');
  assert.match(observer.note, /Linked servers on nas-b/);
  assert.equal(controls.title, 'Workload controls locked on nas-a');
  assert.match(controls.note, /switched off/);
  const [busy, open] = serverStates({ maintenance: true, unlocked: true }, 'nas-a');
  assert.equal(busy.title, 'Maintenance mode on nas-a');
  assert.match(busy.note, /takes no incoming moves/);
  assert.equal(open.title, 'Workload controls enabled on nas-a');
  assert.deepEqual(serverStates(null, 'nas-a'), []);
}

const world = () => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [{ peer: { node_id: SERVER_B, fingerprint: pin('b'), endpoint: '10.0.0.6:9443' }, reachable: true,
      node: { hostname: 'nas-b', status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'db', state: 'running' }] } } }],
    workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'running' }] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    alerts: { settings: {}, active: [] },
    history: [{ id: 'task-1', operation: 'preview', state: 'succeeded', progress: 100, updated_at: '2026-12-08T10:00:00Z' },
      { id: 'task-2', operation: 'auto-move', workload: 'lxc/web', destination: SERVER_B, state: 'succeeded', progress: 100, updated_at: '2026-12-08T10:05:00Z' }],
    tasks: { 'task-1': { id: 'task-1', operation: 'preview', state: 'succeeded', actor: 'local-console', events: [
      { time: 't1', detail: 'request accepted' },
      { time: 't2', detail: `web can move to ${SERVER_B} with 256 MiB memory and up to 1024 MiB archive plus 2048 MiB expanded storage` }] } },
  };
  w.control = args => {
    if (args[2] === 'history') return w.history;
    if (args[2] === 'detail') return w.tasks[args[3]];
    return { maintenance: false, unlocked: false, profiles: [{ id: WORKLOAD, name: 'web', kind: 'lxc', phase: 'owner', owner: true, peers: [SERVER_B] }] };
  };
  return w;
};
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];

// --- Workloads: two state lines; no server column ---
{
  const host = await openPage({ replies: world(), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' } });
  try {
    const workloads = find(host.root, n => n.id === 'nc-workloads');
    const states = findAll(workloads, n => cls(n).includes('nc-state'));
    assert.equal(states.length, 2, 'two lines, one per fact');
    assert.match(text(states[0]).trim(), /^Takes incoming moves on nas-a · nas-a is not in maintenance/);
    assert.match(text(states[1]).trim(), /^Workload controls locked on nas-a · Starting, stopping and moving workloads on nas-a from this page is switched off\./);
    assert.ok(!text(workloads).includes('Accepting workloads'), 'the old line is gone');
    // Each table sits under a heading that names its server (OL-065 as seen
    // in MOS): no Server column, not even one for screen readers.
    assert.equal(findAll(workloads, n => n.type === 'th' && text(n).trim() === 'Server').length, 0, 'no Server header');
    assert.equal(findAll(workloads, n => n.type === 'td' && n['data-label'] === 'Server').length, 0, 'no Server cell');
    assert.ok(findAll(workloads, n => cls(n).includes('nc-source')).length >= 2, 'one table per server, each under its heading');
  } finally { host.close(); }
}

// --- Tasks: the destination's name in the text, its ID as hover text ---
{
  const host = await openPage({ replies: world(), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'tasks' } });
  try {
    const open = findAll(host.root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Check move');
    assert.ok(open.length, 'the task is listed');
    await open[0].onClick(); await host.settle();
    // The list names the workload and a move's destination (OL-065).
    assert.ok(findAll(host.root, n => n.tagName === 'BUTTON' && text(n).trim() === 'Automatic move · LXC container web to nas-b').length,
      'a move task names its workload and its destination');
    const line = findAll(host.root, n => n.type === 'li' && text(n).includes('can move to'))[0];
    assert.ok(line, 'the event is shown');
    assert.match(text(line).replace(/\s+/g, ' ').trim(), /^t2 · web can move to nas-b with 256 MiB memory/);
    assert.ok(!text(line).includes(SERVER_B), 'the ID is not in the text a person reads');
    const named = find(line, n => n.title === SERVER_B);
    assert.ok(named && text(named).trim() === 'nas-b', 'the ID is the hover text of the name');
  } finally { host.close(); }
}
console.log('PASS pagenames: names with IDs as hover text, two explained states, no repeated server column');
