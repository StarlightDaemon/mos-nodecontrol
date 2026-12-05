// The MOS query runner receives only base64url-encoded, single-use ciphertext.
const pack = bytes => btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/, '');
const unpack = text => Uint8Array.from(atob(text.replaceAll('-','+').replaceAll('_','/')), c => c.charCodeAt(0));

export async function administer(query, action, fields = {}, token = localStorage.getItem('authToken')) {
  if (!globalThis.crypto?.subtle) throw new Error('Open this MOS page over HTTPS to use administrator controls.');
  if (!token) throw new Error('Sign in to MOS and reopen the plugin.');
  const server = await query('challenge');
  const algorithm = { name: 'ECDH', namedCurve: 'P-256' };
  const remote = await crypto.subtle.importKey('raw', unpack(server), algorithm, false, []);
  const pair = await crypto.subtle.generateKey(algorithm, false, ['deriveBits']);
  const secret = await crypto.subtle.deriveBits({name:'ECDH',public:remote},pair.privateKey,256);
  const key = await crypto.subtle.importKey('raw',await crypto.subtle.digest('SHA-256',secret),'AES-GCM',false,['encrypt']);
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const body = new TextEncoder().encode(JSON.stringify({ action, token, ...fields }));
  const data = await crypto.subtle.encrypt({name:'AES-GCM',iv},key,body);
  return query('desktop',server,pack(await crypto.subtle.exportKey('raw',pair.publicKey)),pack(iv),pack(data));
}

// The journal deduplicates one request ID per authenticated actor. Keep the
// original ID across timeouts and page reloads until the GUI has its receipt.
// Only a digest and a random request ID are stored in this tab.
export function taskSubmitter(query) {
  const memory = new Map();
  return async function submitTask(originNode, command) {
    const token = localStorage.getItem('authToken');
    if (!token) throw new Error('Sign in to MOS and reopen the plugin.');
    if (command.operation === 'cancel') {
      // Cancellation addresses an existing task directly.
      try {
        return await administer(query, 'command', {command}, token);
      } catch (err) {
        let task;
        try { task = await query('control', command.node, 'detail', command.name); } catch { /* Keep the original error. */ }
        if (task?.id === command.name && task.state === 'cancelled') return task;
        throw err;
      }
    }
    if (!globalThis.crypto?.subtle) throw new Error('Open MOS over HTTPS to submit a task.');
    let account;
    try {
      const claims = JSON.parse(new TextDecoder().decode(unpack(token.split('.')[1])));
      if (claims.id == null) throw new Error();
      account = [claims.id, claims.username ?? null];
    } catch {
      throw new Error('Sign in to MOS again before submitting a task.');
    }
    // Account claims only group browser receipts. MOS authenticates the sealed
    // session and the agent verifies the actual actor before enqueuing work.
    const fields = Object.entries(command).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0);
    const descriptor = JSON.stringify([originNode, account, fields]);
    const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(descriptor));
    const slot = 'mos-nodecontrol:request:' + pack(digest);
    let request = memory.get(slot);
    if (!request) {
      try { request = globalThis.sessionStorage?.getItem(slot); } catch { /* Tab storage disabled. */ }
    }
    request ||= crypto.randomUUID();
    try {
      if (!globalThis.sessionStorage) throw new Error();
      globalThis.sessionStorage.setItem(slot, request);
      memory.delete(slot);
    } catch { memory.set(slot, request); }

    let task;
    try {
      task = await administer(query, 'command', {command:{...command, request_id:request}}, token);
      if (!task?.id || task.request_id !== request || task.operation !== command.operation) {
        throw new Error('Missing task acknowledgement.');
      }
    } catch (err) {
      // A timeout can follow a committed enqueue. Check the receiving node.
      // An absent history entry is inconclusive because recent history is bounded.
      try {
        const history = await query('control', command.node, 'history');
        task = history.find(row => row.request_id === request && row.operation === command.operation);
      } catch { /* A retry will use the same durable journal key. */ }
      if (!task?.id || task.request_id !== request || task.operation !== command.operation) {
        throw new Error(err.message + ' The task is unconfirmed. Repeating this action in this tab reuses its request ID.');
      }
    }
    try { globalThis.sessionStorage?.removeItem(slot); } catch { /* Storage unavailable. */ }
    memory.delete(slot);
    return task;
  };
}
