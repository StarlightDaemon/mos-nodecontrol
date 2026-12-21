// The optional automatic pairing lock (OL-030) and the task-result notices
// (OL-041), as the page shows them: the lock is off until a period is
// chosen, the page says when the lock will happen and that it happened, the
// choice goes to the agent as one sealed administrator action, and the
// Activity view says both in plain words.
import assert from 'node:assert/strict';
import { AUTOLOCK_CHOICES, autoLockChoices, autoLockLines, period } from '../src/autolock.js';
import { fromSettings, toSettings, watchState } from '../src/alerts.js';
import { actor, describe, settingsWords } from '../src/activity.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const show = d => d.toISOString();

// --- the words ---
assert.equal(AUTOLOCK_CHOICES[0].minutes, 0, 'the first choice is "never"');
assert.deepEqual(AUTOLOCK_CHOICES.map(c => c.minutes), [0, 15, 60, 240, 1440]);
assert.deepEqual([1, 15, 60, 90, 240, 1440, 2880, 10080].map(period), ['1 minute', '15 minutes', '1 hour', '90 minutes', '4 hours', '24 hours', '2 days', '7 days']);
assert.equal(autoLockChoices(undefined), AUTOLOCK_CHOICES);
assert.equal(autoLockChoices({ minutes: 60 }), AUTOLOCK_CHOICES);
assert.deepEqual(autoLockChoices({ minutes: 30 }).map(c => c.minutes), [0, 15, 30, 60, 240, 1440], 'a period set another way is still shown as chosen');

assert.deepEqual(autoLockLines(undefined, false), [], 'an agent without the setting: nothing is said');
assert.deepEqual(autoLockLines({ minutes: 0 }, false), [], 'off: nothing is said');
assert.deepEqual(autoLockLines({ minutes: 0 }, true), [], 'off and locked by hand: nothing is said');
let lines = autoLockLines({ minutes: 60, at: '2026-01-02T04:04:05Z' }, false, show);
assert.equal(lines.length, 1);
assert.match(lines[0].text, /^Pairing will lock itself at 2026-01-02T04:04:05\.000Z, 1 hour after the last pairing, unlock or change of this setting, whichever was latest\. A new pairing or unlock moves that time\./);
lines = autoLockLines({ minutes: 60, locked_at: '2026-01-02T04:04:05Z', locked_after: 15 }, true, show);
assert.equal(lines.length, 1);
assert.match(lines[0].text, /^This server locked pairing by itself at 2026-01-02T04:04:05\.000Z, 15 minutes after the last pairing, unlock or change of this setting, whichever was latest\. Unlock pairing/,
  'the period that was in force at the lock is the one named');
lines = autoLockLines({ minutes: 240 }, true, show);
assert.match(lines[0].text, /set to 4 hours\. It starts to count when pairing is unlocked\./, 'locked by hand with the setting on');
lines = autoLockLines({ minutes: 0, problem: 'the file is damaged' }, false, show);
assert.equal(lines.length, 1);
assert.ok(lines[0].warn && lines[0].text.includes('is off') && lines[0].text.includes('the file is damaged') && lines[0].text.includes('A lock that is on stays on'));
assert.equal(autoLockLines({ minutes: 60, at: 'soon' }, false, show)[0].text.includes('at soon,'), true, 'a time that is no time is shown as given, never as "Invalid Date"');
// The page never claims a lock the agent did not report.
assert.deepEqual(autoLockLines({ minutes: 60, locked_at: '2026-01-02T04:04:05Z', locked_after: 60 }, false, show), [], 'unlocked, and no time yet: nothing is claimed');

// --- Activity ---
const who = e => actor(e, 'nas-a');
let e = { kind: 'pairing-locked', actor: 'server', detail: 'automatic' };
assert.deepEqual(describe(e), { title: 'Pairing locked', note: 'by itself, after the pairing timeout' });
assert.deepEqual(describe({...e,detail:"completed"}),{title:"Pairing locked",note:"after the last direct link was confirmed"});
assert.equal(who(e), 'nas-a', 'the automatic lock is recorded as done by the server, not by a person');
assert.deepEqual(describe({ kind: 'pairing-locked', actor: 'administrator', detail: '' }), { title: 'Pairing locked', note: '' }, 'a lock by hand reads as before');
assert.deepEqual(describe({ kind: 'pairing-autolock', actor: 'administrator', detail: '60 minutes' }), { title: 'Automatic pairing lock set to 60 minutes', note: 'counted from the last pairing, unlock or change of this setting, whichever is latest' });
assert.deepEqual(describe({ kind: 'pairing-autolock', actor: 'administrator', detail: 'off' }), { title: 'Automatic pairing lock turned off', note: '' });
e = { kind: 'alert-settings', actor: 'administrator', detail: 'servers on, sender auto, pool 90, cpu off, memory 95, pool missing off, tasks on' };
assert.deepEqual(describe(e), { title: 'Notification settings changed',
  note: 'linked servers on, sender auto, pool limit 90 %, CPU limit off, memory limit 95 %, pool not mounted off, task results on' });
assert.equal(who(e), 'Administrator on nas-a');
assert.equal(settingsWords('something new 5, tasks on'), 'something new 5, task results on', 'a word this page does not know is shown as the agent wrote it');
assert.equal(settingsWords(''), '');

// --- task results in the Notifications form ---
const off = { version: 1, peers: false, send: 'auto', pool_percent: 0, cpu_temp_c: 0, memory_percent: 0, pool_missing: false };
let f = fromSettings(off);
assert.equal(f.form.tasks, false, 'off as delivered');
assert.ok(!('tasks' in toSettings(f.form, f.on, f.values)), 'left out while off');
f.form.tasks = true;
assert.equal(toSettings(f.form, f.on, f.values).tasks, true);
assert.equal(fromSettings({ ...off, tasks: true }).form.tasks, true);
assert.equal(watchState({ settings: off }), 'Nothing is being watched.');
assert.equal(watchState({ settings: { ...off, tasks: true } }), 'No server or limit is being watched. A task that finishes or fails on this server gives a notification.');
assert.match(watchState({ settings: { ...off, peers: true, tasks: true }, watching: 2, sender: true }), /^Watching 2 linked servers\..* A task that finishes or fails on this server gives a notification\.$/);

// --- the whole page ---
const world = lock => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [], workloads: { status: 'ok', items: [] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 },
      servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    alerts: { settings: {}, active: [] },
  };
  if (lock) w.status.pairing_auto_lock = lock;
  w.control = args => args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  return w;
};
const seen = node => node.hidden === true ? '' : [node.text, ...node.children.map(seen)].join(' ').replace(/\s+/g, ' ');
const picker = root => find(root, n => n.type === 'label' && typeof n.class === 'string' && n.class.includes('nc-autolock'));
const select = root => find(picker(root), n => n.type === 'select');

// Off as delivered: the choice is offered, set to "never", and nothing is promised.
{
  const w = world({ minutes: 0 });
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' }, onAdmin: req => {
    if (req.action === 'pair-autolock') w.status.pairing_auto_lock = req.minutes ? { minutes: req.minutes, at: '2030-01-02T04:04:05Z' } : { minutes: 0 };
    if (req.action === 'pair-lock') { w.discovered.pairing_locked = true; delete w.status.pairing_auto_lock.at; }
    if (req.action === 'pair-unlock') { w.discovered.pairing_locked = false; w.status.pairing_auto_lock.at = '2030-01-02T05:00:00Z'; }
    return true;
  } });
  try {
    const { root } = host;
    assert.ok(text(picker(root)).includes('Lock pairing by itself'));
    assert.equal(select(root).value, 0);
    assert.deepEqual(findAll(select(root), n => n.type === 'option').map(n => n.value), [0, 15, 60, 240, 1440]);
    assert.ok(!seen(root).includes('will lock itself') && !seen(root).includes('locked pairing by itself'));
    assert.deepEqual(host.sent.filter(r => r.action === 'pair-autolock'), [], 'looking at the page changes nothing');

    await select(root).onChange({ target: { value: '60' } }); await host.settle();
    assert.deepEqual(host.sent.filter(r => r.action === 'pair-autolock'), [{ action: 'pair-autolock', minutes: 60 }], 'one sealed action, the period as a number');
    assert.equal(select(root).value, 60);
    assert.match(seen(root), /Pairing will lock itself at [^.]*2030[^.]*, 1 hour after the last pairing, unlock or change of this setting, whichever was latest\./);
    assert.ok(seen(root).includes('Pairing is unlocked'), 'choosing a period does not lock pairing');

    // Locking by hand: the promise goes; unlocking brings a new time.
    await find(root, n => n.type === 'button' && text(n).trim() === 'Lock pairing').onClick(); await host.settle();
    assert.ok(seen(root).includes('Pairing is locked') && !seen(root).includes('will lock itself'));
    assert.ok(seen(root).includes('It starts to count when pairing is unlocked.'));
    await find(root, n => n.type === 'button' && text(n).trim() === 'Unlock pairing').onClick(); await host.settle();
    assert.match(seen(root), /Pairing will lock itself at /);

    await select(root).onChange({ target: { value: '0' } }); await host.settle();
    assert.deepEqual(host.sent.at(-1), { action: 'pair-autolock', minutes: 0 });
    assert.ok(!seen(root).includes('will lock itself'));
    assert.ok(seen(root).includes('Pairing no longer locks itself.'));
  } finally { host.close(); }
}

// The server locked pairing by itself: the page says so, with the time and the period.
{
  const w = world({ minutes: 15, locked_at: '2030-01-02T04:04:05Z', locked_after: 15 });
  w.discovered.pairing_locked = true;
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' } });
  try {
    const page = seen(host.root);
    assert.match(page, /This server locked pairing by itself at [^.]*2030[^.]*, 15 minutes after the last pairing, unlock or change of this setting, whichever was latest\. Unlock pairing to add another server\./);
    assert.ok(page.includes('Pairing is locked on nas-a: it refuses pairing requests'));
    assert.ok(!page.includes('will lock itself'));
  } finally { host.close(); }
}

// A refusal from the agent is shown, and the choice goes back to what is in force.
{
  const w = world({ minutes: 0 });
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage' }, onAdmin: () => { throw 'the period must be 0 (off) or 5 to 10080 minutes'; } });
  try {
    await select(host.root).onChange({ target: { value: '60' } }); await host.settle();
    assert.ok(seen(host.root).includes('the period must be 0 (off)'));
    assert.equal(select(host.root).value, 0);
    assert.ok(!seen(host.root).includes('will lock itself'));
  } finally { host.close(); }
}

// A damaged setting is said plainly; an agent from before the setting shows the choice as "never".
{
  const host = await openPage({ replies: world({ minutes: 0, problem: 'the setting file is damaged' }), stored: { 'nodecontrol.view': 'manage' } });
  try { assert.ok(seen(host.root).includes('The automatic pairing lock is off, because its setting could not be read (the setting file is damaged)')); } finally { host.close(); }
  const old = await openPage({ replies: world(null), stored: { 'nodecontrol.view': 'manage' } });
  try { assert.equal(select(old.root).value, 0); assert.ok(!seen(old.root).includes('lock itself at')); } finally { old.close(); }
}

// A current agent advertises a hard limit even if a longer inactivity
// timeout was chosen before the upgrade. The old page remains readable.
{
  const w = world({minutes:60});
  Object.assign(w.discovered,{pairing_locked:true,pairing_window_minutes:10});
  const host = await openPage({replies:w,stored:{'nodecontrol.view':'manage'},onAdmin:req=>{
    if (req.action==='pair-unlock') Object.assign(w.discovered,{pairing_locked:false,pairing_until:'2030-01-02T04:04:05Z'});
    if (req.action==='pair-autolock') w.status.pairing_auto_lock={minutes:req.minutes};
    return true;
  }});
  try {
    const {root}=host;
    assert.ok(seen(root).includes('unlock pairing on both screens'));
    assert.ok(seen(root).includes('cannot extend pairing beyond 10 minutes'));
    assert.deepEqual(findAll(select(root),n=>n.type==='option').map(n=>n.value),[0,5,60]);
    assert.ok(!seen(root).includes('Never (lock it yourself)'));
    await find(root,n=>n.type==='button' && text(n).trim()==='Unlock pairing (10 min)').onClick();
    await host.settle();
    assert.match(seen(root),/Pairing is unlocked on nas-a until .*2030.* at the latest/);
    await select(root).onChange({target:{value:'0'}}); await host.settle();
    assert.ok(seen(root).includes('Pairing still closes after 10 minutes at most.'));
    assert.ok(!seen(root).includes('no longer locks itself'));
  } finally {host.close();}
}
console.log('autolock tests passed');
