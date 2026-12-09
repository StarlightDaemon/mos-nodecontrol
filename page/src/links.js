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

// removedText is the outcome of Remove link, with the count of linked
// servers told when the administrator asked to tell them.
export function removedText(result = {}, here, there, tell) {
  const base = result.remote ? `${here} and ${there} both removed their link.`
    : `${here} removed its link to ${there}. ${there} did not answer: remove its remaining entry on ${there} (Manage → Linked servers) when it answers again.`;
  if (!tell) return base;
  const n = result.told || 0;
  return `${base} ${n ? `${n} other linked server${n === 1 ? '' : 's'} ${n === 1 ? 'was' : 'were'} told; each shows a suggestion and removes nothing by itself.` : 'No other linked server took the notice.'}`;
}
