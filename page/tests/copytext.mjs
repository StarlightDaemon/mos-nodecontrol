// The page as text (OL-055): the text form of buttons, states, tables,
// drawings and fields; what is never written (hidden sections, passwords,
// full keys); the Copy report button on every view, whose text holds what
// the view holds and nothing else; and copying a selection made in the page.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { reportText, selectionPart, shortenKeys, textOf } from '../src/copytext.js';
import { T0, answer, legacy, local, offline, series } from './fixtures.mjs';
import { clicks, find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

// --- the text form, on small hand-made trees (the shape the test renderer and a browser both give) ---
const el = (type, props = {}, ...children) => {
  const node = { type, tagName: type.startsWith('#') ? undefined : type.toUpperCase(), children: children.map(c => typeof c === 'string' ? { type: '#text', text: c, children: [] } : c), ...props };
  node.children.forEach(c => { c.parent = node; });
  return node;
};
{
  const tree = el('div', {},
    el('h2', {}, 'Title'),
    el('p', {}, 'State: ', el('strong', {}, 'locked'), ' ', el('button', { class: 'v-btn' }, 'Unlock pairing')),
    el('button', { 'aria-pressed': true }, 'Cluster'), el('button', { 'aria-pressed': false }, 'Node'), el('button', { role: 'tab', 'aria-selected': true }, 'Manage'),
    el('button', { disabled: true }, 'Pair'), el('button', { 'aria-label': 'Open nas-b' }),
    el('div', { hidden: true }, 'a hidden section'), el('span', { 'aria-hidden': 'true' }, 'decoration'), el('div', { 'data-nc-nocopy': '' }, 'the report bar'),
    el('i', { class: 'mdi v-icon' }, 'mdi-refresh'),
    el('div', { role: 'img', 'aria-label': 'CPU history' }, el('svg', {}, el('path', {}))),
    el('details', {}, el('summary', {}, 'Pair by address'), el('p', {}, 'closed content')),
    el('details', { open: true }, el('summary', {}, 'Change address'), el('p', {}, 'open content')),
    el('table', {}, el('thead', {}, el('tr', {}, el('th', {}, 'Server'), el('th', {}, 'State'))),
      el('tbody', {}, el('tr', {}, el('td', { class: 'nc-lead' }, 'nas-b'), el('td', { 'data-label': 'State' }, 'Paired ', el('button', {}, 'Remove')), el('td', { 'data-label': 'Key' })))),
    el('table', {}, el('tbody', {}, el('tr', {}, el('td', {}, 'Node ID'), el('td', {}, el('code', {}, 'abc'))))),
    el('ul', {}, el('li', {}, 'first'), el('li', {}, 'second')),
    el('dl', {}, el('dt', {}, 'Kernel'), el('dd', {}, '6.12')),
    el('label', {}, 'Address ', el('input', { type: 'text', value: '10.0.0.7' })), el('label', {}, 'Empty ', el('input', { type: 'text', value: '' })),
    el('label', {}, el('input', { type: 'checkbox', checked: true }), 'Watch'), el('label', {}, el('input', { type: 'checkbox', checked: false }), 'Ignore'),
    el('input', { type: 'password', value: 'secret-value' }), el('input', { type: 'hidden', value: 'secret-token' }), el('textarea', {}, 'typed text'),
    el('select', { value: 'b' }, el('option', { value: 'a' }, 'Automatic'), el('option', { value: 'b' }, 'Always this server')),
    el('script', {}, 'code'), el('style', {}, 'rules'));
  const out = textOf(tree);
  assert.deepEqual(out.split('\n'), [
    'Title',
    'State: locked [Unlock pairing]',
    '[Cluster: selected] [Node] [Manage: selected] [Pair: not available] [Open nas-b]',
    '(CPU history)',
    'Pair by address',
    'Change address',
    'open content',
    'nas-b · State: Paired [Remove] · Key: —',
    'Node ID · abc',
    '- first',
    '- second',
    'Kernel: 6.12',
    'Address 10.0.0.7 Empty (empty) [x] Watch [ ] Ignore Always this server',
  ]);
  for (const never of ['hidden section', 'decoration', 'report bar', 'mdi-refresh', 'closed content', 'secret', 'typed text', 'Automatic', 'code', 'rules', 'Server · State']) assert.ok(!out.includes(never), 'not written: ' + never);
}
// A server card that is one big button: one line per row, one per small fact, no line for its small drawing.
{
  const card = el('button', { 'aria-label': 'Open nas-a' },
    el('span', { class: 'nc-head' }, el('strong', {}, 'nas-a'), el('small', {}, 'this server'), el('span', { class: 'nc-chip' }, 'Online')),
    el('span', { class: 'nc-row' }, el('span', {}, 'CPU'), el('span', { class: 'nc-spark' }, el('div', { role: 'img', 'aria-label': 'History chart' }, el('svg', {}))), el('b', {}, '38 %')),
    el('span', { class: 'nc-row' }, el('span', {}, 'Memory'), el('span', { class: 'nc-bar' }, el('i', {})), el('b', {}, '25 %')),
    el('span', { class: 'nc-facts' }, el('span', {}, el('small', {}, 'Uptime'), '3 d 2 h'), el('span', {}, el('small', {}, 'Workloads'), '4')));
  assert.deepEqual(textOf(el('div', {}, card)).split('\n'), ['[Open nas-a]', 'nas-a this server Online', 'CPU 38 %', 'Memory 25 %', 'Uptime: 3 d 2 h', 'Workloads: 4']);
}
// A key is never written whole.
assert.equal(shortenKeys(`key ${pin('a')} and ${'0123456789abcdef'.repeat(4)}.`), 'key aaaaaaaa…aaaa and 01234567…cdef.');
assert.equal(shortenKeys('00000000-0000-4000-8000-00000000000a stays'), '00000000-0000-4000-8000-00000000000a stays', 'a node ID is not a key');

// --- a selection: only what is in it, cut where the selection cuts ---
{
  const a = el('#text'), b = el('#text'), c = el('#text');
  Object.assign(a, { text: 'Pairing is locked. ' }); Object.assign(b, { text: 'Unlock pairing' }); Object.assign(c, { text: 'Servers on this network' });
  const button = el('button', { class: 'v-btn' }, b), first = el('p', {}, a, button), second = el('h4', {}, c), outside = el('p', {}, 'not selected');
  const root = el('div', {}, first, second, outside);
  const inside = node => { for (let n = node; n; n = n.parent) if (n === root) return true; return false; };
  root.contains = inside;
  const picked = new Set([first, a, button, b, second, c]);
  const selection = { isCollapsed: false, rangeCount: 1, containsNode: node => picked.has(node),
    getRangeAt: () => ({ commonAncestorContainer: root, startContainer: a, startOffset: 11, endContainer: c, endOffset: 7 }) };
  assert.equal(textOf(root, selectionPart(root, selection)), 'locked. [Unlock pairing]\nServers', 'the button\'s name is in the copy, in its place');
  assert.equal(selectionPart(root, { ...selection, isCollapsed: true }), null, 'no selection: the browser copies as usual');
  assert.equal(selectionPart(root, { ...selection, getRangeAt: () => ({ commonAncestorContainer: el('body') }) }), null, 'a selection that reaches outside the plugin is left to the browser');
  assert.equal(selectionPart(root, null), null);
}

// --- Copy report on every view of the real page ---
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];
const squash = s => s.replace(/\s+/g, ' ').trim();
// Every piece of text a person sees on the page (hidden sections, closed details, icons and the report bar left out).
const visibleTexts = (node, found = []) => {
  if (node['data-nc-private'] === '' || node['data-nc-private'] === true || node.hidden === true || node['aria-hidden'] === 'true' || node['data-nc-nocopy'] !== undefined || cls(node).includes('v-icon') || ['svg', 'thead', 'option', 'textarea'].includes(node.type)) return found;
  if (node.type === 'details' && node.open !== true) { node.children.filter(c => c.type === 'summary').forEach(c => visibleTexts(c, found)); return found; }
  if (typeof node.text === 'string' && squash(node.text)) found.push(squash(node.text));
  node.children.forEach(child => visibleTexts(child, found));
  return found;
};
const keyB = pin('b');
const world = () => ({
  status: { status: 'ok', hostname: 'nas-a', plugin_version: '0.9.15', mos_version: '0.6.4-stable', mos_compatible: true, cluster_address: '10.0.0.5:9443', node_id: local().node_id, public_key_fingerprint: pin('a'),
    uptime_seconds: 4000, resources: { logical_cpus: 4, load_1m: 0.5, memory_available_bytes: 2 ** 33, memory_total_bytes: 2 ** 34 }, pool: { name: 'tank', state: 'mounted', space: { available_bytes: 2 ** 38, total_bytes: 2 ** 39 } },
    warnings: ['The private key file is readable by others.'] },
  peers: [{ peer: { node_id: offline().node_id, fingerprint: keyB, endpoint: '10.0.0.6:9443', added: T0 }, reachable: true, last_seen: T0 * 1000,
    node: { hostname: 'nas-b', status: 'ok', mos_version: '0.6.4-stable', resources: { logical_cpus: 8 }, workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'running' }] } } }],
  workloads: { status: 'ok', items: [{ kind: 'docker', name: 'frontend', state: 'running', compose: 'project' }] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, accept_introductions: true, pairing_locked: false,
    servers: [{ node_id: offline().node_id, hostname: 'nas-b', endpoint: '10.0.0.6:9443', fingerprint: keyB, plugin_version: '0.9.15', heard: '2026-01-02T03:04:05Z', state: 'paired' },
      { node_id: 'x', hostname: 'nas-e', endpoint: '10.0.0.9:9443', fingerprint: pin('e'), plugin_version: '0.9.15', heard: '2026-01-02T03:04:05Z', state: 'requested' }],
    requests: [{ id: 'r1', hostname: 'nas-e', endpoint: '10.0.0.9:9443', fingerprint: pin('e'), code: '654 321', state: 'pending', seconds_left: 500 }], outgoing: [],
    events: [{ time: '2026-01-01T00:00:00Z', kind: 'requested', message: 'nas-e asked to pair with this server.' }] },
  control: args => args[2] === 'history' ? [{ id: 't1', operation: 'move', state: 'done', progress: 100, updated_at: T0 * 1000 }]
    : { maintenance: false, unlocked: false, profiles: [{ id: 'p1', name: 'web', kind: 'lxc', phase: 'fenced', destination: offline().node_id, owner: false }] },
  alerts: { settings: { version: 1, peers: true, send: 'auto', pool_percent: 80, cpu_temp_c: 0, memory_percent: 0, pool_missing: false }, active: [], sender: true, watching: 1 },
  metrics: args => { const res = args[args.indexOf('--res') + 1] || 'fine';
    const withHistory = n => ({ ...n, history: { [res]: series(res, 1, 30) } });
    return answer([withHistory(local()), offline(), legacy()], res); },
  activity: { cursor: 'c1', nodes: [{ node_id: local().node_id, hostname: 'nas-a', local: true, reachable: true, supported: true, full: true, persistent: true,
    entries: [{ seq: 1, time: '2026-01-02T10:00:00Z', kind: 'pairing-requested', actor: 'administrator', subject: keyB, detail: '' }] }] },
});
const token = 'fixture.' + Buffer.from(JSON.stringify({ id: 7, username: 'fixture-admin' })).toString('base64url') + '.fixture';
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };

async function reportOf(host, clipboard) {
  clipboard.length = 0;
  await clicks(host.root, 'Copy this view')[0](); await host.settle();
  assert.equal(clipboard.length, 1, 'one click, one copy');
  return clipboard[0];
}
{
  const clipboard = [];
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { clipboard: { writeText: async value => { clipboard.push(value); } } } });
  const host = await openPage({ replies: world(), stored: { 'nodecontrol.view': 'cluster' } });
  try {
    const { root } = host;
    const main = label => find(root, n => n.role === 'tab' && text(n).trim() === label);
    const section = label => findAll(find(root, n => n['aria-label'] === 'Manage sections'), n => n.type === 'button').find(n => text(n).trim().startsWith(label));
    const views = [['Cluster'], ['Server'], ['Activity'], ['Manage', 'Pairing'], ['Manage', 'This server'], ['Manage', 'Linked servers'], ['Manage', 'Workloads'],
      ['Manage', 'Moves'], ['Manage', 'Notifications'], ['Manage', 'Tasks']];
    const seenPhrases = {};
    for (const [view, part] of views) {
      await main(view).onClick(); await host.settle();
      if (part) { await section(part).onClick(); await host.settle(); }
      const name = [view, part].filter(Boolean).join(' · ');
      assert.equal(clicks(root, 'Copy this view').length, 1, name + ': the button is at the top of the view');
      const report = await reportOf(host, clipboard);
      const lines = report.split('\n');
      assert.deepEqual(lines.slice(0, 4), ['MOS NodeControl report', 'View: ' + name, 'Server: nas-a', 'MOS NodeControl 0.9.15 · MOS 0.6.4-stable'], name + ': the heading says which view, which server and which versions');
      assert.match(lines[4], /^Time: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/);
      assert.equal(lines[5], '----');
      // The report holds what the view holds: every piece of text on the screen is in it.
      const flat = squash(report);
      const shown = visibleTexts(root);
      if (process.env.NC_SHOW_REPORT) console.log(report);
      assert.ok(shown.length > 12, name + ': the view shows something');
      for (const piece of shown) assert.ok(flat.includes(squash(shortenKeys(piece))), `${name}: the report is missing "${piece}"`);
      // And nothing else: no session, no full key, nothing from a section that is not on the screen.
      assert.ok(!report.includes(token) && !report.includes('fixture-admin') && !/authToken|Bearer/.test(report), name + ': no session data');
      assert.ok(!/[0-9a-f]{64}/.test(report), name + ': no full key');
      assert.ok(!report.includes('Copy this view') && !report.includes('View copied'), name + ': the report bar is not part of the report');
      seenPhrases[name] = report;
      assert.match(text(find(root, n => n['data-nc-nocopy'] !== undefined)), /View copied \(\d+ lines\)\. Review private details before sharing\./);
    }
    // States and action names are in the text.
    assert.match(seenPhrases.Cluster, /\[Cluster: selected\] \[Server\] \[Activity\] \[Manage\]/);
    assert.match(seenPhrases.Cluster, /\(.*history.*\)|newest/i, 'a chart is written in words');
    assert.match(seenPhrases['Manage · Pairing'], /\[Pairing 1 pairing request waiting: selected\]/);
    assert.match(seenPhrases['Manage · Linked servers'], /nas-b \S+ \[Remove link\] · Status: Healthy · Address: 10\.0\.0\.6:9443 · Plugin version: 0\.9\.15 · .* · Key fingerprint: bbbbbbbb…bbbb · Linked since: .+ · Last seen: .+/);
    assert.ok(!seenPhrases['Manage · Pairing'].includes('Remove link'), 'a linked server is listed under Linked servers, not under Servers on this network');
    assert.match(seenPhrases['Manage · Pairing'], /nas-e \(10\.0\.0\.9:9443\) wants to pair · code \[hidden\]/);
    assert.ok(!seenPhrases['Manage · Pairing'].includes('654 321'));
    assert.match(seenPhrases['Manage · Pairing'], /\[Codes match · Approve\] \[Decline\]/);
    assert.match(seenPhrases['Manage · This server'], /Key fingerprint · aaaaaaaa…aaaa/, 'this server\'s key in the short form');
    assert.match(seenPhrases['Manage · This server'], /- The private key file is readable by others\./);
    assert.match(seenPhrases['Manage · Moves'], /Workload controls locked on/);
    assert.match(seenPhrases['Manage · Notifications'], /\[x\] Tell me when a linked server stops answering/);
    // One section's report does not carry another section's content.
    assert.ok(!seenPhrases['Manage · This server'].includes('654 321') && !seenPhrases['Manage · Tasks'].includes('Servers on this network'));
    assert.ok(!seenPhrases.Cluster.includes('Servers on this network'));

    // Copying a selection made inside the page: the same text form goes to the clipboard.
    const sectionNow = find(root, n => cls(n).includes('nc-subtabs'));
    const picked = new Set(); (function all(n) { picked.add(n); n.children.forEach(all); })(sectionNow);
    const pageEl = find(root, n => cls(n).includes('nc-page'));
    pageEl.contains = node => { for (let n = node; n; n = n.parent) if (n === pageEl) return true; return false; };
    globalThis.getSelection = () => ({ isCollapsed: false, rangeCount: 1, getRangeAt: () => ({ commonAncestorContainer: sectionNow, startContainer: null, endContainer: null }),
      // As in a browser: a node that holds part of the selection counts as partly contained.
      containsNode: node => picked.has(node) || [...picked].some(p => { for (let n = p.parent; n; n = n.parent) if (n === node) return true; return false; }) });
    const copied = {}; let prevented = 0;
    pageEl.onCopy({ clipboardData: { setData: (type, value) => { copied[type] = value; } }, preventDefault: () => { prevented++; } });
    assert.match(copied['text/plain'], /^\[Pairing 1 pairing request waiting\] \[This server 1 warning\] .*\[Tasks: selected\]$/);
    assert.equal(prevented, 1);
    globalThis.getSelection = () => ({ isCollapsed: true, rangeCount: 1 });
    pageEl.onCopy({ clipboardData: { setData: () => { throw new Error('must not be called'); } }, preventDefault: () => { prevented++; } });
    assert.equal(prevented, 1, 'with nothing selected in the page, copying is left alone');
  } finally { host.close(); delete globalThis.getSelection; }
}

// --- where the browser does not allow copying (plain HTTP), the text is shown to copy by hand ---
{
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: {} });
  const host = await openPage({ replies: world(), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'node' }, http: true });
  try {
    await clicks(host.root, 'Copy this view')[0](); await host.settle();
    const bar = find(host.root, n => n['data-nc-nocopy'] !== undefined);
    assert.ok(text(bar).includes('This browser did not allow copying here. Select the text below and copy it.'));
    const box = find(bar, n => n.type === 'textarea');
    assert.ok(box && box.readonly !== undefined && box.value.startsWith('MOS NodeControl report\nView: Manage · This server\nServer: nas-a\n'));
    assert.ok(!/[0-9a-f]{64}/.test(box.value));
  } finally { host.close(); delete globalThis.navigator; }
}

// --- select-all: button names are selectable text inside the plugin, and a chart has words ---
{
  const page = await readFile(new URL('../src/Plugin.vue', import.meta.url), 'utf8');
  assert.match(page, /\.nc-page :deep\(\.v-btn\), \.nc-page :deep\(\.v-btn__content\), \.nc-page :deep\(\.v-chip\), \.nc-page :deep\(button\), \.nc-page :deep\(summary\) \{ -webkit-user-select: text; user-select: text; \}/);
  const chart = await readFile(new URL('../src/LineChart.vue', import.meta.url), 'utf8');
  assert.match(chart, /<p v-if="!spark && summary" class="nc-words">/, 'the chart\'s words are text on the page (not shown, but read and copied)');
  assert.ok(!/aria-hidden[^>]*class="nc-words"|class="nc-words"[^>]*aria-hidden/.test(chart), 'and a screen reader gets them too');
  const text = await readFile(new URL('../src/copytext.js', import.meta.url), 'utf8');
  for (const never of ['localStorage', 'authToken', 'fetch(', 'sessionStorage', 'cookie']) assert.ok(!text.includes(never), 'the text form never reads ' + never);
}
console.log('PASS page as text: buttons, states, tables, drawings and fields in words; hidden, secret and full-key text left out; Copy report on every view holds what the view holds; selection copy; fallback without clipboard');
