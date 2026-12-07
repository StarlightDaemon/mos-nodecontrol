// Activity wording for a control message that a server's root process
// refused because it was unsigned or wrongly signed (D-041).
import assert from 'node:assert/strict';
import { actor, describe } from '../src/activity.js';

const key = 'ab'.repeat(32);
const names = { [key]: 'nas-b' };
for (const [detail, note] of [
  ['unsigned request', 'the request was not signed, and that server has signed before'],
  ['unsigned answer', 'the answer was not signed, and that server has signed before'],
  ['bad signature', 'the signature was wrong'],
]) {
  const entry = { kind: 'control-refused', actor: 'server', subject: key, detail };
  assert.deepEqual(describe(entry, names), { title: 'Refused a control message in the name of nas-b', note });
  assert.equal(actor(entry, 'nas-a'), 'nas-a', 'the refusal is the server\'s own act');
}
// A server this page has no name for is shown by its short key; a server
// that is no longer in the registry has no key at all.
assert.equal(describe({ kind: 'control-refused', actor: 'server', subject: key, detail: 'bad signature' }).title, 'Refused a control message in the name of key abababab…abab');
assert.equal(describe({ kind: 'control-refused', actor: 'server', subject: '', detail: 'bad signature' }).title, 'Refused a control message in a paired server\'s name');
console.log('PASS control: refused control messages in the Activity view');

// A message taken without a signature, from a server that has never signed.
{
  const entry = { kind: 'control-unsigned', actor: 'server', subject: key, detail: '' };
  assert.deepEqual(describe(entry, names), { title: 'Took an unsigned control message from nas-b', note: 'that server has never signed a message; update MOS NodeControl on it' });
  assert.equal(describe({ ...entry, subject: '' }).title, 'Took an unsigned control message from a paired server');
  assert.equal(actor(entry, 'nas-a'), 'nas-a');
}
console.log('PASS control: unsigned control messages in the Activity view');
