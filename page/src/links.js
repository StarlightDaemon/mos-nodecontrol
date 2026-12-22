// Link hints and removal suggestions (OL-027, D-066): wording only. Neither
// adds nor removes a link: a hint leads to the normal Pair with its compared
// code, a suggestion to the normal Remove link.

// hintsNote says what asking the linked servers found. label names a
// server by its node ID.
export function hintsNote(result = {}, label = id => id) {
  const hints = result.hints || [], missing = result.unanswered || [];
  const parts = [];
  if (!hints.length) parts.push('Your linked servers know no server that is not linked here.');
  else parts.push(`${hints.length} server${hints.length === 1 ? '' : 's'} linked to your linked servers ${hints.length === 1 ? 'is' : 'are'} not linked here. Pair asks ${hints.length === 1 ? 'it' : 'each'} for a code to compare, as always.`);
  if (missing.length) parts.push(`No list from ${missing.map(label).join(', ')} (not answering, or MOS NodeControl there is older).`);
  return parts.join(' ');
}

// suggestionText is one waiting suggestion as a sentence.
export function suggestionText(s = {}, label = id => id) {
  return `${label(s.from)} removed its link to ${label(s.node_id)}. Remove it here too?`;
}

export function linkPhase(p) {
  const names = {
    registered: 'prepared profile',
    owner: 'owned here',
    transferred: 'retained copy here',
    cleaned: 'local copy removed',
    unknown: 'ownership could not be checked',
  };
  return names[p.phase] || 'unfinished move';
}

// removedText is the outcome of Remove link, with the count of linked
// servers told when the administrator asked to tell them.
export function removedText(result = {}, here, there, tell, label = id => id) {
  const base = result.remote ? `${here} and ${there} both removed their link.`
    : `${here} removed its link to ${there}. Confirmation from ${there} is pending. Open Manage → Linked servers on ${there} and remove the entry there if it remains.`;
  if (!tell) return base;
  const n = result.told || 0;
  const sent = n ? `${n} other linked server${n === 1 ? '' : 's'} ${n === 1 ? 'was' : 'were'} told. Each administrator reviews the suggestion separately.` : 'No other linked server confirmed the notice.';
  const pending = result.pending?.length ? ` Check pending notices on ${result.pending.map(label).join(', ')}.` : '';
  return `${base} ${sent}${pending}`;
}
