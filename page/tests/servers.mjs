// "Servers on this network" (Manage): a paired server's row has a Remove
// button that runs exactly what Remove link under Paired nodes runs, the
// table shows the key, when the server was last heard and since when it is
// paired, and every cell is labelled for the stacked phone layout.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { clicks, find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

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
const cellsOf = (root, hostname) => findAll(table(root), n => n.type === 'tr' && n.parent?.type === 'tbody').find(tr => text(tr).includes(hostname)).children.filter(n => n.type === 'td');

// --- the columns ---
{
  let removed = 0;
  const answers = replies();
  const host = await openPage({ replies: answers, stored: { 'nodecontrol.view': 'manage' }, onAdmin: request => { if (request.action === 'remove') { removed++; return { remote: true }; } return true; } });
  try {
    const { root } = host;
    const heads = findAll(table(root), n => n.type === 'th').map(n => text(n).trim());
    assert.deepEqual(heads, ['Server', 'Address', 'Version', 'Key fingerprint', 'Last heard', 'Linked since', 'State']);
    const b = cellsOf(root, 'nas-b');
    assert.equal(b.length, heads.length, 'one cell per column');
    b.forEach((cell, i) => { if (i) assert.equal(cell['data-label'], heads[i], 'the phone layout labels cell ' + i); });
    assert.equal(text(b[3]).trim(), 'bbbbbbbb…bbbb', 'the key is shown in the short form the Activity view uses, never whole');
    assert.ok(!text(table(root)).includes(pin('b')), 'the full key is not in this table');
    assert.equal(text(b[4]).trim(), new Date(heard).toLocaleString(), 'when the server was last heard');
    assert.equal(text(b[5]).trim(), new Date(added * 1000).toLocaleString(), 'since when it is paired');
    assert.equal(text(cellsOf(root, 'nas-d')[5]).trim(), '—', 'a link from before the date was recorded shows a dash');
    assert.equal(text(cellsOf(root, 'nas-c')[5]).trim(), '—', 'an unpaired server has no pairing date');
    assert.ok(cls(b.at(-1)).includes('nc-wide'), 'the state and its button take a whole line on a phone');

    // --- Remove: only on paired rows, after the state ---
    assert.equal(clicks(table(root), 'Remove link').length, 2, 'Remove link is offered on the two linked rows only');
    assert.match(text(b.at(-1)), /^\s*Linked\s+Remove link\s*$/, 'Remove comes after the state');
    assert.ok(!text(cellsOf(root, 'nas-c').at(-1)).includes('Remove') && !text(cellsOf(root, 'nas-e').at(-1)).includes('Remove'));
    const button = find(b.at(-1), n => typeof n.onClick === 'function');
    assert.equal(button['aria-label'], 'Remove the link between nas-a and nas-b', 'a screen reader hears which server');

    // It runs what Remove link runs: same question, same sealed action, same message.
    host.confirm = false;
    await clicks(table(root), 'Remove link')[0](); await host.refresh();
    assert.deepEqual(host.confirms, ['Remove the link between nas-a and nas-b?\n\nAddress 10.0.0.6:9443 · key fingerprint bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n\nOther links are unaffected. nas-b is asked to remove its entry too.']);
    assert.equal(host.sent.length, 0, 'answering No sends nothing');
    host.confirm = true;
    await clicks(table(root), 'Remove link')[0](); await host.refresh();
    assert.deepEqual(host.sent, [{ action: 'remove', pin: pin('b') }], 'the administrator action Remove link sends, sealed with the MOS session');
    assert.ok(text(root).includes('nas-a and nas-b both removed their link.'));
    const viaTable = { confirm: host.confirms.at(-1), sent: host.sent.at(-1) };
    host.sent.length = 0;
    const inTable = clicks(table(root), 'Remove link');
    await clicks(root, 'Remove link').filter(f => !inTable.includes(f))[0](); await host.refresh();
    assert.deepEqual({ confirm: host.confirms.at(-1), sent: host.sent.at(-1) }, viaTable, 'Remove link under Linked servers asks and sends the same');
    assert.equal(removed, 2);
  } finally { host.close(); }
}

// --- the unreachable case, a refusal, and a row whose registry entry the page has not read ---
{
  let mode = 'local-only';
  const answers = replies();
  answers.peers = []; // the peer list could not be read: Remove still knows the key and address from the row
  const host = await openPage({ replies: answers, stored: { 'nodecontrol.view': 'manage' }, onAdmin: request => {
    if (request.action !== 'remove') return true;
    if (mode === 'refuse') throw 'Only a MOS administrator can remove a link.';
    return { remote: false };
  } });
  try {
    const { root } = host;
    assert.equal(clicks(root, 'Remove link').length, clicks(table(root), 'Remove link').length, 'no Linked servers card without a peer list');
    await clicks(table(root), 'Remove link')[1](); await host.refresh();
    assert.deepEqual(host.sent, [{ action: 'remove', pin: pin('d') }]);
    assert.deepEqual(host.confirms, ['Remove the link between nas-a and nas-d?\n\nAddress 10.0.0.8:9443 · key fingerprint dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd\n\nOther links are unaffected. nas-d is asked to remove its entry too.']);
    assert.ok(text(root).includes('nas-a removed its link to nas-d. nas-d did not answer: remove its remaining entry on nas-d (Manage → Linked servers) when it answers again.'));
    mode = 'refuse';
    await clicks(table(root), 'Remove link')[0](); await host.refresh();
    assert.ok(text(root).includes('Only a MOS administrator can remove a link.'), 'a refusal by the agent is shown as it is');
  } finally { host.close(); }
}

// --- hidden where the other action buttons are hidden: the plain-HTTP page ---
{
  const host = await openPage({ replies: replies(), stored: { 'nodecontrol.view': 'manage' }, http: true });
  try {
    assert.ok(text(host.root).includes('Open over HTTPS'));
    assert.ok(text(table(host.root)).includes('Linked'), 'the list itself is still shown');
    for (const label of ['Remove', 'Remove link', 'Pair', 'Lock pairing']) assert.equal(clicks(host.root, label).length, 0, label + ' is hidden over plain HTTP');
  } finally { host.close(); }
}

// --- the table becomes a table only when it has room for seven columns ---
{
  const css = await readFile(new URL('../src/stack.css', import.meta.url), 'utf8');
  assert.match(css, /@container nc-table \(min-width: 50rem\) \{\s*\.v-table\.nc-stack:is\(\.nc-many, \.nc-servers\) :deep\(table\) \{ display: table; \}/, 'seven columns wait for 50rem of the table\'s own width');
  assert.match(css, /\.v-table\.nc-stack:not\(\.nc-many, \.nc-servers\) :deep\(table\)/, 'and stay stacked at 34rem');
}
console.log('PASS servers table: Remove on paired rows runs Remove link (confirmation, sealed action, messages), hidden over HTTP, key, last heard and paired since, labelled for the phone layout');
