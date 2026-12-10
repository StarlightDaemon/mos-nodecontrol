// Deploying one Compose project to several servers (F-12, D-073): wording
// and the checks the page can make before it asks. Each receiving server
// checks everything again.

// The sealed request the page sends is at most 32 KiB, so the definition is
// at most 16 KiB of text.
export const MAX_DEFINITION = 16 * 1024;
// The agent's rule (agent/internal/control/deploy.go deployName): MOS's
// Compose names the project in lower case, so only lower-case names are
// safe from reaching another project.
const NAME = /^[a-z0-9][a-z0-9_-]{1,62}$/;
const TOP_LEVEL_NAME = /^\uFEFF?["']?name["']?[ \t]*:/m;
// The agent accepts only one top-level shape (deploy.go composeTopLevel):
// plain keys at the start of a line, LF or CRLF line ends.
const TOP_LEVEL_KEY = /^([a-z][a-z0-9_-]*|x-[A-Za-z0-9_.-]+):(?:[ \t]|$)/;
const NAME_LINE = 'Remove the top-level name: line: the project name comes from the name above.';
const SHAPE = 'Write the top level as plain keys at the start of a line (services:, volumes:, …), with no {…} or JSON form, indented top level, ?, tags, anchors, merge keys or quoted keys there, and ordinary line ends: another form could hide a top-level name:.';

export function topLevelProblem(yaml) {
  if (TOP_LEVEL_NAME.test(yaml)) return NAME_LINE;
  const text = yaml.startsWith('\uFEFF') ? yaml.slice(1) : yaml;
  if (/[\u0085\u2028\u2029\uFEFF]/.test(text)) return SHAPE;
  let keys = 0;
  for (let line of text.split('\n')) {
    if (line.endsWith('\r')) line = line.slice(0, -1);
    if (line.includes('\r')) return SHAPE;
    const rest = line.replace(/^[ \t]+/, '');
    if (!rest || rest.startsWith('#')) continue;
    if (line[0] === ' ') {
      if (!keys) return SHAPE;
      continue;
    }
    if (!keys && line.replace(/ +$/, '') === '---') continue;
    const m = TOP_LEVEL_KEY.exec(line);
    if (!m) return SHAPE;
    if (m[1] === 'name') return NAME_LINE;
    keys++;
  }
  return '';
}

export function definitionProblem(name, yaml, nodes) {
  if (!NAME.test(name || '')) return 'Choose a project name: 2 to 63 lower-case letters, digits, _ and -, starting with a letter or digit.';
  const size = new TextEncoder().encode(yaml || '').length;
  if (!size) return 'Paste a Compose definition (compose.yaml).';
  if (size > MAX_DEFINITION || JSON.stringify(yaml).length > 20000) return 'The Compose definition is too long: at most 16 KiB can be sent.';
  if (TOP_LEVEL_NAME.test(yaml)) return NAME_LINE;
  if (!nodes.length) return 'Choose at least one linked server.';
  const top = topLevelProblem(yaml);
  if (top) return top;
  return '';
}

export const allowText = on => on
  ? 'Linked servers may create Compose projects on this server through MOS. A name already in use here is refused.'
  : 'Linked servers cannot create Compose projects on this server.';

export function confirmText(name, servers, start) {
  return `Create the Compose project ${name} on ${servers.join(', ')}? Each server creates it through its own MOS, which downloads the images${start ? ' and starts it' : '; MOS starts a new project, so it is stopped again right after'}. Each copy is its own workload: MOS NodeControl does not keep them in step. No .env file is sent.`;
}

export function resultText(result, server) {
  if (result.created) return `${server}: ${result.message}.`;
  return `${server}: refused, ${result.message}.`;
}
