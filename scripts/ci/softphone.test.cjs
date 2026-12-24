const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const script = fs.readFileSync('pages/phone.js', 'utf8');
function fixture(dial,dialLabel) {
 const listeners = {};
 const documentListeners = {};
 const navigations = [];
 const status = {textContent:''};
 const sent = [];
 const frame = {contentWindow:{postMessage:(message,origin)=>sent.push({message,origin})}};
 const panel = {dataset:{dial:dial||'',dialLabel:dialLabel||'',origin:'https://phone.example.test',messages:JSON.stringify({readyEvent:'ready',startEvent:'call_started',endEvent:'call_ended',dialEvent:'dial'})},querySelector:selector=>selector==='iframe'?frame:status};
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

test('a tab opened by click-to-call dials once when the provider is ready',()=>{
 const f=fixture('+15555550100');
 assert.equal(f.sent.length,0);
 f.listeners.message({source:{},origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.sent.length,0);
 f.listeners.message({source:f.frame.contentWindow,origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.sent.length,1);assert.equal(f.sent[0].message.type,'dialEvent');assert.equal(f.sent[0].message.to_e164,'+15555550100');assert.equal(f.sent[0].origin,'https://phone.example.test');
 f.listeners.message({source:f.frame.contentWindow,origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.sent.length,1);
});
test('a click-to-call result navigates to the softphone tab with its intent',()=>{
 const f=fixture();
 const detail={xhr:{getResponseHeader:()=> 'application/json',responseText:JSON.stringify({id:'synthetic-intent',dial:{type:'dial',to_e164:'+15555550100'},navigate:{module:'phone',tab:'softphone',params:{intent:'synthetic-intent'}}})}};
 f.documentListeners['htmx:beforeSwap']({detail});
 assert.deepEqual(JSON.parse(JSON.stringify(f.navigations)),[{message:{type:'togavsu:navigate',page:'/modules/phone/tabs/softphone',params:{intent:'synthetic-intent'}},origin:'https://core.example.test'}]);
});
test('a click-to-call tab says whom it is dialing when the provider is ready',()=>{
 const f=fixture('+15555550100','Avery Sample at (555) 555-0100');
 f.listeners.message({source:f.frame.contentWindow,origin:'https://phone.example.test',data:{type:'readyEvent'}});
 assert.equal(f.status.textContent,'Dialing Avery Sample at (555) 555-0100.');
 assert.equal(f.sent.length,1);
});

// Builds the page script with forms and links the test supplies.
function pageFixture({links=[],backs=[],contexts=[]}={}) {
 const documentListeners = {};
 const windowListeners = {};
 const fetched = [];
 const status = {textContent:''};
 class HTMLFormElement { constructor(action){this.action=action;this.method='post';} }
 const parent = {postMessage:()=>{}};
 const document = {baseURI:'https://core.example.test/m/phone/matter',body:{dataset:{context:'old-token',csrf:''}},
  querySelector:selector=>selector==='[data-softphone]'?null:status,
  addEventListener:(event,fn)=>documentListeners[event]=fn,
  querySelectorAll:selector=>selector==='[name=context]'?contexts:selector.startsWith('a[')?links:selector==='input[name=back]'?backs:[]};
 const fetch = async (url,opts)=>{fetched.push(url);return {json:async()=>({ok:true})};};
 vm.runInNewContext(script,{document,URL,URLSearchParams,FormData:class{},fetch,window:{parent,addEventListener:(event,fn)=>windowListeners[event]=fn},CustomEvent:class{},HTMLFormElement});
 return {documentListeners,windowListeners,fetched,HTMLFormElement,parent};
}
test('layout forms submit as plain forms; other posts go through the JSON fallback',async()=>{
 const f=pageFixture();
 let prevented=false;
 await f.documentListeners.submit({target:new f.HTMLFormElement('/m/phone/layout/panel'),preventDefault:()=>{prevented=true;}});
 assert.equal(prevented,false);
 assert.equal(f.fetched.length,0);
 await f.documentListeners.submit({target:new f.HTMLFormElement('https://core.example.test/m/phone/layout/reset'),preventDefault:()=>{prevented=true;}});
 assert.equal(prevented,false);
 await f.documentListeners.submit({target:new f.HTMLFormElement('/m/phone/api/calls/c1/handled'),preventDefault:()=>{prevented=true;}});
 assert.equal(prevented,true);
 assert.deepEqual(f.fetched,['/m/phone/api/calls/c1/handled']);
});
test('a refreshed context token reaches the layout links, return addresses and fields',()=>{
 const attrs={href:'/m/phone/matter?context=old-token&edit=1'};
 const link={getAttribute:k=>attrs[k],setAttribute:(k,v)=>{attrs[k]=v;}};
 const plain={href:'/m/phone/help'};
 const other={getAttribute:k=>plain[k],setAttribute:(k,v)=>{plain[k]=v;}};
 const back={value:'/m/phone/matter?context=old-token&calls_cursor=c2'};
 const field={value:'old-token'};
 const f=pageFixture({links:[link,other],backs:[back],contexts:[field]});
 f.windowListeners.message({source:f.parent,origin:'https://core.example.test',data:{type:'togavsu:context.token',token:'new-token'}});
 assert.equal(attrs.href,'/m/phone/matter?context=new-token&edit=1');
 assert.equal(plain.href,'/m/phone/help');
 assert.equal(back.value,'/m/phone/matter?context=new-token&calls_cursor=c2');
 assert.equal(field.value,'new-token');
});

// Builds the page script with a status element that can hold a link.
function linkFixture() {
 const documentListeners = {};
 const opened = [];
 const navigations = [];
 const status = {textContent:'',children:[],replaceChildren(...nodes){this.textContent='';this.children=nodes;}};
 const document = {baseURI:'https://core.example.test/m/phone/matter/click-to-call',body:{dataset:{context:'',csrf:''}},
  querySelector:selector=>selector==='[data-softphone]'?null:status,
  createElement:tag=>({tag,attributes:{},set innerHTML(v){throw new Error('the link must not be built from HTML');}}),
  addEventListener:(event,fn)=>documentListeners[event]=fn,querySelectorAll:()=>[]};
 const window = {parent:{postMessage:(message,origin)=>navigations.push({message,origin})},addEventListener:()=>{},open:(...a)=>opened.push(a),location:{set href(v){opened.push(v);}}};
 vm.runInNewContext(script,{document,URL,window,open:(...a)=>opened.push(a),CustomEvent:class{},HTMLFormElement:class{}});
 const answer = result => documentListeners['htmx:beforeSwap']({detail:{xhr:{getResponseHeader:()=> 'application/json',responseText:JSON.stringify(result)}}});
 return {status,opened,navigations,answer};
}
test('a click-to-call answer with open_url becomes one link the person clicks',()=>{
 for (const open_url of ['zoomphonecall://+15555550100','https://voice.example.test/u/0/calls?a=nc,%2B15555550100']) {
  const f=linkFixture();
  f.status.textContent='Saved.';
  f.answer({id:'synthetic-intent',to_e164:'+15555550100',matter_id:'',accepted:false,open_url});
  assert.equal(f.status.children.length,1);
  const link=f.status.children[0];
  assert.equal(link.tag,'a');
  assert.equal(link.href,open_url);
  assert.equal(link.target,'_blank');
  assert.equal(link.rel,'noopener noreferrer');
  assert.equal(link.textContent,'Open your phone app to call +15555550100');
  assert.equal(f.status.textContent,'');
  // Never opened from script: the browser may block that as a popup.
  assert.equal(f.opened.length,0);
  assert.equal(f.navigations.length,0);
 }
});
test('a number in the link text is text, never markup',()=>{
 const f=linkFixture();
 f.answer({to_e164:'<img src=x onerror=alert(1)>',accepted:false,open_url:'https://voice.example.test/calls'});
 assert.equal(f.status.children[0].textContent,'Open your phone app to call <img src=x onerror=alert(1)>');
});
test('an address that is not https or zoomphonecall is never made a link',()=>{
 for (const open_url of ['javascript:alert(1)','http://voice.example.test/calls','data:text/html,synthetic',' https://voice.example.test/calls']) {
  const f=linkFixture();
  f.answer({to_e164:'+15555550100',accepted:false,open_url});
  assert.equal(f.status.children.length,0);
  assert.equal(f.status.textContent,"The provider's call address isn't valid.");
 }
});
test('an answer without open_url keeps the earlier behaviour',()=>{
 const f=linkFixture();
 f.answer({id:'synthetic-intent',to_e164:'+15555550100',accepted:true,message:'Calling.'});
 assert.equal(f.status.children.length,0);
 assert.equal(f.status.textContent,'Calling.');
});
