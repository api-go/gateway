'use strict';
const $=id=>document.getElementById(id);
let monitorStatuses={},session=null,hosts=[],nodes=[],current=null,routes=[],limits=[],routeTab="proxy",library=[],editingCertificate=null,acmeRevision=0;
const esc=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const clone=value=>JSON.parse(JSON.stringify(value));
function newID(){const bytes=crypto.getRandomValues(new Uint8Array(16));bytes[6]=(bytes[6]&15)|64;bytes[8]=(bytes[8]&63)|128;const value=Array.from(bytes,byte=>byte.toString(16).padStart(2,'0')).join('');return `${value.slice(0,8)}-${value.slice(8,12)}-${value.slice(12,16)}-${value.slice(16,20)}-${value.slice(20)}`}
async function api(path,body,signal){const options={credentials:'same-origin',headers:{}};if(body!==undefined){options.method='POST';options.headers={'Content-Type':'application/json','X-CSRF-Token':session?.csrf||''};options.body=JSON.stringify(body)}if(signal)options.signal=signal;const response=await fetch('/api/'+path,options);const text=await response.text();let result;try{result=JSON.parse(text)}catch{result={error:text}}if(!response.ok){if(response.status===401){showLogin()}throw Error(result.error||text||'操作失败')}return result}
function toast(message){$('toast').textContent=message;$('toast').classList.remove('hidden');setTimeout(()=>$('toast').classList.add('hidden'),5000)}
function showLogin(){clearKeySecret();document.querySelectorAll('dialog[open]').forEach(dialog=>dialog.close());$('app').classList.add('hidden');$('login').classList.remove('hidden');session=null;syncDeploymentTopologyStream()}
async function enter(){session=await api('session');$('login').classList.add('hidden');$('app').classList.remove('hidden');$('account').textContent='管理员';await restorePage()}
async function refreshHosts(){[hosts,nodes,monitorStatuses]=await Promise.all([api('hosts'),api('nodes'),api('monitor-status')]);updateMonitorCount(monitorStatuses);renderHosts()}
let alertCounts={};
function alertCount(group,id){
 const value=alertCounts[group]?.[id];
 let count=Number.isInteger(value)?value:0;
 if(group==='deployment'){
  count+=deploymentFailures(id).length;
 }
 return count;
}
function deploymentFailures(id){
 const item=deploymentItems.find(item=>item.id===id);
 const service=item?.shared ? null : item?.service;
 return deploymentCalls.edges.filter(edge=>(!id||edge.to===id||edge.to===service)&&deploymentCallLevel(edge)==='error');
}
function alertBadge(group,id){
 const count=alertCount(group,id);
 if(group==='deployment') return '<button type="button" class="badge rounded-pill text-bg-danger flex-shrink-0" aria-label="查看 '+esc(id)+' 的运行告警" data-alert-group="deployment" data-alert-id="'+esc(id)+'"'+(count?'':' hidden')+'>'+(count||'')+'</button>';
 return '<span class="badge rounded-pill text-bg-danger ms-1 flex-shrink-0" data-alert-group="'+group+'" data-alert-id="'+esc(id)+'"'+(count?'':' hidden')+'>'+(count||'')+'</span>';
}
function refreshListAlerts(){
 for(const badge of document.querySelectorAll('[data-alert-group]')){
  const count=alertCount(badge.dataset.alertGroup,badge.dataset.alertId);
  badge.hidden=!count;
  if(badge.textContent!==String(count||''))badge.textContent=count||'';
 }
}
let deploymentOperationalAlerts = 0;
let deploymentAlertDetails = {};
let deploymentCollectorUnavailable = false;
function updateDeploymentAlertBadge() {
 const badge=document.querySelector('[data-nav-alert="deployment"]');
 refreshListAlerts();
 const redEdges=deploymentCalls.edges.filter(edge=>deploymentCallLevel(edge)==='error').length;
 const count=deploymentOperationalAlerts+redEdges;
 badge.hidden=!count;
 badge.textContent='服务告警 '+count;
 badge.setAttribute('aria-label',deploymentOperationalAlerts+' 项服务告警，'+redEdges+' 条失败调用');
 if ($('deploymentAlertsDialog').open) renderDeploymentAlerts();
}
async function updateOperationalStatus() {
 const status=await api('operational-status');
 $('managedNodeCount').textContent=status.nodes;
 $('collectedAppCount').textContent=status.applications;
 alertCounts=status.alertCounts||{};
 deploymentOperationalAlerts=status.alerts?.deployment || 0;
 deploymentAlertDetails=status.deploymentAlerts || {};
 deploymentCollectorUnavailable=Boolean(status.collectorUnavailable);
 updateDeploymentAlertBadge();
 document.querySelectorAll('[data-nav-alert]:not([data-nav-alert=deployment])').forEach(badge=>{
  const count=status.alerts?.[badge.dataset.navAlert] || 0;
  badge.hidden=!count;
  badge.textContent=count;
  badge.setAttribute('aria-label',count+' 项报警');
 });
}
function loadNavigationCounts() {
  // The page already owns its data. Only alert badges need background reads.
  if (!session || document.hidden) return;
  void updateOperationalStatus().catch(()=>{});
  if ($('app').dataset.page !== 'deployment') void refreshDeploymentCalls();
}
function updateMonitorCount(statuses) {
  $('monitorCount').textContent = Object.values(statuses).filter(status => status.monitoring).length;
}
function renderHosts(){hostList.setItems(hosts.map((record,index)=>({
    index, name:[...record.draft.domains,...(record.draft.proxies||[]).map(rule=>rule.to||rule.toApp)].join(' '),
    changed:JSON.stringify(record.draft)!==JSON.stringify(record.current), live:!!record.current
  })).filter(item=>!$('hostScope').value||($('hostScope').value==='draft'?item.changed:item.live)));
  hostList.setQuery({search:$('search').value.trim()});
}
function drawHosts(filtered){
  $('hostCount').textContent=hosts.length;
  $('emptyHosts').classList.toggle('hidden',filtered.length>0);
  $('hostRows').replaceChildren(...filtered.map(record=>{
    const host=record.current||record.draft;
    const draft=JSON.stringify(record.draft)!==JSON.stringify(record.current);
    const applied=nodes.length&&nodes.every(node=>node.versions?.[host.id]===record.version&&!node.error);
    const status=!record.current?'未发布':draft?'有修改':!applied?'待同步':!host.enabled?'已停用':'已生效';
    const tests=monitorStatuses[host.id];
    const failed=tests?.configurationOK===false||(!tests?.stale&&tests?.last&&!(tests.last.oK||tests.last.ok));
    const button=document.createElement('button');
    button.className='list-group-item list-group-item-action d-flex gap-2 align-items-center px-2 py-3';
    button.dataset.edit=host.id;
    button.title=record.draft.domains.join(', ');
    button.innerHTML='<span class="flex-fill text-start text-truncate">'+esc(record.draft.domains[0]||host.id)+'</span>'+
      alertBadge('hosts',host.id)+(failed&&!alertCount('hosts',host.id)?'<i class="bi bi-exclamation-triangle-fill text-warning" title="检查异常" aria-label="检查异常"></i>':'')+
      '<small class="text-nowrap">'+status+'</small>';
    button.onclick=()=>run(()=>chooseHost(record));
    return button;
  }));
  syncHostSelection();
}
function syncHostSelection(){
  const open=$('editor').open;
  $('hostsPage').classList.toggle('editing',open);
  for(const item of $('hostRows').children){
    const active=open&&item.dataset.edit===current?.draft.id;
    item.classList.toggle('active',active);
    item.setAttribute('aria-current',String(active));
  }
}
let hostBaseline='';
function hostSnapshot(){
  return JSON.stringify([routes,limits,aclRules,fpDraft,$('hostDefault').value,$('hostForwardDefault').value,affinityRules,
    ...Array.from($('editorBody').querySelectorAll('input,textarea,select'),field=>[field.value,field.checked])]);
}
async function chooseHost(record){
  if(hostBusy||publishing)return;
  if($('editor').open){
    if(record&&current.draft.id===record.draft.id&&current.revision===record.revision)return;
    if(hostSnapshot()!==hostBaseline&&!await confirmAction('放弃未保存的修改？','当前 Host 的修改还没有保存为草稿。','','放弃修改'))return;
    $('editor').close();
  }
  if(record===null)newHost();
  else if(record)openHost(record);
  syncHostSelection();
}
let hostBusy=false;
async function hostOperation(action){
  if(hostBusy||publishing)return;
  hostBusy=true;
  $('editor').inert=true;
  $('hostPicker').inert=true;
  try{await action()}finally{
    $('editor').inert=false;
    $('hostPicker').inert=false;
    hostBusy=false;
    syncHostSelection();
  }
}
function newHost(){openHost({revision:0,version:0,draft:{id:newID(),name:'',domains:[],enabled:true,https:{mode:'adaptive',redirect:'auto',force:false},proxies:[],rewrites:[],statics:{},limits:[],monitor:{configured:true,enabled:true,path:'/healthz',expectedStatus:200}},current:null,history:[]})}
// Keep split legacy destinations intact on unrelated form edits. Only
// serialize a new "to" when the operator actually changes the destination.
const splitDestination=rule=>(rule.toApp||'')+(rule.toPath||'/');
function proxyRoute(rule){
 const original=rule.to?null:{toApp:rule.toApp,toPath:rule.toPath};
 return {type:'proxy',match:clone(rule.match||null),path:rule.path,to:rule.to||splitDestination(rule),
  original,authLevel:rule.authLevel||0,discoverHeaders:rule.discoverHeaders===true};
}
function savedProxy(route){
 const destination=route.original&&splitDestination(route.original)===route.to?route.original:{to:route.to};
 return {...destination,match:route.match||null,path:route.path,authLevel:route.authLevel||0,
  discoverHeaders:isProxyURL(route.to)&&route.discoverHeaders===true};
}
function openHost(record){$('editorMessage').classList.add('hidden');current=clone(record);const host=current.draft;fillACL(host);fillAffinity(host);fillForward(host);$('editorTitle').textContent=host.domains[0]||'新建 Host';$('hostDomains').value=host.domains.join(', ');$('hostEnabled').checked=host.enabled;$('httpsMode').querySelectorAll('option').forEach(option=>{if(['upload','auto'].includes(option.value))option.hidden=option.value!==host.https?.mode});$('httpsMode').value=host.https?.mode||'adaptive';$('forceHTTPS').checked=['','adaptive'].includes(host.https?.mode||'')?host.https?.redirect!=='off':!!host.https?.force;$('certificateFile').value='';$('keyFile').value='';$('certificateSummary').textContent=host.https?.certificate?'已保存证书；私钥不会回显。'+(record.certificateInfo?.expires?' 有效期至 '+new Date(record.certificateInfo.expires).toLocaleString():''):'尚未上传证书';routes=[];for(const rule of host.rewrites||[])routes.push({type:(rule.to||rule.toPath||'').includes('://')?'redirect':'rewrite',path:rule.path,to:rule.to||rule.toPath});for(const rule of host.proxies||[])routes.push(proxyRoute(rule));for(const [path,to]of Object.entries(host.statics||{}))routes.push({type:'static',path,to});limits=clone(host.limits||[]);renderRoutes();renderLimits();renderHistory();certificateMode();$('domainCertificates').textContent=(record.domainTLS||[]).map(item=>item.domain+' → '+(item.state==='https'?'HTTPS · '+item.certificateName:'HTTP · 尚无有效证书')).join('；')||'每个域名自动查找有效证书；无证书时使用 HTTP。';selectTab('config');updateEditorStatus();fillMonitorEditor(host);monitorEdited=false;syncForwardMonitor();$('editor').show();$('editor').querySelector('.tabs').scrollLeft=0;$('editorBody').scrollTop=0;hostBaseline=hostSnapshot();syncHostSelection();api('services').then(items=>{$('serviceTargets').innerHTML=items.map(item=>`<option value="${esc(item.name)}">${esc(item.name)}</option>`).join('');$('serviceSummary').textContent=items.length?'已配置的服务：'+items.map(item=>`${item.name}（${item.nodes.length} 个节点）`).join('，'):''}).catch(()=>{})}
function updateEditorStatus(){$('editorStatus').textContent=current.current?`当前发布 v${current.version} · 草稿修订 ${current.revision}`:'尚未发布 · 保存草稿不会影响线上';$('dirtyStatus').textContent='修改后先保存草稿，再发布';$('deleteHost').classList.toggle('hidden',current.revision===0||!document.querySelector('[data-tab="config"]').classList.contains('active'))}
function selectTab(tab){$('editorBody').scrollTop=0;$('deleteHost').classList.toggle('hidden',tab!=='config'||current.revision===0);document.querySelectorAll('[data-tab]').forEach(button=>button.classList.toggle('active',button.dataset.tab===tab));const isRoute=['proxy','rewrite','redirect','static'].includes(tab);for(const name of ['config','forward','affinity','acl','limits','history','monitoring'])$(name+'Tab').classList.toggle('hidden',name!==tab);$('routesTab').classList.toggle('hidden',!isRoute);if(isRoute){routeTab=tab;$('routeTitle').textContent=Object.fromEntries(routeTypes)[tab];renderRoutes()}}
function certificateMode(){const mode=$('httpsMode').value;$('certUpload').classList.toggle('hidden',mode!=='upload');$('autoNotice').classList.toggle('hidden',mode!=='auto');$('forceHTTPS').disabled=mode==='off';$('domainCertificates').classList.toggle('hidden',!['adaptive',''].includes(mode))}
const routeTypes=[['proxy','反向代理'],['rewrite','重写'],['redirect','重定向'],['static','静态目录']];
const routeHelp={
proxy:{label:'代理目标（服务 / 地址）',placeholder:'orders、orders:http 或 https://upstream.example.com',note:'默认 /* 为整站代理，保留请求路径。/ 仅匹配首页，不代表整站。目标填写应用名或应用名加命名端口（如 orders:http），或以 http://、https:// 开头的完整地址。不带协议的地址会被当作应用名，不会自动补协议。目标路径可省略：llm 与 llm/ 等价，https://upstream.example.com 与末尾加 / 等价；配合 /* 保留原路径和查询参数。服务名自动传递治理信息。URL（含内网 IP）默认过滤内部身份头，仅对可信后端开启传递。新规则不设置网关身份认证，业务认证由目标应用处理。子目录代理不会自动改写页面绝对资源地址、Cookie Path 或 Location，上游需支持公开访问前缀。',examples:[['/*','llm','/v1/models?x=1 → llm 应用的 /v1/models?x=1'],['/*','https://upstream.example.com','/news?id=1 → https://upstream.example.com/news?id=1'],['/api/*','http://127.0.0.1:8080/','/api/users → http://127.0.0.1:8080/users（去掉 /api/）'],['/api/*','user-svc/api/','/api/users → user-svc/api/users（保留 /api/）'],['/health','user-svc/status','仅 /health → user-svc/status'],['/user/([0-9]+)','user-svc/profile/$1','/user/42 → user-svc/profile/42']]},
rewrite:{label:'重写后的路径',placeholder:'/new/',note:'内部重写不会让浏览器跳转，地址栏不变；重写一次后继续匹配代理和静态目录。目标填写以 / 开头的路径。',examples:[['/old/*','/new/','/old/a?x=1 → /new/a?x=1'],['/api/*','/','/api/users → /users（去掉 /api/）'],['/','/index.html','仅首页 / → /index.html'],['/user/([0-9]+)','/profile/$1','/user/42 → /profile/42（无查询参数）']]},
redirect:{label:'跳转到的完整 URL',placeholder:'https://new.example.com/',note:'外部重定向返回 HTTP 302，浏览器地址会改变。目标填写完整 http(s) URL；填写本地路径会被视为内部重写。',examples:[['/*','https://new.example.com/','/news?x=1 → https://new.example.com/news?x=1'],['/old/*','https://new.example.com/','/old/a → https://new.example.com/a'],['/','https://new.example.com/home','仅首页 / → https://new.example.com/home']]},
static:{label:'本地目录',placeholder:'www/',note:'默认 / 挂载整站，目录 www/ 相对于 Gateway 进程工作目录（不是配置文件目录）。www、www/、./www、./www/ 等价，./ 和末尾 / 都非必需；也可填写绝对路径。URL 路径使用正斜杠 /，无需末尾反斜杠。',examples:[['/','www/','/logo.png → www/logo.png'],['/assets/','www/','/assets/logo.png → www/logo.png（去掉挂载前缀）']]}
};
function renderRouteHelp(){const help=routeHelp[routeTab];$('routeHelp').innerHTML=`<p>${esc(help.note)}</p>${routeTab==='static'?'<p>静态挂载使用路径前缀，不支持通配符或正则；子目录建议填写 /assets/，避免误匹配相似前缀。更长的挂载路径优先。</p>':'<p>普通路径精确匹配；末尾 /* 匹配目录下的所有路径，保留后缀并拼接到目标。/api/* 包含 /api/，不包含 /api；如需同时处理 /api，请另加精确规则。填写目标子目录时，应以 / 或 /* 结尾，避免拼接成 /v1users；代理目标仅有应用名或 HTTP(S) 主机时，可省略路径。</p>'}<table><thead><tr><th>匹配路径</th><th>${esc(help.label)}</th><th>请求效果</th></tr></thead><tbody>${help.examples.map(row=>`<tr>${row.map(value=>`<td><code>${esc(value)}</code></td>`).join('')}</tr>`).join('')}</tbody></table>${routeTab==='static'?'':`<details><summary>高级：正则语法与查询参数</summary><p>不是看到 * 就使用正则。只有匹配路径包含左括号 ( 时才启用 Go regexp（RE2 语法），系统自动在两端添加 ^ 和 $。例如 /user/([0-9]+)，目标用 $1 引用第一个捕获组，$0 表示完整匹配；建议最多使用 9 个捕获组。不支持前后查找和反向引用。无需正则开关，常规配置直接使用路径或 /*。</p><p>代理正则只匹配路径；重写和重定向正则匹配完整请求 URI（包含 ? 查询参数），所以在重写 / 重定向中，/user/([0-9]+) 不匹配 /user/42?x=1。如需保留查询参数，可填 /user/([0-9]+)(\\?.*)?，目标填 ${routeTab==='rewrite'?'/profile/$1$2':'https://new.example.com/profile/$1$2'}（此写法用于重写 / 重定向；代理直接使用 /user/([0-9]+)，原查询参数自动保留）。普通规则保留原查询参数；重写或跳转目标自带 ? 时替换原查询参数。</p></details>`}`}
function isProxyURL(target){return /^https?:\/\//i.test(target.trim())}
function renderRouteForm(){
 renderRouteHelp();
 const rule=ruleDraftRows[0];
 if(rule.type==='proxy')return renderProxyForm(rule,false);
 const fields=$('ruleFields'),help=routeHelp[rule.type];
 fields.innerHTML=`<div class="route-row"><label>匹配路径<input data-route="0" data-field="path" value="${esc(rule.path)}" placeholder="${rule.type==='static'?'/':'/*'}"></label><label>${help.label}<input data-route="0" data-field="to" value="${esc(rule.to)}" placeholder="${help.placeholder}"></label></div>`;
 fields.querySelectorAll('[data-route]').forEach(input=>input.oninput=()=>rule[input.dataset.field]=input.value);
}
function renderRoutes(){renderRouteHelp();renderRuleList('route',routes,'routeRows',routeSummary,route=>route.type===routeTab)}
const sources=[['host','Host'],['port','目标端口'],['proxy','接入方式（http / connect / reverse）'],['path','Path'],['ip','IP'],['ua','User Agent'],['method','HTTP 方法'],['header','HTTP Header'],['session','Session'],['cookie','Cookie']];
const operators=[['equals','等于'],['prefix','前缀'],['contains','包含'],['regex','正则'],['cidr','IP 网段'],['exists','存在']];
const options=(pairs,value)=>pairs.map(([key,label])=>`<option value="${key}" ${key===value?'selected':''}>${label}</option>`).join('');
function limitSummary(rule){const path=directionLabel(rule.direction)+' · '+((rule.conditions||[]).map(aclConditionSummary).join(' 且 ')||'全部请求');const dimensions=rule.groupBy||[];const group=!dimensions.length?'合计':dimensions.length===1&&dimensions[0].source==='ip'?'每个 IP':'每个身份';return `${path} · ${group} · ${rule.requests} 次 / ${rule.periodSeconds} 秒`}
function updateLimitTitles(){document.querySelectorAll('[data-limit-title]').forEach(title=>title.textContent=limitSummary(ruleDraftRows[title.dataset.limitTitle]))}
function renderLimitForm(){$('ruleFields').innerHTML=ruleDraftRows.map((rule,index)=>`<div class="limit-card"><div class="limit-head"><strong data-limit-title="${index}">${esc(limitSummary(rule))}</strong><label class="check"><input type="checkbox" data-limit="${index}" data-field="enabled" ${rule.enabled?'checked':''}>启用</label></div><div class="limit-budget"><label>允许次数<input type="number" min="1" max="1000000000" data-limit="${index}" data-field="requests" value="${rule.requests}"></label><label>周期（秒）<input type="number" min="1" max="86400" data-limit="${index}" data-field="periodSeconds" value="${rule.periodSeconds}"></label><label>执行方式<select data-limit="${index}" data-field="mode">${options([['enforce','超额拒绝'],['observe','只观察']],rule.mode||'enforce')}</select></label><label>计数范围<select data-limit="${index}" data-field="scope">${options([['node','本节点'],['cluster','整个集群（Redis）']],rule.scope||'node')}</select></label></div><p class="rule-label">适用条件 <span class="muted small">全部匹配；为空时适用于所有请求</span></p>${(rule.conditions||[]).map((condition,ci)=>`<div class="condition-row"><select data-rule="${index}" data-condition="${ci}" data-field="source">${options(sources,condition.source)}</select><input data-rule="${index}" data-condition="${ci}" data-field="name" value="${esc(condition.name)}" placeholder="Header / Cookie 名称"><select data-rule="${index}" data-condition="${ci}" data-field="operator">${options(operators,condition.operator)}</select><input data-rule="${index}" data-condition="${ci}" data-field="value" value="${esc(condition.value)}" placeholder="匹配值"><button type="button" data-delete-condition="${ci}" data-rule="${index}">✕</button></div>`).join('')}<button type="button" class="add-small" data-add-condition="${index}">＋ 添加条件</button><p class="rule-label">计数方式</p><select data-count-mode="${index}">${options([['total','所有匹配请求合计（默认）'],['ip','每个 IP 分别计算'],['session','每个 Session 分别计算'],['custom','自定义身份或组合']],!(rule.groupBy||[]).length?'total':rule.groupBy.length===1&&['ip','session'].includes(rule.groupBy[0].source)?rule.groupBy[0].source:'custom')}</select><p class="count-note">${!(rule.groupBy||[]).length?'例如 60 秒 100 次：所有符合条件的请求一起使用 100 次额度。':'每个不同身份各有一份额度。例如按 IP：每个 IP 每 60 秒各允许 100 次。'}</p><details class="${(rule.groupBy||[]).length?'':'hidden'}" ${(rule.groupBy||[]).length?'open':''}><summary>高级计数设置</summary><p class="muted small">多项组成一个身份，仅在这条规则内计数。其他限流规则仍独立计算；任何拒绝规则超额都会拒绝请求。</p><label class="${(rule.groupBy||[]).some(dimension=>['session','header','cookie'].includes(dimension.source))?'':'hidden'}">缺少身份时<select data-limit="${index}" data-field="missing">${options([['shared','匿名请求合计'],['ip','按请求 IP 分别计数'],['reject','拒绝缺少身份的请求']],rule.missing||'shared')}</select></label>${(rule.groupBy||[]).map((dimension,di)=>`<div class="dimensions"><select data-rule="${index}" data-dimension="${di}" data-field="source">${options(sources,dimension.source)}</select><input data-rule="${index}" data-dimension="${di}" data-field="name" ${['session','header','cookie'].includes(dimension.source)?'':'disabled'} value="${esc(dimension.name)}" placeholder="名称（Session 默认 Session-ID）"><button type="button" data-delete-dimension="${di}" data-rule="${index}">✕</button></div>`).join('')}<button type="button" class="add-small" data-add-dimension="${index}">＋ 添加身份字段</button><p class="muted small">缺少 Session / Header / Cookie 时，默认把匿名请求合计；也可改为每个 IP 分别计数或拒绝。UA、Cookie、Header 可由客户端改变。</p></details></div>`).join('')||'<div class="empty"><p>当前 Host 没有限流规则。</p></div>';
directionEditor(ruleDraftRows[0]);$('ruleFields').querySelectorAll('[data-count-mode]').forEach(input=>input.onchange=()=>{const rule=ruleDraftRows[input.dataset.countMode];rule.groupBy=input.value==='total'?[]:input.value==='custom'?[{source:'header',name:''}]:[{source:input.value,name:''}];renderLimitForm()});$('ruleFields').querySelectorAll('[data-limit]').forEach(input=>input.onchange=()=>{ruleDraftRows[input.dataset.limit][input.dataset.field]=input.type==='checkbox'?input.checked:input.type==='number'?Number(input.value):input.value;updateLimitTitles()});for(const kind of ['condition','dimension']){$('ruleFields').querySelectorAll(`[data-${kind}]`).forEach(input=>input.onchange=()=>{ruleDraftRows[input.dataset.rule][kind==='condition'?'conditions':'groupBy'][input.dataset[kind]][input.dataset.field]=input.value;if(kind==='dimension'&&input.dataset.field==='source')renderLimitForm();else updateLimitTitles()});$('ruleFields').querySelectorAll(`[data-delete-${kind}]`).forEach(button=>button.onclick=()=>{ruleDraftRows[button.dataset.rule][kind==='condition'?'conditions':'groupBy'].splice(Number(button.dataset[kind==='condition'?'deleteCondition':'deleteDimension']),1);renderLimitForm()});$('ruleFields').querySelectorAll(`[data-add-${kind}]`).forEach(button=>button.onclick=()=>{ruleDraftRows[button.dataset[kind==='condition'?'addCondition':'addDimension']][kind==='condition'?'conditions':'groupBy'].push(kind==='condition'?{source:'path',name:'',operator:'prefix',value:''}:{source:'ip',name:''});renderLimitForm()})}}
function renderLimits(){renderRuleList('limit',limits,'limitRows',limitSummary)}
function collectHost(){syncForwardMonitor();const host=clone(current.draft);host.domains=$('hostDomains').value.split(',').map(value=>value.trim().toLowerCase()).filter(Boolean);host.name=host.domains[0]||'';host.enabled=$('hostEnabled').checked;host.https={...host.https,mode:$('httpsMode').value,redirect:$('forceHTTPS').checked?'auto':'off',force:$('httpsMode').value!=='adaptive'&&$('httpsMode').value!=='off'&&$('forceHTTPS').checked};host.proxies=[];host.rewrites=[];host.statics={};for(const route of routes){if(route.type==='static')host.statics[route.path]=route.to;else if(route.type==='proxy')host.proxies.push(savedProxy(route));else host.rewrites.push({path:route.path,to:route.to})}host.acl=clone(aclRules);host.defaultAction=$('hostDefault').value;host.limits=clone(limits);host.monitor=collectMonitorEditor();host.affinityRules=collectAffinityRules();host.forward=collectForward();host.forwardDefaultAction=$('hostForwardDefault').value;return host}
async function prepareDraft(){
 const record=current, host=collectHost(), snapshot=JSON.stringify(host);
 const fallback=record.revision===0&&await resolveNewHostMonitor(host);
 return {record,host,snapshot,fallback};
}
async function save(notify=true, prepared){
 const {record,host,snapshot,fallback}=prepared||await prepareDraft();
 if(current!==record||!$('editor').open||JSON.stringify(collectHost())!==snapshot)throw Error('配置已修改，请重新保存');
 current=await api('draft',{host,revision:record.revision});
 if(fallback)fillMonitorEditor(current.draft);
 $('monitorHeaders').value='';
 $('monitorHeaderHint').textContent=current.draft.monitor?.hasHeaders?'已加密保存请求 Header，留空保留，填写 {} 清除。':'尚未保存认证 Header。';
 updateEditorStatus();
 hostBaseline=hostSnapshot();
 if(notify)toast(fallback?'草稿已保存，监控路径已采用 /':'草稿已保存，线上配置尚未改变');
 await refreshHosts();
 return current;
}
function confirmAction(title,text,diff,actionLabel='确认'){return new Promise(resolve=>{$('confirmTitle').textContent=title;$('confirmText').textContent=text;$('confirmDiff').textContent=diff;$('acceptConfirm').textContent=actionLabel;$('confirm').showModal();let settled=false;function finish(value){if(settled)return;settled=true;$('confirm').close();resolve(value)}$('acceptConfirm').onclick=()=>finish(true);$('cancelConfirm').onclick=()=>finish(false);$('confirm').oncancel=event=>{event.preventDefault();finish(false)}})}
let publishing=false;
async function publish(){if(publishing)return;$('toast').classList.add('hidden');publishing=true;$('publishHost').disabled=true;$('editorMessage').classList.add('hidden');try{const prepared=await prepareDraft(), {host}=prepared;const fields=['domains','enabled','https','rewrites','proxies','statics','acl','limits','monitor','affinityRules','forward'];const changes=fields.filter(field=>JSON.stringify(current.current?.[field])!==JSON.stringify(host[field])).map(field=>`${field}\n原配置：${JSON.stringify(current.current?.[field]??null,null,2)}\n新配置：${JSON.stringify(field==='monitor'?monitorDiffValue(host[field]):host[field],null,2)}`).join('\n\n');if(!await confirmAction('发布 Host 配置',host.enabled&&host.forward?.enabled&&fpLegacy?.enabled?'此发布会将旧全局正向代理迁入 Host，未匹配 HTTPS 入口的代理请求会被拒绝。':'配置通过校验后生效。各节点独立确认，已有连接继续使用原证书。',changes||'配置没有变化','确认发布'))return;await save(false,prepared);current=await api('publish',{host:{id:host.id},revision:current.revision});$('editor').close();toast(`发布成功 · v${current.version}；节点生效状态见 Host 列表`);await refreshHosts()}finally{publishing=false;$('publishHost').disabled=false}}
function renderHistory(){$('historyRows').innerHTML=[...(current.history||[])].reverse().map(item=>`<div class="history-card"><div><strong>v${item.version}</strong><p class="muted">${esc(new Date(item.time).toLocaleString())} · ${esc(item.actor)}</p><p>${esc(item.host.domains.join(', '))}</p></div><button type="button" data-rollback="${item.version}" >恢复此版本</button></div>`).join('')||'<div class="empty"><p>尚无发布记录。</p></div>';$('historyRows').querySelectorAll('[data-rollback]').forEach(button=>button.onclick=()=>run(()=>hostOperation(async()=>{const version=Number(button.dataset.rollback);if(!await confirmAction('恢复历史版本',`以 v${version} 的配置创建并发布一个新版本。`,'','恢复并发布'))return;current=await api('rollback',{host:{id:current.draft.id},version,revision:current.revision});$('editor').close();await refreshHosts();toast('历史配置已重新发布')})))}
async function showEvents(){const events=await api('events');$('eventRows').innerHTML=events.map(event=>`<tr><td>${esc(new Date(event.time).toLocaleString())}</td><td>${esc(event.type)}</td><td>${esc(event.hostID||event.hostId||'—')}<br><span class="muted">${esc(event.ruleID||event.ruleId||'')}</span></td><td>${esc(event.action)}${event.version?' · v'+event.version:''}</td><td>${esc(event.message||event.actor||'—')}</td></tr>`).join('')||'<tr><td colspan="5" class="muted">尚无管理日志</td></tr>'}
async function showSettings(){const [settings,online]=await Promise.all([api('settings'),api('nodes')]);$('nodeRows').innerHTML=online.map(node=>`<tr><td>${esc(node.id)}</td><td>${node.revision}</td><td>${esc(new Date(node.lastSeen).toLocaleString())}</td><td><span class="badge ${node.error?'bad':'good'}">${esc(node.error||'正常')}</span></td></tr>`).join('');const items=[['分片调度',String(settings.affinity?.shardTables||0)+' 张表；主节点 '+(settings.affinity?.shardLeader||'无需调度')],['分片就绪',settings.affinity?.shardReady===false?'同步中':'已就绪'],['保持同步',settings.affinity?.error?'同步异常：'+settings.affinity.error:settings.affinity?.ready?'已就绪':'同步中'],['保持映射',String(settings.affinity?.entries||0)+' 条；待同步 '+String(settings.affinity?.pending||0)+' 条'],['保持冲突',String(settings.affinity?.conflicts||0)+' 次（保留各节点已有归属）'],['监听',settings.listen||'自动选择'],['管理地址',settings.adminDisabled?'已关闭':settings.adminListen],['计数部署',settings.cluster?'集群（Redis）':'单机'],['监控频率','默认每 60 秒检查；页面每 30 秒刷新'],['监控存储',(settings.cluster?'Redis':'本机文件')+' · 每 Host 最近 10 条检查 + 24 小时/30 天统计'],['运行日志保留',(settings.logRetentionDays||30)+' 天（仅清理本应用日期日志）'],['客户端 IP',JSON.stringify(settings.clientIP)],['自动证书',settings.acmeAcceptTerms?'已接受 ACME 条款':'未启用'],['证书邮箱',settings.acmeEmail||'未配置'],['证书服务',settings.acmeDirectory||'Let’s Encrypt production']];$('settingsList').innerHTML=items.map(([key,value])=>`<dt>${esc(key)}</dt><dd>${esc(value)}</dd>`).join('');}

const gatewayPages=['hosts','layer4','dns','certificates','events','settings','keys','registry','monitor','deployment','nodes','logs'];
const resourceDialogs={keys:'keyDialog',certificates:'libraryDialog'};
function gatewayRoute(){
  const hash=new URLSearchParams(location.hash.slice(1));
  const name=hash.get('gatewayPage');
  return {name:name==='forward'?'hosts':name==='registry'?'deployment':name==='monitor'&&hash.get('gatewayAction')==='logs'?'logs':gatewayPages.includes(name)?name:'hosts',action:hash.get('gatewayAction'),id:hash.get('gatewayID')};
}
function gatewayHash(name,action,id){
  const hash=new URLSearchParams(location.hash.slice(1));
  hash.set('gatewayPage',name);
  hash.delete('gatewayAction');
  hash.delete('gatewayID');
  if(action)hash.set('gatewayAction',action);
  if(id)hash.set('gatewayID',id);
  return '#'+hash.toString();
}
function navigatePage(name,action,id){
  const hash=gatewayHash(name,action,id);
  if(location.hash===hash)return;
  history.pushState(action?{gatewayDialog:true}:null,'',hash);
  return restorePage();
}
function closeResource(){
  const {name}=gatewayRoute();
  const dialog=$(resourceDialogs[name]);
  if(dialog?.open)dialog.close();
  if(history.state?.gatewayDialog)history.back();
  else{
    history.replaceState(null,'',gatewayHash(name));
    run(restorePage);
  }
}
let gatewayRouteRequest=0;
let navigationCountsStarted=false;
// SSO may return a session before the remaining deferred scripts have run.
const workspaceReady=new Promise(resolve=>{
  if(document.readyState==='complete')resolve();
  else document.addEventListener('DOMContentLoaded',resolve,{once:true});
});
async function restorePage(){
  await workspaceReady;
  if(!session)return;
  if (!navigationCountsStarted) {
    navigationCountsStarted=true;
    setTimeout(loadNavigationCounts, 350);
    setInterval(()=>{if(session&&!document.hidden)updateOperationalStatus().catch(()=>{});},30000);
  }
  const request=++gatewayRouteRequest;
  const {name,action,id}=gatewayRoute();
  if($('app').dataset.page==='layer4'&&!loadLayer4.mayLeave()){
    history.replaceState(null,'',gatewayHash('layer4'));return;
  }
  for(const dialogID of Object.values(resourceDialogs)){
    const dialog=$(dialogID);
    if(dialog.open)dialog.close();
  }
  if(name==='logs'){
    const params=new URLSearchParams(location.hash.slice(1)), trace=params.get('trace'), at=Number(params.get('at'));
    if(/^[A-Za-z0-9_-]{1,64}$/.test(trace||'') && Number.isSafeInteger(at)&&at>0){
      setApplicationLogFilter('traceid',trace);
      applicationLogTraceTime=at;
    }
  }
  const data=await page(name);
  if(request!==gatewayRouteRequest||!session)return;
  if(!resourceDialogs[name]||!['new','edit'].includes(action))return;
  const records=name==='keys'?data.keys:data;
  const record=action==='edit'&&records.find(item=>item.id===id);
  if(action==='edit'&&!record){
    history.replaceState(null,'',gatewayHash(name));
    toast('此记录已不存在');
    return;
  }
  if(name==='keys')editKey(record||null,data.hosts);
  else openLibrary(record||null);
}
if(typeof window!=='undefined')window.addEventListener('hashchange',()=>{if(session)run(restorePage)});
async function page(name){if(name!=='logs'&&$('app').dataset.page==='logs')stopApplicationLogTail();$('app').dataset.page=name;syncDeploymentTopologyStream();$('deploymentHeaderActions').classList.toggle('hidden',name!=='deployment');State.gatewayPage=name;for(const value of ['hosts','layer4','dns','certificates','events','settings','keys','registry','monitor','deployment','nodes','logs'])$(value+'Page').classList.toggle('hidden',value!==name);$('toolbar').classList.toggle('hidden',name!=='hosts');updateGatewayHeading(name);if(name==="dns"){clearKeySecret();return loadDNS()}if(name==="layer4"){clearKeySecret();return loadLayer4()}if(name==='hosts'){await refreshHosts();syncHostSelection()}if(name==='certificates'){clearKeySecret();return showCertificates()};if(name==='events')await showEvents();if(name==='settings')await showSettings();if(name==='keys')return showKeys();clearKeySecret();if(name==='registry')await showRegistry();if(name==='monitor')await showMonitor();if(name==='deployment')await showDeployment();if(name==='nodes')await showDockerNodes();if(name==='logs')await showApplicationLogs()}
async function run(action){try{await action()}catch(error){const id=$('editor').open&&$('app').dataset.page==='hosts'?'editorMessage':null;if(id){$(id).textContent=error.message;$(id).classList.remove('hidden')}else toast(error.message)}}
$('loginForm').onsubmit=async event=>{event.preventDefault();$('loginError').textContent='';try{session=await api('login',{password:$('loginPassword').value});$('loginPassword').value='';await enter()}catch(error){$('loginError').textContent=error.message}};
$('logout').onclick=event=>{event.preventDefault();run(async()=>{await api('logout',{});showLogin()});};document.querySelectorAll('[data-tab]').forEach(button=>button.onclick=()=>selectTab(button.dataset.tab));$('newHost').onclick=$('emptyCreate').onclick=()=>run(()=>chooseHost(null));$('search').oninput=renderHosts;$('closeEditor').onclick=()=>run(()=>chooseHost());$('httpsMode').onchange=certificateMode;$('addRoute').onclick=()=>openRuleEditor('route');$('addLimit').onclick=()=>openRuleEditor('limit');$('saveDraft').onclick=()=>run(()=>hostOperation(save));$('publishHost').onclick=()=>run(()=>hostOperation(publish));$('deleteHost').onclick=()=>run(()=>hostOperation(async()=>{if(!await confirmAction('移入回收站','此 Host 将退出托管配置，草稿、发布配置和历史保留，可在回收站恢复。','这会影响线上请求；同域名本地 / 旧 Redis 配置（如果存在）仍可能生效。','移入回收站'))return;await api('delete',{host:{id:current.draft.id},revision:current.revision});$('editor').close();await refreshHosts()}));$('uploadCertificate').onclick=()=>run(()=>hostOperation(async()=>{const certificate=$('certificateFile').files[0],key=$('keyFile').files[0];if(!certificate||!key)throw Error('请选择证书和私钥文件');if(certificate.size>262144||key.size>65536)throw Error('证书或私钥文件过大');await save();current=await api('certificate',{host:{id:current.draft.id},revision:current.revision,certificate:await certificate.text(),key:await key.text()});$('certificateFile').value='';$('keyFile').value='';$('certificateSummary').textContent='证书已保存到草稿，发布后生效。';updateEditorStatus();hostBaseline=hostSnapshot();toast('证书已加密保存')}));$('previewHost').onclick=()=>run(openTests);$('closePreview').onclick=()=>$('preview').close();$('configTestTab').onclick=()=>selectTestTab('config');$('businessTestTab').onclick=()=>selectTestTab('business');$('retestConfig').onclick=checkConfiguration;$('previewForm').onsubmit=event=>{event.preventDefault();testUpstream()};$('resetTestParams').onclick=()=>{resetTestParameters();testUpstream()};$('refreshEvents').onclick=()=>run(showEvents);$('refreshSettings').onclick=()=>run(showSettings);$('export').onclick=()=>run(async()=>{const records=await api('export');const url=URL.createObjectURL(new Blob([JSON.stringify(records,null,2)],{type:'application/json'}));const link=document.createElement('a');link.href=url;link.download='gateway-hosts.json';link.click();URL.revokeObjectURL(url)});$('import').onclick=()=>$('importFile').click();$('importFile').onchange=()=>run(async()=>{const file=$('importFile').files[0];if(!file)return;if(file.size>1048576)throw Error('导入文件不得超过 1 MiB');const records=JSON.parse(await file.text());if(!Array.isArray(records))throw Error('请选择 Host 导出文件');for(const record of records){const host=record.draft||record;const existing=hosts.find(item=>item.draft.id===host.id);await api('draft',{host,revision:existing?.revision||0})}$('importFile').value='';await refreshHosts();toast('配置已导入草稿；上传证书的私钥需重新提供')});

function openLibrary(entry){resetLibrary();editingCertificate=entry;if(entry){$('libraryMode').value=entry.mode;$('libraryDomains').value=entry.domains.join(', ');$('libraryTitle').textContent='替换 / 编辑证书';libraryMode()}$('libraryError').classList.add('hidden');$('libraryDialog').showModal()}
function resetLibrary(){editingCertificate=null;$('libraryForm').reset();$('libraryTitle').textContent='添加证书';libraryMode()}
function libraryMode(){$('libraryUpload').classList.toggle('hidden',$('libraryMode').value!=='upload');$('libraryAuto').classList.toggle('hidden',$('libraryMode').value!=='auto')}
function certificateExpiryBadge(info) {
 const days=(Date.parse(info.expires)-Date.now())/86400000;
 if(days<=0)return '<span class="badge bad">已过期</span>';
 if(days<=10)return '<span class="badge bad">即将到期</span>';
 if(days<=30)return '<span class="badge warn">即将到期</span>';
 return esc({valid:'有效',expired:'已过期',pending:'等待签发','not yet valid':'尚未生效'}[info.state]||info.state);
}
async function showCertificates(){const [entries,acme,settings]=await Promise.all([api('certificates'),api('acme'),api('settings')]);$('certificateDeployment').classList.toggle('hidden',!settings.cluster);$('certificateDeployment').textContent='证书存储加密由 Gateway 自动管理，无需配置额外密钥。Redis 模式自动共享，各节点使用同一份密钥。';library=entries;$('certificateCount').textContent=entries.length;acmeRevision=acme.revision;$('acmeEmail').value=acme.settings.email||'';$('acmeDirectory').value=acme.settings.directory||'';$('acmeTerms').checked=!!acme.settings.acceptTerms;$('certificateRows').innerHTML=entries.map(entry=>`<tr><td><strong>${esc(entry.domains.join(', ')||entry.id)}</strong>${alertBadge('certificates',entry.id)}</td><td>${entry.mode==='auto'?'自动签发':'上传'}</td><td>${certificateExpiryBadge(entry.info)}</td><td>${entry.info.expires?esc(new Date(entry.info.expires).toLocaleString()):'—'}</td><td><button type="button" data-edit-certificate="${esc(entry.id)}">替换 / 编辑</button>${entry.mode==='auto'?`<button type="button" data-issue-certificate="${esc(entry.id)}">申请</button>`:''}<button type="button" data-delete-certificate="${esc(entry.id)}" class="danger">删除</button></td></tr>`).join('')||'<tr><td colspan="5" class="muted">尚无证书。没有证书的 Host 自动使用 HTTP。</td></tr>';$('certificateRows').querySelectorAll('[data-edit-certificate]').forEach(button=>button.onclick=()=>run(()=>navigatePage('certificates','edit',button.dataset.editCertificate)));$('certificateRows').querySelectorAll('[data-delete-certificate]').forEach(button=>button.onclick=()=>run(async()=>{const entry=library.find(item=>item.id===button.dataset.deleteCertificate);if(!await confirmAction('删除证书','使用该证书的域名将寻找其他有效证书；找不到时恢复 HTTP。','','删除'))return;await api('certificates/delete',{certificate:{id:entry.id},revision:entry.revision});resetLibrary();await showCertificates()}));$('certificateRows').querySelectorAll('[data-issue-certificate]').forEach(button=>button.onclick=()=>run(async()=>{await api('certificates/issue',{certificate:{id:button.dataset.issueCertificate}});toast('申请已开始，可在事件中查看进度；完成后刷新证书列表')}));return entries}
$('libraryMode').onchange=libraryMode;$('clearCertificate').onclick=()=>run(()=>navigatePage('certificates','new'));$('refreshCertificates').onclick=()=>run(showCertificates);$('manageCertificates').onclick=()=>run(async()=>{await navigatePage('certificates')});
$('libraryForm').onsubmit=event=>{event.preventDefault();submitResource('saveLibrary','libraryError',async()=>{const entry={id:editingCertificate?.id||newID(),mode:$('libraryMode').value,domains:$('libraryDomains').value.split(',').map(value=>value.trim().toLowerCase()).filter(Boolean)};let key='';if(entry.mode==='upload'){const publicFile=$('libraryCertificateFile').files[0],privateFile=$('libraryKeyFile').files[0];if(publicFile||privateFile){if(!publicFile||!privateFile)throw Error('请选择证书和私钥文件');if(publicFile.size>262144||privateFile.size>65536)throw Error('证书或私钥文件过大');entry.certificate=await publicFile.text();key=await privateFile.text();if(!entry.certificate.includes('-----BEGIN CERTIFICATE-----'))throw Error('证书栏需要证书文件（.crt / .pem），请勿上传私钥');if(!/-----BEGIN (?:RSA |EC )?PRIVATE KEY-----/.test(key))throw Error('私钥栏需要私钥文件（通常为 .key），请勿上传证书 PEM')}else if(editingCertificate?.mode!=='upload')throw Error('请选择证书和私钥文件')}const saved=await api('certificates/save',{certificate:entry,key,revision:editingCertificate?.revision||0});closeResource();if(saved.mode==='auto')await api('certificates/issue',{certificate:{id:saved.id}});toast(saved.mode==='auto'?'已保存并开始申请，进度见事件':'证书已保存，匹配的 Host 自动生效')})};
$('acmeForm').onsubmit=event=>{event.preventDefault();run(async()=>{await api('acme',{settings:{email:$('acmeEmail').value.trim(),directory:$('acmeDirectory').value.trim(),acceptTerms:$('acmeTerms').checked},revision:acmeRevision});await showCertificates();toast('自动签发设置已保存，无需重启')})};

let keyRevision=0;
function clearKeySecret(){$('keySecret').value='';$('keyCopyStatus').textContent='';if($('keySecretBox').open)$('keySecretBox').close()}
async function copyText(text){try{await navigator.clipboard.writeText(text);toast('已复制')}catch{const box=document.createElement('textarea');box.value=text;(document.querySelector('dialog[open]:modal')||document.body).append(box);box.select();const copied=document.execCommand('copy');box.remove();if(!copied)throw Error('请手动选择文本复制');toast('已复制')}}
let editingKeyID='',editingKeyRevision=0;
const keyPermissionLabels={logs:'查询应用日志',read:'读',write:'写',admin:'管理',draft:'草稿 / 预览',publish:'发布 / 回滚',delete:'删除'};
function syncKeyScope(){
  const admin=$('keyForm').querySelector('[value="admin"]').checked;
  if(admin)$('keyAllHosts').checked=true;
  $('keySelectedHosts').disabled=admin;
  $('keyAdminScope').classList.toggle('hidden',!admin);
  $('keyHosts').classList.toggle('hidden',$('keyAllHosts').checked);
}
function editKey(key,records){
  $('keyForm').reset();
  editingKeyID=key?.id||'';
  editingKeyRevision=keyRevision;
  $('keyName').disabled=Boolean(key);
  $('keyExpires').disabled=Boolean(key);
  $('keyTitle').textContent=key?'编辑 API Key':'创建 API Key';
  $('keyError').classList.add('hidden');
  $('keySubmit').textContent=key?'保存权限与范围':'创建 Key';
  const selected=new Set(key?.hostIDs.filter(id=>id!=='*'));
  const options=new Map(records.map(({draft})=>[draft.id,draft.domains.join(', ')||draft.name||draft.id]));
  for(const id of selected)if(!options.has(id))options.set(id,id+'（当前不可用）');
  $('keyHosts').innerHTML=[...options].map(([id,label])=>`<label><input name="keyHost" type="checkbox" value="${esc(id)}" ${selected.has(id)?'checked':''}> <span>${esc(label)}</span></label>`).join('')||'<p class="muted">暂无可选 Host</p>';
  const permissions=key?.permissions||[];
  const legacy=permissions.filter(permission=>['draft','publish','delete'].includes(permission));
  $('keyLegacyPermissions').classList.toggle('hidden',!legacy.length);
  $('keyLegacyPermissions').textContent=legacy.length?'现有旧权限：'+legacy.map(permission=>keyPermissionLabels[permission]).join('、')+'。保存将按上方勾选项更新。':'';
  if(key){
    $('keyName').value=key.name;
    $('keyAllHosts').checked=key.hostIDs.includes('*');
    $('keySelectedHosts').checked=!$('keyAllHosts').checked;
    $('keyForm').querySelectorAll('[name="keyPermission"]').forEach(box=>{
      box.checked=permissions.includes(box.value)||(box.value==='write'&&permissions.includes('draft')&&permissions.includes('publish'));
    });
  }
  syncKeyScope();
  $('keyDialog').showModal();
}
$('keyAllHosts').onchange=$('keySelectedHosts').onchange=syncKeyScope;
$('keyForm').querySelector('[value="admin"]').onchange=syncKeyScope;
$('newKey').onclick=()=>run(()=>navigatePage('keys','new'));
$('keyCancel').onclick=$('keyClose').onclick=$('closeLibrary').onclick=$('cancelLibrary').onclick=closeResource;
for(const id of Object.values(resourceDialogs))$(id).oncancel=event=>{event.preventDefault();closeResource()};
async function submitResource(buttonID,errorID,action){
  const button=$(buttonID);
  if(button.disabled)return;
  button.disabled=true;
  $(errorID).classList.add('hidden');
  try{await action()}catch(error){$(errorID).textContent=error.message;$(errorID).classList.remove('hidden')}
  finally{button.disabled=false}
}

async function showKeys(){
  const [result,records]=await Promise.all([api('keys'),api('hosts?view=names')]);
  keyRevision=result.revision;
  const domains=new Map(records.map(({draft})=>[draft.id,draft.domains.join(', ')||draft.name||draft.id]));
  $('keyRows').innerHTML=result.keys.map(key=>`<tr><td>${esc(key.name)}<br><code>${esc(key.id)}</code></td><td>${esc(key.hostIDs.includes('*')?'全部 Host':key.hostIDs.map(id=>domains.get(id)||id).join('、'))}<br>${esc(key.permissions.map(permission=>keyPermissionLabels[permission]||permission).join(', '))}</td><td>${key.expires.startsWith('0001-')?'永久':esc(new Date(key.expires).toLocaleString())}<br>本节点最近认证：${!key.lastUsed||key.lastUsed.startsWith('0001-')?'—':esc(new Date(key.lastUsed).toLocaleString())}</td><td><button type="button" data-copy-key="${esc(key.id)}" ${key.copyable?'':'disabled title="此密钥不可复制"'}>复制密钥</button> <button type="button" data-edit-key="${esc(key.id)}">编辑</button> <button type="button" data-revoke-key="${esc(key.id)}" class="danger">撤销</button></td></tr>`).join('')||'<tr><td colspan="4">尚无 API Key</td></tr>';
  $('keyRows').querySelectorAll('[data-copy-key]').forEach(button=>button.onclick=()=>run(async()=>{
    const key=result.keys.find(entry=>entry.id===button.dataset.copyKey);
    const {token}=await api('keys/copy',{id:key.id});
    try{await copyText(token)}catch{showKeySecret(token)}
  }));
  $('keyRows').querySelectorAll('[data-edit-key]').forEach(button=>button.onclick=()=>run(()=>navigatePage('keys','edit',button.dataset.editKey)));
  $('keyRows').querySelectorAll('[data-revoke-key]').forEach(button=>button.onclick=()=>run(async()=>{
    if(!await confirmAction('撤销 API Key','此密钥的后续调用将被拒绝。','','撤销'))return;
    await api('keys/revoke',{id:button.dataset.revokeKey,revision:keyRevision});
    clearKeySecret();
    await showKeys();
  }));
  return {keys:result.keys,hosts:records};
}
$('keyForm').onsubmit=event=>{
  event.preventDefault();
  submitResource('keySubmit','keyError',async()=>{
    const hostIDs=$('keyAllHosts').checked?['*']:Array.from($('keyHosts').querySelectorAll('input:checked'),box=>box.value);
    const permissions=Array.from($('keyForm').querySelectorAll('[name="keyPermission"]:checked'),box=>box.value);
    if(!permissions.length)throw Error('请选择权限');
    if(!hostIDs.length)throw Error('请至少选择一个 Host');
    if(editingKeyID){
      await api('keys/update',{id:editingKeyID,hostIDs,permissions,revision:editingKeyRevision});
    }else{
      const result=await api('keys/create',{name:$('keyName').value.trim(),hostIDs,permissions,expires:$('keyExpires').value?new Date($('keyExpires').value).toISOString():'0001-01-01T00:00:00Z',revision:keyRevision});
      closeResource();
      showKeySecret(result.token);
      return;
    }
    closeResource();
  });
};
function showKeySecret(token){
  $('keySecret').value=token;
  $('keyCopyStatus').textContent='';
  $('keySecretBox').showModal();
}
$('refreshKeys').onclick=()=>run(showKeys);
$('copyKey').onclick=async()=>{
  try{await copyText($('keySecret').value);$('keyCopyStatus').textContent='已复制密钥'}
  catch{$('keySecret').focus();$('keySecret').select();$('keyCopyStatus').textContent='请复制已选中的密钥'}
};
$('clearKey').onclick=clearKeySecret;
$('keySecretBox').onclose=clearKeySecret;
$('copyAPIInstructions').onclick=()=>run(()=>copyText(`Gateway 管理 API：${location.origin}/api/v1/\n先读取完整指引：${location.origin}/api-guide.txt\n认证 Authorization: Bearer <API_KEY>；密钥单独配置。\n读取 revision → 保存草稿 → 预览 → 发布 → 检查节点确认。409 时重新读取核对。程序必须能访问该管理地址。`));
let businessTestStarted=false,testGeneration=0,configurationRequest=0,upstreamController=null;
function setTestResult(id,state,title,detail=''){const box=$(id);box.className='test-result '+state;box.replaceChildren();const heading=document.createElement('strong');heading.textContent=title;box.append(heading);if(detail){const text=document.createElement('p');text.textContent=detail;box.append(text)}}
function testStorageKey(){return 'gateway:business-test:v1:'+current.draft.id}
function resetTestParameters(){$('previewDomain').value=$('hostDomains').value.split(',')[0].trim();$('previewPath').value='/';$('previewUA').value='Mozilla/5.0';$('previewHeaders').value='{}';$('previewCookies').value='{}';try{localStorage.removeItem(testStorageKey())}catch{}}
function loadTestParameters(){resetTestParametersWithoutStorage();try{const saved=JSON.parse(localStorage.getItem(testStorageKey())||'null');const domains=$('hostDomains').value.split(',').map(v=>v.trim());if(saved&&typeof saved==='object'){if(typeof saved.domain==='string'&&domains.includes(saved.domain))$('previewDomain').value=saved.domain;if(typeof saved.path==='string')$('previewPath').value=saved.path;if(typeof saved.ua==='string')$('previewUA').value=saved.ua}}catch{}}
function resetTestParametersWithoutStorage(){$('previewDomain').value=$('hostDomains').value.split(',')[0].trim();$('previewPath').value='/';$('previewUA').value='Mozilla/5.0';$('previewHeaders').value='{}';$('previewCookies').value='{}'}
function rememberTestParameters(){try{localStorage.setItem(testStorageKey(),JSON.stringify({domain:$('previewDomain').value,path:$('previewPath').value,ua:$('previewUA').value}))}catch{}}
async function openTests(){upstreamController?.abort();testGeneration++;$('testUpstream').disabled=false;businessTestStarted=false;loadTestParameters();$('businessResponse').classList.add('hidden');setTestResult('businessTestResult','pending','尚未测试业务');selectTestTab('config');$('preview').showModal();await checkConfiguration()}
function selectTestTab(name){const config=name==='config';$('configTestPanel').classList.toggle('hidden',!config);$('businessTestPanel').classList.toggle('hidden',config);for(const [id,selected] of [['configTestTab',config],['businessTestTab',!config]]){$(id).classList.toggle('active',selected);$(id).setAttribute('aria-selected',String(selected))}if(!config&&!businessTestStarted){businessTestStarted=true;testUpstream()}}
async function checkConfiguration(){const generation=testGeneration,request=++configurationRequest;setTestResult('configTestResult','pending','正在检查配置…');try{await api('check-host',{host:collectHost()});if(generation===testGeneration&&request===configurationRequest)setTestResult('configTestResult','success','✓ 配置测试通过','域名、路由、限流、证书及发布冲突校验通过。上游连通性请切换到业务测试。')}catch(error){if(generation===testGeneration&&request===configurationRequest)setTestResult('configTestResult','error','✕ 配置测试未通过',error.message)}}
function previewInput(){return {host:collectHost(),domain:$('previewDomain').value,path:$('previewPath').value,method:'GET',ua:$('previewUA').value,headers:JSON.parse($('previewHeaders').value),cookies:JSON.parse($('previewCookies').value)}}
async function testUpstream(){const button=$('testUpstream');if(button.disabled)return;const generation=testGeneration,controller=new AbortController();upstreamController=controller;button.disabled=true;$('businessResponse').classList.add('hidden');setTestResult('businessTestResult','pending','正在测试上游业务…','从网关发起 GET，最长 10 秒。');try{const input=previewInput();rememberTestParameters();const result=await api('upstream-test',input,controller.signal);if(generation!==testGeneration)return;let state='error',title='✕ 上游业务测试失败';if(result.reachable&&!result.error&&result.status>=200&&result.status<400){state='success';title=result.status>=300?'↗ 上游可访问（跳转，未跟随）':'✓ 上游业务测试通过'}else if(result.reachable&&(result.status===401||result.status===403)){title='✕ 上游认证未通过'}const detail=`${result.reachable?'HTTP '+result.status:'未收到上游响应'} · ${result.durationMS} ms${result.error?'\n'+result.error:''}`;setTestResult('businessTestResult',state,title,detail);$('upstreamResult').textContent=`GET ${result.target}${result.node?'\n发现节点：'+result.node:''}${result.location?'\nLocation：'+result.location:''}\nContent-Type：${result.contentType||'—'}\n\n${result.body||'无响应内容'}${result.truncated?'\n（仅显示前 4096 字节）':''}`;$('businessResponse').classList.remove('hidden');monitorStatuses=await api('monitor-status');renderHosts()}catch(error){if(generation===testGeneration)setTestResult('businessTestResult','error','✕ 上游业务测试未完成',error.message)}finally{if(generation===testGeneration)button.disabled=false}}

let affinityRules=[];
function fillAffinity(host){affinityRules=clone(host.affinityRules||[]);const legacy=host.affinity?.mode&&!['off',''].includes(host.affinity.mode);$('legacyAffinity').classList.toggle('hidden',!legacy);$('legacyAffinity').textContent=legacy?'此 Host 保留旧版全局策略；未匹配新规则时继续使用。旧字段通过 API 保留，可显式设置 affinity.mode=off 停用。':'';renderAffinityRules()}
const affinityGuides={
 off:{summary:'适合无状态服务：普通负载均衡，不固定客户端归属。',scenario:'无状态 API、静态内容，或会话状态已由后端共享。',benefit:'无保持映射和同步开销，节点变化后立即参与普通负载均衡。',cost:'同一标识的请求可能到不同节点，不能用于依赖节点内存状态的会话。'},
 auto:{summary:'适合需要稳定会话的服务：保留已有归属，新增会话可使用新节点。',scenario:'AI 会话、节点内缓存或本地状态，扩容时希望旧会话继续留在原节点。',benefit:'本地内存查表，请求路径无 Redis 访问；后台同步并支持新 Gateway 从已有节点获取快照。扩容不迁移有效映射，主节点离线后使用原备用链。',cost:'每个 Gateway 保存映射，内存随标识数增长；有效期从首次分配起算，到期可重新分配。同步为最终一致，极短时间内不同节点视图的首次冲突可保留各自归属。扩容不会立即均衡已有流量，所有原主备失效时需要重新选节点。'},
 hash:{summary:'适合可接受扩缩容漂移的服务：无需会话表，同一节点集合下归属稳定。',scenario:'可重建缓存、可恢复会话，或节点数量长期稳定、希望节省保持映射内存的服务。',benefit:'Rendezvous 哈希，无逐会话映射或保持同步；同一规则、标识及节点集合得到相同结果。扩容只迁移分配给新增节点的标识，缩容只迁移原属删除节点的标识。',cost:'无法识别新旧会话。3→4 个等权节点时，约 25% 的标识会迁移，包含已有会话；不同 Gateway 的发现视图暂时不一致时可能分配不同。需要减少单次迁移流量时可选渐进迁移；要求旧会话零扩容漂移时请选择自动保持。'},
 manual:{summary:'适合后端布局明确的服务：按标识或末位值指定主节点和备用节点。',scenario:'固定节点的业务分区，例如 lessonid 个位数 0/1 到一组、2/3 到另一组，或 Session ID 末位分组。',benefit:'分配可预测，无自动会话映射表；按配置顺序选择可用主备，扩容不会自动改动指定分区。',cost:'需要维护值与节点地址；分区可能不均衡。未匹配的值或全部指定主备不可用时返回 502，新增节点需调整配置后才会使用。'}
};
function affinityHelpHTML(mode,strategy){const g=mode==='hash'&&strategy==='gradual'?{summary:'适合希望减少扩容影响的服务：共享分片表，优先迁移低负载分片。',scenario:'能接受少量旧会话漂移，希望新增节点优先承接低负载分片，不要求立即均衡实际流量。',benefit:'4096 个固定分片，本地查表，无请求路径 Redis 访问，不依赖 Cookie。调度主节点自动选举，汇总各 Gateway 负载，按内部版本同步分片归属；新 Gateway 可获取现有分配。',cost:'需要 Redis 协调和同步一张有界分片表及近期负载；低流量分片也可能有旧会话。拓扑及负载信息齐备即一次分配并广播，无迁移等待或分批限额；仍不能区分新旧标识，主节点、负载或拓扑未就绪时暂停主动迁移。故障节点所属分片的必要迁移不受速率限制。'}:affinityGuides[mode==='redis'?'auto':mode]||affinityGuides.off;return `<p class="muted small">${esc(g.summary)}</p><details><summary aria-label="查看保持模式的适用场景、收益与代价">💡 适用场景、收益与代价</summary><p><strong>适用场景：</strong>${esc(g.scenario)}</p><p><strong>收益：</strong>${esc(g.benefit)}</p><p><strong>代价：</strong>${esc(g.cost)}</p></details>`}
function renderAffinityForm(){
 $('ruleFields').innerHTML=ruleDraftRows.map((r,i)=>{const a=r.affinity||{};return `<div class="limit-card"><div class="section-heading"><strong>规则 ${i+1}</strong></div><div class="form-grid"><label>匹配路径<input data-affinity="${i}" data-field="path" value="${esc(r.path||'/*')}"></label><label>HTTP 方法（空 = 全部）<input data-affinity="${i}" data-field="methods" value="${esc((r.methods||[]).join(', '))}" placeholder="GET, POST"></label><label>保持模式<select data-affinity="${i}" data-field="mode">${options([['off','不启用'],['auto','自动保持（本地映射 / 后台同步）'],['hash','确定性哈希（允许扩缩容漂移）'],['manual','手动映射']],a.mode==='redis'?'auto':a.mode||'off')}</select></label><div class="full" data-affinity-help="${i}">${affinityHelpHTML(a.mode||'off',a.hashStrategy)}</div><div class="full ${a.mode==='hash'?'':'hidden'}" data-hash-options="${i}"><div class="form-grid"><label>哈希调度策略<select data-affinity="${i}" data-field="hashStrategy">${options([['direct','纯哈希（无分片表）'],['gradual','低负载分片渐进迁移（共享分片表）']],a.hashStrategy||'direct')}</select></label></div><p class="muted small">4096 分片固定；拓扑及负载信息齐备后一次调整低负载分片。内部版本不依赖 Cookie，调度主节点自动接管故障。最多 64 张活动分片表，每个规则与代理应用组合一张。</p></div><label>标识来源<select data-affinity="${i}" data-field="source">${options([['header','Header'],['query','Query 参数'],['cookie','Cookie'],['session','Session（Header / Cookie / Query）'],['ip','客户端 IP']],a.source||'header')}</select></label><label>字段名<input data-affinity="${i}" data-field="name" value="${esc(a.name||'')}" placeholder="sessionid"></label><label>取值方式<select data-affinity="${i}" data-field="transform">${options([['full','完整内容'],['last','最后一位（区分大小写）'],['lastDigit','数字的个位数']],a.transform||'full')}</select></label><label>缺少标识<select data-affinity="${i}" data-field="missing">${options([['balance','普通负载均衡'],['reject','拒绝请求']],a.missing||'balance')}</select></label><label>映射有效期（秒）<input type="number" min="0" max="604800" data-affinity="${i}" data-field="ttlSeconds" value="${a.ttlSeconds||3600}"></label></div><label>手动映射（仅手动模式使用，JSON 数组）<textarea data-affinity="${i}" data-field="mappings" spellcheck="false" placeholder='[{"values":["0","1"],"nodes":["10.0.0.1:8080","10.0.0.2:8080"]}]'>${esc(r.mappingText!==undefined?r.mappingText:JSON.stringify(a.mappings||[],null,2))}</textarea></label><p class="muted small">nodes 依次为主节点及备用节点，必须对应 Discover 地址；未匹配的手动值或所有指定节点不可用时返回 502。自动模式内部生成稳定主备顺序，无需填写。</p></div>`}).join('')||'<p class="muted">尚无保持规则；继续使用普通负载均衡。</p>';
 $('ruleFields').querySelectorAll('textarea[data-affinity]').forEach(el=>codeInput(el,'json'));
 $('ruleFields').querySelectorAll('[data-affinity]').forEach(el=>el.onchange=()=>{const r=ruleDraftRows[Number(el.dataset.affinity)],f=el.dataset.field;r.affinity||={};if(f==='path')r.path=el.value;else if(f==='methods')r.methods=el.value.split(',').map(v=>v.trim().toUpperCase()).filter(Boolean);else if(f==='mappings')r.mappingText=el.value;else r.affinity[f]=el.type==='number'?Number(el.value):el.value;if(f==='mode'||f==='hashStrategy'){$('ruleFields').querySelector(`[data-affinity-help="${el.dataset.affinity}"]`).innerHTML=affinityHelpHTML(r.affinity.mode,r.affinity.hashStrategy);$('ruleFields').querySelector(`[data-hash-options="${el.dataset.affinity}"]`).classList.toggle('hidden',r.affinity.mode!=='hash')}});
}
function renderAffinityRules(){renderRuleList('affinity',affinityRules,'affinityRows',affinitySummary)}
function collectAffinityRules(){return affinityRules.map(r=>{const copy=clone(r);if(copy.mappingText!==undefined){try{copy.affinity.mappings=JSON.parse(copy.mappingText)}catch{throw Error('会话保持的手动映射需要合法 JSON 数组')}delete copy.mappingText}if(copy.affinity.mode!=='hash'){delete copy.affinity.hashStrategy}if(!Array.isArray(copy.affinity.mappings||[]))throw Error('手动映射必须是数组');return copy})}
$('addAffinity').onclick=()=>openRuleEditor('affinity');

let fpDraft,fpOriginal,fpLegacy,fpLoad=0,monitorEdited=false;
$('monitoringTab').addEventListener('input',()=>{monitorEdited=true});
function syncForwardMonitor(){
 if(monitorEdited||current.revision&&current.draft.monitor?.configured||$('monitorURL').value.trim())return;
 const pure=fpDraft.enabled&&!routes.some(r=>r.type==='proxy');
 $('monitorEnabled').checked=pure?false:current.draft.monitor?.enabled??true;
 $('fpMonitor').hidden=!pure;
}
function isOldForward(f){
 return !!(f?.backend||f?.authApp||f?.authBackends||f?.acl?.length||f?.limits?.length||f?.disableHTTP||f?.disableConnect);
}
function renderForwardRules(){
 renderRuleList('forward',fpDraft.rules,'fpRows',r=>[r.disabled?'已停用':'',r.path||'任意路径',matchSummary(r.match),'→ '+r.target].filter(Boolean).join(' · '));
 forwardChanged();
}
function forwardChanged(){
 if(!fpDraft)return;
 fpDraft.enabled=$('fpEnabled').checked;
 if(!isOldForward(fpDraft))fpDraft.defaultTarget=$('fpDefaultTarget').value.trim();
 const dirty=JSON.stringify(fpDraft)!==JSON.stringify(fpOriginal);
 $('fpReset').disabled=!dirty;
 $('fpStatus').textContent=dirty?'随 Host 草稿保存':fpDraft.enabled?'已配置':'已关闭';
}
function collectForward(){
 forwardChanged();
 const f=clone(fpDraft);
 if(!f.enabled&&!f.defaultTarget&&!f.rules.length&&!isOldForward(f))return null;
 return f;
}
function resetForward(value=fpOriginal){
 fpDraft=clone(value);fpDraft.rules??=[];
 const old=isOldForward(fpDraft);
 $('fpUpgrade').hidden=!old;
 $('fpConfig').disabled=$('fpAdd').disabled=old;
 $('fpEnabled').checked=!!fpDraft.enabled;
 $('fpDefaultTarget').value=fpDraft.defaultTarget||fpDraft.backend||'';
 renderForwardRules();
}
function fillForward(host){
 $('fpMonitor').hidden=true;
 $('hostForwardDefault').value=host.forwardDefaultAction||'deny';
 const load=++fpLoad;
 fpOriginal=clone(host.forward||{enabled:false,defaultTarget:'',rules:[]});
 fpOriginal.rules??=[];
 fpLegacy=null;
 $('fpImport').hidden=$('fpLegacy').hidden=true;
 resetForward();
 api('forward').then(old=>{
  if(load!==fpLoad||!old.enabled)return;
  fpLegacy=old;
  $('fpImport').hidden=$('fpLegacy').hidden=false;
 }).catch(()=>{});
}
function convertForward(old){
 if(!confirm('确认代理服务已接管身份验证？原访问控制和限流将按方向迁入 Host，发布后由上游处理凭据。'))return;
 const migrate=(existing,rows)=>{
  for(const r of existing)r.direction||='reverse';
  for(const row of rows||[]){
   const item={...clone(row),direction:'forward'};
   if(existing.some(r=>r.id===item.id))item.id=newID();
   existing.push(item);
  }
 };
 migrate(aclRules,old.acl);migrate(limits,old.limits);
 for(const [disabled,kind] of [[old.disableHTTP,'http'],[old.disableConnect,'connect']]){
  if(disabled)aclRules.unshift({...newACLRow('allow'),direction:'forward',conditions:[{source:'proxy',operator:'equals',value:kind}]});
 }
 $('hostForwardDefault').value=old.defaultAction||'allow';
 resetForward({revision:old.revision||0,enabled:old.enabled,defaultTarget:old.backend||'',rules:[]});
 fpOriginal=clone(fpDraft);
 renderACL();renderLimits();syncForwardMonitor();
}
$('fpImport').onclick=()=>{if(fpLegacy)convertForward(fpLegacy)};
$('fpConvert').onclick=()=>convertForward(fpDraft);
$('fpReset').onclick=()=>{resetForward();syncForwardMonitor()};
$('fpAdd').onclick=()=>openRuleEditor('forward');
$('fpEnabled').onchange=()=>{forwardChanged();syncForwardMonitor()};
$('fpDefaultTarget').oninput=forwardChanged;
