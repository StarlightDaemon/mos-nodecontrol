// Per-workload usage and destination suggestions (F-10, D-068): CPU and
// memory columns in the Node view, "—" for anything not read (never zero),
// and the plan's advice as sentences that leave the choice to the operator.
import assert from 'node:assert/strict';
import { createStore } from '../src/metrics.js';
import { coresText, suggestionLines, usageFor } from '../src/workloadusage.js';
import { T0 } from './fixtures.mjs';
import { findAll, load, mount, text } from './host.mjs';

assert.equal(coresText(0.5), '0.50 cores');
assert.equal(coresText(12.34), '12.3 cores');
assert.equal(coresText(null), '—');
assert.equal(coresText(undefined), '—');
assert.equal(coresText(-1), '—');
assert.equal(usageFor(undefined, { kind: 'lxc', name: 'x' }), null);
assert.deepEqual(usageFor([{ kind: 'lxc', name: 'x', cpu_cores: 1 }], { kind: 'lxc', name: 'x' }), { kind: 'lxc', name: 'x', cpu_cores: 1 });

const names = id => ({ b: 'nas-b', c: 'nas-c', d: 'nas-d' })[id] || id;
assert.deepEqual(suggestionLines({ destination: 'b', suggestion: { pick: 'c', why: 'of 2 servers that pass every check, it keeps the most memory free after the move (2744 MiB; then 900 MiB of pool space)',
  ranked: [{ node: 'c', memory_after_mib: 2744, space_after_mib: 900 }, { node: 'b', memory_after_mib: 1744, space_after_mib: 900 }], left: [{ node: 'd', why: 'could not be asked' }] } }, names), [
  'Suggested destination: nas-c: of 2 servers that pass every check, it keeps the most memory free after the move (2744 MiB; then 900 MiB of pool space). You chose nas-b; the choice is yours.',
  'nas-c: 2744 MiB memory and 900 MiB pool space free after the move',
  'nas-b: 1744 MiB memory and 900 MiB pool space free after the move',
  'nas-d: left out, could not be asked',
]);
assert.deepEqual(suggestionLines({ destination: 'c', suggestion: { pick: 'c', why: 'x', ranked: [], left: [] } }, names), ['Suggested destination: nas-c: x. That is the one chosen.']);
// While the plan is refused, the advice does not call the destination chosen.
assert.deepEqual(suggestionLines({ destination: 'c', ties: [{ refused: true }], suggestion: { pick: 'c', why: 'x', ranked: [], left: [] } }, names), ['Suggested destination: nas-c: x.']);
assert.deepEqual(suggestionLines({ destination: 'c', checks: [{ ok: false }], suggestion: { pick: 'c', why: 'x', ranked: [], left: [] } }, names), ['Suggested destination: nas-c: x.']);
assert.deepEqual(suggestionLines({ destination: 'c', ties: [{ refused: false }], checks: [{ ok: true }], suggestion: { pick: 'c', why: 'x', ranked: [], left: [] } }, names), ['Suggested destination: nas-c: x. That is the one chosen.']);
assert.deepEqual(suggestionLines({ destination: 'c', suggestion: { pick: '', why: 'no linked server passes every check for this move', ranked: [], left: [] } }, names), ['No suggestion: no linked server passes every check for this move.']);
assert.deepEqual(suggestionLines({ destination: 'c' }), [], 'an older server plans without advice');
console.log('PASS workload usage and suggestions: wording');

// The metrics store keeps the list a server sends, and nothing for one that sends none.
const store = createStore();
store.apply({ nodes: [{ node_id: 'n1', local: true, reachable: true, workload_usage: [{ kind: 'lxc', name: 'guest', cpu_cores: 0.25, memory_bytes: 2 ** 27 }] }, { node_id: 'n2', reachable: true }] }, 'fine');
assert.equal(store.nodes.get('n1').workloadUsage[0].cpu_cores, 0.25);
assert.equal(store.nodes.get('n2').workloadUsage, null, 'a server that sends none has none');
const { component: NodeView } = await load('NodeView.vue');
const node = { id: 'n1', reachable: true, hostname: 'nas-a', current: { cpu: 10, load: [0, 0, 0], pools: [] }, static: { threads: 4 },
  workloadUsage: [{ kind: 'lxc', name: 'guest', cpu_cores: 0.25, memory_bytes: 2 ** 27 }, { kind: 'compose', name: 'web', cpu_cores: null, memory_bytes: null }] };
const inventories = { n1: { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'running' }, { kind: 'compose', name: 'web', state: 'running' }, { kind: 'docker', name: 'solo', state: 'running' }] } };
const view = mount(NodeView, { props: { nodes: [node], selected: 'n1', range: '1h', end: T0, inventories } });
const table = findAll(view.root, n => n.type === 'thead' && text(n).includes('Memory'))[0].parent;
assert.deepEqual(findAll(table, n => n.type === 'th').map(n => text(n).trim()), ['Type', 'Name', 'State', 'CPU', 'Memory']);
const rows = findAll(table, n => n.type === 'tr' && n.parent?.type === 'tbody').map(tr => tr.children.filter(c => c.type === 'td').map(td => text(td).trim()));
assert.deepEqual(rows.map(r => r.slice(1)), [['guest', 'running', '0.25 cores', '128 MiB'], ['web', 'running', '—', '—'], ['solo', 'running', '—', '—']]);
view.app.unmount();
console.log('PASS workload usage in the Node view');
