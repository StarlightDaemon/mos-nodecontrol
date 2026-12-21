// The mobile-first pass: the chart's tooltip opens on a tap and closes on a
// second tap or a tap elsewhere (a phone has no hover); wide tables carry the
// labels their stacked phone form shows; the Dashboard card writes its
// figures out; and the layout is sized by container queries scoped to the
// plugin, never by the browser window or the host page.
import assert from 'node:assert/strict';
import { readFile, readdir } from 'node:fs/promises';
import { T0, legacy, local, offline } from './fixtures.mjs';
import { find, findAll, load, mount, settle, text } from './host.mjs';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const src = name => readFile(new URL('../src/' + name, import.meta.url), 'utf8');
const cls = node => typeof node.class === 'string' ? node.class.split(/\s+/) : [];
const tipOf = root => find(root, n => cls(n).includes('tip'));

// A document that records its listeners, so "tap elsewhere" can be played.
const listeners = new Map();
globalThis.document = {
  visibilityState: 'visible',
  addEventListener(type, fn) { listeners.set(type, [...(listeners.get(type) || []), fn]); },
  removeEventListener(type, fn) { listeners.set(type, (listeners.get(type) || []).filter(f => f !== fn)); },
};
const pointerdown = target => (listeners.get('pointerdown') || []).forEach(fn => fn({ target }));

// --- the chart: tap to show, tap again or elsewhere to close ---
{
  const { component: Chart } = await load('LineChart.vue');
  const points = Array.from({ length: 61 }, (_, i) => ({ t: T0 - 3600 + i * 60, v: i }));
  const { app, root } = mount(Chart, { props: { series: [{ name: 'nas-a', color: '#000', points }], seconds: 3600, end: T0, gap: 120, format: v => v + ' %' } });
  const plot = find(root, n => n.role === 'img');
  plot.contains = node => node === plot;
  const at = clientX => ({ currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 100 }) }, clientX });
  assert.equal(typeof plot.onClick, 'function', 'the plot answers a tap');
  assert.equal(plot.onTouchstart, undefined, 'a touch no longer opens a tooltip that nothing closes');

  plot.onClick(at(100)); await settle();
  assert.ok(tipOf(root), 'a tap opens the tooltip');
  assert.match(text(tipOf(root)), /nas-a · 60 %/, 'it names the server and gives the value');
  assert.equal((listeners.get('pointerdown') || []).length, 1, 'while open it listens for a tap elsewhere');

  // The mouse events a phone sends with a tap do not move or close it.
  plot.onMousemove(at(0)); plot.onMouseleave(); await settle();
  assert.match(text(tipOf(root)), /nas-a · 60 %/, 'a tapped tooltip stays put');

  plot.onClick(at(100)); await settle();
  assert.equal(tipOf(root), undefined, 'a second tap on the chart closes it');
  assert.equal((listeners.get('pointerdown') || []).length, 0, 'and stops listening');

  plot.onClick(at(50)); await settle();
  assert.match(text(tipOf(root)), /nas-a · 30 %/, 'a tap elsewhere on the time axis shows that time');
  pointerdown(plot); await settle();
  assert.ok(tipOf(root), 'touching the chart itself does not count as elsewhere');
  pointerdown({ type: 'button' }); await settle();
  assert.equal(tipOf(root), undefined, 'a tap anywhere else closes it');
  assert.equal((listeners.get('pointerdown') || []).length, 0);

  // A mouse still works as before: it follows the pointer and goes on leave.
  plot.onMousemove(at(50)); await settle();
  assert.match(text(tipOf(root)), /nas-a · 30 %/);
  plot.onMouseleave(); await settle();
  assert.equal(tipOf(root), undefined);

  // Unmounting with the tooltip open leaves no listener behind.
  plot.onClick(at(10)); await settle();
  app.unmount();
  assert.equal((listeners.get('pointerdown') || []).length, 0, 'unmount removes the listener');
}
{
  // A sparkline sits inside a server card that is itself a button: a tap on
  // it must open the card, not a tooltip.
  const { component: Chart } = await load('LineChart.vue');
  const { app, root } = mount(Chart, { props: { spark: true, series: [{ name: 'nas-a', color: '#000', points: [{ t: T0, v: 5 }] }], seconds: 3600, end: T0 } });
  const plot = find(root, n => n.role === 'img');
  plot.onClick({ currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 100 }) }, clientX: 50 }); await settle();
  assert.equal((listeners.get('pointerdown') || []).length, 0, 'a sparkline ignores taps');
  app.unmount();
}

// --- the stacked table form: every value cell carries its column's name ---
// In the phone form the header row is hidden and each value shows its label
// from data-label, so the label must match the header of that column.
const checkTables = (root, where) => {
  const tables = findAll(root, n => cls(n).includes('nc-stack'));
  for (const table of tables) {
    const heads = findAll(table, n => n.type === 'th').map(n => text(n).trim());
    assert.ok(heads.length, `${where}: a stacked table keeps its header row for wide screens`);
    for (const row of findAll(table, n => n.type === 'tr' && n.parent?.type === 'tbody')) {
      const cells = row.children.filter(n => n.type === 'td');
      assert.equal(cells.length, heads.length, `${where}: one cell per column`);
      cells.forEach((cell, i) => {
        if (cls(cell).includes('nc-lead')) return; // the row's name, shown bold without a label
        assert.equal(cell['data-label'], heads[i], `${where}: cell ${i + 1} is labelled ${heads[i]}`);
      });
    }
  }
  return tables.length;
};
{
  const ids = { a: local().node_id, b: offline().node_id, c: legacy().node_id };
  const pin = l => l.repeat(64);
  const replies = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: ids.a, public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [{ peer: { node_id: ids.b, fingerprint: pin('b'), endpoint: '10.0.0.6:9443' }, reachable: true, last_seen: T0 * 1000,
      node: { hostname: 'nas-b', status: 'ok', resources: {}, workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'running' }] } } }],
    workloads: { status: 'ok', items: [{ kind: 'docker', name: 'frontend', state: 'running', compose: 'project' }] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, accept_introductions: true,
      servers: [{ node_id: 'x', hostname: 'nas-e', endpoint: '10.0.0.9:9443', fingerprint: pin('e'), plugin_version: '0.9.15', state: 'not_paired' }],
      requests: [], outgoing: [], events: [] },
    alerts: { settings: {}, active: [] },
  };
  const stored = new Map([['authToken', 'fixture.token'], ['nodecontrol.view', 'manage']]);
  globalThis.localStorage = { getItem: k => stored.get(k) ?? null, setItem: (k, v) => stored.set(k, v) };
  globalThis.setInterval = () => 1; globalThis.clearInterval = () => {};
  const realTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, ms) => ms >= 2000 ? 0 : realTimeout(fn, 0);
  globalThis.fetch = async (_path, opts) => {
    const { args } = JSON.parse(opts.body);
    let result = replies[args[0]];
    if (args[0] === 'control') result = args[2] === 'history'
      ? [{ id: 't1', operation: 'move', state: 'done', progress: 100, updated_at: T0 * 1000 }]
      : { maintenance: false, unlocked: false, profiles: [] };
    if (args[0] === 'metrics') result = { observed_at: T0, ready: true, res: 'fine', cursor: 'c', nodes: [local(), offline(), legacy()] };
    return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result ?? {}) }) };
  };
  const { component: Page } = await load('Plugin.vue');
  const { app, root } = mount(Page, { messages });
  await settle(12);
  assert.ok(text(root).includes('Servers on this network'), 'the Manage view is shown');
  // Servers on this network, Paired nodes, one Workloads table per server (2), Tasks.
  assert.equal(checkTables(root, 'Manage'), 5, 'every table in Manage with a header row is stacked on a phone');
  const servers = find(root, n => cls(n).includes('nc-stack') && text(n).includes('nas-e'));
  const stateCell = findAll(servers, n => n.type === 'td').at(-1);
  assert.ok(cls(stateCell).includes('nc-wide') && text(stateCell).includes('Pair'), 'the state and its Pair button take a whole line on a phone');
  const paired = find(root, n => cls(n).includes('nc-many'));
  assert.ok(paired && text(paired).includes('nas-b'), 'Linked servers is marked as a many-column table');
  assert.ok(find(root, n => cls(n).includes('nc-pairs')), 'This server uses the name-above-value form');
  // The pairing actions sit in their own row of thumb-sized buttons.
  assert.ok(findAll(root, n => cls(n).includes('nc-actions')).some(n => text(n).includes('Pair selected (0)')), 'Pair selected is in an action row');

  // The Node view's two tables.
  await find(root, n => n.role === 'tab' && text(n).trim() === 'Server').onClick(); await settle(12);
  assert.ok(text(root).includes('Disks'));
  assert.equal(checkTables(root, 'Server'), 2, 'Disks and Workloads are stacked tables');
  assert.ok(text(root).includes('One bar per thread. Busiest 70 %, least busy 10 %.'), 'per-thread figures are written out, not only in a hover title');
  app.unmount();
}

// --- the Dashboard card writes its figures out ---
{
  const { component: Widget } = await load('Widget.vue');
  globalThis.fetch = async () => ({ ok: true, json: async () => ({ success: true, output: JSON.stringify({ observed_at: T0, ready: true, nodes: [local(), offline(), legacy()] }) }) });
  const { app, root } = mount(Widget, { messages });
  await settle();
  const rows = findAll(root, n => cls(n).includes('nc-line'));
  assert.equal(rows.length, 3);
  assert.match(text(rows[0]), /CPU 38 % Mem 25 %/, 'CPU and memory are written next to their bars');
  assert.match(text(rows[1]), /nas-b offline/, 'an offline server says so in words, not only by colour');
  assert.match(text(rows[2]), /nas-c Online · update needed/);
  app.unmount();
}

// --- the layout rules: container queries, scoped, nothing aimed at the host ---
{
  const files = (await readdir(new URL('../src/', import.meta.url))).filter(f => f.endsWith('.vue'));
  for (const file of files) {
    const source = await src(file);
    for (const [, attrs] of source.matchAll(/<style([^>]*)>/g)) assert.match(attrs, /\bscoped\b/, `${file}: every style block is scoped`);
    for (const [query] of source.matchAll(/@media[^{]*/g)) assert.match(query, /prefers-reduced-motion/, `${file}: no viewport media query (${query.trim()}); size by container`);
    assert.ok(!/(^|[\s,}])(html|body|:root)\s*[{,]/.test(source.slice(source.indexOf('<style'))), `${file}: no rule aimed at the host page`);
  }
  for (const file of ['Plugin.vue', 'ClusterView.vue', 'NodeView.vue', 'ActivityView.vue', 'AlertsCard.vue', 'VersionsCard.vue', 'Widget.vue', 'LineChart.vue']) {
    const source = await src(file);
    assert.match(source, /container-type: inline-size|container: [\w-]+ \/ inline-size/, `${file}: sized by its own box`);
  }
  for (const file of ['Plugin.vue', 'NodeView.vue']) assert.match(await src(file), /<style scoped src="\.\/stack\.css"><\/style>/, `${file}: uses the stacked table form`);
  const stack = await src('stack.css');
  assert.match(stack, /@container nc-table \(min-width: 34rem\)/, 'tables widen by their own width');
  assert.match(stack, /\.v-table\.nc-stack thead \{ position: absolute;/, 'the narrow form is the default, so browsers without container queries get it');
  assert.match(await src('Plugin.vue'), /@media \(prefers-reduced-motion: reduce\)/, 'reduced motion is respected');
}

console.log('PASS mobile: chart tooltip by tap (second tap or tap elsewhere closes, mouse unchanged, sparkline ignores taps), stacked tables labelled per column, Dashboard card figures in words, container-query layout scoped to the plugin');
