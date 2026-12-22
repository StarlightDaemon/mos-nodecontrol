// The activity timeline: what each server's record says, merged by time.
// Every entry keeps the server that reported it, because a server can only
// speak for itself. Pure functions and a small store; no Vue in here.
import { operationWord, refWord } from './moveplan.js';

const TITLES = {
  'pairing-requested': 'Asked to pair with',
  'pairing-approved': 'Approved pairing with',
  'pairing-declined': 'Declined pairing with',
  'pairing-cancelled': 'Cancelled the pairing request to',
  'peer-added': 'Server added:',
  'peer-access': 'Linked server permissions changed',
  'network-mapping': 'Local network label changed',
  'storage-mapping': 'Local LXC storage approved',
  'host-change': 'Local host change',
  'return-route': 'Direct return permission changed',
  'peer-removed': 'Link removed:',
  'pairing-locked': 'Pairing locked',
  'pairing-unlocked': 'Pairing unlocked',
  'introduction-refused': 'Refused an automatic link with',
  'controls-enabled': 'Workload controls enabled',
  'controls-disabled': 'Workload controls locked',
  'profile-approved': 'Move preparation approved for workload',
  'address-changed': 'Address changed:',
  'alert-raised': 'Alert:',
  'alert-cleared': 'Alert ended:',
  'alert-settings': 'Notification settings changed',
  'pairing-autolock': 'Automatic pairing lock',
  'control-refused': 'Refused a control message in the name of',
  'control-unsigned': 'Took an unsigned control message from',
};
const DETAILS = {
  paired: 'paired with a code', introduced: 'added by a linked server', invitation: 'added from the console',
  here: 'removed on this server', 'by the other server': 'removed by the other server',
  'pairing locked': 'pairing is locked', 'introductions off': 'automatic links are turned off',
  'destination added': 'another destination', '10-digit code': 'with a 10-digit code',
  automatic: 'by itself, after the pairing timeout',
  completed: 'after the last direct link was confirmed',
  'unsigned request': 'the request was not signed, and that server has signed before',
  'unsigned answer': 'the answer was not signed, and that server has signed before',
  'bad signature': 'the signature was wrong',
  console: 'removed from the console',
};
// What an alert entry says, when it starts and when it ends.
const ALERTS = {
  'pool space': ['Pool space is running low', 'Pool space is back under the limit'],
  'cpu temperature': ['CPU temperature is over the limit', 'CPU temperature is back under the limit'],
  memory: ['Memory use is over the limit', 'Memory use is back under the limit'],
  'pool missing': ['The selected pool is not mounted', 'The selected pool is mounted again'],
  parity: ['A pool has had no successful parity sync for too long', 'A pool has a recent parity sync again'],
  'pool forecast': ['A pool is expected to be full within 14 days', 'A pool is no longer expected to fill within 14 days'],
  'test notification': ['Test notification sent', 'Test notification sent'],
};
// The agent writes the notification settings as short fixed words
// ("servers on, sender auto, pool 90, …"); the list says them in full.
const SETTING = { servers: 'linked servers', sender: 'sender', pool: 'pool limit', cpu: 'CPU limit', memory: 'memory limit', 'pool missing': 'pool not mounted', tasks: 'task results', grace: 'wait 10 minutes after a start', parity: 'parity sync limit', forecast: 'pool forecast' };
const UNIT = { pool: ' %', cpu: ' °C', memory: ' %', parity: ' days' };
export function settingsWords(detail) {
  return String(detail || '').split(', ').filter(Boolean).map(part => {
    const cut = part.lastIndexOf(' ');
    const key = part.slice(0, cut), value = part.slice(cut + 1);
    if (cut < 0 || !SETTING[key]) return part;
    return `${SETTING[key]} ${/^\d+$/.test(value) ? value + (UNIT[key] || '') : value}`;
  }).join(', ');
}
const WHO = { administrator: 'Administrator', console: 'Console', server: 'This server', peer: 'A linked server' };
export const GROUPS = { all: 'Everything', security: 'Pairing and controls', tasks: 'Tasks' };

const fingerprint = /^[0-9a-f]{64}$/;
const SERVER_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
// A fingerprint is shown as the server's name when this page knows it, else
// shortened: the full value is on the Manage view.
export const subjectName = (subject, names = {}) => {
  if (!subject) return '';
  if (names[subject]) return names[subject];
  return fingerprint.test(subject) ? `key ${subject.slice(0, 8)}…${subject.slice(-4)}` : subject;
};

// describe turns one entry into the two lines the list shows.
export function describe(entry, names = {}) {
  if (entry.kind === 'task') {
    const words = String(entry.detail || '').split(' ');
    const state = words.pop() || '';
    if (words.length) words[0] = operationWord(words[0]);
    // A move's destination is recorded by its ID (OL-065): say "to <name>".
    if (words.length === 3 && SERVER_ID.test(words[2])) words[2] = `to ${names[words[2]] || 'a linked server'}`;
    return { title: (words.length ? `Task · ${words.join(' ')}` : 'Task') + (state ? `: ${state}` : ''), note: '' };
  }
  if (entry.kind === 'alert-raised' || entry.kind === 'alert-cleared') {
    const ended = entry.kind === 'alert-cleared';
    if (entry.detail === 'server offline') {
      const name = subjectName(entry.subject, names);
      return { title: `${name} ${ended ? 'is answering again' : 'is not answering'}`, note: ended ? 'alert ended' : 'alert' };
    }
    // Storage notices name their pool in the subject: "parity-tank".
    const pool = /^(parity|forecast)-([A-Za-z0-9][A-Za-z0-9._-]{0,31})$/.exec(entry.subject || '');
    if (pool && entry.detail === 'parity') return { title: ended ? `Pool ${pool[2]} has a recent parity sync again` : `Pool ${pool[2]} has had no successful parity sync for too long`, note: ended ? 'alert ended' : 'alert' };
    if (pool && entry.detail === 'pool forecast') return { title: ended ? `Pool ${pool[2]} is no longer expected to fill within 14 days` : `Pool ${pool[2]} is expected to be full within 14 days`, note: ended ? 'alert ended' : 'alert' };
    const words = ALERTS[entry.detail];
    if (words) return { title: words[ended ? 1 : 0], note: entry.detail === 'test notification' ? '' : ended ? 'alert ended' : 'alert' };
  }
  if (entry.kind === 'pairing-autolock') {
    const off = entry.detail === 'off' || !entry.detail;
    return { title: off ? 'Automatic pairing lock turned off' : `Automatic pairing lock set to ${entry.detail}`, note: off ? '' : 'counted from the last pairing, unlock or change of this setting, whichever is latest' };
  }
  // An enable the page made by itself because the saved choice was on (D-081).
  if (entry.kind === 'controls-enabled' && entry.detail === 'automatic') return { title: TITLES[entry.kind], note: 'by itself, when an administrator opened the page' };
  if (entry.kind === 'alert-settings') return { title: TITLES[entry.kind], note: settingsWords(entry.detail) };
  if (entry.kind === 'control-unsigned') {
    const from = subjectName(entry.subject, names);
    return { title: from ? `${TITLES[entry.kind]} ${from}` : 'Took an unsigned control message from a linked server', note: 'that server has never signed a message; update MOS NodeControl on it' };
  }
  // Removal suggestions (D-066): who removed which server; nothing was removed here.
  if (entry.kind === 'removal-suggested') {
    return { title: `${subjectName(entry.detail, names) || 'A linked server'} removed its link to ${subjectName(entry.subject, names) || 'a server'}`, note: 'a suggestion to remove it here too; nothing was removed here' };
  }
  // Remote maintenance (D-069): subject is the other server's node ID.
  if (entry.kind === 'terminal-sent') return { title: `Read-only command sent to ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'terminal-received') return { title: `Read-only command from ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'terminal-allowed') return { title: 'Read-only commands from linked servers changed', note: entry.detail || '' };
  if (entry.kind === 'deploy-sent') return { title: `Compose project sent to ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'deploy-received') return { title: `Compose project from ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'deploy-allowed') return { title: 'Compose deploys from linked servers changed', note: entry.detail || '' };
  if (entry.kind === 'wake-sent') return { title: `Wake packet for ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'remote-allowed') return { title: 'Maintenance from linked servers changed', note: entry.detail || '' };
  if (entry.kind === 'remote-sent') return { title: `Maintenance sent to ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  if (entry.kind === 'remote-received') return { title: `Maintenance asked by ${names[entry.subject] || 'a linked server'}`, note: entry.detail || '' };
  // An action asked of, or by, a linked server from the Workloads view
  // (OL-084). The detail starts with the operation: say it in the page's words.
  if (entry.kind === 'command-sent' || entry.kind === 'command-received') {
    const words = String(entry.detail || '').split(' ');
    if (words[0]) words[0] = operationWord(words[0]);
    if (/^(lxc|docker|compose)\//.test(words[1] || '')) words[1] = refWord(words[1]);
    const other = names[entry.subject] || 'a linked server';
    return { title: entry.kind === 'command-sent' ? `Action sent to ${other}` : `Action asked by ${other}`, note: words.join(' ') };
  }
  // Placement tags and rules (D-067).
  if (entry.kind === 'tags-changed') return { title: 'Placement tags of this server changed', note: entry.detail === 'none' ? 'no tags' : (entry.detail || '').split(',').join(', ') };
  if (entry.kind === 'rule-changed') return { title: `Placement rule for ${entry.subject ? refWord(entry.subject) : 'a workload'} changed`, note: entry.detail === 'none' ? 'rule removed' : entry.detail || '' };
  if (entry.kind === 'removal-dismissed') return { title: `Suggestion to remove ${subjectName(entry.subject, names) || 'a server'} dismissed`, note: 'the link stays' };
  if (entry.kind === 'control-refused' && !entry.subject) return { title: 'Refused a control message in a linked server\'s name', note: DETAILS[entry.detail] || entry.detail || '' };
  const title = TITLES[entry.kind] || entry.kind;
  const about = subjectName(entry.subject, names);
  return { title: about ? `${title} ${about}` : title, note: DETAILS[entry.detail] || entry.detail || '' };
}

export const actor = (entry, server) => {
  const who = WHO[entry.actor] || 'Unknown';
  return entry.actor === 'server' ? server : `${who} on ${server}`;
};

export function createActivityStore(limit = 1000) {
  const byNode = new Map();
  const store = {
    cursor: '',
    observedAt: 0,
    apply(answer) {
      const seen = new Set();
      for (const node of answer?.nodes || []) {
        const id = node.node_id || '-';
        seen.add(id);
        const old = byNode.get(id);
        const fresh = Array.isArray(node.entries) ? node.entries : [];
        // A full answer replaces what was shown; otherwise it continues it.
        // A server that did not answer keeps what it said before.
        const entries = node.reachable && node.supported && node.full ? fresh : [...(old?.entries || []), ...fresh];
        byNode.set(id, {
          id, hostname: node.hostname || old?.hostname || id, local: !!node.local, reachable: !!node.reachable,
          supported: !!node.supported, persistent: !!node.persistent, entries: entries.slice(-limit),
        });
      }
      for (const id of [...byNode.keys()]) if (!seen.has(id)) byNode.delete(id);
      store.cursor = answer?.cursor || '';
      store.observedAt = answer?.observed_at || 0;
      return store.servers();
    },
    servers: () => [...byNode.values()].sort((a, b) => (b.local - a.local) || a.hostname.localeCompare(b.hostname)),
    // rows: newest first; entries of the same second keep each server's order.
    rows({ server = '', group = 'all' } = {}) {
      const out = [];
      for (const node of byNode.values()) {
        if (server && node.id !== server) continue;
        for (const entry of node.entries) {
          const task = entry.kind === 'task';
          if ((group === 'tasks' && !task) || (group === 'security' && task)) continue;
          out.push({ ...entry, node: node.id, server: node.hostname });
        }
      }
      return out.sort((a, b) => (a.time < b.time ? 1 : a.time > b.time ? -1 : a.node === b.node ? b.seq - a.seq : a.server.localeCompare(b.server)));
    },
  };
  return store;
}

// notes: what the reader must know about gaps before trusting the list.
export function notes(servers) {
  const out = [];
  for (const s of servers) {
    if (!s.reachable) out.push(`${s.hostname} is not answering. Its entries are missing from this list; that does not mean nothing happened there.`);
    else if (!s.supported) out.push(`${s.hostname} runs a version of MOS NodeControl without an activity record. Update it to see its entries.`);
    else if (!s.persistent) out.push(`${s.hostname} keeps its record in memory only, because no pool is selected there. It is lost when the agent restarts.`);
  }
  return out;
}
