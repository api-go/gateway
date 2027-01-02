'use strict';
// Loads the real HTTPS management origin. API fixtures are intercepted in-browser;
// no requests can write to the shared development registry or Host configuration.
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const base=process.env.GATEWAY_UI_URL||'http://127.0.0.1:81';
const out=process.env.GATEWAY_UI_OUTPUT||'/tmp';
(async()=>{
 const browser=await chromium.launch({headless:true,executablePath:process.env.CHROME_BIN,args:['--no-sandbox','--disable-dev-shm-usage']});
 try{
 const page=await browser.newPage({viewport:{width:1280,height:900}}),errors=[],writes=[];
 page.setDefaultTimeout(5500);
 page.on('pageerror',error=>errors.push(error.message));
 const draft={id:'ui-fixture',domains:['ui-fixture.example.test'],enabled:true,https:{mode:'off'},acl:[],limits:[],proxies:[],rewrites:[],statics:{},affinityRules:[]};
 let nodeAlerts=2;
 let record={draft,current:structuredClone(draft),revision:1,version:1,history:[]};
 await page.route(base+'/**',async route=>{
  const request=route.request(),url=new URL(request.url());
  if(url.pathname.startsWith('/api/')){
   if(request.method()!=='GET')writes.push(url.pathname);
   let data;
   switch(url.pathname){
    case '/api/session':data={csrf:'fixture-token'};break;
    case '/api/hosts':data=[record];break;
    case '/api/nodes':case '/api/services':data=[];break;
    case '/api/forward':data={enabled:false};break;
    case '/api/certificates':data=[];break;
    case '/api/events':data=Array.from({length:60},()=>({type:'deploy',message:'删除',time:new Date().toISOString()}));break;
    case '/api/alerts':data={channels:[]};break;
    case '/api/deployment/resources':data={nodes:{},thresholds:{cpu:{warning:80,critical:90}}};break;
    case '/api/monitor-matrix':data=Array.from({length:64},(_,i)=>({domains:['app-'+i+'.example.com'],hostID:'h'+i,enabled:true,buckets:[]}));break;
    case '/api/deployment':data={nodes:{cloud:{id:'cloud',name:'Dev'}},instanceMonitorHistory:{'log-collector':{hours:[],days:[]}}};break;
    case '/api/operational-status':data={alerts:{nodes:nodeAlerts},alertCounts:{nodes:{cloud:nodeAlerts}}};break;
    case '/api/log-collector/topology':
    case '/api/monitor-status':data={};break;
    case '/api/trash':data=[];break;
    case '/api/draft':record={...record,draft:request.postDataJSON().host,revision:record.revision+1};data=record;break;
    default:throw Error('Unexpected fixture API: '+url.pathname);
   }
   return route.fulfill({json:data});
  }
  if(process.env.GATEWAY_UI_SOURCE){
   const name=url.pathname==='/'?'index.html':url.pathname.slice(1);
   if(['index.html','app.js','acl.js','rule-editor.js','monitor.js','layer4.js','english.js','style.css'].includes(name))return route.fulfill({path:path.join(process.env.GATEWAY_UI_SOURCE,name),contentType:name.endsWith('.js')?'text/javascript':name.endsWith('.css')?'text/css':'text/html'});
  }
  return route.continue();
 });
 const pass=name=>console.log('PASS '+name);
 const tab=async name=>page.locator(`[data-tab="${name}"]`).click();
 const confirm=async()=>{await page.locator('#ruleEditorForm button[type=submit]').click();await page.locator('#ruleEditor').waitFor({state:'hidden'})};
 await page.goto(base);await page.locator('[data-edit="ui-fixture"]').click();assert.equal(await page.locator('#editor').evaluate(el=>el.matches(':modal')),false);
 await page.locator('#hostDomains').fill('changed.example.test');
 await page.locator('#newHost').click();
 await page.locator('#cancelConfirm').click();
 assert.equal(await page.locator('#hostDomains').inputValue(),'changed.example.test');
 await page.locator('#hostDomains').fill(draft.domains[0]);
 await tab('acl');
 assert.equal(await page.locator('#addAdminACL').count(),0);
 assert.equal(await page.locator('#deleteHost').isVisible(),false);
 const origin=page.locator('#ruleFields .acl-policy section').nth(0);
 const target=page.locator('#ruleFields .acl-policy section').nth(1);
 const pathValue=target.locator('.acl-values input').first();
 const pathRule=async()=>{
  await page.locator('#addACL').click();
  await target.locator('.fp-heading button').click();
  await target.locator('select').first().selectOption('path');
 };
 await pathRule();
 assert.equal(await pathValue.inputValue(),'');
 await page.locator('#ruleEditorForm button[type=submit]').click();await page.locator('#ruleEditorError').filter({hasText:'匹配值'}).waitFor();
 await pathValue.fill('/private/');
 await origin.locator('.fp-heading button').click();
 await origin.locator('[aria-label="匹配方式"]').selectOption('cidr');
 const values=origin.locator('.acl-values input');
 await values.first().fill('192.0.2.1/32');
 await origin.locator('[aria-label="添加候选值"]').click();
 await values.last().fill('198.51.100.0/24');
 // Structural edits must leave the in-progress path and both IPs intact.
 await target.locator('.fp-heading button').click();
 assert.equal(await page.locator('#ruleEditor').isVisible(),true);
 assert.deepEqual(await values.evaluateAll(els=>els.map(e=>e.value)),['192.0.2.1/32','198.51.100.0/24']);
 assert.equal(await pathValue.inputValue(),'/private/');
 await target.locator('[aria-label="移除目标条件"]').last().click();await confirm();
 assert.equal(await page.locator('#aclRows input,#aclRows textarea,#aclRows select').count(),0);
 assert.match(await page.locator('#aclRows').innerText(),/192\.0\.2\.1/);
 await page.locator('#aclRows [data-do=edit]').click();
 await pathValue.fill('/discard/');await page.keyboard.press('Escape');
 assert.match(await page.locator('#aclRows').innerText(),/\/private\//);
 await page.locator('#aclRows [data-do=edit]').click();
 await pathValue.fill('/edited/');await confirm();
 await page.locator('#addACL').click();await page.locator('#cancelRuleEditor').click();
 assert.equal(await page.locator('#aclRows [data-do=edit]').count(),1);
 pass('ACL neutral defaults; batch IPs; structural editing; cancel/Escape; confirmed edits; summary-only list');
 await page.locator('#aclRows [data-do=delete]').click();await page.locator('#cancelConfirm').click();
 assert.equal(await page.locator('#aclRows [data-do=edit]').count(),1);
 await page.locator('#aclRows [data-do=delete]').click();
 assert.match(await page.locator('#confirmDiff').innerText(),/后续规则/);
 await page.locator('#acceptConfirm').click();assert.equal(await page.locator('#aclRows [data-do=edit]').count(),0);
 pass('Rule deletion confirmation only removes the rule');
 // Add a final ACL for save/reopen, then exercise sibling modules.
 await pathRule();await pathValue.fill('/saved/');await confirm();
 for(const [name,target] of [['proxy','backend'],['rewrite','/new'],['redirect','https://example.test/'],['static','www/']]){
  await tab(name);await page.locator('#addRoute').click();await page.locator('[data-route][data-field=to]').fill(target);await confirm();
  assert.equal(await page.locator('#routeRows [data-edit-rule]').count(),1);
  assert.equal(await page.locator('#routeRows input').count(),0);
 }
 await tab('limits');await page.locator('#addLimit').click();await page.locator('[data-count-mode]').selectOption('custom');
 await page.locator('[data-dimension][data-field=source]').selectOption('ip');
 await page.locator('[data-add-condition]').click();assert.equal(await page.locator('#ruleEditor').isVisible(),true);
 await page.locator('[data-condition][data-field=value]').fill('/api/');await confirm();
 await tab('affinity');await page.locator('#addAffinity').click();await page.locator('[data-affinity][data-field=path]').fill('/chat/*');await confirm();
 pass('Proxy/rewrite/redirect/static/limit/affinity use independent modal drafts');
 await page.locator('#saveDraft').click();await page.locator('#toast').filter({hasText:'草稿已保存'}).waitFor();
 await page.locator('#closeEditor').click();await page.locator('[data-edit="ui-fixture"]').click();await tab('acl');
 assert.match(await page.locator('#aclRows').innerText(),/\/saved\//);
 assert.equal(record.draft.proxies.length,1);assert.equal(record.draft.rewrites.length,2);assert.equal(record.draft.limits.length,1);assert.equal(record.draft.affinityRules.length,1);
 assert.equal(await page.locator('#deleteHost').isVisible(),false);
 await tab('config');assert.equal(await page.locator('#deleteHost').innerText(),'移入回收站');
 pass('Save/reopen retains all rule categories; Host deletion is confined to configuration');
 await tab('acl');await page.locator('#aclRows [data-do=edit]').click();
 await page.setViewportSize({width:390,height:844});
 await page.screenshot({path:path.join(out,'acl-dialog-mobile.png'),fullPage:true});
 const layout=await page.locator('#ruleEditor').evaluate(el=>{const r=el.getBoundingClientRect();return {left:r.left,right:r.right,width:innerWidth,overflow:el.scrollWidth>el.clientWidth+1}});
 assert.ok(layout.left>=0&&layout.right<=layout.width&&!layout.overflow,JSON.stringify(layout));
 await page.locator('#ruleEditorForm button[type=submit]').scrollIntoViewIfNeeded();await confirm();
 await page.screenshot({path:path.join(out,'acl-list-mobile.png'),fullPage:true});
 assert.deepEqual(errors,[]);assert.deepEqual(writes,['/api/draft']);
 await page.locator('#closeEditor').click();await page.locator('#openTrash').click();await page.locator('#trashRows .empty').waitFor();await page.screenshot({path:path.join(out,'trash-mobile.png'),fullPage:true});await page.locator('#doneTrash').click();
 pass('390px layout and modal footer reachable; no page errors; all API writes intercepted');
 await page.setViewportSize({width:1280,height:700});
 await page.evaluate(()=>{LocalStorage.gatewayLanguage='en'});
 await page.evaluate(()=>navigatePage('events'));
 await page.locator('#eventRows tr').first().waitFor();
 const audit=page.locator('#eventsPage .table-scroll');
 assert.equal(await audit.locator('th').first().innerText(),'Time');
 assert.equal(await audit.locator('td').nth(4).innerText(),'删除');
 assert.equal(await audit.evaluate(box=>{
   const header=box.querySelector('th'),top=header.getBoundingClientRect().top;
   box.scrollTop=180;
   return box.scrollTop===180&&Math.abs(header.getBoundingClientRect().top-top)<1;
 }),true);
 await page.evaluate(()=>navigatePage('monitor'));
 await page.locator('#monitorHelp').click();
 await page.locator('#monitorMatrixHint').waitFor();
 await page.keyboard.press('Escape');
 await page.locator('#monitorMatrixHint').waitFor({state:'hidden'});
 await page.locator('#monitorMatrixRows tr:nth-child(64)').waitFor({state:'attached'});
 assert.equal(await page.locator('#monitorMatrixRows').evaluate(async body=>{
   const header=body.closest('table').tHead;
   const top=header.getBoundingClientRect().top;
   for(let y=20;y<=200;y+=20){
     body.scrollTop=y;
     await new Promise(requestAnimationFrame);
     if(body.scrollTop!==y||Math.abs(header.getBoundingClientRect().top-top)>0.5)return false;
   }
   return true;
 }),true);
 await page.getByRole('button',{name:'Instances',exact:true}).click();
 await page.locator('#serviceMonitorRows').getByText('log-collector').waitFor();
 assert.equal(await page.locator('#collectorMonitorPanel,#deploymentOpenLogs').count(),0);
 await page.evaluate(()=>navigatePage('nodes'));
 const nodeBadge=page.locator('[data-node-detail="cloud"] .badge');
 const navBadge=page.locator('#topNav .nav-link:has(.bi-hdd-network) .badge');
 await nodeBadge.waitFor({timeout:3000});
 await navBadge.waitFor({timeout:3000});
 assert.equal(await nodeBadge.innerText(),'2');
 assert.equal(await navBadge.innerText(),'2');
 await page.setViewportSize({width:390,height:844});
 await navBadge.waitFor({timeout:3000});
 assert.equal(await navBadge.innerText(),'2');
 nodeAlerts=0;
 await page.evaluate(()=>updateOperationalStatus());
 await navBadge.waitFor({state:'hidden',timeout:3000});
 assert.equal(await nodeBadge.isVisible(),false);
 await page.setViewportSize({width:1280,height:700});
 await page.locator('#openResourcePolicy').click();
 await page.locator('#resourcePolicy .bi-x-lg').waitFor();
 await page.locator('#resourcePolicy [data-node-close]').click();
 await page.evaluate(()=>{LocalStorage.gatewayLanguage='zh-CN'});
 await page.locator('#openResourcePolicy').filter({hasText:'全局阈值'}).waitFor();
 assert.deepEqual(errors,[]);
 pass('Language switch, raw audit data, sticky headings, collector matrix and resource dialog');
 }finally{await browser.close()}
})().catch(error=>{console.error(error);process.exitCode=1});
