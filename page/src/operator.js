// The MOS query runner receives only base64url-encoded, single-use ciphertext.
const pack = bytes => btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/, '');
const unpack = text => Uint8Array.from(atob(text.replaceAll('-','+').replaceAll('_','/')), c => c.charCodeAt(0));

export async function administer(query, action, fields = {}) {
  if (!globalThis.crypto?.subtle) throw new Error('Open this MOS page over HTTPS to use administrator controls.');
  const token = localStorage.getItem('authToken');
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

// The administrator chooses the other MOS origin. Each authenticated page
// creates only its own invitation and releases it to that exact window/origin.
export function pairing({admin, identity, status, review, changed, host = window}) {
  let outgoing, incoming, timer;
  const tag = 'mos-nodecontrol-pair-v1';
  const send = (peer, type, fields = {}) => peer.win.postMessage({tag, type, id:peer.id,...fields},peer.origin);
  const stop = () => { clearInterval(timer); outgoing = incoming = null; review(''); };
  function start(address) {
    if (!host.crypto?.subtle) throw new Error('Open MOS over HTTPS on both nodes.');
    const url = new URL(address.includes('://') ? address : 'https://' + address);
    if (url.protocol !== 'https:' || url.origin === host.location.origin || url.username || url.password || !['/','/plugins',host.location.pathname].includes(url.pathname)) throw new Error('Enter the HTTPS address of a different MOS node.');
    stop();
    const win = host.open(url.origin + host.location.pathname + host.location.search + host.location.hash,'_blank');
    if (!win) throw new Error('Allow the peer sign-in window in your browser.');
    const peer = outgoing = {win,origin:url.origin,id:host.crypto.randomUUID(),until:Date.now()+300000};
    const hello = () => {
      if (win.closed || Date.now()>peer.until) { stop(); status('Pairing ended. Choose Add node to retry.'); return; }
      const pin = identity(); if (pin && !peer.busy) send(peer,'hello',{pin});
    };
    hello(); timer = setInterval(hello,1200);
    status('Sign in and open MOS NodeControl in the other window, then approve the connection.');
  }
  async function approve() {
    const p = incoming;
    if (!p || p.busy || Date.now()>p.until) return;
    p.busy = true;
    try {
      p.invite = await admin('invite',{pin:p.pin});
      if (incoming!==p) return;
      send(p,'offer',{pin:identity(),invite:p.invite});
      status('Waiting for the other node to confirm.');
    } catch(e) {p.busy=false;status(e.message);}
  }
  async function receive(event) {
    const m = event.data;
    if (!m || m.tag!==tag || !event.origin.startsWith('https://') || event.origin===host.location.origin || !event.source || typeof m.id!=='string' || m.id.length!==36) return;
    const same = p => p && p.id===m.id && p.win===event.source && p.origin===event.origin && Date.now()<=p.until;
    try {
      if (m.type==='hello' && event.source===host.opener && /^[a-f0-9]{64}$/.test(m.pin)) {
        if (!incoming || Date.now()>incoming.until) {
          incoming={id:m.id,win:event.source,origin:event.origin,pin:m.pin,until:Date.now()+300000};
          review(event.origin);status('');
        }
      } else if (m.type==='offer' && same(outgoing) && !outgoing.busy && /^[a-f0-9]{64}$/.test(m.pin)) {
        const p=outgoing; p.busy=true;
        const invite=await admin('invite',{pin:m.pin});
        if (outgoing!==p) return;
        await admin('accept',{pin:m.pin,invite:m.invite});
        send(p,'confirm',{invite});status('Waiting for confirmation from '+p.origin);
      } else if (m.type==='confirm' && same(incoming) && incoming.invite) {
        const p=incoming;
        await admin('accept',{pin:p.pin,invite:m.invite});
        send(p,'done');stop();status('Node paired. Refreshing cluster inventory.');changed();
      } else if (m.type==='done' && same(outgoing) && outgoing.busy) {
        stop();status('Node paired. Refreshing cluster inventory.');changed();
      } else if (m.type==='cancel' && (same(incoming)||same(outgoing))) {
        stop();status('The other node ended pairing. You can retry.');
      }
    } catch(e) {cancel();status(e.message);}
  }
  function cancel() {const p=incoming||outgoing;if(p)send(p,'cancel');stop();}
  host.addEventListener('message',receive);
  return {start, approve, cancel, close(){host.removeEventListener('message',receive);stop();}};
}
