'use strict';
const loadDNS = (()=>{
 const el=k=>document.getElementById('dns'+k);
 const list=s=>s.trim().split(/[\s,，]+/).filter(Boolean);
 let revision=0,dirty=false;
 const actions={
  records:['静态记录','每行一条，例如 A 192.0.2.1 或 HTTPS 1 . alpn="h3,h2"'],
  gateway:['当前 Gateway','自动返回本节点的服务地址。指定 VIP 请使用静态记录。'],
  discover:['Discover','应用名或应用名:端口名。* 按域名前缀查注册应用，域名填 * 时只匹配短名称。SRV 查询用 _http._tcp.域名 或 _端口名._tcp.域名。'],
  rewrite:['域名重写','输入目标域名，将返回 CNAME 并继续解析。'],
  forward:['条件转发','填写上游 IP 或 IP:端口，多个地址用空格分隔。'],
  block:['阻止解析','返回 NXDOMAIN。仅影响经过此 DNS 的查询。']
 };
 function add(rule={}){
  const row=document.createElement('article');
  row.className='border rounded p-3 mb-3';
  row.innerHTML=`<div class="row g-2 align-items-end">
  <label class="col-lg-3">查询域名<input class="form-control" placeholder="example.test"></label>
  <label class="col-lg-3">访问来源<input class="form-control" placeholder="全部允许的来源"></label>
  <label class="col-lg-2">动作<select class="form-select"></select></label>
  <label class="col-lg-2">TTL（秒）<input type="number" class="form-control" min="1" max="86400"></label>
  <div class="col-lg-2 d-flex gap-1"><button class="btn btn-sm btn-outline-secondary" title="上移">↑</button><button class="btn btn-sm btn-outline-secondary" title="下移">↓</button><button class="btn btn-sm btn-outline-danger">删除</button></div></div>
  <textarea aria-label="解析目标" class="form-control mt-2" rows="2"></textarea><small class="text-body-secondary"></small>`;
  const [domain,sources,action,ttl,value]=row.querySelectorAll('input,select,textarea');
  for(const [id,[label]] of Object.entries(actions))action.add(new Option(label,id));
  domain.value=rule.domain||'';sources.value=(rule.sources||[]).join(', ');ttl.value=rule.ttl||30;
  value.value=rule.value||'';action.value=rule.action||'records';
  function update(){
   row.querySelector('small').textContent=actions[action.value][1];
   value.hidden=['gateway','block'].includes(action.value);
   ttl.disabled=['forward','block'].includes(action.value);
  }
  action.onchange=update;update();
  const [up,down,del]=row.querySelectorAll('button');
  up.onclick=()=>{if(row.previousElementSibling)row.previousElementSibling.before(row);dirty=true};
  down.onclick=()=>{if(row.nextElementSibling)row.nextElementSibling.after(row);dirty=true};
  del.onclick=()=>{row.remove();dirty=true};
  row.readRule=()=>({domain:domain.value.trim(),sources:list(sources.value),action:action.value,ttl:Number(ttl.value),value:value.hidden?'':value.value.trim()});
  el('Rows').appendChild(row);
 }
 function historyRows(events){
  el('History').replaceChildren();
  for(const item of [...(events||[])].reverse()){
   const row=el('History').insertRow();
   for(const v of [new Date(item.time).toLocaleTimeString(),item.source,item.name,item.type,item.action,item.result,item.micros])row.insertCell().textContent=v;
  }
 }
 function draw(data){
  const s=data.settings,p=s.policy;
  revision=s.revision;el('Allow').value=(p.allow||[]).join(', ');el('Up').value=(p.upstreams||[]).join(', ');
  el('Docker').value=(s.docker||[]).join(', ');el('Resolver').value=s.resolver||'';el('Log').checked=p.log;
  el('Rows').replaceChildren();(p.rules||[]).forEach(add);historyRows(data.events);
  el('State').textContent=data.listeners?.length?'本节点监听配置 '+data.listeners.join(' · '):'本节点未启用 DNS。可在 service.Listen 中添加 :53,dns，发布规则不会打开端口。';
  dirty=false;
 }
 async function run(fn){
  el('Save').disabled=true;
  try{await fn()}catch(e){toast(e.message)}finally{el('Save').disabled=false}
 }
 el('Page').oninput=()=>dirty=true;
 el('Add').onclick=()=>{add();dirty=true};
 el('Events').onclick=()=>run(async()=>historyRows((await api('dns')).events));
 el('Refresh').onclick=()=>{if(!dirty||confirm('放弃未发布的 DNS 修改？'))return run(async()=>draw(await api('dns')))};
 el('Save').onclick=()=>run(async()=>{
  const policy={allow:list(el('Allow').value),upstreams:list(el('Up').value),log:el('Log').checked,rules:Array.from(el('Rows').children,r=>r.readRule())};
  const settings={revision,policy,resolver:el('Resolver').value.trim(),docker:list(el('Docker').value)};
  draw(await api('dns',settings));toast('DNS 规则已发布');
 });
 return ()=>dirty?undefined:run(async()=>draw(await api('dns')));
})();
