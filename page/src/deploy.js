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

export function definitionProblem(name, yaml, nodes) {
  if (!NAME.test(name || '')) return 'Choose a project name: 2 to 63 lower-case letters, digits, _ and -, starting with a letter or digit.';
  const size = new TextEncoder().encode(yaml || '').length;
  if (!size) return 'Paste a Compose definition (compose.yaml).';
  if (size > MAX_DEFINITION || JSON.stringify(yaml).length > 20000) return 'The Compose definition is too long: at most 16 KiB can be sent.';
  if (TOP_LEVEL_NAME.test(yaml)) return 'Remove the top-level name: line: the project name comes from the name above.';
  if (!nodes.length) return 'Choose at least one linked server.';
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
