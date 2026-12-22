// Manage shows one section at a time (sub-tabs). The choice is remembered in
// localStorage only; a section is offered while it has something to show; a
// pairing request, a message or work under way is noticed from any section;
// and an unfinished setup opens on the section where setup happens.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { clicks, find, findAll, text } from './host.mjs';
import { openPage, pin, removalFacts, removalRequests } from './pagehost.mjs';

const row = (hostname, last, state) => ({ node_id: 'id-' + hostname, hostname, endpoint: `10.0.0.${last}:9443`, fingerprint: pin(hostname.at(-1)), plugin_version: '0.9.15',
  heard: '2026-01-02T03:04:05Z', scan: false, clock_differs: false, state });
const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'running' }] } } });
const world = () => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [peer('nas-b', 6)],
    workloads: { status: 'ok', items: [] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 },
      servers: [row('nas-b', 6, 'paired'), row('nas-c', 7, 'not_paired')], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    profiles: [], history: [],
    alerts: { settings: {}, active: [] },
  };
  w.control = args => args[2] === 'history' ? w.history : { maintenance: false, unlocked: false, profiles: w.profiles };
  return w;
};

const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];
const bar = root => find(root, n => n.role === 'group' && n['aria-label'] === 'Manage sections');
const tabs = root => bar(root) ? findAll(bar(root), n => n.type === 'button') : [];
const labels = root => tabs(root).map(n => text(n).replace(/\s+/g, ' ').trim());
const tab = (root, label) => tabs(root).find(n => text(n).trim().startsWith(label));

const shownOn = node => { for (let n = node; n; n = n.parent) if (n.hidden === true) return false; return true; };
// The text a person sees: hidden sections left out.
const seen = node => node.hidden === true ? '' : [node.text, ...node.children.map(seen)].join(' ').replace(/\s+/g, ' ');
const ALL = ['Pairing', 'This server', 'Linked servers', 'Workloads', 'Moves', 'Notifications', 'Tasks'];
// The chosen section, by its name (a tab can also carry a count).
const chosen = root => { const pressed = tabs(root).filter(n => n['aria-pressed'] === true); assert.equal(pressed.length, 1, 'exactly one section is chosen'); return ALL.find(label => text(pressed[0]).trim().startsWith(label)); };
// One phrase that only that section shows.
const MARK = { 'Pairing': 'Servers on this network', 'This server': 'Last updated', 'Linked servers': 'Last seen', 'Workloads': 'Filter workloads',
  'Moves': 'Moves on', 'Notifications': 'Send test notification', 'Tasks': 'No recorded tasks on' };

// --- one section at a time, chosen by its tab, remembered in localStorage only ---
{
  const w = world();
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' } });
  try {
    const { root } = host;
    assert.deepEqual(labels(root), ALL, 'one tab per section, in the order the page had them');
    assert.equal(chosen(root), 'Pairing', 'the first visit opens the first section');
    for (const label of ALL) {
      await tab(root, label).onClick(); await host.refresh();
      assert.equal(chosen(root), label);
      const page = seen(root);
      for (const [section, phrase] of Object.entries(MARK)) {
        assert.equal(page.includes(phrase), section === label, `${label} chosen: "${phrase}" ${section === label ? 'is shown' : 'is hidden'}`);
        assert.ok(text(root).includes(phrase), 'a hidden section stays in the page, so its state and its work are kept');
      }
    }
    assert.equal(host.store.get('nodecontrol.manage'), 'tasks', 'the choice is remembered under the plugin\'s own key');
    assert.equal(globalThis.location, undefined, 'the host\'s address is not touched');
    // The tab bar is a labelled group of toggle buttons, like the Node view's server choice.
    assert.ok(tabs(root).every(n => typeof n['aria-pressed'] === 'boolean'));
    assert.deepEqual(findAll(root, n => n.role === 'tab').map(n => text(n).trim()), ['Cluster', 'Server', 'Activity', 'Manage'], 'the four views are unchanged');
  } finally { host.close(); }
  // The remembered section is opened next time; a value that is no section is ignored.
  for (const [saved, opens] of [['tasks', 'Tasks'], ['controls', 'Moves'], ['../etc', 'Pairing'], ['', 'Pairing']]) {
    const again = await openPage({ replies: world(), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': saved } });
    try { assert.equal(chosen(again.root), opens, `saved "${saved}" opens ${opens}`); } finally { again.close(); }
  }
}

// --- a pairing request is noticed from any section ---
{
  const w = world();
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' } });
  try {
    const { root } = host;
    assert.equal(chosen(root), 'This server');
    assert.ok(!seen(root).includes('wants to pair'));
    assert.equal(text(tab(root, 'Pairing')).trim(), 'Pairing', 'no count while nothing waits');
    w.discovered.requests = [{ id: 'r1', hostname: 'nas-c', endpoint: '10.0.0.7:9443', fingerprint: pin('c'), code: '654 321', state: 'pending', seconds_left: 500 }];
    w.discovered.servers[1].state = 'requested';
    await host.refresh();
    assert.equal(chosen(root), 'This server', 'the page does not jump to another section by itself');
    assert.match(text(tab(root, 'Pairing')), /Pairing\s+1\s+pairing request waiting/, 'the tab counts it, with words for a screen reader');
    const notice = find(root, n => cls(n).includes('nc-notice'));
    assert.ok(notice && shownOn(notice) && notice.role === 'status', 'a notice above the sections says so');
    assert.ok(seen(root).includes('nas-c wants to pair with this server.'));
    assert.ok(!seen(root).includes('654 321'), 'the code itself is in the pairing section');
    await clicks(root, 'Show pairing requests')[0](); await host.refresh();
    assert.equal(chosen(root), 'Pairing');
    assert.ok(seen(root).includes('654 321') && clicks(root, 'Codes match · Approve').length === 1);
    assert.ok(!find(root, n => cls(n).includes('nc-notice')), 'in the pairing section the request itself is the notice');
    // Two requests, and one of ours waiting for approval elsewhere: three things wait.
    w.discovered.requests.push({ id: 'r2', hostname: 'nas-d', endpoint: '10.0.0.8:9443', fingerprint: pin('d'), code: '111 222', state: 'pending', seconds_left: 400 });
    w.discovered.outgoing = [{ id: 'o1', hostname: 'nas-e', endpoint: '10.0.0.9:9443', fingerprint: pin('e'), code: '333 444', state: 'waiting', seconds_left: 300 }];
    await tab(root, 'Workloads').onClick(); await host.refresh();
    assert.match(text(tab(root, 'Pairing')), /\s3\s+pairing requests waiting/);
    assert.ok(seen(root).includes('2 servers want to pair with this server: nas-c, nas-d.'));
    // An approved request no longer waits for this administrator.
    w.discovered.requests = [{ ...w.discovered.requests[0], state: 'approved' }]; w.discovered.outgoing = [];
    await host.refresh();
    assert.equal(text(tab(root, 'Pairing')).trim(), 'Pairing');
    assert.ok(!find(root, n => cls(n).includes('nc-notice')));
  } finally { host.close(); }
}

// --- an action's outcome is shown beside the action, in its own section (OL-060) ---
{
  const w = world();
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers' }, onAdmin: request =>
    request.action === 'removal-review' ? removalFacts(request) : request.action === 'remove' ? { local: true, remote: true } : true });
  try {
    const { root } = host;
    assert.equal(chosen(root), 'Linked servers');
    await clicks(root, 'Remove link')[0](); await host.refresh();
    assert.equal(clicks(root, 'Confirm removal').length, 1);
    await tab(root, 'Notifications').onClick(); await host.refresh();
    assert.equal(clicks(root, 'Confirm removal').length, 0, 'leaving the review drops the pending decision');
    await tab(root, 'Linked servers').onClick(); await host.refresh();
    await clicks(root, 'Remove link')[0](); await host.refresh();
    await clicks(root, 'Confirm removal')[0](); await host.refresh();
    assert.deepEqual(host.sent.slice(-2), removalRequests('b'));
    assert.ok(seen(root).includes('nas-a and nas-b both removed their link.'), 'the outcome of Remove link is visible in Linked servers');
    await tab(root, 'Notifications').onClick(); await host.refresh();
    assert.ok(!seen(root).includes('nas-a and nas-b both removed their link.'), 'not in another section');
    await tab(root, 'Linked servers').onClick(); await host.refresh();
    assert.ok(seen(root).includes('nas-a and nas-b both removed their link.'), 'and still there on coming back');
    assert.equal(findAll(root, n => n.role === 'status' && text(n).includes('nas-a and nas-b both removed their link.')).length, 1, 'it is on the page once');
  } finally { host.close(); }
}

// --- a section is offered only while it has something to show ---
{
  const w = world();
  w.peers = [];
  w.discovered.servers = w.discovered.servers.filter(row => row.state !== 'paired');
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'peers' } });
  try {
    const { root } = host;
    assert.deepEqual(labels(root), ['Pairing', 'This server', 'Workloads', 'Moves', 'Notifications', 'Tasks'], 'no paired server: no Linked servers tab');
    assert.equal(chosen(root), 'Pairing', 'a remembered section that is not there falls back to the first');
    w.peers = [peer('nas-b', 6)];
    await host.refresh();
    assert.ok(labels(root).includes('Linked servers'));
    assert.equal(chosen(root), 'Linked servers', 'and is opened again once it is there: the choice was kept');
    assert.equal(host.store.get('nodecontrol.manage'), 'peers');
  } finally { host.close(); }
}

// --- work under way and errors are marked on their tabs ---
{
  const w = world();
  w.profiles = [{ id: 'p1', name: 'web', kind: 'lxc', phase: 'fenced', destination: 'id-nas-b', owner: false }, { id: 'p2', name: 'db', kind: 'lxc', phase: 'transferred', destination: 'id-nas-b', owner: false }];
  w.history = [{ id: 't1', operation: 'move', state: 'running', progress: 40, updated_at: 1e12 }, { id: 't2', operation: 'stop', state: 'queued', progress: 0, updated_at: 1e12 }, { id: 't3', operation: 'start', state: 'done', progress: 100, updated_at: 1e12 }];
  w.status.warnings = ['The private key file is readable by others.'];
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' } });
  try {
    const { root } = host;
    assert.match(text(tab(root, 'Moves')), /\s1\s+move to finish/, 'a move that is not finished');
    assert.match(text(tab(root, 'Tasks')), /\s2\s+tasks under way/, 'queued and running tasks');
    assert.match(text(tab(root, 'This server')), /\s1\s+warning/);
    assert.equal(text(tab(root, 'Linked servers')).trim(), 'Linked servers');
    w.peers = undefined; // the peer list cannot be read
    await host.refresh();
    const peersTab = tab(root, 'Linked servers');
    assert.ok(peersTab, 'the section stays while it has an error to show');
    assert.ok(find(peersTab, n => cls(n).includes('nc-dot')) && text(peersTab).includes('has a message'), 'a dot, with words for a screen reader');
  } finally { host.close(); }
}

// --- setup unfinished: the Set up this server card comes before the views, whatever was remembered ---
{
  const w = world();
  w.status = { status: 'starting', hostname: 'nas-a', needs_pool_setup: true, resources: { logical_cpus: 4 } };
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'cluster', 'nodecontrol.manage': 'pairing' } });
  try {
    const { root } = host;
    assert.equal(bar(root), undefined, 'only This server has something to show: no section bar');
    const card = find(root, n => cls(n).includes('nc-setup'));
    assert.ok(card && text(card).includes('Set up this server') && text(card).includes('Choose storage'), 'the setup step is in its own card');
    const tablist = find(root, n => n.role === 'tablist');
    const order = findAll(root, n => n === card || n === tablist);
    assert.deepEqual(order, [card, tablist], 'the setup card comes before the view tabs');
    assert.ok(seen(root).includes('Last updated'), 'Manage shows This server, with status and warnings');
  } finally { host.close(); }
  // The agent is not running: one section, so no tab bar at all.
  const down = await openPage({ replies: { status: { status: 'stopped', error: 'the agent is not running' } }, stored: { 'nodecontrol.view': 'manage' } });
  try {
    assert.equal(bar(down.root), undefined);
    assert.ok(seen(down.root).includes('the agent is not running'));
  } finally { down.close(); }
}

// --- layout and scope ---
{
  const source = await readFile(new URL('../src/Plugin.vue', import.meta.url), 'utf8');
  assert.match(source, /\.nc-manage > \[hidden\] \{ display: none !important; \}/, 'hidden sections are really hidden, also where Vuetify sets a display');
  assert.match(source, /\.nc-subtabs \{ display: flex; flex-wrap: wrap;/, 'the tabs wrap on a phone');
  assert.match(source, /\.nc-subtabs button \{ min-height: 44px;/, 'and are thumb-sized');
  for (const gone of ['$router', 'useRouter', 'history.pushState', 'history.replaceState', 'location.hash']) assert.ok(!source.includes(gone), 'the page never uses ' + gone);
}
console.log('PASS Manage sub-tabs: one section at a time, remembered in localStorage, offered while they have content, pairing requests, messages and work under way noticed from any section, setup opens first');
