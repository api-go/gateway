'use strict';
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const path=require('node:path');
const root=path.join(__dirname,'../core/web');
const elements={};
// DOM interaction is covered by rule-editor-browser.cjs. These lightweight
// elements let us check the underlying draft and validation code in Node.
function element(){
 return {innerHTML:'',textContent:'',value:'',open:false,dataset:{},
  classList:{add(){},remove(){},toggle(){},contains(){return true}},
  get firstElementChild(){return element()},
  addEventListener(){},prepend(){},append(){},insertAdjacentHTML(){},remove(){},
  querySelectorAll:s=>s==='select'?[element(),element()]:[],querySelector:element,closest:element,
  replaceChildren(){this.innerHTML=''},showModal(){this.open=true},close(){this.open=false}};
}
const ctx=vm.createContext({document:{readyState:'complete',createElement:element,getElementById:id=>elements[id]??=element(),
 querySelectorAll:()=>[],querySelector:element},codeInput(){},crypto:require('node:crypto').webcrypto,console});
for(const name of ['app.js','acl.js','rule-editor.js'])vm.runInContext(fs.readFileSync(path.join(root,name),'utf8'),ctx);
const evaluate=source=>vm.runInContext(source,ctx);
const submit=()=>elements.ruleEditorForm.onsubmit({preventDefault(){}});
evaluate(`fillACL({acl:[{id:'saved',enabled:true,action:'deny',conditions:[{source:'path',operator:'prefix',value:'/private/'},{source:'ip',operator:'equals',value:'192.0.2.1'}]}]})`);
assert.match(elements.aclRows.innerHTML,/\/private\//);
assert.match(elements.aclRows.innerHTML,/192\.0\.2\.1/);
assert.match(elements.aclRows.innerHTML,/data-do="delete"/);
assert.doesNotMatch(elements.aclRows.innerHTML,/<input|<textarea|<select/);
evaluate(`openRuleEditor('acl')`);
assert.equal(evaluate('aclRules.length'),1,'opening must not append a rule');
assert.equal(evaluate('ruleDraftRows[0].conditions.length'),0);
assert.doesNotMatch(elements.ruleFields.innerHTML,/\/admin/);
evaluate(`ruleDraftRows[0].conditions.push({source:'path',operator:'prefix',value:''})`);
submit();assert.equal(evaluate('aclRules.length'),1,'blank condition must not silently protect entire host');
assert.match(elements.ruleEditorError.textContent,/匹配值/);
evaluate(`ruleDraftRows[0].conditions[0].value='/private/';ruleDraftRows[0].conditions.push({source:'ip',operator:'cidr',value:'192.0.2.1/32',additionalValues:['']})`);
submit();assert.equal(evaluate('aclRules.length'),1,'blank alternative is invalid');
evaluate(`ruleDraftRows[0].conditions[1].additionalValues[0]='198.51.100.0/24'`);
submit();assert.equal(evaluate('aclRules.length'),2);
assert.equal(evaluate('aclRules[1].conditions[1].additionalValues[0]'),'198.51.100.0/24');
evaluate(`openRuleEditor('acl',0);ruleDraftRows[0].conditions[0].value='/discard/';closeRuleEditor()`);
assert.equal(evaluate('aclRules[0].conditions[0].value'),'/private/');
evaluate(`openRuleEditor('acl',0);ruleDraftRows[0].conditions[0].value='/saved/'`);submit();
assert.equal(evaluate('aclRules[0].conditions[0].value'),'/saved/');
for(const kind of ['route','limit','affinity']){
 evaluate(`openRuleEditor('${kind}');closeRuleEditor()`);
 assert.equal(evaluate(`ruleKinds['${kind}'].items().length`),0,kind+' cancel');
 evaluate(`openRuleEditor('${kind}')`);
 if(kind==='route')evaluate(`ruleDraftRows[0].to='backend'`);
 submit();assert.equal(evaluate(`ruleKinds['${kind}'].items().length`),1,kind+' confirm');
 const target={route:'routeRows',limit:'limitRows',affinity:'affinityRows'}[kind];
 assert.doesNotMatch(elements[target].innerHTML,/<input|<textarea|<select/);
}
evaluate(`openRuleEditor('route',0);ruleDraftRows[0].to='discard';closeRuleEditor()`);
assert.equal(evaluate('routes[0].to'),'backend');
evaluate(`openRuleEditor('affinity',0);ruleDraftRows[0].mappingText='invalid'`);submit();
assert.equal(elements.ruleEditor.open,true);assert.match(elements.ruleEditorError.textContent,/JSON/);evaluate('closeRuleEditor()');
// Legacy migration is now performed on the server. Preserve directory
// predicates and migrated exceptions in an edit, including validation.
evaluate(`fillACL({acl:[{id:'legacy',enabled:true,action:'deny',conditions:[{source:'path',operator:'directory',value:'/admin'}],except:[{conditions:[{source:'ip',operator:'cidr',value:'127.0.0.1/32'}]}]}]});openRuleEditor('acl',0);ruleDraftRows[0].action='allow'`);
submit();assert.equal(elements.ruleEditor.open,true);assert.match(elements.ruleEditorError.textContent,/迁移例外/);
evaluate(`ruleDraftRows[0].action='deny'`);submit();
assert.equal(evaluate('aclRules[0].conditions[0].operator'),'directory');
assert.equal(evaluate('aclRules[0].except[0].conditions[0].value'),'127.0.0.1/32');
assert.equal(evaluate('routes[0].path'),'/*');
assert.equal(evaluate('routes[0].match'),undefined,'optional source and path must not leak into conditions');
const html=fs.readFileSync(path.join(root,'index.html'),'utf8');
assert.doesNotMatch(html,/addAdminACL|白名单模板/);
assert.match(html,/移入回收站/);
console.log('PASS summary-only lists; isolated add/edit/cancel; blank ACL scope guard; batch IP commit; route/limit/affinity dialogs; migrated exceptions; explicit Host deletion');
