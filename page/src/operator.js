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

// The administrator chooses the other MOS origin. Each authenticated page
// creates only its own invitation and releases it to that exact window/origin.

export function pairing({admin, identity, status, review, changed, active = () => {}, host = window}) {
  const tag = 'mos-nodecontrol-pair-v1';
  const lifetime = 5 * 60 * 1000;
  let pending, previous, timer;
  const send = (p, type, fields = {}) => p.win.postMessage({tag, type, id:p.id, ...fields}, p.origin);
  const sameWindow = (p, event) => p && p.id === event.data.id && p.win === event.source &&
    p.origin === event.origin && Date.now() < p.until;

  function stop(confirmedInvite) {
    if (pending) {
      const {id, win, origin, until} = pending;
      previous = {id, win, origin, until, confirmedInvite};
    }
    clearInterval(timer);
    pending = null;
    review('');
    active(false);
  }
  function tick() {
    const p = pending;
    if (!p) return;
    if (p.win.closed || Date.now() >= p.until) {
      stop();
      status('Pairing interrupted. Choose Add node again to complete the connection.');
      return;
    }
    if (p.confirm) send(p, 'confirm', {invite:p.confirm});
    else if (p.offer) send(p, 'offer', {pin:p.localPin, invite:p.offer});
    else if (p.initiator && !p.busy) send(p, 'hello', {pin:p.localPin});
  }
  function begin(p) {
    pending = p;
    active(true);
    timer = setInterval(tick, 1200);
  }
  function start(address) {
    if (pending) throw new Error('Finish or cancel the current connection first.');
    if (!host.crypto?.subtle) throw new Error('Open MOS over HTTPS on both nodes.');
    const localPin = identity();
    if (!/^[a-f0-9]{64}$/.test(localPin)) throw new Error('Wait for the local node identity to load.');
    const url = new URL(address.includes('://') ? address : 'https://' + address);
    if (url.protocol !== 'https:' || url.origin === host.location.origin || url.username || url.password ||
        !['/', '/plugins', host.location.pathname].includes(url.pathname)) {
      throw new Error('Enter the HTTPS address of a different MOS node.');
    }
    const win = host.open(url.origin + host.location.pathname + host.location.search + host.location.hash, '_blank');
    if (!win) throw new Error('Allow the peer sign-in window in your browser.');
    begin({win, origin:url.origin, id:host.crypto.randomUUID(), localPin, initiator:true, until:Date.now()+lifetime});
    status('Sign in and open MOS NodeControl in the other window, then approve the connection.');
    tick();
  }
  async function approve() {
    const p = pending;
    if (!p || p.initiator || p.busy || p.offer || Date.now() >= p.until) return;
    p.busy = true;
    try {
      const localPin = identity();
      if (!/^[a-f0-9]{64}$/.test(localPin)) throw new Error('Wait for the local node identity to load.');
      const invite = await admin('invite', {pin:p.pin});
      if (pending !== p) return;
      p.localPin = localPin;
      p.offer = invite;
      review('');
      status('Waiting for the other node to confirm.');
      tick();
    } catch (e) {
      if (pending === p) status(e.message);
    } finally { p.busy = false; }
  }
  async function receive(event) {
    const m = event.data;
    if (!m || m.tag !== tag || !event.origin.startsWith('https://') || event.origin === host.location.origin ||
        !event.source || event.source.closed || typeof m.id !== 'string' || m.id.length !== 36) return;
    if (sameWindow(previous, event)) {
      if (previous.confirmedInvite && m.type === 'confirm' && m.invite === previous.confirmedInvite) send(previous, 'done');
      return;
    }
    if (!pending && m.type === 'hello' && event.source === host.opener && /^[a-f0-9]{64}$/.test(m.pin)) {
      begin({id:m.id, win:event.source, origin:event.origin, pin:m.pin, until:Date.now()+lifetime});
      review(event.origin);
      status('');
      return;
    }
    const p = pending;
    if (!sameWindow(p, event)) return;
    if (m.type === 'cancel') {
      stop();
      status('The other node ended pairing. Choose Add node to reconnect.');
      return;
    }
    if (p.busy) return;
    try {
      if (p.initiator && m.type === 'offer' && !p.confirm && /^[a-f0-9]{64}$/.test(m.pin)) {
        p.busy = true;
        const invite = await admin('invite', {pin:m.pin});
        if (pending !== p) return;
        await admin('accept', {pin:m.pin, invite:m.invite});
        if (pending !== p) return;
        p.confirm = invite;
        status('Waiting for confirmation from '+p.origin);
        tick();
      } else if (!p.initiator && m.type === 'confirm' && p.offer) {
        p.busy = true;
        await admin('accept', {pin:p.pin, invite:m.invite});
        if (pending !== p) return;
        send(p, 'done');
        stop(m.invite);
        status('Node paired. Refreshing cluster inventory.');
        changed();
      } else if (p.initiator && m.type === 'done' && p.confirm) {
        stop();
        status('Node paired. Refreshing cluster inventory.');
        changed();
      }
    } catch (e) {
      if (pending === p) { cancel(); status(e.message); }
    } finally { p.busy = false; }
  }
  function cancel() {
    if (pending) send(pending, 'cancel');
    stop();
    status('Pairing ended. Choose Add node to reconnect.');
  }
  host.addEventListener('message', receive);
  return {start, approve, cancel, close() {host.removeEventListener('message', receive); stop();}};
}
