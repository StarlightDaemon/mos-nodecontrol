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
function post(from,to,source,msg,target){
  assert.equal(target,to.location.origin);
  assert.ok(!Object.keys(msg).some(k=>['token','command','password'].includes(k)));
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
  console.log('PASS two GUI windows, exact origins, explicit approval, bilateral enrollment and decline');
} finally {pa.close();pb.close();}
