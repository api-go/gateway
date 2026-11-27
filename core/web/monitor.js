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
async function showMonitor(){const selected=$('monitorHost').value;const [entries,result]=await Promise.all([api('hosts'),api('alerts')]);alertChannels=result.channels;alertRevision=result.revision;$('monitorHost').innerHTML=entries.map(record=>`<option value="${esc(record.draft.id)}">${esc(record.draft.domains[0])} → ${esc((record.current?.proxies||record.draft.proxies||[]).map(rule=>rule.to||rule.toApp||'').join(', ')||'自定义地址')}${record.current&&(!record.current.monitor?.configured||record.current.monitor.enabled)?'':'（监控未启用）'}</option>`).join('');if(entries.some(record=>record.draft.id===selected))$('monitorHost').value=selected;renderAlerts();await showMonitorMatrix(true);await showMonitorHistory()}
let monitorMatrix=[],monitorSelectedPeriod=null;
async function showMonitorMatrix(scrollEnd=false){monitorMatrix=await api('monitor-matrix');renderMonitorMatrix();if(scrollEnd)scrollMonitorToLatest()}
function scrollMonitorToLatest(){const box=document.querySelector('.monitor-matrix');box.scrollLeft=box.scrollWidth}
function monitorDayKey(time){const d=new Date(time);return d.getFullYear()+'-'+String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0')}
function monitorPeriodState(bucket){const recent=bucket?.recent||[];return recent.length?recent.at(-1)?'good':'bad':bucket?.error?'unknown':'good'}
function monitorRecentDots(recent=[]){const values=recent.slice(-5);return `<span class="monitor-dots" aria-label="最近${values.length}次检查，左旧右新">${values.map(ok=>`<i class="${ok?'good':'bad'}"></i>`).join('')}</span>`}
function renderMonitorMatrix(){const daily=$('monitorScale').value==='day';const now=new Date();now.setMinutes(0,0,0);if(daily)now.setHours(0);const count=daily?30:24;const periods=Array.from({length:count},(_,i)=>{const d=new Date(now);if(daily)d.setDate(d.getDate()-(count-1-i));else d.setHours(d.getHours()-(count-1-i));return d});const key=d=>daily?monitorDayKey(d):String(new Date(d).getTime());$('monitorMatrixHead').innerHTML='<tr><th>Host</th>'+periods.map(d=>`<th title="${esc(d.toLocaleString())}">${daily?(d.getMonth()+1)+'/'+d.getDate():String(d.getHours()).padStart(2,'0')+':00'}</th>`).join('')+'</tr>';$('monitorMatrixRows').innerHTML=monitorMatrix.map(row=>{const buckets={};for(const b of [...((daily&&row.days?.length?row.days:row.buckets)||[])].sort((a,b)=>new Date(a.time)-new Date(b.time))){const k=key(b.time);const v=buckets[k]||(buckets[k]={checks:0,successes:0,duration:0,error:'',errors:0,legacyErrors:false,output:null,recent:[]});v.recent=[...v.recent,...(b.recent||[])].slice(-5);v.checks+=b.checks;v.successes+=b.successes;v.duration+=b.durationTotalMS||0;v.errors+=b.errors||0;v.legacyErrors ||= !!b.legacyErrors||!!b.error&&!b.errors; if(b.error){v.error=b.error;v.output=b.output}else if(!v.error)v.output=b.output}return `<tr><td><button class="host-name host-entry" data-monitor-detail="${esc(row.hostID)}"><strong>${esc(row.domains.join('；'))}</strong>${row.error||!row.enabled?'<span class="muted">'+esc(row.error||row.reason)+'</span>':''}</button></td>${periods.map(d=>{const b=buckets[key(d)];const state=b?monitorPeriodState(b):'empty';const counts=b?(b.legacyErrors?'≤':'')+b.successes+'/'+b.checks:'';const status=state==='unknown'?'旧数据未记录最近状态':state==='good'?'最近成功':'最近失败';const title=b?`${d.toLocaleString()} · ${status} · 成功 ${counts} · 平均 ${Math.round(b.duration/b.checks)} ms · 最近5次左旧右新${b.error?' · 周期失败：'+b.error:''}`:d.toLocaleString()+' · 无检查数据';return `<td><button class="monitor-cell ${state}" data-monitor-detail="${esc(row.hostID)}" data-period-start="${d.toISOString()}" data-period-day="${daily}" title="${esc(title)}"><span>${!b?'—':state==='good'?Math.round(b.duration/b.checks)+' ms':esc(counts)}</span>${monitorRecentDots(b?.recent)}</button></td>`}).join('')}</tr>`}).join('')||'<tr><td colspan="'+(count+1)+'">暂无 Host</td></tr>';$('monitorMatrixRows').querySelectorAll('[data-monitor-detail]').forEach(button=>button.onclick=()=>{const id=button.dataset.monitorDetail;monitorSelectedPeriod=null;if(button.dataset.periodStart){const start=new Date(button.dataset.periodStart),end=new Date(start);if(button.dataset.periodDay==='true')end.setDate(end.getDate()+1);else end.setHours(end.getHours()+1);monitorSelectedPeriod={start,end}}if(Array.from($('monitorHost').options).some(option=>option.value===id)){$('monitorHost').value=id;$('monitorDetail').open=true;run(showMonitorHistory)}})}
$('monitorScale').onchange=()=>{monitorSelectedPeriod=null;renderMonitorMatrix();scrollMonitorToLatest();run(showMonitorHistory)};$('refreshMonitorMatrix').onclick=()=>run(async()=>{await showMonitorMatrix();await showMonitorHistory()});
async function showMonitorHistory(){
 const row=monitorMatrix.find(row=>row.hostID===$('monitorHost').value);
 const daily=$('monitorScale').value==='day';
 const periods=(daily?row?.days:row?.buckets)||[];
 const bucket=monitorSelectedPeriod?periods.find(item=>new Date(item.time)>=monitorSelectedPeriod.start&&new Date(item.time)<monitorSelectedPeriod.end):periods.at(-1);
 $('monitorBars').innerHTML='';
 if(!bucket){$('monitorSummary').textContent='此周期暂无检查数据';$('monitorHistoryRows').innerHTML='';return}
 const unknown=bucket.legacyErrors||!!bucket.error&&!bucket.errors;
 $('monitorSummary').textContent=`${monitorTime(bucket.time)} · 检查 ${bucket.checks} 次 · 平均 ${Math.round(bucket.durationTotalMS/bucket.checks)} ms · 失败 ${unknown?'至少 '+Math.max(1,bucket.errors||0)+' 次（旧数据未记录完整次数）':(bucket.errors||0)+' 次'}`;
 const output=bucket.output;
 const state=monitorPeriodState(bucket);
 $('monitorBars').innerHTML=monitorRecentDots(bucket.recent);
 $('monitorSummary').textContent+=' · '+(state==='unknown'?'最近状态未记录':state==='good'?'最近成功':'最近失败');
 if(row?.last){$('monitorSummary').textContent+=' · 当前连续失败 '+(row.last.failures||0)+' 次';if(row.last.alertError)$('monitorSummary').textContent+=' · 报警未送达：'+row.last.alertError}
 $('monitorHistoryRows').innerHTML=`<tr><td><span class="badge ${state==='unknown'?'':state}">${state==='unknown'?'最近状态未记录':state==='good'?'最近成功':'最近失败'}</span><p>${esc(bucket.error||'')}</p><p>${output?esc((bucket.error?'保留失败响应':'最后成功响应')+' · '+monitorTime(output.time)+' · '+output.domain+' · HTTP '+(output.status||'—')):'旧周期未保存响应输出'}</p>${output?'<pre class="monitor-output">'+esc(output.body||'（响应正文为空，失败原因见上方）')+'</pre>'+(output.truncated?'<p class="muted">响应正文仅保留前 4096 字节</p>':'')+(output.location?'<p>Location：'+esc(output.location)+'</p>':''):''}</td></tr>`;
}
$('monitorHost').onchange=()=>{monitorSelectedPeriod=null;run(showMonitorHistory)};$('refreshMonitor').onclick=()=>run(showMonitor);
function alertMode(){const provider=$('alertChannelProvider').value,custom=provider==='custom',signing=provider==='dingtalk'||provider==='feishu';$('alertScriptLabel').classList.toggle('hidden',!custom);$('alertWebhookLabel').classList.toggle('hidden',custom);$('alertSignLabel').classList.toggle('hidden',!signing);if(!signing)$('alertChannelSign').checked=false;$('alertSecretLabel').classList.toggle('hidden',!signing||!$('alertChannelSign').checked);$('alertCredentialHelp').innerHTML=(custom?'http.request 支持自定 URL、签名与请求，最多 5 次、总计 8 秒，返回 {ok:true}。脚本内的凭据随脚本保存并对管理员可见。 <a href="/lowcode-guide.txt" target="_blank" rel="noopener">低代码指引 ↗</a>':'Webhook 和签名密钥加密保存，不回显；编辑时留空保留。');$('alertProviderHelp').textContent={wecom:'企微使用 Webhook 中的 key。',dingtalk:'机器人开启加签后勾选签名并填写密钥。',feishu:'机器人开启签名校验后勾选签名并填写密钥。',custom:'独立发送函数 (event, http)：在脚本内自定 URL、签名、请求参数与业务回执。无需填写标准 Webhook 或签名表单。'}[provider]}
function resetAlert(){editingAlert=null;$('alertChannelForm').reset();$('alertFormError').classList.add('hidden');$('alertChannelTitle').textContent='添加报警通道';alertMode()}
async function editAlert(channel){alertHosts=await api('hosts');resetAlert();editingAlert=channel;if(channel){$('alertHostMode').value=channel.hostMode||'all';$('alertFailureThreshold').value=channel.failureThreshold||3;$('alertChannelName').value=channel.name;$('alertChannelProvider').value=channel.provider;$('alertChannelEnabled').checked=channel.enabled;$('alertChannelSign').checked=channel.sign;$('alertChannelScript').value=channel.script||'';$('alertRepeatSeconds').value=channel.repeatSeconds||0;$('alertTimezone').value=channel.timezone||'Asia/Shanghai';$('alertQuietStart').value=channel.quietStart||'';$('alertQuietEnd').value=channel.quietEnd||'';$('alertChannelTitle').textContent='编辑通道 · '+channel.name;alertMode()}renderAlertHosts(channel?.hostIDs||[]);$('alertDialog').showModal()}
function renderAlertHosts(selected=[]){$('alertHostChoices').innerHTML=alertHosts.map(record=>`<label class="check"><input type="checkbox" name="alertHost" value="${esc(record.draft.id)}" ${selected.includes(record.draft.id)?'checked':''}>${esc((record.current?.domains||record.draft.domains).join('；'))}</label>`).join('')||'<p class="muted">暂无Host</p>';alertHostMode()}
function alertHostMode(){$('alertHostChoices').classList.toggle('hidden',$('alertHostMode').value!=='selected')}
$('alertHostMode').onchange=alertHostMode;
function renderAlerts(){$('alertChannelRows').innerHTML=alertChannels.map(channel=>`<tr><td>${esc(channel.name)}</td><td>${esc({dingtalk:'钉钉',wecom:'企微',feishu:'飞书',custom:'高级自定义'}[channel.provider])}</td><td>${channel.sign?'已启用':'—'}</td><td><span class="badge ${channel.enabled?'good':'warn'}">${channel.enabled?'启用':'停用'}</span><br><span class="muted small">${channel.hostMode==='selected'?'已选 '+(channel.hostIDs||[]).length+' 个 Host':'全部 Host'} · 连续失败 ${channel.failureThreshold||3} 次</span><br><span class="muted small">${channel.repeatSeconds?'故障每 '+channel.repeatSeconds+' 秒提醒':'状态变化时提醒'}${channel.quietStart?'；勿扰 '+esc(channel.quietStart)+'–'+esc(channel.quietEnd):''}</span></td><td><button data-alert-edit="${esc(channel.id)}">编辑</button><button data-alert-test="${esc(channel.id)}">发送测试报警</button><button data-alert-delete="${esc(channel.id)}" class="danger">删除</button></td></tr>`).join('')||'<tr><td colspan="5">暂无报警通道</td></tr>';$('alertChannelRows').querySelectorAll('[data-alert-edit]').forEach(button=>button.onclick=()=>run(()=>editAlert(alertChannels.find(channel=>channel.id===button.dataset.alertEdit))));$('alertChannelRows').querySelectorAll('[data-alert-delete]').forEach(button=>button.onclick=()=>run(async()=>{if(!await confirmAction('删除报警通道','删除后该通道停止接收所有Host的报警。','','删除'))return;await api('alerts/delete',{channel:{id:button.dataset.alertDelete},revision:alertRevision});await showMonitor()}));$('alertChannelRows').querySelectorAll('[data-alert-test]').forEach(button=>button.onclick=()=>run(async()=>{if(!await confirmAction('发送测试报警','这会向该通道发送一条真实消息。测试消息不受勿扰时段影响。','','发送'))return;await api('alerts/test',{channel:{id:button.dataset.alertTest}});toast('机器人已确认接收测试消息')}))}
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

setInterval(()=>{if($('app').classList.contains('hidden')||document.hidden)return;if(!$('hostsPage').classList.contains('hidden'))refreshHosts().catch(()=>{monitorStatuses={};renderHosts()});if(!$('registryPage').classList.contains('hidden'))run(showRegistry);if(!$('monitorPage').classList.contains('hidden')){run(showMonitorMatrix);if($('monitorDetail').open)run(showMonitorHistory)}},30000);
enter().catch(()=>showLogin());
