'use strict';
// Test the embedded gateway UI. All APIs are replaced before the first navigation.
const assert=require('node:assert/strict');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=new URL(process.env.GATEWAY_UI_URL||'http://127.0.0.1:81').origin;
const source=process.env.GATEWAY_UI_SOURCE,out=process.env.GATEWAY_UI_OUTPUT;
const extra={source:'path',operator:'prefix',value:'/v1',additionalValues:['/v2']};
const draft={id:'ui-proxy',domains:['proxy.example.test'],enabled:true,https:{mode:'off'},acl:[],limits:[],
 proxies:[{path:'/user/([0-9]+)',to:'users/profile/$1',authLevel:2,match:{conditions:[extra],script:"function(request) { return request.method === 'GET'; }"}},
  {path:'/old/*',toApp:'https://upstream.example.test',toPath:'/base/*',authLevel:3,discoverHeaders:true}],
 forward:{enabled:true,rules:[{path:'/api/*',target:'orders:proxy',match:{conditions:[extra]}}]},rewrites:[],statics:{},affinityRules:[]};
let host={draft,current:structuredClone(draft),revision:1,version:1,history:[]};
const listener={key:'tcp/8443',address:':8443'};
const state={rules:{},nodes:{edge:[listener],internal:[]}};
function change({key,draftKey,revision,action,rule,version}){
 const rec=state.rules[key]||{version:0,revision:0,history:[]};
 assert.equal(revision,rec.revision);
 if(action==='preview')return rec;
 if(action==='delete'){delete state.rules[key];return rec}
 if(action==='draft'){
  if(rule.allow[0]==='*')rule.allow=['0.0.0.0/0','::/0'];
  rec.draft=rule;rec.draftKey=draftKey||'';
 }else{
  if(action==='rollback'){
   const old=rec.history.find(v=>v.version===version);
   rec.draft=old.rule;rec.draftKey=old.key;
  }
  if(rec.version)rec.history.unshift({key,version:rec.version,rule:rec.current});
  if(rec.draftKey){delete state.rules[key];key=rec.draftKey;rec.draftKey=''}
  rec.current=rec.draft;rec.version=rec.revision+1;
 }
 rec.revision++;
 return state.rules[key]=rec;
}
(async()=>{
 const browser=await chromium.launch({headless:true,executablePath:process.env.CHROME_BIN});
 try{
 const wide={width:1280,height:890},mobile={width:390,height:844};
 const page=await browser.newPage({viewport:wide,locale:'zh-CN',colorScheme:'dark'});
 const errors=[],dialogs=[];
 page.setDefaultTimeout(5000);
 page.on('pageerror',e=>{errors.push(e.message);console.error(e.message)});
 page.on('dialog',d=>{dialogs.push(d.message());return d.accept()});
 await page.route('**/*',async route=>{
  const req=route.request(),url=new URL(req.url());
  if(url.origin!==base)return route.abort();
  if(url.pathname.startsWith('/api/')){
   let data;
   switch(url.pathname){
    case '/api/session':data={csrf:'fixture'};break;
    case '/api/hosts':data=[host];break;
    case '/api/nodes':case '/api/certificates':case '/api/trash':data=[];break;
    case '/api/services':data=[{name:'orders'}];break;
    case '/api/forward':data={enabled:false};break;
    case '/api/operational-status':data={alerts:{},alertCounts:{}};break;
    case '/api/draft':host={...host,draft:req.postDataJSON().host,revision:host.revision+1};data=host;break;
    case '/api/layer4':data=req.method()==='GET'?state:change(req.postDataJSON());break;
    default:assert.equal(req.method(),'GET');data={};
   }
   return route.fulfill({json:data});
  }
  if(req.method()!=='GET')return route.abort();
  const file=url.pathname==='/'?'index.html':url.pathname.slice(1);
  if(source&&/^(index\.html|style\.css|[a-z0-9-]+\.js)$/.test(file)){
   return route.fulfill({path:path.join(source,file),contentType:file.endsWith('.js')?'text/javascript':file.endsWith('.css')?'text/css':'text/html'});
  }
  return route.continue();
 });
 const loc=s=>page.locator(s),click=s=>loc(s).click(),value=s=>loc(s).inputValue(),fill=(s,v)=>loc(s).fill(v);
 const tab=t=>click('[data-tab="'+t+'"]');
 const confirm=async()=>{await click('#ruleEditorForm button[type=submit]');await loc('#ruleEditor').waitFor({state:'hidden'})};
 const capture=async(name,selector)=>{
  await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve()))));
  const overflow=await loc(selector).evaluate(el=>el.scrollWidth-el.clientWidth);
  assert.ok(overflow<=1,name+' overflow '+overflow);
  if(out)await page.screenshot({path:path.join(out,'gateway-'+name+'.png')});
 };
 const origins='#ruleFields section:nth-of-type(1)',targets='#ruleFields section:nth-of-type(2)';
 await page.goto(base);
 await click('[data-edit="ui-proxy"]');
 for(const [mode,rows,add] of [['proxy','#routeRows','#addRoute'],['forward','#fpRows','#fpAdd']]){
  const reverse=mode==='proxy';
  await tab(mode);await loc(rows+' [data-edit-rule]').first().click();
  assert.equal(await loc(origins+' .acl-condition').count(),0);
  assert.deepEqual(await loc(targets+' .acl-condition select:first-child').evaluateAll(els=>els.map(el=>el.value)),['path','path']);
  assert.equal(await value(reverse?'[data-route][data-field=path]':'#proxyPath'),reverse?draft.proxies[0].path:'/api/*');
  await confirm();
  if(reverse){
   await loc(rows+' [data-edit-rule]').nth(1).click();
   assert.equal(await value('#proxyDestination'),'https://upstream.example.test/base/*');
   assert.equal(await loc('[data-relay]').isChecked(),true);
   await confirm();
  }
  await click(add);
  assert.equal(await loc(origins+' strong').innerText(),'访问来源');
  assert.equal(await loc(targets+' strong').innerText(),'访问目标');
  assert.equal(await loc(origins+' .acl-condition').count(),0);
  assert.deepEqual(await loc(targets+' .acl-condition select:first-child').evaluateAll(els=>els.map(el=>el.value)),['path']);
  await capture(mode+'-new','#ruleEditorBody');
  assert.equal(await value(reverse?'[data-route][data-field=path]':'#proxyPath'),reverse?'/*':'');
  assert.equal(await loc('#proxyDestination').evaluate(el=>el.closest('section').previousElementSibling.querySelector('select').value),'path');
  if(reverse){
   await fill('[data-field=path]','/api/*');await fill('#proxyDestination','https://upstream.example.test/');
   await loc('[data-relay]').check();await fill('#proxyDestination','orders:http');
   assert.equal(await loc('[data-relay]').isChecked(),false);
   await click(origins+' .fp-heading button');
   assert.equal(await loc(origins+' select option[value=path]').count(),0);
   await loc(origins+' [aria-label="匹配方式"]').first().selectOption('cidr');
   await loc(origins+' .acl-values input').first().fill('2001:db8::/32');
  }else await fill('#proxyDestination','orders');
  await click(targets+' .fp-heading button');
  assert.equal(await loc(targets+' select option[value=path]').count(),2);
  await loc(targets+' .acl-values input').last().fill('api.example.test');
  await capture(mode,'#ruleEditorBody');
  await page.setViewportSize(mobile);await capture(mode+'-mobile','#ruleEditorBody');await page.setViewportSize(wide);
  await confirm();
 }
 await tab('proxy');await click('#addRoute');
 await click(targets+' .acl-condition:last-child [aria-label="移除访问目标条件"]');
 await fill('#proxyDestination','orders');await confirm();
 await tab('forward');await click('#fpAdd');
 await locatorPath('prefix','/prefix');await fill('#proxyDestination','orders:proxy');await confirm();
 async function locatorPath(op,text){
  const row=loc(targets+' .acl-condition').last();
  await row.locator('[aria-label="匹配方式"]').selectOption(op);await row.locator('input').fill(text);
 }
 await tab('acl');await click('#addACL');await click(targets+' .fp-heading button');
 assert.equal(await loc(targets+' select option[value=path]').count(),1);
 await click('#cancelRuleEditor');
 await click('#saveDraft');await loc('#toast').filter({hasText:'草稿已保存'}).waitFor();
 const h=host.draft,r=h.proxies.filter(p=>!p.toApp),f=h.forward.rules;
 assert.equal(h.proxies.length,4);
 assert.deepEqual(h.proxies[1],{...draft.proxies[1],match:null});
 assert.equal(r[0].path,draft.proxies[0].path);assert.equal(r[0].to,'users/profile/$1');
 assert.equal(r[0].authLevel,2);assert.equal(r[0].match.script,draft.proxies[0].match.script);
 assert.deepEqual(r[0].match.conditions,[extra]);assert.deepEqual(f[0].match.conditions,[extra]);assert.equal(f[0].path,'/api/*');
 assert.equal(r[1].path,'/api/*');assert.equal(r[1].to,'orders:http');assert.equal(r[1].discoverHeaders,false);
 assert.deepEqual(r[1].match.conditions.map(c=>c.source),['ip','host']);assert.equal(r[1].match.conditions[0].value,'2001:db8::/32');
 assert.equal(r[2].path,'/*');assert.ok(!r[2].match);
 assert.equal(f[1].path,'');assert.deepEqual(f[1].match.conditions.map(c=>c.source),['host']);
 assert.equal(f[2].path,'');assert.equal(f[2].match.conditions[0].operator,'prefix');
 assert.doesNotMatch(JSON.stringify(h),/"starter"|"operator":"route"/);
 await page.reload();await click('[data-edit="ui-proxy"]');await tab('proxy');
 await loc('#routeRows [data-edit-rule]').nth(1).click();
 assert.equal(await value('#proxyDestination'),'https://upstream.example.test/base/*');
 assert.equal(await value('[data-route][data-field=path]'),'/old/*');
 await fill('#proxyDestination','orders:rpc');await confirm();
 await click('#saveDraft');await loc('#toast').filter({hasText:'草稿已保存'}).waitFor();
 const changed=host.draft.proxies[1];assert.equal(changed.to,'orders:rpc');
 assert.ok(!changed.toApp&&!changed.toPath&&!changed.discoverHeaders);
 console.log('PASS legacy proxy round-trip, explicit target change and disclosure reset');
 console.log('PASS Host path mapping, captures, conditions, script, IP, default CONNECT, relay and ACL separation');
 await page.locator('#topNav').getByText('四层代理',{exact:true}).first().click();
 await loc('#l4Status').filter({hasText:'发布前'}).waitFor();
 assert.equal(await loc('#l4List button,#l4Nodes').count(),0);assert.equal(await value('#l4Allow'),'*');
 assert.equal(await loc('#l4Enabled').isChecked(),false);
 await fill('#l4Listen','8443');await fill('#l4Target','orders');await loc('#l4Enabled').check();
 for(const invalid of ['', '*\n::1']){
  await fill('#l4Allow',invalid);await click('#l4Preview');
  assert.ok(await loc('#l4Allow').evaluate(el=>!el.validity.valid));
 }
 await fill('#l4Allow','*');await click('#l4Preview');await loc('#l4Status').filter({hasText:'1 个节点已监听'}).waitFor();
 for(const id of ['l4Allow','l4Target']){
  assert.ok(await loc('#'+id).evaluate(el=>getComputedStyle(el.closest('label')).color===getComputedStyle(document.body).color));
 }
 await capture('layer4','#layer4Page article');
 await page.setViewportSize(mobile);await capture('layer4-mobile','#layer4Page article');await page.setViewportSize(wide);
 const revision=n=>loc('#l4Version').filter({hasText:'当前发布修订 '+n+' ·'}).waitFor({state:'attached'});
 assert.equal(await loc('#l4Allow').evaluate(el=>el.closest('label').textContent),'允许的来源 IP 或网段');
 await click('#l4Publish');await revision(2);
 assert.equal(await loc('#l4Title').innerText(),'TCP/8443');
 assert.ok(dialogs.at(-1).includes('IPv4 和 IPv6'));assert.equal(await value('#l4Allow'),'*');
 await fill('#l4Allow','::1, 127.0.0.1');await click('#l4Draft');
 await loc('#l4Status').filter({hasText:'未发布'}).waitFor();await click('#l4Publish');
 await revision(4);assert.deepEqual(state.rules['tcp/8443'].current.allow,['::1','127.0.0.1']);
 await click('#l4History >> .. >> summary');await click('#l4History button');
 await revision(5);assert.ok(dialogs.at(-1).includes('IPv4 和 IPv6'));
 await click('#l4New');await loc('#l4Protocol').selectOption('udp');await fill('#l4Listen','53');
 assert.equal(await value('#l4Idle'),'60');await fill('#l4Target','udp://[2001:db8::1]:53');
 assert.equal(await loc('#l4Affinity').isDisabled(),true);await click('#l4Preview');
 await loc('#l4Status').filter({hasText:'暂无节点监听'}).waitFor();
 await click('#l4Draft');await loc('#l4Title').filter({hasText:'UDP/53'}).waitFor();
 await loc('#l4Protocol').selectOption('tcp');await fill('#l4Listen','8443');await click('#l4Draft');
 await loc('#l4Status').filter({hasText:'占用'}).waitFor();
 assert.ok(state.rules['udp/53']&&state.rules['tcp/8443']);
 await click('#l4Delete');await loc('#l4Title').filter({hasText:'TCP/8443'}).waitFor();
 for(const selector of ['#l4Protocol','#l4Listen'])assert.equal(await loc(selector).isEnabled(),true);
 await click('#l4Options summary');await fill('#l4Idle','123');
 await loc('#l4Protocol').selectOption('udp');await fill('#l4Listen','9053');
 assert.equal(await value('#l4Idle'),'123');
 await click('#l4Preview');await loc('#l4Status').filter({hasText:'udp/9053'}).waitFor();
 assert.equal(state.rules['tcp/8443'].draftKey,'');
 await click('#l4Draft');await loc('#l4Title').filter({hasText:'TCP/8443 → UDP/9053'}).waitFor();
 assert.equal(state.rules['tcp/8443'].draftKey,'udp/9053');assert.ok(!state.rules['udp/9053']);
 await page.reload();await loc('#l4Title').filter({hasText:'TCP/8443 → UDP/9053'}).waitFor();
 assert.equal(await value('#l4Listen'),'9053');assert.equal(await value('#l4Protocol'),'udp');
 await click('#l4Publish');await revision(7);
 assert.ok(dialogs.at(-1).includes('TCP/8443 → UDP/9053')&&dialogs.at(-1).includes('暂无节点监听'));
 assert.equal(await loc('#l4Title').innerText(),'UDP/9053');
 assert.equal(state.rules['udp/9053'].current.idleSeconds,123);assert.ok(!state.rules['tcp/8443']);
 await click('#l4History >> .. >> summary');await loc('#l4History button').first().click();await revision(8);
 assert.equal(await loc('#l4Title').innerText(),'TCP/8443');
 assert.ok(dialogs.at(-1).includes('UDP/9053 → TCP/8443'));
 assert.ok(state.rules['tcp/8443']&&!state.rules['udp/9053']);
 console.log('PASS protocol/port editing, duplicate rejection, preview, draft reload, publication and rollback');
 assert.equal(await loc('#l4List button').count(),1);
 await page.emulateMedia({colorScheme:'light'});
 await page.reload();await loc('#l4Title').filter({hasText:'TCP/8443'}).waitFor();
 assert.equal(await value('#l4Allow'),'*');
 await capture('layer4-light','#layer4Page article');
 assert.deepEqual(errors,[]);
 console.log('PASS local ports, wildcard ACL, CIDRs, publish, rollback, unbound UDP, deletion and mobile widths');
 }finally{await browser.close()}
})().catch(err=>{console.error(err);process.exitCode=1});
