'use strict';
let aclRules=[];
const aclSources=[['ip','客户端 IP'],['ua','User Agent'],['header','Header'],['cookie','Cookie'],['session','Session']];
const aclTargets=[['host','域名'],['path','路径'],['method','HTTP 方法'],['port','端口'],['proxy','接入方式']];
const aclLabels=Object.fromEntries([...aclSources,...aclTargets]);
const isOrigin=c=>aclSources.some(([key])=>c.source===key);
const aclAction=a=>a==='deny'?'拒绝':'允许';
function aclConditionSummary(c){
 const op=c.operator==='directory'?'目录前缀':Object.fromEntries(operators)[c.operator];
 return [aclLabels[c.source],c.name,op,c.operator==='exists'?'':[c.value,...c.additionalValues||[]].join(' 或 ')].filter(Boolean).join(' ');
}
const aclSideSummary=(r,origin)=>(r.conditions||[]).filter(c=>isOrigin(c)===origin).map(aclConditionSummary).join(' 且 ')||'任意';
function newACLRow(fallback){
 return {id:newID(),enabled:true,mode:'enforce',action:fallback==='allow'?'deny':'allow',conditions:[],except:[],script:'',timeoutMS:10};
}
function fillACL(host){
 aclRules=clone(host.acl||[]);
 $('hostDefault').value=host.defaultAction||'allow';
 renderACL();
}
function renderACL(){renderACLList($('aclRows'),ruleKinds.acl,$('hostDefault').value)}
$('addACL').onclick=()=>openRuleEditor('acl');
$('hostDefault').onchange=renderACL;

function renderACLList(container,spec,fallback){
 const items=spec.items();
 if(!items.length){
  container.replaceChildren();
  return;
 }
 container.innerHTML=items.map((r,i)=>`<div class="acl-row" data-index="${i}" draggable="true">
 <div class="acl-position"><span title="拖动排序">⠿ ${i+1}</span>
 <button type="button" data-do="up" aria-label="上移第 ${i+1} 条" ${i?'':'disabled'}>↑</button><button type="button" data-do="down" aria-label="下移第 ${i+1} 条" ${i===items.length-1?'disabled':''}>↓</button></div>
 <div class="acl-sides"><div><small>来源</small>${esc(aclSideSummary(r,true))}</div><div><small>目标</small>${esc(aclSideSummary(r,false))}</div></div>
 <div class="acl-state"><span>${directionLabel(r.direction)}</span><span class="badge ${r.action==='allow'?'good':'bad'}">${aclAction(r.action)}</span>
 ${!r.enabled?'<span>停用</span>':r.mode==='observe'?'<span>仅观察</span>':''}${r.script?' · JS':''}${r.except?.length?' · '+r.except.length+' 项例外':''}</div>
 <div class="actions"><button type="button" data-do="edit">编辑</button><button type="button" class="danger" data-do="delete">删除</button></div></div>`).join('');
 let from=-1;
 const move=(src,dest)=>{
  if(src<0||dest<0||src>=items.length||dest>=items.length||src===dest)return;
  items.splice(dest,0,items.splice(src,1)[0]);spec.render();
 };
 container.querySelectorAll('.acl-row').forEach((row,i)=>{
  row.ondragstart=e=>{from=i;e.dataTransfer.effectAllowed='move';e.dataTransfer.setData('text/plain',String(i))};
  row.ondragover=e=>{if(from>=0&&from!==i){e.preventDefault();row.classList.add('acl-drop')}};
  row.ondragleave=()=>row.classList.remove('acl-drop');
  row.ondragend=()=>{from=-1;container.querySelectorAll('.acl-drop').forEach(r=>r.classList.remove('acl-drop'))};
  row.ondrop=e=>{e.preventDefault();move(from,i);from=-1};
  row.onclick=e=>{
   const action=e.target.closest('button')?.dataset.do;
   if(action==='edit')openRuleEditor('acl',i,spec);
   if(action==='up'||action==='down')move(i,i+(action==='up'?-1:1));
   if(action==='delete')run(async()=>{
    if(await confirmAction('删除第 '+(i+1)+' 条规则？',aclAction(items[i].action)+' · '+aclSideSummary(items[i],true)+' → '+aclSideSummary(items[i],false),'后续规则的匹配结果可能改变。','删除规则')){
     items.splice(i,1);spec.render();
    }
   });
  };
 });
}

// The two editors share the ordered conditions array. A missing side matches any request.
function aclConditionEditor(parent,conditions,origin,proxy=''){
 const section=document.createElement('section'),side=origin?'来源':'目标';
 const label=proxy?'访问'+side:side;
 const fields=origin?aclSources:aclTargets;
 const hasPath=()=>conditions.some(c=>c.operator==='route');
 const defaultPath=proxy==='forward'?'':'/*';
 parent.append(section);
 function render(){
  section.innerHTML=`<div class="fp-heading"><strong>${label}</strong><button type="button">＋ 添加${side}</button></div>`;
  section.querySelector('button').onclick=()=>{
   conditions.push({source:fields[0][0],operator:'equals',value:'',name:''});render();
  };
  const list=conditions.filter(c=>isOrigin(c)===origin);
  if(!list.length)section.insertAdjacentHTML('beforeend','<div class="muted small">任意'+side+'</div>');
  for(const c of list){
   const row=document.createElement('div');
   const named=['header','cookie','session'].includes(c.source);
   const ops=[...operators,['directory','目录前缀']].filter(([key])=>(key!=='directory'||c.source==='path')&&(key!=='cidr'||c.source==='ip'));
   const route=proxy&&c.operator==='route';
   if(proxy&&c.source==='path'&&(route||!hasPath()&&!c.additionalValues?.length))ops.unshift(['route','匹配路径']);
   row.className='acl-condition';
   row.innerHTML=`<select aria-label="${label}字段">${options(fields,c.source)}</select>
    ${named?`<input aria-label="字段名称" placeholder="${c.source==='session'?'Session-ID（默认）':'字段名称'}" value="${esc(c.name)}">`:''}
    <select aria-label="匹配方式">${options(ops,c.operator)}</select>
    <div class="acl-values"></div><button type="button" aria-label="移除${label}条件">×</button>`;
   section.append(row);
   const [field,op]=row.querySelectorAll('select');
   field.onchange=()=>{
    const mapped=proxy&&field.value==='path'&&!hasPath();
    Object.assign(c,{source:field.value,name:'',operator:mapped?'route':'equals',value:mapped?defaultPath:'',additionalValues:[]});render();
   };
   if(named)row.querySelector('input').oninput=e=>c.name=e.target.value;
   op.onchange=()=>{
    c.operator=op.value;
    if(op.value==='exists'){c.value='';c.additionalValues=[]}
    if(op.value==='route'&&!c.value)c.value=defaultPath;
    render();
   };
   row.querySelector('button').onclick=()=>{conditions.splice(conditions.indexOf(c),1);render()};
   if(c.operator==='exists')continue;
   const values=row.querySelector('.acl-values'),extra=c.additionalValues??=[];
   [c.value,...extra].forEach((v,i)=>{
    const box=document.createElement('div');
    const hint=({host:'example.org',ip:c.operator==='cidr'?'192.0.2.0/24':'192.0.2.1',method:'GET',port:'443',proxy:'http / connect / reverse',path:'/api'})[c.source]||'匹配值';
    box.innerHTML=`<input aria-label="${label}匹配值" value="${esc(v)}" placeholder="${hint}"><button type="button" aria-label="${i?'删除候选值':'添加候选值'}">${i?'−':'＋'}</button>`;
    const input=box.querySelector('input'),add=box.querySelector('button');
    if(route){
     add.remove();
     if(proxy==='forward'){input.id='proxyPath';input.placeholder='可选，留空包含 CONNECT'}
     else {input.dataset.route='0';input.dataset.field='path';input.placeholder='/*'}
    }else{
     add.onclick=()=>{if(i)extra.splice(i-1,1);else extra.push('');render()};
    }
    input.oninput=e=>{if(i)extra[i-1]=e.target.value;else c.value=e.target.value};
    values.append(box);
   });
  }
 }
 render();
}
const directions=[['both','全部请求'],['reverse','反向代理'],['forward','正向代理']];
const directionLabel=v=>Object.fromEntries(directions)[v||'both']||'全部请求';
function directionEditor(rule){
 const label=document.createElement('label');
 label.className='mb-3';
 label.innerHTML='<span>适用范围</span><select aria-label="适用范围">'+options(directions,rule.direction||'both')+'</select>';
 label.querySelector('select').onchange=e=>rule.direction=e.target.value;
 $('ruleFields').prepend(label);
}
// The native path controls suffix handling and capture substitution. Keep it
// separate from extra path predicates when serializing a Host configuration.
function renderProxyForm(rule,forward){
 const root=$('ruleFields'),panel=document.createElement('div');
 panel.className='acl-policy';
 const note=forward?'路径留空时可匹配 CONNECT。填写路径后只匹配带路径的 HTTP 请求。':'匹配路径默认 /* 保留原路径。/api/* 会去掉 /api/ 前缀，其他筛选方式保留原路径。';
 panel.innerHTML='<p class="muted small">访问来源和访问目标需同时满足。同一条件的多个值匹配其一即可。'+note+'</p>';
 root.replaceChildren(panel);
 const match=rule.match??={},conditions=match.conditions??=[];
 const path={source:'path',operator:'route',value:rule.path??(forward?'':'/*')};
 conditions.unshift(path);
 const proxy=forward?'forward':'reverse';
 aclConditionEditor(panel,conditions,true,proxy);
 aclConditionEditor(panel,conditions,false,proxy);
 const target=document.createElement('section');
 target.className='proxy-target';
 target.innerHTML='<label>代理目标（服务 / 地址）<input required id="proxyDestination" list="serviceTargets" spellcheck="false"></label>';
 const input=target.querySelector('input'),field=forward?'target':'to';
 input.placeholder=forward?'orders、orders:proxy 或 https://proxy.example:443':routeHelp.proxy.placeholder;
 input.value=rule[field]||'';
 input.oninput=()=>rule[field]=input.value;
 if(forward){
  target.insertAdjacentHTML('beforeend','<label class="check"><input id="proxyActive" type="checkbox">启用</label>');
  const enabled=target.querySelector('#proxyActive');
  enabled.checked=!rule.disabled;enabled.onchange=()=>rule.disabled=!enabled.checked;
 }else{
  input.dataset.route='0';input.dataset.field='to';
  target.insertAdjacentHTML('beforeend','<label class="check relay-option"><input type="checkbox" data-relay="0">传递服务治理信息（仅限可信后端）</label>');
  const relay=target.querySelector('[data-relay]');
  relay.checked=!!rule.discoverHeaders;
  relay.closest('label').classList.toggle('hidden',!isProxyURL(input.value));
  relay.onchange=()=>rule.discoverHeaders=relay.checked;
  input.oninput=()=>{
   if(rule.to!==input.value)relay.checked=rule.discoverHeaders=false;
   rule.to=input.value;relay.closest('label').classList.toggle('hidden',!isProxyURL(rule.to));
  };
  if(rule.authLevel>0)target.insertAdjacentHTML('beforeend','<p class="muted small mt-2">此旧规则保留认证级别 '+esc(rule.authLevel)+'，依赖已有 Service 身份认证集成。业务认证由目标服务处理。</p>');
 }
 panel.append(target);
 scriptEditor(panel,match,'高级 · JavaScript 判断');
}
function renderForwardForm(){renderProxyForm(ruleDraftRows[0],true)}
function readProxyForm(rule,forward){
 const conditions=rule.match.conditions;
 const path=conditions.find(c=>c.operator==='route');
 rule.path=path?path.value.trim():forward?'':'/*';
 rule.match.conditions=conditions.filter(c=>c!==path);
}
function matchSummary(match){
 return [...(match?.conditions||[]).map(aclConditionSummary),match?.script?'JS':''].filter(Boolean).join(' 且 ');
}
function renderACLForm(){
 const r=ruleDraftRows[0],root=$('ruleFields');
 r.conditions??=[];r.except??=[];
 root.innerHTML=`<div class="acl-policy">
 <section class="acl-action"><label>动作<select id="aclAction">${options([['allow','允许'],['deny','拒绝']],r.action)}</select></label>
 <label>执行方式<select id="aclMode">${options([['enforce','执行'],['observe','只记录，继续匹配']],r.mode||'enforce')}</select></label>
 <label class="check"><input type="checkbox" id="aclEnabled" ${r.enabled?'checked':''}>启用</label></section>
 <p class="muted small">来源和目标需同时满足。留空表示任意，同一字段的多个值匹配其一即可。</p></div>`;
 const panel=root.firstElementChild;
 $('aclAction').onchange=e=>r.action=e.target.value;
 $('aclMode').onchange=e=>r.mode=e.target.value;
 $('aclEnabled').onchange=e=>r.enabled=e.target.checked;
 directionEditor(r);
 aclConditionEditor(panel,r.conditions,true);aclConditionEditor(panel,r.conditions,false);
 panel.append(panel.querySelector('.acl-action'));
 scriptEditor(panel,r,'高级 · JavaScript 判断');
 appendExceptions();
}
function scriptEditor(panel,obj,title){
  const details=document.createElement('details');details.open=!!obj.script;
  details.innerHTML=`<summary>${title}</summary><div class="acl-code"><textarea aria-label="JavaScript 回调" spellcheck="false" placeholder="function(request) { return request.method === 'GET'; }"></textarea></div>
  <label class="acl-timeout">超时（毫秒）<input type="number" min="1" max="100" value="${Number(obj.timeoutMS)||10}"></label>
  <p class="muted small">request 提供 host、port、proxy、path、method、ip、ua、session、headers 和 cookies。返回 true 表示匹配，false 继续下一条。执行失败时拒绝请求，观察模式只记录。</p>`;
  const input=details.querySelector('textarea');input.value=obj.script||'';
  input.oninput=()=>obj.script=input.value;
  details.querySelector('input').oninput=e=>obj.timeoutMS=Number(e.target.value);
  panel.append(details);codeInput(input,'javascript');
}
function appendExceptions(){
 const r=ruleDraftRows[0],panel=$('ruleFields').querySelector('.acl-policy');
 r.except.forEach((grant,i)=>{
  const box=document.createElement('details');panel.append(box);
  box.innerHTML=`<summary>迁移例外 ${i+1} · ${esc((grant.conditions||[]).map(aclConditionSummary).join(' 且 ')||'脚本')}</summary>
  <p>命中此例外只跳过本条拒绝，继续匹配后面的规则。</p><button type="button">移除例外</button>`;
  box.querySelector('button').onclick=()=>{r.except.splice(i,1);renderACLForm()};
  grant.conditions??=[];aclConditionEditor(box,grant.conditions,true);aclConditionEditor(box,grant.conditions,false);
  scriptEditor(box,grant,'例外脚本 '+(i+1));
 });
}
function validateACLRow(rule){
 if(rule.except.length&&rule.action!=='deny')throw Error('请先移除迁移例外，再将动作改为允许。');
 for(const part of [rule,...rule.except]){
  if(part!==rule&&!part.conditions.length&&!part.script?.trim())throw Error('请填写例外条件或删除空例外。');
  for(const c of part.conditions){
   if(['header','cookie'].includes(c.source)&&!c.name?.trim())throw Error('请填写字段名称。');
   if(c.operator!=='exists'&&[c.value,...c.additionalValues||[]].some(v=>!v?.trim()))throw Error('请填写匹配值或移除空条件。');
  }
 }
}
