// Move a workload (OL-059): the words and decisions of the automatic and
// advanced modes, kept apart from Plugin.vue so they can be tested alone.
// New text uses the OL-060 glossary: server, linked server, move, prepare.

export const PLAN_PREFIX = 'plan ';

const KIND_WORDS = { lxc: 'LXC container', docker: 'Docker container', compose: 'Compose project' };
export const kindWord = kind => KIND_WORDS[kind] || kind;
// refWord says a workload reference such as lxc/plex in words.
export const refWord = ref => {
  const at = String(ref || '').indexOf('/');
  return at > 0 ? `${kindWord(ref.slice(0, at))} ${ref.slice(at + 1)}` : String(ref || '');
};

// Workloads that can be moved: LXC containers and Compose projects.
export const movable = items => items.filter(item => item.kind === 'lxc' || item.kind === 'compose')
  .map(item => ({ kind: item.kind, name: item.name, label: `${item.name} (${kindWord(item.kind)})` }));

// Every possible destination is listed. One that cannot take a move is
// greyed with the reason, never hidden.
// ids: destination server IDs; reachable(id): whether it answers; state:
// { [id]: { unlocked, old } } learned by this page (workload controls on that
// server; it cannot plan moves).
export const destinationChoices = (ids, reachable = () => true, state = {}, name = id => id) => ids.map(id => {
  const known = state[id] || {};
  let reason = '';
  if (!reachable(id)) reason = 'not answering';
  else if (known.old) reason = 'runs an older MOS NodeControl that cannot plan moves; use advanced mode';
  else if (known.workload_access === false) reason = 'this link needs workload permission on that server';
  else if (known.unlocked === false) reason = 'workload controls are off on that server; turn them on there first';
  return { id, label: reason ? `${name(id)} (${reason})` : name(id), reason, disabled: !!reason };
});

// The plan travels in the task record as one event: "plan {json}".
export const planFrom = detail => {
  if (detail?.state !== 'succeeded' || detail.operation !== 'plan' || !Array.isArray(detail.events)) return null;
  const events = detail.events;
  for (let i = events.length - 1; i >= 0; i--) {
    const text = events[i]?.detail;
    if (typeof text === 'string' && text.startsWith(PLAN_PREFIX)) {
      try {
        const p = JSON.parse(text.slice(PLAN_PREFIX.length));
        const list = (values, ok) => values == null || (Array.isArray(values) && values.every(ok));
        const word = value => typeof value === 'string';
        if (!word(p?.kind) || !word(p.name) || !word(p.destination) ||
            !list(p.ties, t => word(t?.what) && word(t.fix) && typeof t.refused === 'boolean') ||
            !list(p.checks, c => word(c?.what) && typeof c.ok === 'boolean') ||
            !list(p.on_source, word) || !list(p.on_destination, word)) return null;
        return p;
      } catch { return null; }
    }
  }
  return null;
};

const mib = v => (v == null ? '–' : `${v} MiB`);
// A tie's fix follows its description after a full stop, so it starts with a capital.
const capital = t => (t ? t[0].toUpperCase() + t.slice(1) : '');
const CLASS_WORDS = { networked: 'Networked connection', local: 'Tied to the source server', setting: 'Setting' };

// The summary screen, as lines: what is created on each server, the pool
// mapping, budgets, the expected stop, ties and checks.
// source: the name of the source server.
const MEMORY_FROM = { limit: "the workload's own limit, unchanged", saved: 'saved when it was first prepared' };

const positive = n => Number.isSafeInteger(n) && n > 0 && n <= 2 ** 30;
const memoryPending = (plan, c) => plan.memory_mib == null && !!plan.memory_question &&
  c.ok === false && c.unknown === true && positive(c.memory_available_mib);

// A manual memory question with an explicit destination limit is the only
// outstanding check the operator can answer here. Never project a handover
// from an incomplete report, even if it contains an old review identifier.
const viable = plan => {
  if (!plan || plan.blocked || plan.host_needs != null || plan.old_destination || !['lxc', 'compose'].includes(plan.kind) ||
      !(plan.source_state === 'running' || (plan.kind === 'lxc' && plan.source_state === 'stopped')) ||
      !positive(plan.archive_mib) || !positive(plan.expanded_mib) ||
      !Array.isArray(plan.checks) || !plan.checks.length || (plan.ties || []).some(t => t.refused)) return false;
  const pending = plan.checks.filter(c => c.ok !== true || c.unknown);
  if (plan.memory_mib == null) return pending.length === 1 && memoryPending(plan, pending[0]);
  return plan.ready === true && positive(plan.memory_mib) && pending.length === 0;
};

// A blocked report is useful diagnosis even without a trusted inventory.
// Only a confirmable review projects what will run after handover.
export function sourceChanged(plan, inventory) {
  if (!plan?.review_id || !viable(plan)) return false;
  if (inventory?.status !== 'ok' || !Array.isArray(inventory.items)) return true;
  const rows = inventory.items.filter(item => item?.kind === plan.kind && item.name === plan.name);
  return rows.length !== 1 || typeof rows[0].state !== 'string' || rows[0].state.toLowerCase() !== plan.source_state;
}

const impact = (plan, source, destination) => plan.source_state === 'stopped'
  ? `It is stopped on ${source} now and will stay stopped on ${destination}. Choose Start there when ready.`
  : `It stops on ${source} while its data is copied and starts on ${destination} after the copy is checked.`;

// The note on saved figures (D-083): which figures the move uses, and what
// the plan measured now.
const savedNote = (plan, source) => {
  const s = plan.saved;
  if (!s) return '';
  const now = [['memory', s.measured_memory_mib], ['archive limit', s.measured_archive_mib], ['unpacked data limit', s.measured_expanded_mib]]
    .filter(([, v]) => v != null).map(([what, v]) => `${what} ${v} MiB`);
  return `${plan.name} was prepared on ${source} before. The move uses the memory and storage limits saved then, because each server's administrator approved them.`
    + (now.length ? ` Worked out from what it uses now: ${now.join(', ')}.` : '');
};

function destinationNeeds(needs) {
  if (needs == null) return [];
  const lines = [];
  if (needs.network === true) {
    const s = needs.segment;
    if (typeof s?.label === 'string' && /^[a-z][a-z0-9-]{0,31}$/.test(s.label) &&
        Number.isInteger(s.vlan) && s.vlan >= 0 && s.vlan < 4095 &&
        Number.isInteger(s.mtu) && s.mtu >= 576 && s.mtu <= 65535) {
      const attachment = s.vlan ? 'VLAN ' + s.vlan : 'untagged';
      const next = s.mtu > 9000 ? 'This MTU exceeds the MOS host preview limit of 9000.' :
        s.vlan ? 'Keep the VLAN tag when checking a spare uplink.' : 'Use the untagged bridge preview only on a spare port.';
      lines.push(`Check for an existing bridge for ${s.label} (${attachment}, MTU ${s.mtu}). Verify the switch and approve the network label on the destination. ${next}`);
    } else lines.push('Check the network. Approve matching bridge labels on both servers before considering a new interface.');
  }
  if (needs.pool === true) {
    const amount = Number.isSafeInteger(needs.required_mib) && needs.required_mib > 0 && needs.required_mib <= 2 ** 31
      ? ` with at least ${needs.required_mib} MiB free` : '';
    lines.push(`Check the existing ext4 pool${amount} and confirm its workload storage mapping before considering a new pool.`);
  }
  return lines.length ? lines : ['Check the required resources directly on the destination.'];
}

export const summary = (plan, names = id => id, source = 'this server') => {
  if (!plan) return null;
  const preview = viable(plan);
  const memory = plan.memory_mib == null ? '–' : `${plan.memory_mib} MiB (${MEMORY_FROM[plan.memory_from] || 'measured use plus a margin'})`;
  return {
    title: `Move ${plan.name} (${kindWord(plan.kind)}) from ${source} to ${names(plan.destination)}`,
    facts: [
      ...(plan.source_state ? [['Source state when planned', plan.source_state]] : []),
      ['Memory to reserve on the destination', memory],
      ['Data size now', mib(plan.size_mib)],
      ['Archive limit', mib(plan.archive_mib)],
      ['Unpacked data limit', mib(plan.expanded_mib)],
      ['Pool', `${plan.source_pool || '–'} on ${source} → ${plan.destination_pool || '–'} on ${names(plan.destination)}`],
      ...(plan.kind === 'compose' && plan.bind_directory ? [['Bind data folder', plan.bind_directory]] : []),
    ],
    question: plan.memory_question || '',
    hostNeeds: destinationNeeds(plan.host_needs),
    saved: savedNote(plan, source),
    preview,
    onSource: preview ? plan.on_source || [] : [],
    onDestination: preview ? plan.on_destination || [] : [],
    stop: preview ? impact(plan, source, names(plan.destination)) : '',
    ties: (plan.ties || []).map(t => ({ ...t, heading: CLASS_WORDS[t.class] || t.class, line: `${t.what}. ${capital(t.fix)}${t.refused ? ' (refused today: the move cannot start until this is fixed)' : ''}` })),
    // A check that could not be made yet reads as such, not as a failure
    // (LR-015 W-5); it still keeps Move from being offered.
    checks: (plan.checks || []).map(c => ({ ...c, line: `${c.ok ? 'Passes' : c.unknown ? 'Not known yet' : 'Fails'}: ${c.what}${c.detail ? ` (${c.detail})` : ''}` })),
    blocked: plan.blocked || '',
    old: !!plan.old_destination,
  };
};

const reviewed = (plan, now) => /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(plan?.review_id || '')
  && Date.parse(plan.review_until) > now;

// The values automatic mode sends, from the plan and the operator's answer to
// its question. Nothing is filled in that the plan did not work out or the
// operator did not type.
export const autoFields = (plan, memoryAnswer, now = Date.now()) => {
  if (!reviewed(plan, now) || !viable(plan)) return null;
  const memory = plan.memory_mib ?? (positive(memoryAnswer) ? memoryAnswer : null);
  if (!positive(memory) || plan.checks.some(c => memoryPending(plan, c) && memory > c.memory_available_mib)) return null;
  return { operation: 'auto-move', review_id: plan.review_id, kind: plan.kind, name: plan.name, destination: plan.destination,
    memory_mib: memory, archive_mib: plan.archive_mib, expanded_mib: plan.expanded_mib,
    ...(plan.kind === 'compose' && plan.bind_directory ? { bind_directory: plan.bind_directory } : {}) };
};

// Ready to confirm: the plan found nothing that today's checks refuse.
export const canMove = (plan, memoryAnswer, now = Date.now()) => !!autoFields(plan, memoryAnswer, now);

// MOS restores external backups independently of the plugin (OL-070).
export const backupWarning = (source, listed) => {
  let hint = 'The MOS backup count is unavailable.';
  if (Number.isInteger(listed) && listed >= 0 && listed <= 1024) {
    hint = listed === 0 ? 'MOS returned an empty list. This can also mean it could not read backup storage.'
      : `MOS lists ${listed} external backup${listed === 1 ? '' : 's'} for this container.`;
  }
  return `${hint} Check other backup locations too. After the move, do not restore an LXC backup made before preparation on ${source}. It lacks the start check and could run a second copy.`;
};

// The one confirmation, as text.
export const confirmText = (plan, fields, names = id => id, source = 'this server') => [
  `Move ${plan.name} (${kindWord(plan.kind)}) from ${source} to ${names(plan.destination)}?`,
  impact(plan, source, names(plan.destination)),
  ...(plan.kind === 'lxc' ? [backupWarning(source, plan.listed_backups)] : []),
  ...(fields.bind_directory ? [`Bind data folder on ${source}: ${fields.bind_directory}\nConfirm only if the entire folder belongs to this project.`] : []),
  `Memory ${fields.memory_mib} MiB · archive limit ${fields.archive_mib} MiB · unpacked data limit ${fields.expanded_mib} MiB.`,
  `Preparation, the move check and the move run as one task on ${source} and stop at the first refusal. The data left on ${source} is deleted only when you choose Permanently delete retained source data in Moves.`,
].join('\n\n');

// Advanced mode starts from the plan's values; each stays editable.
export const advancedDefaults = (plan, memoryAnswer) => plan ? {
  memory: plan.memory_mib ?? (positive(memoryAnswer) ? memoryAnswer : null),
  archive: plan.archive_mib ?? null,
  expanded: plan.expanded_mib ?? null,
  bind: plan.bind_directory || '',
} : null;

// What a plan or automatic move task shows in the task list: the plan's own
// event is data for the page, not a sentence.
// Task operation and state words as the page shows them; the agent, the
// console and the JSON report keep the raw words.
const OPERATION_WORDS = { plan: 'Plan move', 'auto-move': 'Automatic move', 'prepare-lxc': 'Prepare LXC container', 'prepare-compose': 'Prepare Compose project',
  preview: 'Check move', move: 'Move', 'resume-move': 'Resume interrupted move', 'preview-evacuation': 'Preview evacuation', evacuate: 'Evacuate', 'remove-retained': 'Permanent deletion of retained source data',
  'increase-storage': 'Increase move limits', start: 'Start', stop: 'Stop', restart: 'Restart', 'maintenance-on': 'Enter maintenance', 'maintenance-off': 'Leave maintenance',
  cancel: 'Cancel task', 'inventory-refresh': 'Refresh inventory' };
export const operationWord = op => (Object.prototype.hasOwnProperty.call(OPERATION_WORDS, op) ? OPERATION_WORDS[op] : op);
// taskWords: a task as the task list shows it, with the workload its request
// named and, for a move, the destination by its name (OL-065).
export const taskWords = (job, nameOf = () => '') => {
  const words = [operationWord(job?.operation)];
  if (job?.workload) words.push(refWord(job.workload));
  if (job?.destination) words.push(`to ${nameOf(job.destination) || 'a linked server'}`);
  return words.join(' · ').replace(' · to ', ' to ');
};
const STATE_WORDS = { queued: 'Queued', running: 'Running', succeeded: 'Succeeded', failed: 'Failed', cancelled: 'Cancelled', interrupted: 'Interrupted' };
export const stateWord = state => STATE_WORDS[state] || state;

// Moves to resume: this server's move records that are neither finished nor
// its own any more (the Moves section lists them with Resume interrupted move).
export const toResume = profiles => (profiles || []).filter(p => p && p.destination && !p.owner && ['fencing', 'fenced', 'relinquished'].includes(p.phase));

// D-092. Match each unfinished move to the newest relevant task on its
// source. A source restart leaves an interrupted task. A destination
// failure can leave a failed task. Both may need the same Resume action.
// Show the recorded state again once the move leaves the list.
const about = (job, p) => {
  if (job.destination && job.destination !== p.destination) return false;
  if (job.operation === 'resume-move') return !!p.transaction && job.transaction === p.transaction && job.workload_id === p.id;
  if (p.transaction && ['move', 'auto-move'].includes(job.operation) && job.id !== p.transaction) return false;
  if (job.operation === 'move') return !!job.workload_id && job.workload_id === p.id;
  if (job.operation === 'auto-move') return !!job.workload && job.workload === `${p.kind}/${p.name}`;
  return job.operation === 'evacuate' && job.destination === p.destination;
};
export const resumeMarks = (tasks, profiles) => {
  const marks = new Set();
  const jobs = (Array.isArray(tasks) ? tasks : []).filter(job => job && typeof job === 'object');
  // Newest first; the agent sends that order, and a stable sort keeps it for equal times.
  const newest = [...jobs].sort((a, b) => String(b.created_at || '').localeCompare(String(a.created_at || '')));
  for (const p of toResume(profiles)) {
    const job = newest.find(j => about(j, p));
    if (job?.state === 'failed' || job?.state === 'interrupted') marks.add(job.id);
  }
  return marks;
};
export const NEEDS_RESUME = 'Move interrupted – needs Resume';
export const taskState = (job, marks) => (marks?.has?.(job?.id) ? NEEDS_RESUME : stateWord(job?.state));

// A receipt is evidence of acceptance only. History and detail can cross
// during a refresh. Never replace a terminal result with an older busy one.
export function moveOutcome(receipt, history, detail, marks) {
  const records = [detail, ...(history || [])].filter(job => job?.id === receipt.id && job.operation === 'auto-move');
  const job = records.find(j => ['succeeded', 'failed', 'interrupted', 'cancelled'].includes(j.state))
    || records.find(j => j.state === 'running' || j.state === 'queued');
  if (!job) return 'Task recorded. Check Tasks for its current status.';
  if (marks?.has(job.id)) return NEEDS_RESUME + '. Check Moves on the source before continuing.';
  if (job.state === 'failed' && Array.isArray(job.events) && job.events.at(-1)?.detail ===
      'the workload, mapping or available resources changed. No preparation started. Choose Plan the move again') {
    return 'Failed. The workload, mapping or available resources changed. No preparation started. Choose Plan the move again.';
  }
  return stateWord(job.state) + '. Check Tasks on the source for details.';
}
export const resumeNote = server => `Check the transfer step and the workload on both servers. Do not start a copy manually. Once the reported problem is fixed, open Manage → Moves on ${server || 'this server'} and choose Resume interrupted move.`;

export const eventText = text => (typeof text === 'string' && text.startsWith(PLAN_PREFIX) ? 'Move plan recorded' : text);

// What the page learns about a destination from a plan.
export const learned = plan => {
  if (!plan) return null;
  if (plan.old_destination) return { old: true };
  if (/locked/.test(plan.blocked || '')) return { unlocked: false };
  return plan.blocked ? null : { unlocked: true };
};

// Why the last start on a server failed (OL-064): the agent sends one fixed
// word and, for an LXC container, where LXC's own log is on that server. The
// page shows plain words and the place to look, never any log text.
const START_WORDS = {
  gate: "MOS NodeControl's start check refused it (this server does not own the workload)",
  config: 'LXC could not read its settings',
  network: 'its network device could not be set up',
  rootfs: 'its root filesystem or a mount could not be set up',
  exited: 'a container stopped right after it started',
  unhealthy: "a container's health check failed",
  oom: 'a container ran out of memory',
  missing: 'Docker created no container for it',
  port: 'a port it publishes is already in use on this server',
  unknown: 'the reason is not one MOS NodeControl recognises',
};
const SAFE_PATH = /^\/[A-Za-z0-9_./-]{1,512}$/;
export const startFailure = row => {
  if (!row?.start_failure) return null;
  const words = START_WORDS[row.start_failure] || START_WORDS.unknown;
  const where = row.kind === 'lxc'
    ? (SAFE_PATH.test(row.start_log || '') && !row.start_log.includes('..') ? `LXC's log: ${row.start_log}` : '')
    : `Docker's record: docker compose -p compose_${row.name} ps -a`;
  return { words, where };
};

// Text the agent wrote names servers and workloads by ID (OL-065 note 1).
// What a person reads shows the name this page already shows elsewhere; the
// ID stays as the part's title (hover text). Records keep the IDs: only the
// display changes, and no name from another server is trusted beyond the
// display this page already gives it.
const ID_TEXT = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g;
export const namedParts = (text, nameOf = () => '') => {
  const value = typeof text === 'string' ? text : String(text ?? '');
  const parts = [];
  let last = 0;
  for (const m of value.matchAll(ID_TEXT)) {
    const name = nameOf(m[0]);
    if (!name || name === m[0]) continue;
    if (m.index > last) parts.push({ text: value.slice(last, m.index) });
    parts.push({ text: name, title: m[0] });
    last = m.index + m[0].length;
  }
  if (last < value.length || !parts.length) parts.push({ text: value.slice(last) });
  return parts;
};
export const namedText = (text, nameOf) => namedParts(text, nameOf).map(p => p.text).join('');

// "Accepting workloads · Workload controls locked" read as one contradiction
// (OL-065 note 2). Two separate facts, each with what it means (D-047 words).
export const serverStates = (controls, server) => {
  if (!controls) return [];
  return [
    controls.maintenance
      ? { key: 'incoming', title: `Maintenance mode on ${server}`, note: `${server} takes no incoming moves, and MOS NodeControl starts nothing new on it.` }
      : { key: 'incoming', title: `Takes incoming moves on ${server}`, note: `${server} is not in maintenance. Authorized linked servers can move workloads here when controls are enabled.` },
    controls.workload_access === false
      ? { key: 'controls', title: `Read-only access to ${server}`, note: `To operate workloads, grant this link workload control under Manage → Linked servers on ${server}.` }
      : controls.unlocked
      ? { key: 'controls', title: `Workload controls enabled on ${server}`, note: `Starting, stopping and moving workloads on ${server} from this page is switched on.` }
      : { key: 'controls', title: `Workload controls locked on ${server}`, note: `Starting, stopping and moving workloads on ${server} from this page is switched off.` },
  ];
};
