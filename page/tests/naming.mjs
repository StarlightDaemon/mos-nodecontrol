// OL-060: every workload action names the server it acts on, in its button
// and its confirmation; actions sit only on the chosen source server's rows;
// a refusal and a task receipt appear beside the action that caused them;
// Moves keeps resuming apart from permanent deletion; the Server view's
// shortcut opens Workloads for the server being viewed. Whole mounted page
// with a host double; no request field changes.
import assert from 'node:assert/strict';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const peer = (hostname, last, reachable, items = []) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items } } });
const world = () => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [peer('nas-b', 6, true, [{ kind: 'lxc', name: 'web', state: 'running' }]), peer('nas-c', 7, false, [{ kind: 'compose', name: 'old', state: 'running' }])],
    workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'running' }, { kind: 'docker', name: 'cache', state: 'running' }, { kind: 'compose', name: 'site', state: 'running' }] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    history: [], tasks: {}, alerts: { settings: {}, active: [] },
    profiles: { 'local': [], 'id-nas-b': [] },
  };
  w.control = args => {
    if (args[2] === 'history') return w.history;
    if (args[2] === 'detail') return w.tasks[args[3]];
    return { maintenance: false, unlocked: true, profiles: w.profiles[args[1]] || [] };
  };
  return w;
};
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];
const shown = node => { for (let n = node; n; n = n.parent) if (n.hidden === true) return false; return true; };
const buttons = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label);
const card = (root, id) => find(root, n => n.id === id);
const select = (root, label) => find(root, n => n.tagName === 'SELECT' && n.parent && text(n.parent).trim().startsWith(label));
// Each server's workloads are one table under a heading that names the
// server (OL-065 as seen in MOS: no repeated Server column).
const sourceOf = (scope, server) => findAll(scope, n => typeof n.class === 'string' && n.class.split(' ').includes('nc-source')
  && text(find(n, m => m.type === 'strong') || n).trim() === server)[0];
const rowOf = (scope, server, name) => {
  const source = sourceOf(scope, server);
  return source && findAll(source, n => n.type === 'tr' && n.parent?.type === 'tbody' && n.children[1] && text(n.children[1]).trim() === name)[0];
};
const commands = host => host.sent.filter(r => r.action === 'command').map(r => ({ ...r.command, request_id: undefined }));

async function page(w, onCommand = () => null, stored = { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' }) {
  let n = 0;
  return openPage({ replies: w, stored, onAdmin: request => {
    if (request.action !== 'command') return true;
    const answer = onCommand(request.command);
    if (answer) return answer;
    const id = 'task-' + (++n);
    w.tasks[id] = { id, operation: request.command.operation, state: 'queued', actor: 'local-console', request_id: request.command.request_id, events: [{ time: 't', detail: 'request accepted' }] };
    w.history.unshift(w.tasks[id]);
    return w.tasks[id];
  } });
}

// --- the three workload kinds, each server's table under its name, actions only on the chosen source's rows ---
{
  const w = world();
  const host = await page(w);
  try {
    const { root } = host;
    const workloads = card(root, 'nc-workloads');
    assert.ok(shown(workloads), 'Workloads is the open section');
    for (const [server, name, kind] of [['nas-a', 'web', 'LXC container'], ['nas-a', 'cache', 'Docker container'], ['nas-a', 'site', 'Compose project'], ['nas-b', 'web', 'LXC container'], ['nas-c', 'old', 'Compose project']]) {
      const row = rowOf(workloads, server, name);
      assert.ok(row, `${name} on ${server} has a row in its server's table`);
      assert.equal(text(row.children[0]).trim(), kind, `${name} is shown as ${kind}`);
    }
    // Two servers have a workload called web: only the chosen source's row has buttons.
    assert.equal(buttons(rowOf(workloads, 'nas-a', 'web'), 'Stop').length, 1);
    assert.equal(buttons(rowOf(workloads, 'nas-b', 'web'), 'Stop').length, 0, 'no action on another server\'s row');
    assert.equal(buttons(rowOf(workloads, 'nas-c', 'old'), 'Stop').length, 0);
    for (const verb of ['Start', 'Stop', 'Restart']) {
      assert.equal(buttons(rowOf(workloads, 'nas-a', 'cache'), verb)[0]['aria-label'], `${verb} cache on nas-a`, 'the button names the workload and the server');
    }
    // The confirmation names the workload, its kind and the server; No sends nothing.
    host.confirm = false;
    await buttons(rowOf(workloads, 'nas-a', 'cache'), 'Stop')[0].onClick(); await host.settle();
    assert.equal(host.confirms.at(-1), 'Stop cache (Docker container) on nas-a?');
    assert.equal(commands(host).length, 0);
    host.confirm = true;
    await buttons(rowOf(workloads, 'nas-a', 'cache'), 'Stop')[0].onClick(); await host.settle();
    assert.deepEqual(commands(host), [{ operation: 'stop', kind: 'docker', name: 'cache', node: 'local-node', request_id: undefined }], 'the request is unchanged');
    // The receipt is beside the row, names the server and points to Tasks there.
    const after = rowOf(workloads, 'nas-a', 'cache');
    const receipt = after.parent.children[after.parent.children.indexOf(after) + 1];
    assert.equal(receipt.children[0].role, 'status');
    assert.equal(text(receipt).trim(), 'Task recorded on nas-a · task-1. Its steps are in Tasks on nas-a.');

    // Another source server: its rows get the buttons, and every question names it.
    select(workloads, 'Source server').onChange({ target: { value: 'id-nas-b' } }); await host.settle();
    assert.equal(buttons(rowOf(workloads, 'nas-b', 'web'), 'Restart').length, 1);
    assert.equal(buttons(rowOf(workloads, 'nas-a', 'web'), 'Restart').length, 0);
    await buttons(rowOf(workloads, 'nas-b', 'web'), 'Restart')[0].onClick(); await host.settle();
    assert.equal(host.confirms.at(-1), 'Restart web (LXC container) on nas-b?');
    assert.equal(commands(host).at(-1).node, 'id-nas-b');
    assert.match(text(card(root, 'nc-controls')), /Moves on nas-b/, 'the three pickers are one choice');
    assert.equal(select(card(root, 'nc-controls'), 'Source server').value, 'id-nas-b');
  } finally { host.close(); }
}
console.log('PASS naming: three workload kinds, each server\'s table under its name, actions only on the chosen source, buttons and confirmations name the server');

// MOS still lists a former owner's stopped project. Its containers may
// carry only Docker's project name after boot. Stop must stay available.
{
  const w = world();
  const profile = { id: 'p2', name: 'site', kind: 'compose', destination: 'id-nas-b', phase: 'relinquished', owner: false };
  w.profiles.local = [profile];
  w.workloads.items.push({ kind: 'docker', name: 'app', compose: 'site' },
    { kind: 'docker', name: 'proxy', compose: 'compose_site' });
  const host = await page(w);
  try {
    const root = card(host.root, 'nc-workloads');
    for (const name of ['site', 'app', 'proxy']) {
      const row = rowOf(root, 'nas-a', name);
      assert.equal(buttons(row, 'Start').length, 0, name);
      assert.equal(buttons(row, 'Restart').length, 0);
      assert.equal(buttons(row, 'Stop').length, 1);
      assert.match(text(row), /See Manage → Moves/);
    }
    assert.equal(buttons(rowOf(root, 'nas-a', 'cache'), 'Start').length, 1);
    assert.doesNotMatch(text(select(root, 'Workload')), /site/);
    w.profiles.local = [{ ...profile, owner: true, phase: 'owner', destination: '' }];
    await host.refresh();
    assert.equal(buttons(rowOf(root, 'nas-a', 'site'), 'Start').length, 1);
    assert.match(text(select(root, 'Workload')), /site/);
    assert.deepEqual(commands(host), []);
  } finally { host.close(); }
}

// --- a refusal (no task confirmed) is shown beside the action, with the reason whole ---
{
  const w = world();
  const host = await page(w, command => { if (command.operation === 'restart') throw 'workload controls are locked on this server'; return null; });
  try {
    const { root } = host;
    const workloads = card(root, 'nc-workloads');
    await buttons(rowOf(workloads, 'nas-a', 'web'), 'Restart')[0].onClick(); await host.settle();
    const row = rowOf(workloads, 'nas-a', 'web');
    const note = row.parent.children[row.parent.children.indexOf(row) + 1];
    assert.equal(note.children[0].role, 'alert', 'a refusal is announced');
    assert.equal(text(note).trim(), 'Restart web (LXC container) on nas-a: no task was confirmed. workload controls are locked on this server The task is unconfirmed. Repeating this action in this tab reuses its request ID.');
    assert.ok(!text(card(root, 'nc-controls')).includes('no task was confirmed'), 'it is not shown in another section');
  } finally { host.close(); }
}
{
  const w = world();
  const host = await page(w, command => { if (command.operation === 'plan') throw 'peer refused: local write authority locked'; return null; });
  try {
    const { root } = host;
    const workloads = card(root, 'nc-workloads');
    select(workloads, 'Workload').onChange({ target: { value: 'lxc/web' } }); await host.settle();
    select(workloads, 'Destination').onChange({ target: { value: 'id-nas-b' } }); await host.settle();
    await buttons(workloads, 'Plan the move')[0].onClick(); await host.settle();
    const plan = buttons(workloads, 'Plan the move')[0];
    const note = plan.parent.children[plan.parent.children.indexOf(plan) + 1];
    assert.equal(note.role, 'alert');
    assert.equal(text(note).trim(), 'Plan the move of web on nas-a: no task was confirmed. peer refused: local write authority locked The task is unconfirmed. Repeating this action in this tab reuses its request ID.');
  } finally { host.close(); }
}
console.log('PASS naming: a refusal is shown beside its action, with the server, the workload and the agent\'s reason');

// --- Moves: resuming and permanent deletion apart; maintenance, evacuation and limits name the server ---
{
  const w = world();
  w.profiles.local = [
    { id: 'p1', name: 'web', kind: 'lxc', destination: 'id-nas-b', phase: 'fenced', owner: false, transaction: 't1', archive_mib: 10, expanded_mib: 20 },
    { id: 'p2', name: 'site', kind: 'compose', destination: 'id-nas-b', phase: 'transferred', owner: false, transaction: 't2', archive_mib: 10, expanded_mib: 20 },
  ];
  const host = await page(w, () => null, { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' });
  try {
    const { root } = host;
    const moves = card(root, 'nc-controls');
    assert.ok(shown(moves));
    const page = text(moves);
    assert.match(page, /Moves to resume web · Source stop confirmed. Ownership still held back · to nas-b Resume interrupted move/);
    assert.match(page, /Completed moves with retained source data site · Activation confirmed · to nas-b Permanently delete retained source data/);
    assert.ok(page.indexOf('Resume interrupted move') < page.indexOf('Completed moves with retained source data'), 'resuming is listed apart from deletion');

    await buttons(moves, 'Resume interrupted move')[0].onClick(); await host.settle();
    assert.equal(host.confirms.at(-1), 'Resume the interrupted move of web from nas-a to nas-b?\n\nContinue only the recorded transfer after checking both servers. Do not start a copy manually.');
    assert.deepEqual(commands(host).at(-1), { operation: 'resume-move', workload: 'p1', destination: 'id-nas-b', transaction: 't1', node: 'local-node', request_id: undefined });
    assert.equal(text(find(moves, n => cls(n).includes('nc-outcome'))).trim(), 'Task recorded on nas-a · task-1. Its steps are in Tasks on nas-a.', 'the receipt is in Moves');

    await buttons(moves, 'Permanently delete retained source data')[0].onClick(); await host.settle();
    assert.equal(host.confirms.at(-1), 'Permanently delete the retained source data of site on nas-a?\n\nVerify site and its data on nas-b first. This permanently deletes the retained data and archive on nas-a. It does not resume or undo the move.');
    assert.deepEqual(commands(host).at(-1), { operation: 'remove-retained', workload: 'p2', transaction: 't2', node: 'local-node', request_id: undefined }, 'the destination is named, not sent');

    // Two clicks at once: the second arrives while the first is still being
    // sent. It is not sent, asks nothing, and the page says so.
    const asked = host.confirms.length, sent = commands(host).length;
    const first = buttons(moves, 'Enter maintenance')[0].onClick();
    await buttons(moves, 'Enter maintenance')[0].onClick();
    assert.match(text(root), /Your last click was not sent: another action on this page was still running\. Nothing was changed by that click\. Choose it again\./);
    await first; await host.settle();
    assert.equal(host.confirms.length, asked + 1, 'the second click asked nothing');
    assert.equal(commands(host).length, sent + 1, 'the second click sent nothing');
    assert.equal(host.confirms.at(-1), 'Enter maintenance on nas-a?');

    select(moves, 'Evacuate to').onChange({ target: { value: 'id-nas-b' } }); await host.settle();
    const evacuate = buttons(moves, 'Evacuate eligible workloads from nas-a to nas-b')[0];
    assert.ok(evacuate, 'the button names both servers');
    await evacuate.onClick(); await host.settle();
    assert.ok(!/Your last click was not sent/.test(text(root)), 'the note goes with the next accepted action');
    assert.match(host.confirms.at(-1), /^Evacuate eligible workloads from nas-a to nas-b\?\n\nAny interrupted moves to nas-b resume first\./);
    assert.match(host.confirms.at(-1), /VMs and standalone Docker containers stay on nas-a/);
    assert.deepEqual(commands(host).at(-1), { operation: 'evacuate', destination: 'id-nas-b', node: 'local-node', request_id: undefined });
    assert.ok(!text(card(root, 'nc-workloads')).includes('Evacuate eligible'), 'evacuation is in Moves, not in Workloads');
  } finally { host.close(); }
}
console.log('PASS naming: Moves keeps resuming apart from permanent deletion; resume, deletion, maintenance and evacuation name their servers');

// --- the Server view's shortcut opens Workloads with the server being viewed as source ---
{
  const w = world();
  w.metrics = { observed_at: 1, ready: true, res: 'fine', cursor: 'c', nodes: [
    { node_id: 'local-node', hostname: 'nas-a', local: true, reachable: true, status: 'ok', plugin_version: '0.9.18', last_seen: 1 },
    { node_id: 'id-nas-b', hostname: 'nas-b', local: false, reachable: true, status: 'ok', plugin_version: '0.9.18', last_seen: 1 }] };
  const host = await page(w, () => null, { 'nodecontrol.view': 'node', 'nodecontrol.node': 'id-nas-b' });
  try {
    const { root } = host;
    await buttons(root, 'Workloads in Manage')[0].onClick(); await host.settle();
    const workloads = card(root, 'nc-workloads');
    assert.ok(workloads && shown(workloads), 'Manage opens on Workloads');
    assert.equal(select(workloads, 'Source server').value, 'id-nas-b', 'with the server that was being viewed');
    assert.equal(buttons(rowOf(workloads, 'nas-b', 'web'), 'Stop').length, 1);
  } finally { host.close(); }
}
console.log('PASS naming: the Server view opens Workloads for the server being viewed');
