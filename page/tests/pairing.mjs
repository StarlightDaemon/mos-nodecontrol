import assert from 'node:assert/strict';
import { webcrypto } from 'node:crypto';
import { pairing } from '../src/operator.js';

const state = () => ({links:[],prompts:[],messages:[],calls:[]});
const a=state(), b=state();
function host(name) {
  return {crypto:webcrypto, location:{origin:'https://'+name+'.example',pathname:'/plugins/nodecontrol',search:'',hash:''},
    addEventListener(_,fn){this.receive=fn;},removeEventListener(){delete this.receive;}};
}
const left=host('left'), right=host('right');
let inFlight=[];
const clocks = new Map();
let clockId = 0;
const originalSet = globalThis.setInterval, originalClear = globalThis.clearInterval;
globalThis.setInterval = fn => { clocks.set(++clockId, fn); return clockId; };
globalThis.clearInterval = id => clocks.delete(id);
let drop;
let delayedAccept;

function post(from,to,source,msg,target){
  assert.equal(target,to.location.origin);
  assert.ok(!Object.keys(msg).some(k=>['token','command','password'].includes(k)));
  if (msg.type === drop) { drop = null; return; }
  inFlight.push(Promise.resolve().then(()=>to.receive({data:msg,source,origin:from.location.origin})));
}
const wRight={postMessage:(msg,origin)=>post(left,right,wLeft,msg,origin)};
const wLeft={postMessage:(msg,origin)=>post(right,left,wRight,msg,origin)};
left.open=()=>wRight;right.opener=wLeft;
function create(host,s,pin) {
  return pairing({host,identity:()=>pin,review:value=>s.prompts.push(value),status:value=>s.messages.push(value),
    changed:()=>s.complete=true,admin:async(action,{pin:other,invite})=>{
      s.calls.push(action);
      if(action==='invite') return pin+'-'+other;
      if (delayedAccept && host === left) await delayedAccept;
      assert.equal(invite,other+'-'+pin);s.links.push(other);
    }});
}
async function settle(){while(inFlight.length){const batch=inFlight;inFlight=[];await Promise.all(batch);}}
const pa=create(left,a,'a'.repeat(64)),pb=create(right,b,'b'.repeat(64));
try {
  assert.throws(()=>pa.start('http://right.example'));
  pa.start(right.location.origin);await settle();
  assert.equal(b.prompts.at(-1),left.location.origin);
  assert.deepEqual(a.calls,[]);assert.deepEqual(b.calls,[]);
  await right.receive({origin:'https://wrong.example',source:{},data:{tag:'mos-nodecontrol-pair-v1',id:webcrypto.randomUUID(),type:'hello',pin:'c'.repeat(64)}});
  assert.equal(b.prompts.at(-1),left.location.origin);
  await pb.approve();await settle();
  assert.deepEqual(a.calls,['invite','accept']);assert.deepEqual(b.calls,['invite','accept']);
  assert.equal(a.complete,true);assert.equal(b.complete,true);
  pa.start(right.location.origin);await settle();pb.cancel();await settle();
  assert.match(a.messages.at(-1),/ended pairing/);
  assert.equal(a.links.length,1);
  for (const stage of ['hello','offer','confirm','done']) {
    a.complete = b.complete = false;
    const before = a.calls.length;
    drop = stage;
    pa.start(right.location.origin); await settle();
    for (const tick of [...clocks.values()]) tick();
    await settle(); await pb.approve(); await settle();
    for (const tick of [...clocks.values()]) tick();
    await settle(); assert.equal(a.complete,true,stage); assert.equal(b.complete,true,stage);
    assert.equal(a.calls.length,before+2); assert.equal(clocks.size,0);
  }
  pa.start(right.location.origin); await settle();
  wLeft.closed = true;
  for (const tick of [...clocks.values()]) tick();
  await settle();
  assert.match(b.messages.at(-1),/interrupted/);
  assert.equal(b.prompts.at(-1),'');
  pa.cancel(); wLeft.closed = false;
  pa.start(right.location.origin); await settle();
  let resume;
  delayedAccept = new Promise(resolve => { resume=resolve; });
  await pb.approve();
  for (let i=0; i<4; i++) await Promise.resolve();
  pa.cancel(); resume(); await settle();
  assert.equal(clocks.size,0);
  assert.match(b.messages.at(-1),/ended pairing/);
  console.log('PASS bilateral GUI pairing, origin checks, decline, lost messages, interrupted approval and peer window closure');
} finally {pa.close();pb.close();globalThis.setInterval=originalSet;globalThis.clearInterval=originalClear;}
