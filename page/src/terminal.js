// The cluster terminal (OL-056, D-074): wording only. The page sends a
// command's name; each server maps it to code that reads.

export const allowText = on => on
  ? 'Linked servers may run the read-only commands here (status, versions, uptime, memory, pools, disks, workloads, tasks, log). Nothing they send is run as typed.'
  : 'Linked servers cannot run commands here.';

// runTitle heads one run: the command and where it went.
export const runTitle = (command, target) => `${command} on ${target}`;

// resultText is one server's answer.
export const resultText = r => r.error ? `no answer: ${r.error}` : (r.output || '(no output)');

export const KEEP = 5;
