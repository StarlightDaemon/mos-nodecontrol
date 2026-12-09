// Placement tags and rules (F-09, D-067): wording and the same check the
// agent makes. The agent's check is the one that counts; the page only
// shows it before a move is planned.

// parseTags turns "ssd, gpu" into ["gpu", "ssd"]: trimmed, no repeats.
export const parseTags = text => [...new Set(String(text || '').split(/[\s,]+/).map(t => t.trim()).filter(Boolean))].sort();

export const ruleWords = (rule = {}) => {
  const parts = [];
  if (rule.needs?.length) parts.push('needs ' + rule.needs.join(', '));
  if (rule.avoid?.length) parts.push('avoids ' + rule.avoid.join(', '));
  return parts.join('; ') || 'no rule';
};

// unmet says why a server's tags do not meet a rule, '' when they do; tags
// null or undefined means the server did not report them.
export function unmet(rule, tags) {
  if (!rule || (!rule.needs?.length && !rule.avoid?.length)) return '';
  if (!Array.isArray(tags)) return 'placement rule: tags not reported, counts as not met';
  const missing = (rule.needs || []).filter(t => !tags.includes(t));
  const avoided = (rule.avoid || []).filter(t => tags.includes(t));
  const parts = [];
  if (missing.length) parts.push('lacks ' + missing.join(', '));
  if (avoided.length) parts.push('has ' + avoided.join(', '));
  return parts.length ? 'placement rule: ' + parts.join('; ') : '';
}

// withRule marks destination choices that a workload's rule excludes. They
// stay in the list, disabled, with the reason.
export const withRule = (choices, rule, servers = {}) => choices.map(choice => {
  if (choice.disabled) return choice;
  const reason = unmet(rule, servers[choice.id]);
  return reason ? { ...choice, label: `${choice.label} (${reason})`, reason, disabled: true } : choice;
});

export const tagsText = tags => tags?.length ? tags.join(', ') : 'none';
