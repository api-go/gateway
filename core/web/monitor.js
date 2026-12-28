'use strict';
let alertChannels=[],alertRevision=0,editingAlert=null,alertHosts=[];
let monitorTestGeneration=0;
function monitorTime(value){const parsed=new Date(value);return Number.isNaN(parsed.getTime())?String(value):parsed.toLocaleString()}
function monitorDiffValue(value){const result=clone(value);if(result.headers)result.headers=Object.fromEntries(Object.keys(result.headers).map(name=>[name,'已填写（加密保存）']));return result}
function monitorFailureLabel(sample){return {service_unregistered:'未注册服务',service_offline:'服务离线',registry_unavailable:'注册中心不可用',timeout:'请求超时',dns_error:'域名解析失败',tls_error:'TLS 校验失败',response_incomplete:'响应不完整',connection_failed:'无法访问',route_unmatched:'未匹配代理',configuration_error:'配置错误',unauthorized:'需要认证',forbidden:'访问被拒绝',server_error:'上游服务错误',http_status:'状态不符',response_mismatch:'内容检查失败',script_error:'检查脚本异常',script_rejected:'响应检查失败'}[sample?.failure]||'检查失败'}
function renderTestColumns(tests){const config=tests?`<span class="badge ${tests.configurationOK?'good':'bad'}" title="${esc(tests.configurationError||'配置校验通过')}">${tests.configurationOK?'通过':'配置错误'}</span>`:'<span class="badge">未检查</span>';const last=tests?.last;const upstream=tests?.historyError?'<span class="badge bad">记录不可用</span>':tests?.stale?'<span class="badge warn">检查已过期</span>':last?`<span class="badge ${last.oK||last.ok?'good':'bad'}" title="${esc(monitorTime(last.time)+' · '+(last.source==='manual'?'手动测试':'自动监控')+' · '+last.reason)}">${last.oK||last.ok?'通过':monitorFailureLabel(last)}${last.status?' · '+last.status:''}</span>`:`<span class="badge">${tests?.monitoring?'等待检查':'未测试'}</span>`;return `<td>${config}</td><td>${upstream}</td>`}
async function showRegistry(){const services=await api('registry');$('registryRows').innerHTML=services.flatMap(service=>service.nodes.map((node,index)=>`<tr><td>${index?'':`<strong>${esc(service.name)}</strong>${service.self?'<span class="badge">网关自身</span>':''}`}</td><td>${index?'':`<span class="badge" title="注册记录不含协议；此处为网关调用协议">${esc(service.protocol||'H2C')}${service.protocolConfigured?'':'（默认）'}</span>`}</td><td><code>${esc(node.address)}</code></td><td>${node.weight}</td><td><span class="badge ${node.alive?'good':'bad'}">${node.alive?'在线':'心跳已过期'}</span></td></tr>`)).join('')||'<tr><td colspan="5">注册中心尚无原生服务节点，或未配置注册中心。</td></tr>'}
$('refreshRegistry').onclick=()=>run(showRegistry);
function fillMonitorEditor(host){const value=host.monitor||{};$('monitorEnabled').checked=value.configured?!!value.enabled:true;$('monitorURL').value=value.url||'';$('monitorDomain').value=value.domain||'';$('monitorPath').value=value.path||'/';$('monitorInterval').value=value.intervalSeconds||60;$('monitorExpectedStatus').value=value.expectedStatus||0;$('monitorBodyContains').value=value.bodyContains||'';$('monitorCheckScript').value=value.checkScript||'';$('monitorHeaders').value='';$('monitorHeaderHint').textContent=value.hasHeaders?'已加密保存请求 Header，留空保留，填写 {} 清除。':'尚未保存认证 Header。';monitorTestGeneration++;$('testMonitor').disabled=false;$('monitorTestResult').classList.add('hidden');$('useMonitorRoot').classList.add('hidden');}

function jsonObject(value,label){let data;try{data=JSON.parse(value)}catch{throw Error(label+' 必须是 JSON 对象')}if(!data||Array.isArray(data)||typeof data!=='object'||Object.values(data).some(v=>typeof v!=='string'))throw Error(label+' 必须是字符串键值对象');return data}
function collectMonitorEditor(){const value={configured:true,enabled:$('monitorEnabled').checked,url:$('monitorURL').value.trim(),domain:$('monitorDomain').value.trim(),path:$('monitorPath').value.trim()||'/',intervalSeconds:Number($('monitorInterval').value),expectedStatus:Number($('monitorExpectedStatus').value),bodyContains:$('monitorBodyContains').value,checkScript:$('monitorCheckScript').value.trim()};if($('monitorHeaders').value.trim())value.headers=jsonObject($('monitorHeaders').value,'监控 Header');return value}
async function resolveNewHostMonitor(host){
 const monitor=host.monitor;
 if(!host.enabled||!host.proxies.length||!monitor.enabled||monitor.path!=='/healthz'||monitor.expectedStatus!==200||
    monitor.url||monitor.domain||monitor.headers||monitor.bodyContains||monitor.checkScript)return false;
 let result;
 try {
  result=await api('monitor-test',{host});
 }catch{
  return false;
 }
 if(!result.fallback?.length||!result.fallback.every(check=>check.oK||check.ok))return false;
 monitor.path='/';
 monitor.expectedStatus=0;
 return true;
}
async function testMonitorSettings(){
 const host=collectHost();
 const tested=JSON.stringify(host);
 const generation=++monitorTestGeneration;
 const button=$('testMonitor'), useRoot=$('useMonitorRoot');
 const show=(state,title,detail)=>setTestResult('monitorTestResult',state,title,detail);
 const describe=(path,checks)=>checks.map(check=>`${path} · ${check.domain} · ${check.status?'HTTP '+check.status:'未收到 HTTP 响应'} · ${check.reason}`).join('\n');
 button.disabled=true;
 useRoot.classList.add('hidden');
 show('pending','正在测试监控…');
 try {
  const result=await api('monitor-test',{host});
  if(generation!==monitorTestGeneration)return;
  if(JSON.stringify(collectHost())!==tested){show('pending','配置已修改，请重新测试');return}
  const passed=result.check.every(check=>check.oK||check.ok);
  const detail=[describe(host.monitor.url||host.monitor.path,result.check)];
  if(result.fallback)detail.push(describe('/',result.fallback));
  show(passed?'success':'error',passed?'监控测试通过':'监控测试未通过',detail.join('\n'));
  if(result.fallback?.length&&result.fallback.every(check=>check.oK||check.ok)){
   useRoot.classList.remove('hidden');
   useRoot.onclick=()=>run(()=>{
    useRoot.classList.add('hidden');
    if(generation!==monitorTestGeneration||JSON.stringify(collectHost())!==tested){show('pending','配置已修改，请重新测试');return}
    $('monitorPath').value='/';
    $('monitorExpectedStatus').value=0;
    show('success','已在表单采用 /，发布后生效',describe('/',result.fallback));
   });
  }
 }catch(error){
  if(generation===monitorTestGeneration)show('error','监控测试未完成',error.message);
 }finally{
  if(generation===monitorTestGeneration)button.disabled=false;
 }
}
$('testMonitor').onclick=()=>run(testMonitorSettings);
let channelRequest=0;
async function loadAlertChannels(){
 const request=++channelRequest;
 $('newAlertChannel').disabled=true;
 $('alertChannelRows').innerHTML='<tr><td colspan="5">正在读取报警通道…</td></tr>';
 try{
  const result=await api('alerts');
  if(request!==channelRequest)return;
  alertChannels=result.channels;
  alertRevision=result.revision;
  renderAlerts();
  $('newAlertChannel').disabled=false;
 }catch(error){
  if(request!==channelRequest)return;
  $('alertChannelRows').innerHTML='<tr><td colspan="5">报警通道读取失败，请刷新重试。</td></tr>';
  throw error;
 }
}
$('refreshAlerts').onclick=()=>run(loadAlertChannels);
async function showMonitor() {
  switch ($('monitorPage').dataset.panel) {
    case '1': renderServiceMonitor(await api('deployment?view=history'));scrollMonitorToLatest();return;
    case '2': renderContainerResources(await api('deployment/resources'),false);return;
    case '3': return loadAlertChannels();
    default: return showMonitorMatrix(true);
  }
}
function openMonitorDetail(anchor,title,body) {
 const panel=$('monitorDetail');
 $('monitorDetailTitle').textContent=title;
 $('monitorDetailBody').innerHTML=body;
 if (!panel.matches(':popover-open')) panel.showPopover({source:anchor});
 const rect=anchor.getBoundingClientRect();
 const left=Math.max(8,Math.min(rect.right+8,window.innerWidth-panel.offsetWidth-8));
 const top=Math.max(8,Math.min(rect.top,window.innerHeight-panel.offsetHeight-8));
 panel.style.left=left+'px';
 panel.style.top=top+'px';
}
let serviceMonitorMatrix=[];
function renderServiceMonitor(data) {
 serviceMonitorMatrix=Object.entries(data.instanceMonitorHistory || {}).sort(([a],[b])=>a.localeCompare(b)).map(([name,health])=>({
  hostID:name, domains:[name], enabled:true, buckets:health.hours, days:health.days,
 }));
 renderMonitorMatrix();
}
let monitorMatrix=[];
async function showMonitorMatrix(scrollEnd=false){monitorMatrix=(await api('monitor-matrix')).filter(row=>row.enabled);renderMonitorMatrix();if(scrollEnd)scrollMonitorToLatest()}
// Only the body scrolls vertically. Both rows use the same grid tracks.
const monitorBodies=document.querySelectorAll('.monitor-matrix tbody');
function alignMonitorHeader(body){
  const head=body.closest('table').tHead;
  const gutter=body.offsetWidth-body.clientWidth;
  head.style.paddingInlineEnd=gutter+'px';
  head.scrollLeft=body.scrollLeft;
}
for(const body of monitorBodies){
  body.tabIndex=0;
  body.addEventListener('scroll',()=>alignMonitorHeader(body),{passive:true});
}
const monitorSize=new ResizeObserver(entries=>{
  for(const {target} of entries)alignMonitorHeader(target);
});
monitorBodies.forEach(body=>monitorSize.observe(body));
function scrollMonitorToLatest(){
  for(const body of monitorBodies){
    body.scrollLeft=body.scrollWidth;
    alignMonitorHeader(body);
  }
}
function monitorBucketTime(bucket){return new Date(bucket.unixMS ?? bucket.time)}
function monitorDayKey(time){const d=new Date(time);return d.getFullYear()+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0')}
function monitorPeriodState(bucket){if(bucket?.states?.length)return bucket.states.at(-1);const recent=bucket?.recent||[];return recent.length?recent.at(-1)?'good':'bad':bucket?.error?'unknown':'good'}
function monitorRecentDots(recent=[]){const values=recent.slice(-5);return `<span class="monitor-dots" aria-label="最近${values.length}次检查，左旧右新">${values.map(ok=>`<i class="${typeof ok==='string'?ok:ok?'good':'bad'}"></i>`).join('')}</span>`}
function renderMonitorMatrix(){
 renderProbeMatrix(monitorMatrix,'monitorMatrixHead','monitorMatrixRows','Host');
 renderProbeMatrix(serviceMonitorMatrix,'serviceMonitorHead','serviceMonitorRows','服务');
}
function renderProbeMatrix(matrix,head,body,label){const daily=$('monitorScale').value==='day';const now=new Date();now.setMinutes(0,0,0);if(daily)now.setHours(0);const count=daily?30:24;$(head).closest('table').style.setProperty('--periods',count);const periods=Array.from({length:count},(_,i)=>{const d=new Date(now);if(daily)d.setDate(d.getDate()-(count-1-i));else d.setHours(d.getHours()-(count-1-i));return d});const key=d=>daily?monitorDayKey(d):String(new Date(d).getTime());$(head).innerHTML='<tr><th>'+label+'</th>'+periods.map(d=>`<th title="${esc(d.toLocaleString())}">${daily?(d.getMonth()+1)+'/'+d.getDate():String(d.getHours()).padStart(2,'0')+':00'}</th>`).join('')+'</tr>';$(body).innerHTML=matrix.map(row=>{const buckets={};for(const b of [...((daily&&row.days?.length?row.days:row.buckets)||[])].sort((a,b)=>monitorBucketTime(a)-monitorBucketTime(b))){const k=key(monitorBucketTime(b));const v=buckets[k]||(buckets[k]={checks:0,successes:0,duration:0,error:'',errors:0,legacyErrors:false,output:null,recent:[]});v.recent=[...v.recent,...(b.states||b.recent||[])].slice(-5);v.states=b.states;v.checks+=b.checks;v.successes+=b.successes;v.duration+=b.durationTotalMS||0;v.errors+=b.errors||0;v.legacyErrors ||= !!b.legacyErrors||!!b.error&&!b.errors; if(b.error){v.error=b.error;v.output=b.output}else if(!v.error)v.output=b.output}return `<tr><td><button class="host-name host-entry" data-monitor-detail="${esc(row.hostID)}"><strong>${esc(row.domains.join('；'))}</strong>${alertBadge(body==='monitorMatrixRows'?'hosts':'instances',row.hostID)}${row.error||!row.enabled?'<span class="muted">'+esc(row.error||row.reason)+'</span>':''}</button></td>${periods.map(d=>{const b=buckets[key(d)];const state=b?monitorPeriodState(b):'empty';const counts=b?(b.legacyErrors?'≤':'')+b.successes+'/'+b.checks:'';const status=state==='unknown'?'旧数据未记录最近状态':state==='good'?'最近成功':state==='warn'?'最近部分实例成功':'最近失败';const title=b?`${d.toLocaleString()} · ${status} · 成功 ${counts} · 平均 ${Math.round(b.duration/b.checks)} ms · 最近5次左旧右新${b.error?' · 周期失败：'+b.error:''}`:d.toLocaleString()+' · 无检查数据';return `<td><button class="monitor-cell ${state}" data-monitor-detail="${esc(row.hostID)}" data-period-start="${d.toISOString()}" data-period-day="${daily}" title="${esc(title)}"><span>${!b?'—':state==='good'?Math.round(b.duration/b.checks)+' ms':esc(counts)}</span>${monitorRecentDots(b?.recent)}</button></td>`}).join('')}</tr>`}).join('')||'<tr><td colspan="'+(count+1)+'">暂无检查数据</td></tr>';
 $(body).onclick=event=>{
  const button=event.target.closest('[data-monitor-detail]');
  if (!button) return;
  const row=matrix.find(item=>item.hostID===button.dataset.monitorDetail);
  const values=(daily&&row.days?.length?row.days:row.buckets)||[];
  const bucket=button.dataset.periodStart
   ? values.find(item=>key(monitorBucketTime(item))===key(new Date(button.dataset.periodStart)))
   : values.at(-1);
  const info=bucket?.output;
  const summary=bucket?'<p>'+esc(monitorTime(bucket.unixMS ?? bucket.time))+' · 成功 '+bucket.successes+'/'+bucket.checks+
   ' · 平均 '+Math.round(bucket.durationTotalMS/bucket.checks)+' ms</p>'+monitorRecentDots(bucket.states||bucket.recent)+
   (bucket.error?'<p>'+esc(bucket.error)+'</p>':'')+
   (bucket.instances?renderMonitorInstances(bucket.instances):'')+
   (info?'<p>'+esc(info.domain)+' · HTTP '+esc(info.status||'—')+'</p><pre class="monitor-output">'+esc(info.body||'')+'</pre>':''):
   '<p>此周期暂无检查数据</p>';
  openMonitorDetail(button,row.domains.join('；'),summary);
 };
}
function renderMonitorInstances(round) {
 const checks=round.checks || [];
 const missing=Math.max(0,round.expected-checks.length);
 return '<p>最近实例检查 · '+esc(monitorTime(round.unixMS))+'</p><ul>'+
  checks.map(check=>'<li>'+esc(check.address)+' · '+(check.status?'HTTP '+check.status:check.ok?'通过':'失败')+
   (check.durationMS!==undefined?' · '+check.durationMS+' ms':'')+'</li>').join('')+
  (missing?'<li>'+missing+' 个实例未发现探测端点</li>':'')+'</ul>';
}
$('monitorScale').onchange=()=>{renderMonitorMatrix();scrollMonitorToLatest()};
$('refreshMonitorMatrix').onclick=()=>run(showMonitor);
function alertMode(){const provider=$('alertChannelProvider').value,custom=provider==='custom',signing=provider==='dingtalk'||provider==='feishu';$('alertScriptLabel').classList.toggle('hidden',!custom);$('alertWebhookLabel').classList.toggle('hidden',custom);$('alertSignLabel').classList.toggle('hidden',!signing);if(!signing)$('alertChannelSign').checked=false;$('alertSecretLabel').classList.toggle('hidden',!signing||!$('alertChannelSign').checked);$('alertCredentialHelp').innerHTML=(custom?'http.request 支持自定 URL、签名与请求，最多 5 次、总计 8 秒，返回 {ok:true}。脚本内的凭据随脚本保存并对管理员可见。 <a href="/lowcode-guide.txt" target="_blank" rel="noopener">低代码指引 ↗</a>':'Webhook 和签名密钥加密保存，不回显；编辑时留空保留。');$('alertProviderHelp').textContent={wecom:'企微使用 Webhook 中的 key。',dingtalk:'机器人开启加签后勾选签名并填写密钥。',feishu:'机器人开启签名校验后勾选签名并填写密钥。',custom:'独立发送函数 (event, http)：在脚本内自定 URL、签名、请求参数与业务回执。无需填写标准 Webhook 或签名表单。'}[provider]}
function resetAlert(){editingAlert=null;$('alertChannelForm').reset();$('alertFormError').classList.add('hidden');$('alertChannelTitle').textContent='添加报警通道';alertMode()}
async function editAlert(channel){alertHosts=await api('hosts');resetAlert();editingAlert=channel;if(channel){$('alertHostMode').value=channel.hostMode||'all';$('alertFailureThreshold').value=channel.failureThreshold||3;$('alertChannelName').value=channel.name;$('alertChannelProvider').value=channel.provider;$('alertChannelEnabled').checked=channel.enabled;$('alertChannelSign').checked=channel.sign;$('alertChannelScript').value=channel.script||'';$('alertRepeatSeconds').value=channel.repeatSeconds||0;$('alertTimezone').value=channel.timezone||'Asia/Shanghai';$('alertQuietStart').value=channel.quietStart||'';$('alertQuietEnd').value=channel.quietEnd||'';$('alertChannelTitle').textContent='编辑通道 · '+channel.name;alertMode()}renderAlertHosts(channel?.hostIDs||[]);$('alertDialog').showModal()}
function renderAlertHosts(selected=[]){$('alertHostChoices').innerHTML=alertHosts.map(record=>`<label class="check"><input type="checkbox" name="alertHost" value="${esc(record.draft.id)}" ${selected.includes(record.draft.id)?'checked':''}>${esc((record.current?.domains||record.draft.domains).join('；'))}</label>`).join('')||'<p class="muted">暂无Host</p>';alertHostMode()}
function alertHostMode(){$('alertHostChoices').classList.toggle('hidden',$('alertHostMode').value!=='selected')}
$('alertHostMode').onchange=alertHostMode;
function renderAlerts(){$('alertChannelRows').innerHTML=alertChannels.map(channel=>`<tr><td>${esc(channel.name)}</td><td>${esc({dingtalk:'钉钉',wecom:'企微',feishu:'飞书',custom:'高级自定义'}[channel.provider])}</td><td>${channel.sign?'已启用':'—'}</td><td><span class="badge ${channel.enabled?'good':'warn'}">${channel.enabled?'启用':'停用'}</span><br><span class="muted small">${channel.hostMode==='selected'?'已选 '+(channel.hostIDs||[]).length+' 个 Host':'全部 Host'} · 连续失败 ${channel.failureThreshold||3} 次</span><br><span class="muted small">${channel.repeatSeconds?'故障每 '+channel.repeatSeconds+' 秒提醒':'状态变化时提醒'}${channel.quietStart?'；勿扰 '+esc(channel.quietStart)+'–'+esc(channel.quietEnd):''}</span></td><td><button data-alert-edit="${esc(channel.id)}">编辑</button><button data-alert-test="${esc(channel.id)}">发送测试报警</button><button data-alert-delete="${esc(channel.id)}" class="danger">删除</button></td></tr>`).join('')||'<tr><td colspan="5">当前网关未配置报警通道。监控仍在运行，无法通过机器人发送通知。</td></tr>';$('alertChannelRows').querySelectorAll('[data-alert-edit]').forEach(button=>button.onclick=()=>run(()=>editAlert(alertChannels.find(channel=>channel.id===button.dataset.alertEdit))));$('alertChannelRows').querySelectorAll('[data-alert-delete]').forEach(button=>button.onclick=()=>run(async()=>{if(!await confirmAction('删除报警通道','删除后该通道停止接收所有Host的报警。','','删除'))return;await api('alerts/delete',{channel:{id:button.dataset.alertDelete},revision:alertRevision});await showMonitor()}));$('alertChannelRows').querySelectorAll('[data-alert-test]').forEach(button=>button.onclick=()=>run(async()=>{if(!await confirmAction('发送测试报警','这会向该通道发送一条真实消息。测试消息不受勿扰时段影响。','','发送'))return;await api('alerts/test',{channel:{id:button.dataset.alertTest}});toast('机器人已确认接收测试消息')}))}
$('alertChannelForm').onsubmit=async event=>{event.preventDefault();$('alertFormError').classList.add('hidden');try{const custom=$('alertChannelProvider').value==='custom';await api('alerts/save',{channel:{hostMode:$('alertHostMode').value,hostIDs:$('alertHostMode').value==='all'?[]:Array.from(document.querySelectorAll('[name="alertHost"]:checked')).map(input=>input.value),failureThreshold:Number($('alertFailureThreshold').value),id:editingAlert?.id||'',name:$('alertChannelName').value.trim(),provider:$('alertChannelProvider').value,enabled:$('alertChannelEnabled').checked,sign:!custom&&$('alertChannelSign').checked,script:custom?$('alertChannelScript').value.trim():'',repeatSeconds:Number($('alertRepeatSeconds').value),quietStart:$('alertQuietStart').value,quietEnd:$('alertQuietEnd').value,timezone:$('alertTimezone').value.trim()},webhook:custom?'':$('alertChannelWebhook').value.trim(),secret:custom||!$('alertChannelSign').checked?'':$('alertChannelSecret').value,revision:alertRevision});$('alertDialog').close();resetAlert();await showMonitor();toast('报警通道已保存')}catch(error){$('alertFormError').textContent=error.message;$('alertFormError').classList.remove('hidden')}};
$('alertChannelProvider').onchange=alertMode;$('alertChannelSign').onchange=alertMode;$('cancelAlertEdit').onclick=$('closeAlertDialog').onclick=()=>{$('alertDialog').close();resetAlert()};$('newAlertChannel').onclick=()=>run(()=>editAlert(null));
const dingTalkExample=`function(event, http) {
  // 替换为自己的机器人 URL 与加签密钥；不使用加签时删除对应部分。
  const webhook = "https://oapi.dingtalk.com/robot/send?access_token=替换为自己的token";
  const secret = "替换为自己的SEC密钥";
  const timestamp = String(Date.now());
  const signature = encoding.Base64(crypto.HMACSHA256(secret, timestamp + "\\n" + secret));
  const url = webhook + "&timestamp=" + timestamp + "&sign=" + encodeURIComponent(signature);
  const response = http.request({
    url: url, method: "POST", headers: {"Content-Type": "application/json"},
    payload: {msgtype: "text", text: {content: "Gateway " + event.state + "\\nHost: " + event.domain + "\\n" + event.reason}}
  });
  return {ok: response.ok && response.data && response.data.errcode === 0};
}`;
$('insertDingExample').onclick=async()=>{if($('alertChannelScript').value.trim()&&!await confirmAction('插入钉钉示例','这会替换当前编辑框中的脚本。','','替换'))return;$('alertChannelScript').value=dingTalkExample};

setInterval(()=>{if($('app').classList.contains('hidden')||document.hidden)return;if(!$('hostsPage').classList.contains('hidden'))refreshHosts().catch(()=>{monitorStatuses={};renderHosts()});if(!$('registryPage').classList.contains('hidden'))run(showRegistry);if(!$('monitorPage').classList.contains('hidden')){if($('monitorPage').dataset.panel!=='3')run(showMonitor)}},30000);
// The SSO overlay starts its own session request in app.js.
if($('loginForm'))enter().catch(()=>showLogin());

const resourceLabels = {
  cpu:'CPU',memory:'内存',fd:'文件句柄',net:'外网带宽',gpu:'GPU','gpu-memory':'显存',
  disk:'磁盘空间',
};
const resourcePeriods = {minute:'最近 2 小时 · 每分钟',hour:'最近 48 小时 · 每小时峰值',day:'最近 30 天 · 每日峰值（UTC）'};
let resourceNode='',resourceHistoryRequest=0;

function resourceReading(points) {
  const point=points.reduce((peak,next)=>{
    if (!peak) return next;
    if (peak.known!==next.known) return next.known ? next : peak;
    return (next.known ? next.percent>peak.percent : next.rateMbps>peak.rateMbps) ? next : peak;
  },null);
  const level=points.some(p=>p.level==='报警')?'报警':points.some(p=>p.level==='预警')?'预警':point?.known?'正常':'';
  return {point,level};
}

function resourceMeter({point,level},label='') {
  const value=Number(point?.percent);
  const percent=point?.known && Number.isFinite(value) ? Math.min(100,Math.max(0,value)).toFixed(1) : null;
  const text=percent===null?'—':percent+'%';
  return '<span class="node-resource-meter" data-resource-level="'+esc(level)+'" title="'+
    esc([label,point?.detail,level].filter(Boolean).join(' · '))+'">'+
    (label ? '<small>'+esc(label)+'</small>' : '')+
    '<progress class="node-resource-track" aria-hidden="true" max="100" value="'+(percent ?? 0)+'"></progress><strong>'+text+'</strong></span>';
}

function nodeGPUModels(points) {
  const models=new Map();
  for (const point of points) {
    if (!point.model) continue;
    const name=point.model.replace(/^(?:NVIDIA )?(?:GeForce RTX )/i,'').replace(/^NVIDIA /i,'');
    models.set(name,(models.get(name) || 0)+1);
  }
  return Array.from(models,([name,count])=>count+'x'+name).join(' · ');
}

function renderNodeResourceCards(data) {
  $('nodeResourceCards').innerHTML=Object.entries(data.nodes || {}).sort(([a],[b])=>a.localeCompare(b)).map(([id,snapshot])=>{
    const points=snapshot.metrics || [];
    const tiles=Object.entries(resourceLabels).filter(([metric])=>metric!=='net').map(([metric,label])=>{
      const samples=points.filter(point=>point.metric===metric);
      const reading=resourceReading(samples),point=reading.point;
      let detail='';
      if (metric==='cpu' && data.cores?.[id]) detail=data.cores[id]+' 核';
      if ((metric==='memory' || metric==='disk') && point?.usedKiB>0) detail=(point.usedKiB/1048576).toFixed(2)+' GiB';
      if (metric==='gpu') detail=nodeGPUModels(samples);
      if (metric==='gpu-memory') {
        const total=samples.reduce((sum,p)=>sum+Number(p.capacityKiB || 0),0);
        if (total) detail=(total/1048576).toFixed(1)+' GiB 总量';
      }
      return '<span class="node-resource-reading"><span class="node-resource-label"><strong>'+esc(gatewayText(label))+'</strong>'+
        (detail ? '<span>'+esc(detail)+'</span>' : '')+'</span><span class="node-resource-values">'+resourceMeter(reading)+'</span></span>';
    }).join('');
    const io=['io-read','io-write'].map((metric,index)=>[
      ['R','W'][index],points.find(point=>point.metric===metric)?.rateMiB
    ]);
    const net=resourceReading(points.filter(point=>point.metric==='net'));
    const link=[
      [gatewayText('上行'),net.point?.upMbps],[gatewayText('下行'),net.point?.downMbps]
    ];
    const rateTile=(label,unit,values,digits,level='')=>
      '<span class="node-resource-reading"><span class="node-resource-label"><strong>'+esc(gatewayText(label))+
      '</strong><span>('+unit+')</span></span><span class="node-resource-values node-resource-rates" data-resource-level="'+esc(level)+'">'+
      values.map(([name,value])=>'<span>'+esc(name)+' <strong>'+(Number.isFinite(value)?value.toFixed(digits):'—')+'</strong></span>').join('')+
      '</span></span>';
    return '<button class="node-resource-card" type="button" data-resource-node="'+esc(id)+'"><span class="node-resource-card-head"><strong>'+
      '资源概览</strong><span>'+esc(snapshot.error || gatewayText((snapshot.metrics || []).length ? '查看历史 →' : '等待首次采样'))+
      '</span></span><span class="node-resource-readings">'+tiles+rateTile('磁盘 I/O','MiB/s',io,2)+rateTile('外网带宽','Mbps',link,1,net.level)+'</span></button>';
  }).join('') || '<p class="muted">暂无纳管节点</p>';
}

function resourceChart(label, metric, buckets, period) {
  const points=buckets.map(bucket=>bucket.metrics?.[metric]);
  if (!points.some(Number.isFinite)) {
    return '<section class="node-resource-chart"><h3>'+esc(label)+'</h3><p class="muted small">暂无历史数据</p></section>';
  }
  const unit=metric==='wan-rate'?' Mbps':metric.startsWith('io-')?' MiB/s':'%';
  const rate=unit!=='%';
  const max=rate?Math.max(1,Math.ceil(Math.max(...points.filter(Number.isFinite)))):100;
  const x=i=>65+555*i/Math.max(1,points.length-1), y=value=>126-108*value/max;
  const timestamp=bucket=>new Date(bucket.at*1000);
  const formatTime=bucket=>timestamp(bucket).toLocaleString(undefined,period==='day'?
    {month:'numeric',day:'numeric',timeZone:'UTC'}:{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit'});
  const column=555/Math.max(1,points.length-1);
  let path='',lastValid=false;
  const dots=points.map((value,i)=>{
    if (!Number.isFinite(value)) {lastValid=false;return '';}
    path+=(lastValid?'L':'M')+x(i).toFixed(2)+','+y(value).toFixed(2);
    lastValid=true;
    const hint=formatTime(buckets[i])+' · '+value.toFixed(1)+unit;
    return '<g class="resource-chart-point" tabindex="0" aria-label="'+esc(hint)+'" data-sample="'+esc(hint)+'"><rect x="'+
      (x(i)-column/2)+'" y="16" width="'+column+'" height="112"/><circle cx="'+x(i)+'" cy="'+y(value)+'" r="2.5"/></g>';
  }).join('');
  const ticks=[max,max/2,0].map(value=>'<line x1="65" x2="620" y1="'+y(value)+'" y2="'+y(value)+'"/><text x="58" y="'+(y(value)+4)+'" text-anchor="end">'+
    Number(value.toFixed(1))+unit+'</text>').join('');
  const times=[0,Math.floor((buckets.length-1)/2),buckets.length-1].map((i,j)=>'<text x="'+x(i)+'" y="151" text-anchor="'+['start','middle','end'][j]+'">'+
    esc(formatTime(buckets[i]))+'</text>').join('');
  return '<section class="node-resource-chart"><header><h3>'+esc(label)+'</h3><output class="node-resource-tooltip" aria-hidden="true"></output></header><svg viewBox="0 0 630 158" aria-label="'+esc(label+'历史趋势')+'">'+
    ticks+times+'<path d="'+path+'"/>'+dots+'</svg></section>';
}

async function showNodeResourceHistory(period) {
  const request=++resourceHistoryRequest;
  $('nodeResourceCharts').replaceChildren();
  $('nodeResourceHistoryStatus').textContent='正在读取历史…';
  $('nodeResourcePeriods').querySelectorAll('[data-period]').forEach(button=>{
    button.setAttribute('aria-pressed',String(button.dataset.period===period));
  });
  try {
    const buckets=await api('deployment/resources?'+new URLSearchParams({node:resourceNode,period}));
    if (request!==resourceHistoryRequest || !$('nodeResourceHistory').open) return;
    const series=Object.entries(resourceLabels).flatMap(([metric,label])=>{
      if (metric!=='net') return [[metric,label]];
      return buckets.some(bucket=>Number.isFinite(bucket.metrics?.wan)) ? [['wan',label+'使用率']] : [['wan-rate',label+'吞吐量']];
    });
    series.push(['io-read','磁盘读取'],['io-write','磁盘写入']);
    $('nodeResourceHistoryStatus').textContent=resourcePeriods[period];
    $('nodeResourceCharts').innerHTML=series.map(([metric,label])=>resourceChart(label,metric,buckets,period)).join('');
  } catch(error) {
    if (request===resourceHistoryRequest) $('nodeResourceHistoryStatus').textContent=error.message;
  }
}
function revealResourceSample(event) {
  const point=event.target.closest('[data-sample]');
  if (point) point.closest('.node-resource-chart').querySelector('output').textContent=point.dataset.sample;
}
const nodeResourceCharts=$('nodeResourceCharts');
nodeResourceCharts.addEventListener('pointerover',revealResourceSample);
nodeResourceCharts.addEventListener('focusin',revealResourceSample);
for (const type of ['pointerout','focusout']) {
  nodeResourceCharts.addEventListener(type,event=>{
    const point=event.target.closest('[data-sample]');
    if (point && !point.contains(event.relatedTarget)) point.closest('.node-resource-chart').querySelector('output').textContent='';
  });
}
$('nodeResourceCards').onclick=event=>{
  const card=event.target.closest('[data-resource-node]');
  if (!card) return;
  resourceNode=card.dataset.resourceNode;
  $('nodeResourceHistoryTitle').textContent=($('chooseNode').selectedOptions[0]?.text||resourceNode)+' · 资源历史';
  $('nodeResourceHistory').showModal();
  showNodeResourceHistory('minute');
};
$('nodeResourcePeriods').onclick=event=>{
  const button=event.target.closest('[data-period]');
  if (button) showNodeResourceHistory(button.dataset.period);
};
$('closeNodeResourceHistory').onclick=()=>$('nodeResourceHistory').close();

function renderContainerResources(data, showContainers=true) {
  const bytes = value => value == null ? '—' : value >= 1073741824 ?
    (value / 1073741824).toFixed(1) + ' GiB' : (value / 1048576).toFixed(1) + ' MiB';
  const rows = Object.entries(data.nodes || {}).filter(([node])=>node===selectedDockerNode).flatMap(([node, snapshot]) =>
    (snapshot.containers || []).map(point => {
      const cells = [
        point.app + (point.running ? '' : ' · 已停止') + ' · ' + deploymentNodeLogPath(point.app),
        (point.cpuPercent == null ? '—' : point.cpuPercent.toFixed(1) + '%') +
          (point.cpuQuota ? ' / ' + point.cpuQuota + ' 核' : '') + ' · ' + (point.throttled ?? '—'),
        bytes(point.memoryBytes) + (point.memoryLimit ? ' / ' + bytes(point.memoryLimit) : ''),
        (point.oomCount ?? (point.oomKilled ? '已 OOM' : '—')) + ' / ' + point.restartCount,
        bytes(point.blockRead) + ' / ' + bytes(point.blockWrite),
        bytes(point.networkIn) + ' / ' + bytes(point.networkOut),
        point.threads ?? '—',
      ];
      return '<tr>' + cells.map(value => '<td>' + esc(String(value)) + '</td>').join('') + '</tr>';
    }));
  if(showContainers) $('containerResourceRows').innerHTML = rows.join('') || '<tr><td colspan="7">暂无容器采样</td></tr>';
  $('containerTrafficRows').innerHTML = Object.entries(data.traffic || {}).map(([service, point]) => {
    const cells = [service,point.concurrency ?? 0,point.requests ?? 0,
      point.requests ? (point.p95MS > 10000 ? '>10 s' : '≤ ' + point.p95MS + ' ms') : '—',
      point.requests ? (100 * point.errors / point.requests).toFixed(1) + '%' : '—'];
    return '<tr>' + cells.map(value => '<td>' + esc(String(value)) + '</td>').join('') + '</tr>';
  }).join('') || '<tr><td colspan="5">暂无 Discover 请求采样</td></tr>';
}

let selectedDockerNode='';
let resourceRequest=0;
async function showNodeResources(resources) {
  const request=++resourceRequest;
  $('nodeResourceCards').replaceChildren();
  $('containerResourceRows').replaceChildren();
  $('nodeDetails').hidden = !selectedDockerNode;
  if (!selectedDockerNode) return;
  $('nodeResourceStatus').textContent = '正在读取节点资源…';
  try {
    const result=resources ? await resources : {data:await api('deployment/resources')};
    if(result.error)throw result.error;
    const data=result.data;
    if(request!==resourceRequest)return;
    if (!data.nodes?.[selectedDockerNode]) {
      $('nodeDetails').hidden=true;
      return;
    }
    renderNodeResourceCards({...data,nodes:{[selectedDockerNode]:data.nodes[selectedDockerNode]}});
    renderContainerResources(data);
    const time=Date.parse(data.nodes[selectedDockerNode].at);
    $('nodeResourceStatus').textContent=Number.isFinite(time)?'最近采样 '+new Date(time).toLocaleString():'等待首次采样';
  } catch(error) {
    if(request===resourceRequest)$('nodeResourceStatus').textContent = error.message;
  }
}
$('openResourcePolicy').onclick=()=>run(async()=>{
    const [data,{channels}]=await Promise.all([api('deployment/resources'),api('alerts')]);
    $('nodeResourceThresholds').innerHTML = Object.entries(data.thresholds || {}).map(([metric,rule]) =>
      '<tr data-resource-rule="'+esc(metric)+'"><td>'+esc(resourceLabels[metric] || metric)+'</td>'+
      '<td><input type="number" min="1" max="99" step="0.1" required aria-label="'+esc(resourceLabels[metric]+'预警')+'" value="'+esc(rule.warning)+'"></td>'+
      '<td><input type="number" min="1" max="100" step="0.1" required aria-label="'+esc(resourceLabels[metric]+'报警')+'" value="'+esc(rule.critical)+'"></td></tr>').join('');
    $('nodeResourceChannel').replaceChildren(new Option(channels.some(c=>c.enabled)?'自动使用首个已启用通道':'无启用通道，仅页面展示',''), ...channels.map(channel => new Option(channel.name, channel.id)));
    $('nodeResourceChannel').value = data.channel || data.defaultChannel || '';
    $('resourcePolicy').showModal();
});
$('nodeResourceForm').onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const thresholds=Object.fromEntries(Array.from($('nodeResourceThresholds').querySelectorAll('[data-resource-rule]'), row => {
      const [warning,critical]=Array.from(row.querySelectorAll('input'),field=>Number(field.value));
      return [row.dataset.resourceRule,{warning,critical}];
    }));
    await deploymentPut('resources',{thresholds,channel:$('nodeResourceChannel').value});
    $('resourcePolicy').close();
    await showNodeResources();
    toast('资源阈值已保存');
  });
};


let logCollectorSettings;
let logCollectorQuery=0;
let logCollectorLevel='';
let logTailSource;
const logTailKeys=new Map();
let logTailRequest;
let logFieldFilter=null;
let applicationLogTraceTime=0;
let applicationLogTimeApp="";
const logFieldLabels={traceid:'TraceID',userid:'UserID',clientip:'客户端 IP',sessionid:'SessionID',deviceid:'DeviceID'};

function renderLogLine(event) {
  if(!event.formatted) return esc(event.line);
  const parts=[];
  let end=0;
  for(const field of (event.fields || [])) {
    if(!Object.hasOwn(logFieldLabels,field.field)||!Number.isInteger(field.start)||!Number.isInteger(field.end)||
      field.start<end||field.end<=field.start||field.end>event.formatted.length) continue;
    parts.push(ansiLogHTML(event.formatted.slice(end,field.start)));
    parts.push('<button type="button" class="log-field-link" data-field="'+field.field+'" data-value="'+esc(field.value)+'" title="'+logFieldLabels[field.field]+'">'+ansiLogHTML(event.formatted.slice(field.start,field.end))+'</button>');
    end=field.end;
  }
  parts.push(ansiLogHTML(event.formatted.slice(end)));
  return parts.join('');
}

function updateLogFieldFilter() {
  $('logFieldFilter').hidden=!logFieldFilter;
  $('logFieldFilterLabel').textContent=logFieldFilter?logFieldLabels[logFieldFilter.field]+' = '+logFieldFilter.value:'';
}

function renderCollectorRuntime(runtime={}) {
  const state=runtime.state || 'disabled';
  const label={running:'收集器运行中',starting:'收集器正在启动',unavailable:'收集器不可用',disabled:'收集器已停用'}[state];
  const badge=$('logCollectorRuntime');
  badge.textContent=label || state;
  badge.className='badge '+({running:'good',starting:'warn',unavailable:'bad'}[state] || '');
  badge.title=[runtime.node,runtime.address].filter(Boolean).join(' · ');
  $('logCollectorStatus').textContent=[label,runtime.node,runtime.address].filter(Boolean).join(' · ');
  $('collectedAppCount').textContent=(runtime.apps || []).length;
}

async function showApplicationLogs() {
  logCollectorSettings=await api('log-collector');
  if (applicationLogTraceTime > 0) {
    const date=new Intl.DateTimeFormat('en',{timeZone:logCollectorSettings.timeZone?.startsWith(':') ? undefined : logCollectorSettings.timeZone || undefined,year:'numeric',month:'2-digit',day:'2-digit'});
    const parts=Object.fromEntries(date.formatToParts(new Date(applicationLogTraceTime*1000)).map(part=>[part.type,part.value]));
    $('logCollectorDate').value=[parts.year,parts.month,parts.day].join('-');
  }
  if (!$('logCollectorDate').value) $('logCollectorDate').value=logCollectorSettings.date;
  $('logCollectorDate').title=logCollectorSettings.timeZone || '';
  renderCollectorRuntime(logCollectorSettings.runtime);
  const select=$('logCollectorApp'), selected=select.value;
  select.replaceChildren(...Object.entries(logCollectorSettings.apps || {}).sort(([a,an],[b,bn])=>(an||a).localeCompare(bn||b, undefined, {sensitivity:"base"}) || a.localeCompare(b)).map(([id,name])=>new Option(name || id,id)));
  if ([...select.options].some(option=>option.value===selected)) select.value=selected;
  if ([...select.options].some(option=>option.value===applicationLogTimeApp)) select.value=applicationLogTimeApp;
  applicationLogTimeApp="";
  await showApplicationLogLines();
}

function ansiLogHTML(value) {
  const codes=/\x1b\[([0-9;]*)m/g;
  const style=new Map();
  let output='', end=0;
  const append=text=>{
    if (!text) return;
    const cleaned=esc(text.replace(/[\x00-\x08\x0b-\x1f\x7f]/g,''));
    if (!cleaned) return;
    const classes=[...style.values()].join(' ');
    output+=classes?'<span class="'+classes+'">'+cleaned+'</span>':cleaned;
  };
  for (const match of value.matchAll(codes)) {
    append(value.slice(end,match.index));
    for (const entry of match[1].split(';')) {
      const code=Number(entry);
      if (code===0) style.clear();
      else if(code===1||code===2) style.set('weight','ansi-'+code);
      else if(code===3||code===4) style.set('decor-'+code,'ansi-'+code);
      else if(code===22) style.delete('weight');
      else if(code===23||code===24) style.delete('decor-'+(code-20));
      else if(code===39) style.delete('fg');
      else if(code===49) style.delete('bg');
      else if(code>=30&&code<=37||code>=90&&code<=97) style.set('fg','ansi-'+(code>=90?code-60:code));
      else if(code>=40&&code<=47||code>=100&&code<=107) style.set('bg','ansi-'+(code>=100?code-60:code));
    }
    end=match.index+match[0].length;
  }
  append(value.slice(end));
  return output;
}

function stopApplicationLogTail() {
  logTailSource?.close();
  logTailSource=null;
  logTailRequest?.abort();
  logCollectorQuery++;
  $('logCollectorTail').checked=false;
}

function applicationLogRow(event, trace, search) {
  const row=document.createElement('pre');
  row.className='log-viewer';
  row.innerHTML=(trace&&event.app?'<strong>'+esc(event.app)+'</strong> ':'')+renderLogLine(event);
  if (!search) return row;
  const walker=document.createTreeWalker(row,NodeFilter.SHOW_TEXT);
  const nodes=[];
  while(walker.nextNode()) nodes.push(walker.currentNode);
  const text=nodes.map(node=>node.data).join('');
  const needle=search.toLowerCase(), haystack=text.toLowerCase();
  const matches=[];
  for(let at=haystack.indexOf(needle);at>=0;at=haystack.indexOf(needle,at+needle.length)) {
    matches.push([at,at+needle.length]);
  }
  let offset=0, index=0;
  for(const node of nodes) {
    const end=offset+node.length;
    while(index<matches.length && matches[index][1]<=offset) index++;
    let pos=0;
    const result=document.createDocumentFragment();
    for(let i=index;i<matches.length && matches[i][0]<end;i++) {
      const start=Math.max(0,matches[i][0]-offset);
      const stop=Math.min(node.length,matches[i][1]-offset);
      result.append(node.data.slice(pos,start));
      const mark=document.createElement('mark');
      mark.textContent=node.data.slice(start,stop);
      result.append(mark);
      pos=stop;
    }
    if(pos) {
      result.append(node.data.slice(pos));
      node.replaceWith(result);
    }
    offset=end;
  }
  return row;
}

function appendApplicationLogLines(lines, events, trace, initialLimit, search) {
  const snapshot=new Map();
  const added=[];
  for(const event of events) {
    const key=event.id || JSON.stringify([event.app,event.time,event.level,event.line]);
    const count=(snapshot.get(key)||0)+1;
    snapshot.set(key,count);
    if(count>(logTailKeys.get(key)||0)) added.push(event);
  }
  if(initialLimit) added.splice(initialLimit);
  for(const event of added.reverse()) {
    lines.append(applicationLogRow(event,trace,search));
  }
  for(const [key,count] of snapshot) logTailKeys.set(key,Math.max(count,logTailKeys.get(key)||0));
  while(logTailKeys.size>4096) logTailKeys.delete(logTailKeys.keys().next().value);
  while(lines.childElementCount>1000) lines.firstElementChild.remove();
  if(added.length) lines.scrollTop=lines.scrollHeight;
}

async function showApplicationLogLines() {
  logTailSource?.close();
  logTailSource=null;
  logTailRequest?.abort();
  const tail=$('logCollectorTail').checked;
  const generation=++logCollectorQuery;
  const search=$('logCollectorSearch').value.trim();
  const pastedTrace=/^traceid:\s*([A-Za-z0-9_-]+)$/i.exec(search)?.[1] || (/^(?:[A-Za-z0-9]{12}|[A-Za-z0-9]{32})$/.test(search)?search:'');
  if (pastedTrace) setApplicationLogFilter('traceid',pastedTrace);
  const trace=logFieldFilter?.field==='traceid';
  const app=trace?'':$('logCollectorApp').value;
  $('logCollectorApp').disabled=trace;
  renderLogApps();
  const lines=$('logCollectorLines');
  lines.replaceChildren();
  logTailKeys.clear();
  if(!logCollectorSettings?.policy?.node || (!app && !trace)) {
    $('logCollectorSummary').textContent=app?'日志收集已停用。':'暂无受管应用。';
    return;
  }
  const date=$('logCollectorDate').value || logCollectorSettings?.date;
  const query=new URLSearchParams({app,level:logCollectorLevel,q:$('logCollectorSearch').value.trim(),limit:$('logCollectorLimit').value,date});
  if(logFieldFilter){query.set('field',logFieldFilter.field);query.set('value',logFieldFilter.value);}
  const nearCall=applicationLogTraceTime > 0;
  const clock=search.match(/^([01]\d|2[0-3]):([0-5]\d)(?::([0-5]\d?)?)?$/);
  if (nearCall) {
    query.delete('date');
    query.set('from',applicationLogTraceTime-120);
    query.set('to',applicationLogTraceTime+120);
  } else if (clock && date) {
    const start=new Date(date+'T'+clock[1]+':'+clock[2]+':'+((clock[3] || '').padEnd(2,'0')));
    if (Number.isFinite(start.getTime())) {
      const seconds=start.getTime()/1000;
      query.delete('date');
      query.delete('q');
      query.set('from',seconds);
      query.set('to',seconds+(clock[3]?.length===2 ? 1 : clock[3] ? 10 : 60));
    }
  }
  const current=()=>generation===logCollectorQuery&&$('app').dataset.page==='logs';
  const summary=partial=>{
    const count=lines.childElementCount;
    $('logCollectorSummary').textContent=(count?'最近 '+count+' 条日志':'暂无匹配日志')+(nearCall?' · 调用前后各 2 分钟':clock?' · 按本地时间查询':'')+(partial?' · 已达到归档搜索范围上限':'');
  };
  const initialLimit=Number(query.get('limit'));
  let partial=false;
  const load=async()=>{
    const request=new AbortController();
    logTailRequest=request;
    const result=await api('log-collector/recent?'+query,undefined,request.signal);
    if(!current()) return;
    partial=result.partial;
    if(tail) appendApplicationLogLines(lines,result.events,trace,initialLimit,search);
    else lines.replaceChildren(...result.events.map(event=>applicationLogRow(event,trace,search)));
    summary(partial);
  };
  $('logCollectorSummary').textContent='正在读取日志…';
  if(!tail) {
    try { await load(); }
    catch(error) { if(current()&&error.name!=='AbortError') $('logCollectorSummary').textContent=error.message; }
    return;
  }
  query.set('mode','raw');
  query.set('limit','1000');
  const pending=[];
  let started=false, ready=false;
  const source=new EventSource('/api/log-collector/tail?'+query);
  logTailSource=source;
  source.addEventListener('ready',async()=>{
    if(!current()) return;
    if(started) {
      if(ready) summary(partial);
      return;
    }
    started=true;
    try { await load(); }
    catch(error) { if(current()&&error.name!=='AbortError') $('logCollectorSummary').textContent=error.message; }
    if(!current()) return;
    ready=true;
    if(pending.length) appendApplicationLogLines(lines,pending.reverse(),trace,0,search);
    pending.length=0;
    summary(partial);
  });
  source.addEventListener('logs',event=>{
    if(!current()) return;
    const entries=JSON.parse(event.data);
    if(ready) {
      appendApplicationLogLines(lines,entries.reverse(),trace,0,search);
      summary(partial);
    } else {
      for(const entry of entries) pending.push(entry);
      if(pending.length>1000) pending.splice(0,pending.length-1000);
    }
  });
  source.onerror=()=>{
    if(current()) $('logCollectorSummary').textContent=source.readyState===EventSource.CLOSED?'日志连接已关闭':'日志连接中断，正在重连…';
  };
}

$('openLogCollectorSettings').onclick=()=>run(async()=>{
  logCollectorSettings=await api('log-collector');
  renderCollectorRuntime(logCollectorSettings.runtime);
  const policy=logCollectorSettings.policy || {};
  $('logCollectorEnabled').checked=!!policy.node;
  $('logCollectorNode').replaceChildren(new Option('选择节点',''),...Object.entries(logCollectorSettings.nodes || {}).map(([id,node])=>new Option(node.name || id,id)));
  $('logCollectorNode').value=policy.node || '';
  $('logCollectorDirectory').textContent=logCollectorSettings.runtime?.directory || '/home/docker/.gateway-logs';
  $('logCollectorIndexMode').value=policy.index?.mode || 'all';
  const indexed=new Set((policy.index?.apps || '').split(','));
  $('logCollectorIndexApps').replaceChildren(...Object.entries(logCollectorSettings.apps || {}).sort(([a,an],[b,bn])=>(an||a).localeCompare(bn||b, undefined, {sensitivity:"base"}) || a.localeCompare(b)).map(([id,name])=>new Option(name||id,id,false,indexed.has(id))));
  $('logCollectorIndexFields').value=policy.index?.fields && policy.index.fields !== 'info,error,warn,warning,err,message' ? policy.index.fields : 'info,error,warn,warning,err,message,path,args,request';
  $('logCollectorIndexAppLabel').hidden=$('logCollectorIndexMode').value!=='selected';
  if(!policy.node && logCollectorSettings.owner) $('logCollectorStatus').textContent='正在等待收集器停止。';
  $('logCollectorSettingsDialog').showModal();
});
$('closeLogCollectorSettings').onclick=()=>$('logCollectorSettingsDialog').close();
$('logCollectorForm').onsubmit=event=>{
  event.preventDefault();
  run(async()=>{
    const enabled=$('logCollectorEnabled').checked;
    const node=enabled?$('logCollectorNode').value:'';
    if(enabled&&!node){
      $('logCollectorStatus').textContent='请选择收集节点。';
      return;
    }
    const wasEnabled=!!logCollectorSettings?.policy?.node;
    const index={mode:$('logCollectorIndexMode').value,apps:[...$('logCollectorIndexApps').selectedOptions].map(option=>option.value).join(','),fields:$('logCollectorIndexFields').value.trim()};
    await api('log-collector',{node,index});
    $('logCollectorSettingsDialog').close();
    if(enabled&&!wasEnabled){
      const refresh=await confirmAction('立即更新服务？','确认后会排队滚动更新所有正在运行的受管服务。取消则在下次发布或由 Gateway 重建容器时生效。','','立即更新');
      if(refresh){
        const result=await api('log-collector/refresh',{});
        const failed=Object.entries(result.failed || {}).map(([id,reason])=>id+'：'+reason);
        toast('已排队 '+result.queued.length+' 个服务'+(failed.length?'；'+failed.join('；'):''));
      }
    }
    await showApplicationLogs();
  });
};
$('rebuildLogCollectorIndex').onclick=()=>run(async ()=>{
  $('logCollectorMenu').open=false;
  const date=$('logCollectorDate').value || logCollectorSettings?.date;
  if (!await confirmAction('重建日志索引', '重新生成 '+date+' 的日志索引？', '按日志时区的本地日期重建索引，原始日志和实时收集继续保留。','重建索引')) return;
  const {from,to}=await api('log-collector/rebuild',{date});
  toast(date+' 的索引正在后台重建');
  const check=async ()=>{
    if ($('app').dataset.page !== 'logs') return;
    try {
      const job=await api('log-collector/rebuild');
      if (job.from !== from || job.to !== to) return;
      if (job.state === 'running') { window.setTimeout(check,3000); return; }
      if (job.state === 'completed') {
        toast(date+' 的索引重建完成');
        if ($('logCollectorDate').value === date) await showApplicationLogLines();
      } else if (job.state === 'failed') toast(date+' 的索引重建失败');
    } catch (error) { toast(error.message); }
  };
  window.setTimeout(check,3000);
});
$('logCollectorTail').onchange=()=>run(showApplicationLogLines);
$('logCollectorRefresh').onclick=$('logCollectorLimit').onchange=()=>run(showApplicationLogLines);
$('logCollectorApp').onchange=()=>{applicationLogTraceTime=0;run(showApplicationLogLines);};
$('logCollectorDate').onchange=()=>{applicationLogTraceTime=0;run(showApplicationLogLines);};
$('logCollectorSearch').onsearch=()=>{applicationLogTraceTime=0;run(showApplicationLogLines);};
$('logCollectorSearch').onkeydown=event=>{if(event.key==='Enter'){applicationLogTraceTime=0;run(showApplicationLogLines);}};

$('logCollectorLevels').onclick=event=>{
  const button=event.target.closest('[data-log-level]');
  if(!button) return;
  logCollectorLevel=button.dataset.logLevel;
  $('logCollectorLevels').querySelectorAll('[data-log-level]').forEach(item=>item.setAttribute('aria-pressed',String(item===button)));
  run(showApplicationLogLines);
};

function setApplicationLogFilter(field,value) {
  applicationLogTraceTime=0;
  logFieldFilter={field,value};
  $('logCollectorSearch').value='';
  logCollectorLevel='';
  $('logCollectorLevels').querySelectorAll('[data-log-level]').forEach(option=>option.setAttribute('aria-pressed',String(!option.dataset.logLevel)));
  updateLogFieldFilter();
}

$('logCollectorLines').onclick=event=>{
  const button=event.target.closest('.log-field-link');
  if(!button) return;
  setApplicationLogFilter(button.dataset.field,button.dataset.value);
  run(showApplicationLogLines);
};
$('clearLogFieldFilter').onclick=()=>{
  applicationLogTraceTime=0;
  logFieldFilter=null;
  updateLogFieldFilter();
  run(showApplicationLogLines);
};

$('logCollectorIndexMode').onchange=()=>{$('logCollectorIndexAppLabel').hidden=$('logCollectorIndexMode').value!=='selected';};

window.addEventListener('pagehide',stopApplicationLogTail);
