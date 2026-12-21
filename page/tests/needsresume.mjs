// OL-085 (D-092): a move that stopped after the source fenced or handed over
// the workload ends its task as "failed", but it only waits for Resume
// interrupted move. The Tasks list and the task's detail say "Stopped – needs
// Resume" and where to press it, while the server still lists that move to
// resume; a real failure, and the same task after the move was finished,
// read "Failed". The mark is worked out from the server's own lists; the page
// sends nothing for it.
import assert from 'node:assert/strict';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';
import { NEEDS_RESUME, resumeMarks, resumeNote, taskState, toResume } from '../src/moveplan.js';

const DEST = '22222222-2222-4222-8222-222222222222';
const OTHER = '33333333-3333-4333-8333-333333333333';
const W1 = 'aaaaaaaa-0000-4000-8000-000000000001';
const W2 = 'bbbbbbbb-0000-4000-8000-000000000002';
const waiting = (over = {}) => ({ id: W1, name: 'web', kind: 'lxc', owner: false, phase: 'fenced', destination: DEST, peers: [DEST], ...over });
const task = (id, over = {}) => ({ id, operation: 'move', state: 'failed', progress: 100, workload_id: W1, destination: DEST, created_at: `2026-12-18T10:00:0${id.slice(-1)}Z`, updated_at: '2026-12-18T10:01:00Z', ...over });

// --- the rule ---
{
  // A failed move of a record that waits for Resume: marked.
  assert.deepEqual([...resumeMarks([task('t1')], [waiting()])], ['t1']);
  // Each unfinished phase counts; a finished move or no record does not.
  for (const phase of ['fencing', 'fenced', 'relinquished']) assert.equal(resumeMarks([task('t1')], [waiting({ phase })]).size, 1, phase);
  for (const phase of ['owner', 'prepared', 'unknown', 'granted', 'committed', 'transferring']) assert.equal(resumeMarks([task('t1')], [waiting({ phase })]).size, 0, phase);
  const pending = waiting({ transaction: 't1' });
  assert.deepEqual([...resumeMarks([task('t1'), task('t2')], [pending])], ['t1'], 'ignore a different transfer of this workload');
  const resume = task('t3', { operation: 'resume-move', transaction: 't1' });
  assert.deepEqual([...resumeMarks([task('t1'), resume], [pending])], ['t3']);
  assert.equal(resumeMarks([task('t1'), { ...resume, state: 'running' }], [pending]).size, 0);
  assert.equal(resumeMarks([{...resume, transaction:'stale'}], [pending]).size, 0);
  for (const phase of ['transferred', 'cleaned']) assert.equal(resumeMarks([task('t1')], [waiting({ phase })]).size, 0, phase);
  assert.equal(resumeMarks([task('t1')], []).size, 0, 'the record is gone');
  assert.equal(resumeMarks([task('t1')], null).size, 0, 'the server\'s moves could not be read');
  assert.equal(resumeMarks([task('t1')], [waiting({ owner: true })]).size, 0, 'this server owns the workload again');
  // Only the newest task about the move: an older failure and a later Resume.
  assert.deepEqual([...resumeMarks([task('t2'), task('t1')], [waiting()])], ['t2']);
  assert.equal(resumeMarks([task('t2', { state: 'running' }), task('t1')], [waiting()]).size, 0, 'a Resume under way: nothing waits');
  assert.equal(resumeMarks([task('t2', { state: 'queued' }), task('t1')], [waiting()]).size, 0);
  // The order of the list does not matter; the time of each task does.
  assert.deepEqual([...resumeMarks([task('t1'), task('t2')], [waiting()])], ['t2']);
  // A real failure stays a failure: another workload, another destination, a check, a succeeded task.
  assert.equal(resumeMarks([task('t1', { workload_id: W2 })], [waiting()]).size, 0);
  assert.equal(resumeMarks([task('t1', { destination: OTHER })], [waiting()]).size, 0);
  assert.equal(resumeMarks([task('t1', { operation: 'preview' })], [waiting()]).size, 0);
  assert.equal(resumeMarks([task('t1', { state: 'succeeded' })], [waiting()]).size, 0);
  // A source restart during transfer leaves the task interrupted and the source fenced.
  const interrupted = task('t2', { state: 'interrupted' });
  assert.deepEqual([...resumeMarks([task('t1'), interrupted], [waiting()])], ['t2']);
  assert.equal(resumeMarks([interrupted], []).size, 0);
  assert.equal(resumeMarks([interrupted], [waiting({ phase: 'transferred' })]).size, 0);
  assert.equal(resumeMarks([interrupted, task('t3', { state: 'running' })], [waiting()]).size, 0);
  // An older agent sends no workload_id for a move: no mark, the task reads as before.
  assert.equal(resumeMarks([task('t1', { workload_id: undefined })], [waiting()]).size, 0);
  // An automatic move names its workload by kind and name; an evacuation by its destination.
  assert.deepEqual([...resumeMarks([task('t1', { operation: 'auto-move', workload_id: undefined, workload: 'lxc/web' })], [waiting()])], ['t1']);
  assert.equal(resumeMarks([task('t1', { operation: 'auto-move', workload_id: undefined, workload: 'compose/web' })], [waiting()]).size, 0);
  assert.deepEqual([...resumeMarks([task('t1', { operation: 'evacuate', workload_id: undefined })], [waiting()])], ['t1']);
  assert.equal(resumeMarks([task('t1', { operation: 'evacuate', workload_id: undefined, destination: OTHER })], [waiting()]).size, 0);
  // Two moves to resume, each with its own failed task.
  assert.deepEqual([...resumeMarks([task('t1'), task('t2', { workload_id: W2 })], [waiting(), waiting({ id: W2, name: 'db' })])].sort(), ['t1', 't2']);
  // Odd input is ignored, never thrown on.
  assert.equal(resumeMarks(null, [waiting()]).size, 0);
  assert.equal(resumeMarks([null, 'x', task('t1')], [null, waiting()]).size, 1);
  // The words.
  assert.equal(taskState(task('t1'), new Set(['t1'])), 'Move interrupted – needs Resume');
  assert.equal(taskState(task('t1'), new Set()), 'Failed');
  assert.equal(taskState({ state: 'running' }), 'Running');
  assert.match(resumeNote('nas-a'), /Manage → Moves on nas-a and choose Resume interrupted move/);
  assert.deepEqual(toResume([waiting(), waiting({ id: W2, phase: 'transferred' })]).map(p => p.id), [W1]);
}

// --- the page ---
const world = state => ({
  status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
  alerts: { settings: {}, active: [] },
  control: args => {
    if (args[2] === 'history') return state.tasks;
    if (args[2] === 'detail') return { ...state.tasks.find(t => t.id === args[3]), actor: 'administrator-session', events: [{ time: 't', state: 'failed', detail: 'the move stopped after ownership passed to the destination' }] };
    return { maintenance: false, unlocked: true, profiles: state.profiles };
  },
});
const row = (root, word) => findAll(root, n => n.type === 'tr').find(r => text(r).includes(word));
{
  const state = {
    tasks: [task('t2'), task('t1', { operation: 'start', workload_id: undefined, destination: undefined, workload: 'lxc/other' })],
    profiles: [waiting()],
  };
  const host = await openPage({ replies: world(state), stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'tasks' } });
  try {
    const move = row(host.root, 'Move');
    assert.ok(move, 'the move task is listed');
    assert.match(text(move), /Move interrupted – needs Resume/);
    assert.ok(!/Failed/.test(text(move)));
    assert.match(text(row(host.root, 'Start')), /Failed/, 'a real failure still reads Failed');
    // The detail says where to press Resume.
    await find(move, n => n.type === 'button').onClick();
    await host.settle();
    const note = find(host.root, n => typeof n.class === 'string' && n.class.includes('nc-needs-resume') && n.type === 'p');
    assert.ok(note, 'the detail shows the mark');
    assert.equal(text(note).trim(), `${NEEDS_RESUME} · ${resumeNote('nas-a')}`);
    // The move was resumed and finished: the next read gives no mark.
    state.profiles = [waiting({ phase: 'transferred' })];
    await host.refresh();
    assert.match(text(row(host.root, 'Move')), /Failed/);
    assert.ok(!text(host.root).includes('needs Resume'), 'no mark once the move is finished');
    state.tasks[0].state = 'interrupted';
    state.profiles = [waiting()];
    await host.refresh();
    assert.match(text(row(host.root, 'Move')), /Move interrupted – needs Resume/);
    state.profiles = [];
    await host.refresh();
    assert.match(text(row(host.root, 'Move')), /Interrupted/);
    // Nothing was sent for the mark.
    assert.deepEqual(host.sent, []);
    assert.ok(host.queries.every(q => /^control \S+ (status|history|detail)/.test(q) || !q.startsWith('control')), host.queries.join('\n'));
  } finally { host.close(); }
}
console.log('needsresume: ok');
