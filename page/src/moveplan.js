// Move a workload (OL-059): the words and decisions of the automatic and
// advanced modes, kept apart from Plugin.vue so they can be tested alone.
// New text uses the OL-060 glossary: server, linked server, move, prepare.

export const PLAN_PREFIX = 'plan ';

const KIND_WORDS = { lxc: 'LXC container', docker: 'Docker container', compose: 'Compose project' };
export const kindWord = kind => KIND_WORDS[kind] || kind;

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
  else if (known.unlocked === false) reason = 'workload controls are off on that server; turn them on there first';
  return { id, label: reason ? `${name(id)} (${reason})` : name(id), reason, disabled: !!reason };
});

// The plan travels in the task record as one event: "plan {json}".
export const planFrom = detail => {
  const events = detail?.events || [];
  for (let i = events.length - 1; i >= 0; i--) {
    const text = events[i]?.detail || '';
    if (text.startsWith(PLAN_PREFIX)) {
      try { return JSON.parse(text.slice(PLAN_PREFIX.length)); } catch { return null; }
    }
  }
  return null;
};

const mib = v => (v == null ? '–' : `${v} MiB`);
const CLASS_WORDS = { networked: 'Networked connection', local: 'Tied to the source server', setting: 'Setting' };

// The summary screen, as lines: what is created on each server, the pool
// mapping, budgets, the expected stop, ties and checks.
// source: the name of the source server.
export const summary = (plan, names = id => id, source = 'this server') => {
  if (!plan) return null;
  const memory = plan.memory_mib == null ? '–' : `${plan.memory_mib} MiB (${plan.memory_from === 'limit' ? "the workload's own limit, unchanged" : 'measured use plus a margin'})`;
  return {
    title: `Move ${plan.name} (${kindWord(plan.kind)}) from ${source} to ${names(plan.destination)}`,
    facts: [
      ['Memory to reserve on the destination', memory],
      ['Data size now', mib(plan.size_mib)],
      ['Archive limit', mib(plan.archive_mib)],
      ['Unpacked data limit', mib(plan.expanded_mib)],
      ['Pool', `${plan.source_pool || '–'} on ${source} → ${plan.destination_pool || '–'} on ${names(plan.destination)}`],
      ...(plan.kind === 'compose' && plan.bind_directory ? [['Bind data folder', plan.bind_directory]] : []),
    ],
    question: plan.memory_question || '',
    onSource: plan.on_source || [],
    onDestination: plan.on_destination || [],
    stop: plan.stop || '',
    ties: (plan.ties || []).map(t => ({ ...t, heading: CLASS_WORDS[t.class] || t.class, line: `${t.what}. ${t.fix}${t.refused ? ' (refused today: the move cannot start until this is fixed)' : ''}` })),
    checks: (plan.checks || []).map(c => ({ ...c, line: `${c.ok ? 'Passes' : 'Fails'}: ${c.what}${c.detail ? ` (${c.detail})` : ''}` })),
    blocked: plan.blocked || '',
    old: !!plan.old_destination,
  };
};

const positive = n => Number.isSafeInteger(n) && n > 0 && n <= 2 ** 30;

// The values automatic mode sends, from the plan and the operator's answer to
// its question. Nothing is filled in that the plan did not work out or the
// operator did not type.
export const autoFields = (plan, memoryAnswer) => {
  if (!plan) return null;
  const memory = plan.memory_mib ?? (positive(memoryAnswer) ? memoryAnswer : null);
  if (!positive(memory) || !positive(plan.archive_mib) || !positive(plan.expanded_mib)) return null;
  return { operation: 'auto-move', kind: plan.kind, name: plan.name, destination: plan.destination,
    memory_mib: memory, archive_mib: plan.archive_mib, expanded_mib: plan.expanded_mib,
    ...(plan.kind === 'compose' && plan.bind_directory ? { bind_directory: plan.bind_directory } : {}) };
};

// Ready to confirm: the plan found nothing that today's checks refuse.
export const canMove = (plan, memoryAnswer) => !!plan && !plan.blocked && !(plan.ties || []).some(t => t.refused)
  && !(plan.checks || []).some(c => !c.ok) && !!autoFields(plan, memoryAnswer);

// The one confirmation, as text.
export const confirmText = (plan, fields, names = id => id, source = 'this server') => [
  `Move ${plan.name} (${kindWord(plan.kind)}) from ${source} to ${names(plan.destination)}?`,
  `It stops on ${source} while its data is copied and starts on ${names(plan.destination)} after the copy is checked.`,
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
  preview: 'Check move', move: 'Move', 'preview-evacuation': 'Preview evacuation', evacuate: 'Evacuate', 'remove-retained': 'Permanent deletion of retained source data',
  'increase-storage': 'Increase move storage limits', start: 'Start', stop: 'Stop', restart: 'Restart', 'maintenance-on': 'Enter maintenance', 'maintenance-off': 'Leave maintenance',
  cancel: 'Cancel task', 'inventory-refresh': 'Refresh inventory' };
export const operationWord = op => OPERATION_WORDS[op] || op;
const STATE_WORDS = { queued: 'Queued', running: 'Running', succeeded: 'Succeeded', failed: 'Failed', cancelled: 'Cancelled', interrupted: 'Interrupted' };
export const stateWord = state => STATE_WORDS[state] || state;

export const eventText = text => (typeof text === 'string' && text.startsWith(PLAN_PREFIX) ? 'Move plan recorded' : text);

// What the page learns about a destination from a plan.
export const learned = plan => {
  if (!plan) return null;
  if (plan.old_destination) return { old: true };
  if (/locked/.test(plan.blocked || '')) return { unlocked: false };
  return plan.blocked ? null : { unlocked: true };
};
