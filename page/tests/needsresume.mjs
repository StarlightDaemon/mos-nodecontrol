// OL-085 (D-092): a move that stopped after the source fenced or handed over
// the workload ends its task as "failed", but it only waits for Resume
// interrupted move. The Tasks list and the task's detail say "Move interrupted – needs
// Resume" and where to press it, while the server still lists that move to
// resume; a real failure, and the same task after the move was finished,
// read "Failed". The mark is worked out from the server's own lists; the page
// sends nothing for it.
import assert from 'node:assert/strict';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';
import { archiveProgress } from '../src/transfer.js';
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
    assert.doesNotMatch(text(move), /100%/, 'a closed journal entry can still need Resume');
    assert.doesNotMatch(text(row(host.root, 'Start')), /100%/, 'failed tasks do not present completion');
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
// A restart can leave the receiver connected to its peers with no MOS
// session. A stale handler must not send the original click after a refresh.
{
  const state = { tasks: [task('t1')], profiles: [waiting({ transaction: 't1', phase: 'relinquished', kept_stopped: true })] };
  const replies = world(state);
  const receiver = { peer: { node_id: DEST, fingerprint: pin('b') }, reachable: true,
    node: { node_id: DEST, hostname: 'nas-b', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } };
  replies.peers = [receiver];
  const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' } });
  try {
    const card = () => find(host.root, n => n.id === 'nc-controls');
    const button = () => find(card(), n => n.type === 'button' && text(n).trim() === 'Resume interrupted move');
    const hint = () => find(card(), n => n.class === 'nc-resume-help');
    assert.equal(!!button().disabled, false);
    const before = button().onClick;
    receiver.node.workloads.status = 'locked';
    await host.refresh();
    assert.ok(button().disabled);
    assert.match(text(hint()), /administrator on nas-b to reconnect its MOS session/);
    assert.match(text(card()), /installed stopped/);
    await before();
    await host.settle();
    assert.match(text(card()), /Resume was not sent/);
    assert.deepEqual(host.confirms, []);
    receiver.reachable = false;
    await host.refresh();
    assert.ok(button().disabled);
    assert.match(text(hint()), /unreachable/);
    receiver.reachable = true;
    receiver.node.workloads.status = 'ok';
    await host.refresh();
    assert.equal(!!button().disabled, false);
    assert.ok(!hint());
    host.confirm = false;
    await button().onClick();
    assert.equal(host.confirms.length, 1);
    assert.match(host.confirms[0], /Resume the interrupted move of web from nas-a to nas-b/);
    state.tasks.unshift(task('t2', { state: 'queued', operation: 'resume-move', transaction: 't1' }));
    await host.refresh();
    assert.ok(button().disabled);
    assert.match(text(hint()), /already has a task/);
    await before();
    state.tasks.shift();
    state.profiles = [waiting({ transaction: 't3' })];
    await host.refresh();
    await before();
    await host.settle();
    assert.match(text(card()), /transfer or access changed/);
    assert.equal(host.confirms.length, 1);
    assert.deepEqual(host.sent, []);
  } finally { host.close(); }
}
// From a third dashboard, access to a summary is not the state of another
// server's session. Also cover a remote source sending to this dashboard.
{
  const state = { tasks: [task('t1')], profiles: [waiting({ transaction: 't1' })] };
  const replies = world(state);
  const peer = (id, name, status) => ({ peer: { node_id: id, fingerprint: pin(name.at(-1)) }, reachable: true,
    node: { node_id: id, hostname: name, status: 'ok', resources: {}, workloads: { status, items: [] } } });
  replies.peers = [peer(OTHER, 'nas-c', 'ok'), peer(DEST, 'nas-b', 'restricted')];
  const host = await openPage({ replies, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' } });
  try {
    host.confirm = false;
    const card = () => find(host.root, n => n.id === 'nc-controls');
    const button = () => find(card(), n => n.type === 'button' && text(n).trim() === 'Resume interrupted move');
    const hint = () => find(card(), n => n.class === 'nc-resume-help');
    find(card(), n => n.type === 'select').onChange({ target: { value: OTHER } });
    await host.settle();
    assert.equal(!!button().disabled, false);
    assert.ok(!hint());
    await button().onClick();
    assert.match(host.confirms[0], /web from nas-c to nas-b/);
    replies.peers[1].node.workloads.status = 'locked';
    await host.refresh();
    assert.ok(button().disabled);
    assert.match(text(hint()), /on nas-b to reconnect/);
    state.profiles = [waiting({ transaction: 't4', destination: 'local-node' })];
    replies.status.workload_controls = { session: true, unlocked: false, wanted: false };
    await host.refresh();
    assert.ok(button().disabled);
    assert.match(text(hint()), /locked on nas-a/);
    replies.status.workload_controls.unlocked = true;
    await host.refresh();
    assert.ok(!button().disabled);
    assert.ok(!hint());
    await button().onClick();
    assert.match(host.confirms[1], /web from nas-c to nas-a/);
    const prior = button().onClick;
    const control = replies.control;
    replies.control = args => args[2] === 'status' ? { ...control(args), session: false, unlocked: false } : control(args);
    await host.refresh();
    assert.ok(!button());
    assert.match(text(card()), /administrator on nas-c to reconnect the source/);
    await prior();
    assert.equal(host.confirms.length, 2);
    replies.control = args => args[2] === 'status'
      ? { ...control(args), session: false, unlocked: false, workload_access: false } : control(args);
    await host.refresh();
    assert.doesNotMatch(text(card()), /reconnect the source/);
    assert.match(text(card()), /Read-only access/);
    assert.deepEqual(host.sent, []);
  } finally { host.close(); }
}
// Report a resumed byte range separately from the current response.
{
  const MiB = 1048576;
  const sample = { stage: 'sending', length: 128*MiB, offset: 32*MiB, sent: 16*MiB, bytes_per_second: 4*MiB, seconds_left: 20 };
  const current = (transfer, over = {}) => task('t2', { state:'running', operation:'resume-move', transaction:'t1', progress:50, transfer, ...over });
  for (const operation of ['move','auto-move','resume-move','evacuate']) {
    assert.equal(archiveProgress([current(sample, {operation})]).percent, 37);
  }
  for (const rows of [[], null, [null], [current(null)], [current(sample), current(sample)], [current(sample, {state:'failed'})],
    [current(sample, {operation:'start'})], [current(sample, {state:'succeeded'})], [current(undefined)]]) {
    assert.equal(archiveProgress(rows), null);
  }
  for (const bad of [{length:0}, {length:2**53}, {offset:-1}, {sent:sample.length}, {sent:0.5}, {stage:'unknown'},
    {stage:'__proto__'}, {stage:'verifying'}, {stage:'waiting'}, {bytes_per_second:'100'}, {seconds_left:NaN}]) {
    assert.equal(archiveProgress([current({...sample,...bad})]),null);
  }
  const state = {tasks: [current(sample)], profiles: [waiting({transaction:'t1'})]};
  const replies = world(state);
  let deny = false;
  const host = await openPage({replies, stored:{'nodecontrol.view':'manage','nodecontrol.manage':'workloads'},
    refuse: args => deny && args[0]==='control' && args[2]==='history' ? 503 : 0});
  try {
    const card = () => find(host.root, n => n.class === 'nc-copy');
    const view = () => text(card());
    const update = async (value, over) => { state.tasks=[current(value,over)]; await host.refresh(); };
    assert.match(view(), /Sending the archive/);
    assert.match(view(), /37%/);
    assert.match(view(), /Resumed at 32 MiB/);
    assert.match(view(), /16 MiB sent this attempt/);
    assert.match(view(), /4 MiB\/s average/);
    assert.match(view(), /About 20 s left to send/);
    assert.equal(find(card(), n=>n.type==='progress').value,37);
    await find(card(), n=>n.type==='button').onClick();
    await host.settle();
    assert.equal(host.store.get('nodecontrol.manage'),'tasks');
    assert.doesNotMatch(text(row(host.root,'Resume interrupted move')), /50%/);
    await update({...sample, idle_seconds:12});
    assert.match(view(), /No new bytes for 12 s/);
    assert.doesNotMatch(view(), /left to send|average/);
    await update({...sample, stage:'incomplete'});
    assert.match(view(), /Wait for the task result/);
    await update({stage:'verifying',length:1024,offset:0,sent:1024});
    assert.match(view(), /Awaiting destination verification/);
    assert.doesNotMatch(view(), /100%|left to send|succeeded/i);
    assert.ok(!find(card(), n=>n.type==='progress'));
    await update({stage:'handover',length:256,offset:0,sent:0});
    assert.match(view(), /Awaiting handover confirmation/);
    assert.match(view(), /256 B archive/);
    deny=true;
    await host.refresh();
    assert.ok(!card(), 'failed refresh cannot retain byte counts');
    deny=false;
    await update(sample);
    assert.ok(card());
    await update(undefined);
    assert.ok(!card(), 'revoked access or older peer');
    await update(sample, {state:'succeeded'});
    assert.ok(!card());
    assert.deepEqual(host.sent,[]);
  } finally {host.close();}
}
console.log('needsresume: ok');
