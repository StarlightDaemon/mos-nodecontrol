// "Servers on this network" (Manage → Pairing) lists the servers not linked
// yet; "Linked servers" lists every saved link once, with what discovery adds,
// and Remove link there names both servers. Every cell is labelled for the
// stacked phone layout.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { clicks, find, findAll, text } from './host.mjs';
import { openPage, pin, removalFacts, removalRequests } from './pagehost.mjs';

const heard = '2026-01-02T03:04:05Z';
const row = (hostname, last, state, extra = {}) => ({ node_id: 'id-' + hostname, hostname, endpoint: `10.0.0.${last}:9443`,
  fingerprint: pin(hostname.at(-1)), plugin_version: '0.9.15', heard, scan: false, clock_differs: false, state, ...extra });
const network = () => ({ cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 3 }, scan: { running: false, found: 0 },
  servers: [row('nas-b', 6, 'paired'), row('nas-c', 7, 'not_paired'), row('nas-d', 8, 'paired'), row('nas-e', 9, 'key_changed')],
  requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false });
const peer = (hostname, last, added) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443`, ...(added ? { added } : {}) }, reachable: true,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
const added = Date.UTC(2026, 0, 1, 12) / 1000;
const replies = () => ({
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  // nas-d was paired by a version that did not record when (no "added").
  peers: [peer('nas-b', 6, added), peer('nas-d', 8)],
  workloads: { status: 'ok', items: [] },
  discovered: network(),
  control: args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] },
  alerts: { settings: {}, active: [] },
});
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];
const table = root => find(root, n => cls(n).includes('nc-servers'));
const linked = root => find(root, n => cls(n).includes('nc-linked'));
const linkedCells = (root, hostname) => findAll(linked(root), n => n.type === 'tr' && n.parent?.type === 'tbody').find(tr => text(tr).includes(hostname)).children.filter(n => n.type === 'td');
const cellsOf = (root, hostname) => findAll(table(root), n => n.type === 'tr' && n.parent?.type === 'tbody').find(tr => text(tr).includes(hostname)).children.filter(n => n.type === 'td');

// --- Servers on this network lists servers not linked yet; Linked servers lists every link once ---
{
  let removed = 0;
  const answers = replies();
  const host = await openPage({ replies: answers, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers' }, onAdmin: request => {
    if (request.action === 'removal-review') return removalFacts(request);
    if (request.action === 'remove') { removed++; return { local: true, remote: true }; }
    return true;
  } });
  try {
    const { root } = host;
    const heads = findAll(table(root), n => n.type === 'th').map(n => text(n).trim());
    assert.deepEqual(heads, ['Server', 'Address', 'Version', 'Key fingerprint', 'Last heard', 'State']);
    assert.deepEqual(findAll(table(root), n => n.type === 'tr' && n.parent?.type === 'tbody').map(tr => text(tr.children[0]).trim()), ['nas-c', 'nas-e'], 'linked servers are not repeated here');
    const c = cellsOf(root, 'nas-c');
    assert.equal(c.length, heads.length, 'one cell per column');
    c.forEach((cell, i) => { if (i) assert.equal(cell['data-label'], heads[i], 'the phone layout labels cell ' + i); });
    assert.equal(text(c[3]).trim(), 'cccccccc…cccc', 'the key is shown in the short form the Activity view uses, never whole');
    assert.ok(!text(table(root)).includes(pin('c')), 'the full key is not in this table');
    assert.equal(text(c[4]).trim(), new Date(heard).toLocaleString(), 'when the server was last heard');
    assert.ok(cls(c.at(-1)).includes('nc-wide'), 'the state and its button take a whole line on a phone');
    assert.equal(clicks(table(root), 'Remove link').length, 0, 'nothing to remove among servers that are not linked');

    // --- Linked servers: one row per link, discovery data added, Remove link names both ends ---
    const lheads = findAll(linked(root), n => n.type === 'th').map(n => text(n).trim());
    assert.deepEqual(lheads, ['Server', 'Status', 'Address', 'Plugin version', 'MOS version', 'Logical CPUs', 'Memory available', 'Pool space available', 'Key fingerprint', 'Linked since', 'Last seen']);
    const b = linkedCells(root, 'nas-b');
    assert.equal(b.length, lheads.length, 'one cell per column');
    b.forEach((cell, i) => { if (i) assert.equal(cell['data-label'], lheads[i], 'the phone layout labels cell ' + i); });
    assert.equal(text(b[2]).trim(), '10.0.0.6:9443');
    assert.equal(text(b[3]).trim(), '0.9.15', 'the plugin version comes from discovery');
    assert.equal(text(b[8]).trim(), 'bbbbbbbb…bbbb');
    assert.ok(!text(linked(root)).includes(pin('b')), 'the full key is not in this table');
    assert.equal(text(b[9]).trim(), new Date(added * 1000).toLocaleString(), 'since when it is linked');
    assert.equal(text(linkedCells(root, 'nas-d')[9]).trim(), '—', 'a link from before the date was recorded shows a dash');
    assert.equal(clicks(linked(root), 'Remove link').length, 2, 'Remove link on each linked server');
    const button = find(b[0], n => typeof n.onClick === 'function');
    assert.equal(button['aria-label'], 'Remove the link between nas-a and nas-b', 'a screen reader hears both servers');

    await clicks(linked(root), 'Remove link')[0](); await host.refresh();
    const panel = find(root, n => n['aria-labelledby'] === 'nc-remove-heading');
    for (const expected of ['Remove the link between nas-a and nas-b?', '10.0.0.6:9443', pin('b'), 'Other links are unaffected']) assert.ok(text(panel).includes(expected), expected);
    await clicks(root, 'Keep link')[0](); await host.refresh();
    assert.deepEqual(host.sent, [removalRequests('b')[0]], 'cancelling sends only the review request');
    assert.equal(removed, 0);
    await clicks(linked(root), 'Remove link')[0](); await host.refresh();
    await clicks(root, 'Confirm removal')[0](); await host.refresh();
    assert.deepEqual(host.sent.slice(-2), removalRequests('b'));
    const note = find(root, n => n.role === 'status' && text(n).includes('nas-a and nas-b both removed their link.'));
    assert.ok(note && find(note.parent, n => n === linked(root)), 'the outcome is beside the action, in the Linked servers card');
    assert.equal(removed, 1);
  } finally { host.close(); }
}

// --- the unreachable case, a refusal, and a link the page could not read from the saved list ---
{
  let mode = 'local-only';
  const answers = replies();
  answers.peers = []; // the peer list could not be read: discovery still says nas-b and nas-d are linked
  const host = await openPage({ replies: answers, stored: { 'nodecontrol.view': 'manage' }, onAdmin: request => {
    if (request.action === 'removal-review') return removalFacts(request, { tasks_incomplete: true });
    if (request.action !== 'remove') return true;
    if (mode === 'refuse') throw 'Only a MOS administrator can remove a link.';
    return { local: true, remote: false };
  } });
  try {
    const { root } = host;
    assert.deepEqual(findAll(linked(root), n => n.type === 'tr' && n.parent?.type === 'tbody').map(tr => text(tr.children[0]).trim().split(' ')[0]), ['nas-b', 'nas-d'], 'listed from discovery, so the link can still be removed');
    assert.match(text(linkedCells(root, 'nas-d')[1]), /Linked \(not in the saved list read just now\)/);
    await clicks(linked(root), 'Remove link')[1](); await host.refresh();
    assert.ok(text(root).includes('Remove the link between nas-a and nas-d?'));
    assert.ok(text(root).includes(pin('d')));
    assert.ok(text(root).includes('Some workloads or tasks could not be checked.'));
    await clicks(root, 'Confirm removal')[0](); await host.refresh();
    assert.deepEqual(host.sent, removalRequests('d'));
    assert.ok(text(root).includes('Confirmation from nas-d is pending. Open Manage → Linked servers on nas-d'), 'a partial removal explains how to finish');
    mode = 'refuse';
    await clicks(linked(root), 'Remove link')[0](); await host.refresh();
    await clicks(root, 'Confirm removal')[0](); await host.refresh();
    assert.ok(text(root).includes('Only a MOS administrator can remove a link.'), 'a refusal by the agent is shown as it is');
  } finally { host.close(); }
}

// --- hidden where the other action buttons are hidden: the plain-HTTP page ---
{
  const w = replies();
  w.discovered.requests = [{ id:'incoming', state:'pending', code:'908 567', seconds_left:60 }];
  w.discovered.events = [{ message:'private pairing event' }];
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' }, http: true });
  try {
    assert.deepEqual(host.queries.filter(q => q.startsWith('discovered')), ['discovered servers']);
    assert.doesNotMatch(text(host.root), /908 567|private pairing event|Pairing is unlocked/);
    assert.ok(text(host.root).includes('Open over HTTPS'));
    assert.ok(text(table(host.root)).includes('Not linked'), 'the list itself is still shown');
    assert.ok(text(linked(host.root)).includes('nas-b'), 'and so are the links');
    for (const label of ['Remove link', 'Pair', 'Lock pairing']) assert.equal(clicks(host.root, label).length, 0, label + ' is hidden over plain HTTP');
  } finally { host.close(); }
}

// --- the table becomes a table only when it has room for seven columns ---
{
  const css = await readFile(new URL('../src/stack.css', import.meta.url), 'utf8');
  assert.match(css, /@container nc-table \(min-width: 50rem\) \{\s*\.v-table\.nc-stack:is\(\.nc-many, \.nc-servers\) :deep\(table\) \{ display: table; \}/, 'seven columns wait for 50rem of the table\'s own width');
  assert.match(css, /\.v-table\.nc-stack:not\(\.nc-many, \.nc-servers\) :deep\(table\)/, 'and stay stacked at 34rem');
}
console.log('PASS servers tables: unlinked servers under Pairing, one Linked servers table with discovery data, Remove link names both ends, partial removal, hidden over HTTP, labelled for the phone layout');
