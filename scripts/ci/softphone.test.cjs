const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const script = fs.readFileSync('pages/phone.js', 'utf8');
function fixture() {
 const listeners = {};
 const documentListeners = {};
 const navigations = [];
 const status = {textContent:''};
 const sent = [];
 const frame = {contentWindow:{postMessage:(message,origin)=>sent.push({message,origin})}};
 const panel = {dataset:{origin:'https://phone.example.test',messages:JSON.stringify({readyEvent:'ready',startEvent:'call_started',endEvent:'call_ended',dialEvent:'dial'})},querySelector:selector=>selector==='iframe'?frame:status};
 const document = {baseURI:'https://core.example.test/m/phone/softphone',body:{dataset:{context:'',csrf:''}},querySelector:selector=>selector==='[data-softphone]'?panel:status,addEventListener:(event,fn)=>documentListeners[event]=fn,querySelectorAll:()=>[]};
 const parent = {postMessage:(message,origin)=>navigations.push({message,origin})};
 vm.runInNewContext(script,{document,URL,window:{parent,addEventListener:(event,fn)=>listeners[event]=fn},CustomEvent:class{},HTMLFormElement:class{}});
 return {listeners,status,frame,sent,parent,documentListeners,navigations};
}
test('softphone rejects messages from another origin and another source',()=>{
 const f=fixture();
 f.listeners.message({source:f.frame.contentWindow,origin:'https://attacker.example.test',data:{type:'readyEvent'}});
 assert.equal(f.status.textContent,'');
 f.listeners.message({source:{},origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.status.textContent,'');
 f.listeners.message({source:f.frame.contentWindow,origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.status.textContent,'Phone ready.');
 for(const [type,want] of [['startEvent','Call in progress.'],['endEvent','Call ended.']]) {
 f.listeners.message({source:f.frame.contentWindow,origin:'https://phone.example.test',data:{type}});assert.equal(f.status.textContent,want);
 }
});
test('dial uses the provider message map and exact allowed origin',()=>{
 const f=fixture();f.listeners['phone:dial']({detail:{type:'dial',to_e164:'+15555550100'}});
 assert.equal(f.sent.length,1);assert.equal(f.sent[0].message.type,'dialEvent');assert.equal(f.sent[0].origin,'https://phone.example.test');
});

test('intake result navigates through the core bridge with returned lead params',()=>{
 const f=fixture();
 const detail={xhr:{getResponseHeader:()=> 'application/json',responseText:JSON.stringify({lead_id:'synthetic-lead',phone_number:'+15555550123',navigate:{module:'intake',tab:'leads',params:{lead:'synthetic-lead'}}})}};
 f.documentListeners['htmx:beforeSwap']({detail});
 assert.equal(detail.shouldSwap,false);
 assert.deepEqual(JSON.parse(JSON.stringify(f.navigations)),[{message:{type:'togavsu:navigate',page:'/modules/intake/tabs/leads',params:{lead:'synthetic-lead'}},origin:'https://core.example.test'}]);
});
test('unlinked intake result shows the staff message',()=>{
 const f=fixture();
 f.documentListeners['htmx:beforeSwap']({detail:{xhr:{getResponseHeader:()=> 'application/json',responseText:JSON.stringify({message:"The intake module isn't linked."})}}});
 assert.equal(f.status.textContent,"The intake module isn't linked.");
 assert.equal(f.navigations.length,0);
});
