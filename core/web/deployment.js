async function deploymentRequest(path, method, data) {
  const response = await fetch('/api/deployment/' + path, {
    method,
    credentials: 'same-origin',
    headers: {'Content-Type': 'application/json', 'X-CSRF-Token': session?.csrf || ''},
    body: data === undefined ? undefined : JSON.stringify(data),
  });
  if (!response.ok) throw Error(await response.text());
  return response.status === 202 ? null : response.json();
}

function deploymentPut(path,data) { return deploymentRequest(path,'PUT',data); }

function deploymentField(id) {
  return $('deployment' + id).value.trim();
}

let deploymentState = {};
let deploymentItems = [];
let deploymentMode = 'graph';
let deploymentEditing = '';
let deploymentFocus = '';
let deploymentDetailID = '';
let deploymentCalls = {edges: []};
let deploymentEdgePaths = [];
const deploymentCallColors = {unknown:'#77828b', healthy:'#21834f', warning:'#ac7800', error:'#cd3b39'};

function deploymentCallLevel(edge) {
  if (!edge?.lastAt) return 'unknown';
  if (!edge.lastOK && !edge.lastOk) return 'error';
  return edge.lastFailure >= Math.floor(edge.lastAt/1e9)-300 ? 'warning' : 'healthy';
}

function deploymentCallWidth(edge) {
  return Math.min(10,1+Math.floor((edge?.requestsPerSecond || 0)/10));
}

function deploymentVisibleFailures(edge) {
  const level = deploymentCallLevel(edge);
  if (level === 'healthy' || level === 'unknown') return [];
  return edge.failures?.length ? edge.failures : edge.lastFailureDetail ? [edge.lastFailureDetail] : [];
}

function deploymentCallDetails(title, edges, item) {
  const dialog = $('deploymentCallDialog');
  $('deploymentCallTitle').textContent = title;
  const rounds = (item?.health?.recent || []).slice(-5).reverse();
  const probeDetails = rounds.length ? '<section><h3>最近实例探测</h3><ul>' + rounds.map(round => {
    const status = deploymentHealthStatus({health:round});
    return '<li>' + esc(new Date(round.unixMS).toLocaleString()) + ' · ' + status.healthy + '/' + status.expected + ' 通过</li>';
  }).join('') + '</ul></section>' : '';
  $('deploymentCallResults').innerHTML = probeDetails + (deploymentCalls.unavailable ? '<p>暂时无法读取调用统计。</p>' : '') +
    (deploymentCalls.partial ? '<p>采样未覆盖整个窗口，计数为已观察到的下限。</p>' : '') +
    (edges.map(([from,to,edge]) => '<section class="deployment-call-result"><h3>' + esc(from+' → '+to) + ' <span class="badge '+({healthy:'good',warning:'warn',error:'bad'}[deploymentCallLevel(edge)] || '')+'">'+({healthy:'正常',warning:'已恢复',error:'失败',unknown:'暂无有效结果'}[deploymentCallLevel(edge)])+'</span></h3><p>' +
      (edge ? '最近 5 分钟 <span class="badge good">成功 '+edge.success+'</span> <span class="badge '+(edge.failed ? 'bad' : '')+'">失败 '+edge.failed+'</span> <span class="badge">取消 '+(edge.canceled || 0)+'</span>'+' · 最近 30 秒 '+(edge.requestsPerSecond || 0).toFixed(1)+' 请求/秒' : '暂无调用记录') +
      '</p>' + (edge?.lastFailure && deploymentCallLevel(edge) !== 'healthy' && !deploymentVisibleFailures(edge).length ? '<p>最近一次失败于 '+esc(new Date(edge.lastFailure*1000).toLocaleString())+'，详情未留存。 <button type="button" class="log-field-link" data-log-app="'+esc(from)+'" data-time="'+esc(edge.lastFailure)+'">查看附近日志</button></p>' : '') + deploymentVisibleFailures(edge).map(failure => '<p class="deployment-call-failure"><time>' + esc(new Date(failure.time*1000).toLocaleString()) +
      '</time> · ' + esc([failure.status || '', failure.path, failure.error].filter(Boolean).join(' · ')) +
      ((failure.traceID || failure.traceId) ? '<br>Trace ID <button type="button" class="log-field-link" data-trace="' + esc(failure.traceID || failure.traceId) + '" data-time="' + esc(failure.time) + '"><code>' + esc(failure.traceID || failure.traceId) + '</code></button>' : '') + '</p>').join('') + '</section>').join('') ||
     '<p>最近 5 分钟暂无调用记录。</p>');
  $('deploymentCallResults').querySelectorAll('[data-trace], [data-log-app]').forEach(button => {
    button.onclick=()=>run(()=>{
      dialog.close();
      setApplicationLogFilter('traceid',button.dataset.trace);
      if (button.dataset.logApp) {
        logFieldFilter=null;
        updateLogFieldFilter();
        applicationLogTimeApp=button.dataset.logApp;
      }
      applicationLogTraceTime=Number(button.dataset.time);
      return navigatePage('logs');
    });
  });
  if (!dialog.open) dialog.showModal();
}

let deploymentAlertScope = '';

function deploymentBadges(item) {
  const history = item.release?.error ? '<button type="button" class="deployment-history-badge" data-history-id="' +
    esc(item.id) + '" aria-label="查看 ' + esc(item.id) + ' 上次发布失败详情">发布失败</button>' : '';
  return alertBadge('deployment',item.id) + history;
}

function showDeploymentAlerts(id = '') {
  deploymentAlertScope = id;
  renderDeploymentAlerts();
  $('deploymentAlertsDialog').showModal();
}

function deploymentAlertSummary(id, failures) {
  const item = deploymentItems.find(entry => entry.id === id);
  const release = item?.release;
  const reasons = deploymentAlertDetails[id] || [];
  const collector = id === 'log-collector' && deploymentCollectorUnavailable;
  const count = alertCount('deployment',id);
  const entries = reasons.map(reason => '<li>' + esc(reason) + '</li>');
  if (collector) entries.push('<li><button data-alert-collector>日志采集器无法连接</button></li>');
  for (const edge of failures) {
    const detail = edge.lastFailureDetail;
    entries.push('<li><button data-alert-from="' + esc(edge.from) + '" data-alert-to="' + esc(edge.to) + '">' +
      esc(edge.from + ' → ' + edge.to) + '</button> ' +
      esc([detail?.status,detail?.path,detail?.error].filter(Boolean).join(' · ')) + '</li>');
  }
  const logs = item?.app && count ? '<button data-error-logs="' + esc(id) + '">查看错误日志</button>' : '';
  const nodes = (release?.nodes || []).map(node => node.name || node.id).join('、');
  const history = release?.error ? '<section><h3>上次发布失败</h3><p>' +
    esc([release.started,nodes,release.app?.tag].filter(Boolean).join(' · ')) +
    '</p><pre>' + esc(release.error) + '</pre><button data-versions="' + esc(id) + '">查看发布记录</button></section>' : '';
  return '<section><h3>当前运行告警 · ' + count + '</h3>' +
    (entries.length ? '<ul>' + entries.join('') + '</ul>' : '<p>暂无运行告警</p>') +
    (item?.app && !item.health ? '<p class="muted">暂无该应用的实例探测结果</p>' : '') + logs + '</section>' + history;
}

for (const container of [$('deploymentCards'),$('deploymentApps')]) {
  container.addEventListener('click',event => {
    const button = event.target.closest('[data-alert-group="deployment"],[data-history-id]');
    if (!button) return;
    event.stopPropagation();
    showDeploymentAlerts(button.dataset.alertId || button.dataset.historyId);
  });
}

function renderDeploymentAlerts() {
  const failures = deploymentFailures(deploymentAlertScope);
  $('deploymentAlertsTitle').textContent = deploymentAlertScope ? deploymentAlertScope + ' · 服务详情' : '服务告警明细';
  const applications = Object.entries(deploymentAlertDetails).sort(([a], [b]) => a.localeCompare(b));
  const results = $('deploymentAlertsResults');
  const markup = deploymentAlertScope ? deploymentAlertSummary(deploymentAlertScope,failures) : '<p>' + deploymentOperationalAlerts + ' 项服务告警、' + failures.length + ' 条失败调用</p>' +
    (applications.length || deploymentCollectorUnavailable ? '<ul>' + applications.map(([id, reasons]) =>
      '<li><button type="button" data-alert-app="' + esc(id) + '">' + esc(id) + '</button> · ' + esc(reasons.join('；')) + '</li>'
    ).join('') + (deploymentCollectorUnavailable ? '<li><button type="button" data-alert-collector>日志采集器</button> · 连接不可用</li>' : '') + '</ul>' : '') +
    (failures.length ? '<ul>' + failures.map(edge =>
      '<li><button type="button" data-alert-from="' + esc(edge.from) + '" data-alert-to="' + esc(edge.to) + '">' +
      esc(edge.from + ' → ' + edge.to) + '</button></li>'
    ).join('') + '</ul>' : '');
  if (results.innerHTML === markup) return;
  const focused = results.contains(document.activeElement) ? document.activeElement : null;
  results.innerHTML = markup;
  if (focused) {
    const replacement = [...results.querySelectorAll('button')].find(button =>
      JSON.stringify(button.dataset) === JSON.stringify(focused.dataset));
    (replacement || $('deploymentAlertsDialog').querySelector('header button')).focus();
  }
}

$('deploymentAlertsResults').onclick = event => {
  const button = event.target.closest('button');
  if (!button) return;
  const {alertApp, alertFrom, alertTo} = button.dataset;
  const edge = deploymentCalls.edges.find(entry => entry.from === alertFrom && entry.to === alertTo);
  $('deploymentAlertsDialog').close();
  run(async () => {
    if (button.dataset.versions) {
      const item = deploymentItems.find(entry => entry.id === button.dataset.versions);
      if (!item?.app) throw Error('应用已不可用');
      await openDeploymentItem(item);
      $('deploymentHistory').open = true;
      $('deploymentHistory').scrollIntoView({block:'nearest'});
      return;
    }
    if (button.dataset.errorLogs) {
      applicationLogTimeApp = button.dataset.errorLogs;
      logFieldFilter = null;
      applicationLogTraceTime = 0;
      $('logCollectorDate').value = '';
      $('logCollectorSearch').value = '';
      $('logCollectorTail').checked = false;
      logCollectorLevel = 'error';
      $('logCollectorLevels').querySelectorAll('[data-log-level]').forEach(option =>
        option.setAttribute('aria-pressed',String(option.dataset.logLevel === logCollectorLevel)));
      updateLogFieldFilter();
      await navigatePage('logs');
      return;
    }
    if (button.hasAttribute('data-alert-collector')) {
      await navigatePage('logs');
      $('openLogCollectorSettings').click();
      return;
    }
    await navigatePage('deployment');
    if (alertApp) {
      const item = deploymentItems.find(entry => entry.id === alertApp);
      if (!item) throw Error('应用已不可用');
      showDeploymentAlerts(alertApp);
    } else if (edge) {
      deploymentMode = 'graph';
      $('deploymentSearch').value = '';
      const caller = deploymentItems.find(item => item.id === alertFrom || item.service === alertFrom);
      deploymentFocus = caller?.id || '';
      renderDeploymentView();
      deploymentCallDetails(alertFrom + ' → ' + alertTo, [[alertFrom, alertTo, edge]]);
    }
  });
};

document.querySelector('[data-nav-alert="deployment"]').onclick = () => showDeploymentAlerts();

function deploymentCallFor(items, caller, called) {
  const source = items.find(item => item.id === caller);
  const target = items.find(item => item.id === called);
  return deploymentCalls.edges.find(edge => (edge.from === caller || edge.from === source?.service) &&
    (edge.to === called || edge.to === target?.service));
}

const deploymentTopologyFallbackInterval = 5000;
const deploymentTopologyBadgeInterval = 30000;
let deploymentTopologyStream = null;
let deploymentTopologyLive = false;
let deploymentCallsRequestedAt = -Infinity;
let deploymentCallsPending = false;

function deploymentGraphSignature(edges) {
  return JSON.stringify(edges.map(edge => [
    edge.from, edge.to, deploymentCallLevel(edge), deploymentCallWidth(edge),
  ]));
}

async function refreshDeploymentCalls() {
  if (!session || document.hidden || deploymentCallsPending) return;
  deploymentCallsPending = true;
  deploymentCallsRequestedAt = performance.now();
  const activeSession = session;
  try {
    const result = await api('log-collector/topology', undefined, AbortSignal.timeout(10000));
    if (session !== activeSession || deploymentTopologyLive) return;
    applyDeploymentCalls(result);
  } catch {
    if (session !== activeSession || deploymentTopologyLive) return;
    applyDeploymentCalls({...deploymentCalls, unavailable: true});
  } finally {
    deploymentCallsPending = false;
  }
}

function applyDeploymentCalls(result) {
  const previousSignature = deploymentGraphSignature(deploymentCalls.edges);
  deploymentCalls = {...result, edges: result.edges || []};
  updateDeploymentAlertBadge();
  if ($('app').dataset.page !== 'deployment' || deploymentMode !== 'graph') return;
  if (previousSignature !== deploymentGraphSignature(deploymentCalls.edges)) {
    renderDeploymentView();
  } else {
    // Canvas hit targets retain the latest call details even when their geometry is unchanged.
    for (const link of deploymentEdgePaths) {
      link.edge = deploymentCallFor(deploymentItems, link.caller, link.called);
    }
  }
}

$('deploymentCallClose').onclick = () => $('deploymentCallDialog').close();
function syncDeploymentTopologyStream() {
  const active = session && !document.hidden && $('app').dataset.page === 'deployment';
  if (!active) {
    deploymentTopologyStream?.close();
    deploymentTopologyStream = null;
    deploymentTopologyLive = false;
    return;
  }
  if (deploymentTopologyStream) return;
  deploymentCallsRequestedAt = performance.now();
  const source = new EventSource('/api/log-collector/topology-stream');
  deploymentTopologyStream = source;
  source.addEventListener('topology', event => {
    if (deploymentTopologyStream !== source) return;
    const snapshot = JSON.parse(event.data);
    deploymentTopologyLive = true;
    applyDeploymentCalls(snapshot);
  });
  source.onerror = () => {
    if (deploymentTopologyStream !== source) return;
    deploymentTopologyLive = false;
    if (source.readyState === EventSource.CLOSED) {
      deploymentTopologyStream = null;
    }
    if (performance.now() - deploymentCallsRequestedAt >= deploymentTopologyFallbackInterval - 100) void refreshDeploymentCalls();
  };
}

setInterval(() => {
  const interval = $('app').dataset.page === 'deployment' ? deploymentTopologyFallbackInterval : deploymentTopologyBadgeInterval;
  if (!deploymentTopologyLive && performance.now() - deploymentCallsRequestedAt >= interval - 100) {
    void refreshDeploymentCalls();
  }
  syncDeploymentTopologyStream();
}, deploymentTopologyFallbackInterval);
document.addEventListener('visibilitychange', syncDeploymentTopologyStream);
let deploymentViewRequest=0, deploymentEditRequest=0;
async function showDeployment() {
  const request=++deploymentViewRequest;
  $('deploymentMessage').textContent = '正在读取服务…';
  try {
    const state = await api('deployment?view=cards');
    if (request!==deploymentViewRequest) return;
    deploymentState = state;
  } catch (error) {
    if(request===deploymentViewRequest) $('deploymentMessage').textContent = error.message;
    return;
  }
  const {apps = {}, discover = {}, releases = {}, instanceHealth = {}} = deploymentState;
  const linked = new Set();
  const owners=new Map();
  for(const app of Object.values(apps)){
    const name=app.service||app.id;
    owners.set(name,(owners.get(name)||0)+1);
  }
  deploymentItems = Object.values(apps).map(app => {
    const service = app.service || app.id;
    linked.add(service);
    linked.add(app.id);
    const release = releases[app.id];
    const shared = owners.get(service)>1;
    const stopped = release?.stopped ?? (release?.done && !release.error &&
      release.app?.replicas===0 && !release.nodes?.length && !release.previous?.length && !release.retired?.length && !release.scalePending);
    const endpoints=new Set(release?.endpoints || release?.nodes?.map(node=>node.endpoint) || []);
    const instances = stopped ? [] : (discover[service] || []).filter(node=>!shared || endpoints.has(node.address));
    const snapshot = instanceHealth?.[app.id];
    const health = !stopped && snapshot?.revision === release?.app?.revision ? snapshot : null;
    return {
      id: app.id, label: app.id, service, app, release, instances, health, shared, stopped, history: [],
      count: stopped ? 0 : release?.error && !health ? '—' : Object.hasOwn(discover, service) ? instances.filter(node => node.alive).length :
        app.service ? 0 : (release?.finished || 0),
    };
  });
  for (const [id, instances] of Object.entries(discover)) {
    if (!linked.has(id)) deploymentItems.push({
      id, label: id, instances, history: [], count: instances.filter(node => node.alive).length,
    });
  }
  const collector=deploymentState.collector;
  if (collector?.state && collector.state!=='disabled' && !deploymentItems.some(item=>item.id==='log-collector')) {
    deploymentItems.push({id:'log-collector',label:'log-collector',system:collector,count:collector.state==='running'?1:0,history:collector.history || [],instances:[]});
  }
  $('deploymentCount').textContent = deploymentItems.length;
  deploymentItems.sort((a, b) => Number(Boolean(b.app)) - Number(Boolean(a.app)) || a.label.localeCompare(b.label));
  renderDeploymentView();
  if (!deploymentTopologyStream && !deploymentTopologyLive) void refreshDeploymentCalls();
}

let nodeView='overview', dockerNodes={}, nodeRequest=0, nodeCheck=0;
function displayNodeView(view){
  nodeView=view;
  for(const button of document.querySelectorAll('[data-node-view]')){
    const active=button.dataset.nodeView===view;
    button.classList.toggle('active',active);
    button.setAttribute('aria-pressed',String(active));
  }
  $('nodeOverview').hidden=view!=='overview';
  $('nodeContainers').hidden=view!=='containers';
  $('deploymentNodes').hidden=view!=='capacity';
  $('nodeResourceStatus').hidden=view==='capacity';
  $('nodeScroll').scrollTop=0;
}
for(const button of document.querySelectorAll('[data-node-view]')){
  button.onclick=()=>displayNodeView(button.dataset.nodeView);
}
for(const button of document.querySelectorAll('[data-node-close]')){
  button.onclick=()=>button.closest('dialog').close();
}
function selectDockerNode(id,resources){
  const node=dockerNodes[id];
  selectedDockerNode=id;
  $('chooseNode').value=id;
  ++nodeCheck;
  $('nodeCheckResult').textContent='';
  for(const action of ['checkNode','renameNode','deleteNode'])$(action).disabled=!node;
  for(const button of $('nodePicker').children){
    const active=button.dataset.nodeDetail===id;
    button.classList.toggle('active',active);
    button.setAttribute('aria-current',String(active));
  }
  for(const panel of $('deploymentNodes').children)panel.hidden=panel.dataset.node!==id;
  if(node?.fingerprint==='local-process')for(const id of ['deleteNode','renameNode','checkNode'])$(id).disabled=true;
  $('nodeFacts').innerHTML=node?
    '<code class="text-body">'+esc(node.fingerprint==='local-process'?'本机进程 · 无需 SSH':node.address)+'</code>'+
    (node.cpu?'<span class="text-body-secondary">'+esc(node.cpu)+' 核 · '+(node.memoryKiB/1048576).toFixed(1)+' GiB</span>':''):
    '暂无节点，使用安装节点命令接入。';
  displayNodeView(nodeView);
  return showNodeResources(resources);
}
$('chooseNode').onchange=()=>run(()=>selectDockerNode($('chooseNode').value));
async function showDockerNodes(){
  const request=++nodeRequest;
  const resources=api('deployment/resources').then(data=>({data}),error=>({error}));
  const data=await api('deployment?view=nodes');
  if(request!==nodeRequest)return;
  dockerNodes=data.nodes||{};
  const entries=Object.values(dockerNodes);
  $('chooseNode').replaceChildren(...entries.map(node=>new Option(node.name||node.id,node.id)));
  $('nodePicker').replaceChildren(...entries.map(node=>{
    const button=document.createElement('button');
    button.className='list-group-item list-group-item-action text-truncate flex-shrink-0';
    button.dataset.nodeDetail=node.id;
    button.classList.add('d-flex','align-items-center');
    const label=document.createElement('span');
    label.className='text-truncate flex-grow-1 text-start';
    label.textContent=node.name||node.id;
    button.append(label);
    button.insertAdjacentHTML('beforeend',alertBadge('nodes',node.id));
    button.title=node.address;
    button.onclick=()=>run(()=>selectDockerNode(node.id));
    return button;
  }));
  $('deploymentNodes').replaceChildren(...entries.map(node=>{
    const form=document.createElement('form');
    form.dataset.node=node.id;
    form.className='mt-3';
    form.innerHTML='<div class="row g-3 mb-3">'+
      '<label class="col-12 col-sm-4">可分配 CPU (%)<input class="form-control mt-1" required type="number" min="100" max="500" name="cpu" value="'+esc(node.cpuPercent||150)+'"></label>'+
      '<label class="col-12 col-sm-4">可分配内存 (%)<input class="form-control mt-1" required type="number" min="100" max="200" name="memory" value="'+esc(node.memoryPercent||100)+'"></label></div>'+
      '<button class="btn btn-sm btn-primary">保存配额</button>';
    form.onsubmit=event=>{
      event.preventDefault();
      run(async()=>{
        await deploymentPut('nodes/capacity',{id:node.id,cpuPercent:form.elements.cpu.valueAsNumber,memoryPercent:form.elements.memory.valueAsNumber});
        toast('配额已保存');
      });
    };
    return form;
  }));
  await selectDockerNode(dockerNodes[selectedDockerNode]?selectedDockerNode:entries[0]?.id||'',resources);
}
$('renameNode').onclick=()=>{
  const node=dockerNodes[selectedDockerNode];
  $('deploymentNodeName').value=node.name||node.id;
  $('renameDialog').showModal();
  $('deploymentNodeName').select();
};
$('renameForm').onsubmit=event=>{
  event.preventDefault();
  run(async()=>{
    await deploymentPut('nodes/name',{id:selectedDockerNode,name:$('deploymentNodeName').value.trim()});
    $('renameDialog').close();
    await showDockerNodes();
  });
};
$('deleteNode').onclick=()=>run(async()=>{
  const node=dockerNodes[selectedDockerNode];
  if(!await confirmAction('删除节点','从 Gateway 节点列表移除该节点。','仍有应用依赖时会拒绝删除。',node.name||node.id))return;
  await deploymentRequest('nodes?'+new URLSearchParams({id:node.id}),'DELETE');
  await showDockerNodes();
});
$('checkNode').onclick=async()=>{
  const request=++nodeCheck;
  const status=$('nodeCheckResult');
  $('checkNode').disabled=true;
  status.textContent='验证中…';
  status.removeAttribute('data-error');
  try{
    await api('deployment/nodes/check',{id:selectedDockerNode});
    if(request===nodeCheck)status.textContent='SSH 连接正常，至少一种运行方式可用';
  }catch(error){
    if(request!==nodeCheck)return;
    status.dataset.error='true';
    status.textContent=error.message;
  }finally{
    if(request===nodeCheck)$('checkNode').disabled=false;
  }
};

function deploymentHealthStatus(item) {
  if (!item.health) return null;
  const checked=item.health.checks || [];
  const healthy=checked.filter(check=>check.ok).length;
  const expected=Math.max(item.health.expected,checked.length);
  return {healthy,expected,level:healthy===0?'bad':healthy<expected?'warn':'good'};
}

function deploymentStatus(item) {
  if(item.system)return {running:'运行中',starting:'启动中',unavailable:'不可用'}[item.system.state] || '';
  if (!item.app) return '';
  if (item.stopped) return '已停止';
  if (item.release?.error && !item.health) return '暂无探测结果';
  if (item.release && !item.release.done && !item.release.error) return '发布中';
  if (!item.release) return '草稿';
  const health=deploymentHealthStatus(item);
  if (health) {
    if (health.level==='warn') return '部分实例异常';
    if (health.level==='bad') return '无健康实例';
  }
  return item.count ? '运行中' : '无在线实例';
}

function deploymentProbeLabel(sample) {
  if (sample.level) return {good:'成功',warn:'部分通过',bad:'失败'}[sample.level];
  return (sample.ok ?? sample.oK) ? '成功' : '失败';
}
function deploymentDots(item) {
  const samples = item.health?.recent?.length ?
    item.health.recent.slice(-5).map(round => ({
      level:deploymentHealthStatus({health:round}).level,
      time:new Date(round.unixMS).toLocaleString(),
    })) : item.history.slice(0,5);
  return '<button type="button" class="deployment-dots" data-call-status="' + esc(item.id) + '" aria-label="查看调用和监控状态：' +
    esc(samples.length ? samples.map(deploymentProbeLabel).join('、') : '暂无监控记录') + '">' +
    Array.from({length:5}, (_, i) => {
      const sample = samples[i];
      const result = sample ? (sample.level || ((sample.ok ?? sample.oK) ? 'ok' : 'fail')) : 'unknown';
      return '<span class="deployment-dot" data-result="' + result + '" aria-hidden="true" title="' +
        esc(sample ? deploymentProbeLabel(sample) + ' ' + sample.time : '暂无记录') + '"></span>';
    }).join('') + '</button>';
}

function renderDeploymentView() {
  const search = deploymentField('Search').toLowerCase();
  const items = deploymentItems.filter(item => (item.label + ' ' + item.id).toLowerCase().includes(search));
  const graph = deploymentMode === 'graph';
  $('deploymentGraphMode').setAttribute('aria-pressed', String(graph));
  $('deploymentListMode').setAttribute('aria-pressed', String(!graph));
  $('deploymentGraph').hidden = !graph;
  $('deploymentList').hidden = graph;
  $('deploymentZoomControl').hidden = !graph;
  $('deploymentFullscreen').hidden = !graph && document.fullscreenElement !== $('deploymentPage');
  const count = items.length;
  $('deploymentMessage').textContent = deploymentState.discoverError ||
    (count ? count + ' 个服务' : search ? '没有匹配的服务' : '暂无服务');
  if (graph) {
    const connections = deploymentConnections(items);
    const layers = deploymentLayers(items, connections);
    const maxColumns = layers.length || 4;
    const columns = Array.from({length:maxColumns},()=>[]);
    const positionById = new Map();
    for (const [column,layer] of layers.entries()) {
      layer.slice(1).forEach((id,row) => positionById.set(id,[column,row]));
    }
    const overflow = [];
    for (const item of items) {
      const position = positionById.get(item.id) || positionById.get(item.service);
      if (position) columns[position[0]].push([position[1],item]);
      else overflow.push(item);
    }
    columns.forEach(items => items.sort((a,b)=>a[0]-b[0]));
    let remainingStart = Math.max(0,...columns.map(items=>items.length));
    for (const [i,item] of overflow.entries()) columns[i%maxColumns].push([remainingStart+Math.floor(i/maxColumns),item]);
    const rows = [];
    columns.forEach((entries, column) => entries.forEach(([row, item], index) => {
      const rowIndex = (positionById.has(item.id) || positionById.has(item.service)) ? index : row;
      rows[rowIndex] ||= Array(maxColumns).fill('<span aria-hidden="true"></span>');
      const health=deploymentHealthStatus(item);
      const calls=connections.filter(([a,b]) => a===item.id || b===item.id)
        .map(([a,b]) => deploymentCallLevel(deploymentCallFor(items,a,b)));
      const callLevel=calls.includes('error') ? 'error' : calls.includes('warning') ? 'warning' : '';
      rows[rowIndex][column] =
      '<article class="deployment-card" data-col="' + column + '" data-card="' + esc(item.id) + '" data-muted="' + !deploymentRelated(item,connections) +
      '" data-selected="' + (deploymentFocus===item.id) + '" data-call-level="' + callLevel + '"><button type="button" class="deployment-card-hit" aria-label="查看 ' +
      esc(item.label) + ' 的调用关系" aria-pressed="' + (deploymentFocus===item.id) + '" data-focus="' + esc(item.id) +
      '"></button><div class="deployment-card-top"><strong>' + esc(item.label) + '</strong>' + deploymentBadges(item) + '<span class="deployment-count" data-offline="' +
      !item.count + '" data-health="' + (health?.level || (item.count==='—' ? 'unknown' : '')) + '" title="' +
      (health ? '探测通过 '+health.healthy+'/'+health.expected : item.stopped ? '已停止' : item.count==='—' ? '暂无探测结果' : '在线实例') + '">' + (health?.healthy ?? item.count) + '</span></div><div class="deployment-card-foot">' +
      deploymentDots(item) + '<button class="deployment-card-action' + (item.app?' primary':'') +
      '" type="button" data-item="' + esc(item.id) + '">' + (item.app||item.system?'编辑':'查看') + '</button></div></article>';
    }));
    $('deploymentCards').innerHTML = rows.map(row =>
      '<div class="deployment-card-row">' + row.join('') + '</div>').join('');
    $('deploymentCards').querySelectorAll('[data-focus]').forEach(button => {
      button.onclick = () => {
        deploymentFocus = deploymentFocus === button.dataset.focus ? '' : button.dataset.focus;
        renderDeploymentView();
        $('deploymentCards').querySelector('[data-focus="' + CSS.escape(button.dataset.focus) + '"]')?.focus();
      };
    });
    requestAnimationFrame(() => drawDeploymentEdges(items));
  } else {
    $('deploymentApps').innerHTML = items.map(item =>
      '<tr><td>' + esc(item.label) + deploymentBadges(item) + '</td><td>' + item.count + '</td><td>' + deploymentDots(item) +
      '</td><td>' + esc(deploymentStatus(item)) + '</td><td><button class="' + (item.app ? 'primary' : '') + '" type="button" data-item="' +
      esc(item.id) + '">' + (item.app || item.system ? '编辑' : '查看') + '</button></td></tr>').join('');
  }
  (graph ? $('deploymentCards') : $('deploymentApps')).querySelectorAll('[data-call-status]').forEach(button => {
    button.onclick = () => {
      const id = button.dataset.callStatus;
      deploymentCallDetails(id, deploymentConnections(deploymentItems)
        .filter(([from,to]) => from === id || to === id)
        .map(([from,to]) => [from,to,deploymentCallFor(deploymentItems,from,to)]),
        deploymentItems.find(item => item.id === id));
    };
  });
  (graph ? $('deploymentCards') : $('deploymentApps')).querySelectorAll('[data-item]').forEach(button => {
    button.onclick = () => run(() => openDeploymentItem(items.find(item => item.id === button.dataset.item)));
  });
}

function drawDeploymentEdges(items) {
  if ($('deploymentGraph').hidden) return;
  const canvas = $('deploymentEdges');
  const bounds = canvas.getBoundingClientRect();
  if (!bounds.width || !bounds.height) return;
  const pixelRatio = window.devicePixelRatio || 1;
  canvas.width = Math.ceil(bounds.width * pixelRatio);
  canvas.height = Math.ceil(bounds.height * pixelRatio);
  const context = canvas.getContext('2d');
  if (!context) return;
  context.scale(canvas.width / bounds.width, canvas.height / bounds.height);
  context.strokeStyle = '#456eaa';
  context.fillStyle = '#456eaa';
  context.lineWidth = 1.5;
  const cards = new Map(Array.from($('deploymentCards').querySelectorAll('[data-card]')).map(card => [card.dataset.card,{
    bounds:card.getBoundingClientRect(), column:Number(card.dataset.col),
  }]));
  const sides = new Map();
  const connections = deploymentConnections(items).flatMap(([caller, called]) => {
    const source = cards.get(caller), target = cards.get(called);
    if (!source || !target) return [];
    const outgoing = Math.sign(target.column-source.column) || 1;
    const incoming = source.column === target.column ? 1 : -outgoing;
    const link = {caller, called, edge:deploymentCallFor(items, caller, called)};
    const addPort = (id, card, side, opposite) => {
      const key = id+'\n'+side;
      const port = {side, bounds:card.bounds, opposite:opposite.bounds};
      if (!sides.has(key)) sides.set(key, []);
      sides.get(key).push(port);
      return port;
    };
    link.source = addPort(caller, source, outgoing, target);
    link.target = addPort(called, target, incoming, source);
    return [link];
  });
  for (const ports of sides.values()) {
    ports.sort((a,b) => a.opposite.top-b.opposite.top || a.opposite.left-b.opposite.left);
    ports.forEach((port,index) => {
      port.x=(port.side > 0 ? port.bounds.right : port.bounds.left)-bounds.left;
      port.y=port.bounds.top-bounds.top + port.bounds.height*(.14+.72*(index+1)/(ports.length+1));
    });
  }
  const priority = link => {
    if (deploymentFocus && link.caller !== deploymentFocus && link.called !== deploymentFocus) return -1;
    return ['unknown','healthy','warning','error'].indexOf(deploymentCallLevel(link.edge));
  };
  deploymentEdgePaths = [];
  for (const {caller, called, edge, source, target} of connections.sort((a,b)=>priority(a)-priority(b))) {
    const highlighted = !deploymentFocus || caller === deploymentFocus || called === deploymentFocus;
    const level=deploymentCallLevel(edge);
    context.globalAlpha = highlighted ? (deploymentFocus || level==='warning' || level==='error' ? .95 : .5) : .055;
    context.lineWidth = deploymentCallWidth(edge);
    context.strokeStyle = deploymentCallColors[level];
    context.fillStyle = context.strokeStyle;
    const {x,y,side:direction} = source;
    const {x:a,y:b,side:targetSide} = target;
    const bend = Math.max(32,Math.abs(a-x)*.45);
    const path = new Path2D();
    path.moveTo(x,y);
    path.bezierCurveTo(x+direction*bend,y,a+targetSide*bend,b,a,b);
    context.stroke(path);
    deploymentEdgePaths.push({path, caller, called, edge});
    context.beginPath();
    context.moveTo(a,b);
    context.lineTo(a+targetSide*7,b-3.5);
    context.lineTo(a+targetSide*7,b+3.5);
    context.fill();
  }
}

function deploymentConnections(items) {
  const connections = new Map();
  const locate = name => (items.find(item=>item.id===name) || items.find(item=>!item.shared && item.service===name))?.id;
  const put = (from,to,kind) => {
    const caller = locate(from), called = locate(to);
    if (caller && called && caller !== called) connections.set(caller+'\n'+called,[caller,called,kind]);
  };
  for (const [target, callers] of Object.entries(deploymentState.relations || {})) {
    for (const caller of Object.keys(callers || {})) put(caller, target, 'reference');
  }
  for (const item of items) {
    for (const caller of Object.keys(item.app?.callers || deploymentState.relations?.[item.id] || {})) {
      put(caller,item.id,item.app ? 'token' : 'reference');
    }
  }
  for (const edge of deploymentCalls.edges) put(edge.from, edge.to, 'observed');
  return [...connections.values()];
}

function deploymentLayers(items, edges) {
  const outgoing = new Map();
  for (const [from,to] of edges) {
    if (!outgoing.has(from)) outgoing.set(from, new Set());
    if (!outgoing.has(to)) outgoing.set(to, new Set());
    outgoing.get(from).add(to);
  }
  const reachable = new Map();
  for (const id of outgoing.keys()) {
    const seen = new Set([id]);
    for (const current of seen) {
      for (const next of outgoing.get(current)) seen.add(next);
    }
    reachable.set(id, seen);
  }
  const component = new Map();
  const members = new Map();
  for (const [id, targets] of reachable) {
    if (component.has(id)) continue;
    const peers = [...targets].filter(target => reachable.get(target).has(id));
    members.set(id, peers);
    for (const peer of peers) component.set(peer, id);
  }
  const incoming = new Map([...members.keys()].map(id => [id, new Set()]));
  for (const [from,to] of edges) {
    const source = component.get(from), target = component.get(to);
    if (source !== target) incoming.get(target).add(source);
  }
  const waiting = new Set(members.keys());
  const layers = [];
  while (waiting.size) {
    const ready = [...waiting].filter(id => ![...incoming.get(id)].some(from => waiting.has(from)));
    layers.push(['', ...ready.flatMap(id => members.get(id))]);
    ready.forEach(id => waiting.delete(id));
  }
  return layers;
}

function deploymentRelated(item,connections) {
  return !deploymentFocus || item.id === deploymentFocus ||
    connections.some(([a,b]) => a===deploymentFocus && b===item.id || b===deploymentFocus && a===item.id);
}

function deploymentCallerChecks(container, own, selected) {
  $(container).replaceChildren(...deploymentItems.filter(item => item.id !== own).map(item => {
    const label = document.createElement('label');
    const checkbox = document.createElement('input');
    checkbox.type = 'checkbox';
    checkbox.value = item.id;
    checkbox.checked = selected.has(item.id);
    label.append(checkbox,document.createTextNode(item.label));
    return label;
  }));
}

function checkedDeploymentCallers(container, levels = {}) {
  return Object.fromEntries(Array.from($(container).querySelectorAll('input:checked'),
    checkbox => [checkbox.value, levels[checkbox.value] ?? 1]));
}

function deploymentNodeLogPath(app) {
  return '/home/docker/.gateway-deployment/' + app + '/logs';
}

function deploymentInstanceDetails(item) {
  const release = item?.release;
  const instances = item?.instances || [];
  const nodes = release?.nodes || [];
  const planned = (item?.app?.nodes || []).map(id => deploymentState.nodes?.[id] || {id});
  const placements = nodes.length ? nodes : planned;
  return '<h3>节点与服务实例</h3>' +
    (placements.length ? '<p>部署节点：' + placements.map(node => esc(node.name || node.id) +
      (node.address ? ' · ' + esc(node.address) : '')).join('；') + '</p>' : '') +
    (release?.app?.revision && nodes.length ? '<ul>'+nodes.map(node => {
      const instance=node.instanceID || node.instanceId;
      const base='/home/docker/.gateway-deployment/'+release.app.id+(instance?'/'+instance:'');
      const name=instance?release.app.id+'-'+instance:'gateway-'+release.app.id;
      return '<li><strong>'+esc(name)+'</strong> · '+esc(node.name||node.id)+
        (node.endpoint?' · '+esc(node.endpoint):'')+'<br>运行目录 <code>'+esc(base+'/'+release.app.revision)+
        '</code><br>日志目录 <code>'+esc(base+'/logs')+'</code></li>';
    }).join('')+'</ul>' : '') +
    (item?.health?.checks?.length ? '<p>实例探测</p><ul>' + item.health.checks.map(check=>'<li>'+esc(check.address)+' · '+(check.ok?'通过':'异常')+'</li>').join('')+'</ul>' : '') +
    (instances.length ? '<ul>' + instances.map(node => '<li>' + esc(node.address) + ' · ' +
      (node.alive ? '在线' : '离线') + '</li>').join('') + '</ul>' : '<p class="muted">暂无已注册实例</p>');
}

async function openDeploymentItem(item) {
  if(item?.system){run(async()=>{await navigatePage('logs');$('openLogCollectorSettings').click();});return;}
  if (!item?.app) {
    deploymentDetailID = item.id;
    const callers = new Set(deploymentConnections(deploymentItems).filter(([,target]) => target === item.id).map(([caller]) => caller));
    deploymentCallerChecks('deploymentUnmanagedCallers',item.id,callers);
    $('deploymentDetailTitle').textContent = item.label;
    $('deploymentDetail').innerHTML = deploymentInstanceDetails(item);
    $('deploymentDetailDialog').showModal();
    return;
  }
  const request=++deploymentEditRequest;
  const state=deploymentState;
  const details=await api('deployment?'+new URLSearchParams({view:'edit',id:item.id}));
  if(request!==deploymentEditRequest || state!==deploymentState || $('app').dataset.page!=='deployment')return;
  // Older members may still return the full deployment during a rolling update.
  const app=details.app || details.apps?.[item.id];
  if(!app)throw Error('应用已不可用');
  const release=details.app ? details.release : details.releases?.[item.id];
  if((release?.app?.revision||'')!==(item.release?.app?.revision||'')){
    await showDeployment();
    throw Error('部署已变更，列表已刷新，请重新打开');
  }
  state.apps[item.id]=item.app=app;
  state.releases[item.id]=item.release=release;
  state.versions ||= {};
  state.versions[item.id]=details.app ? details.versions : details.versions?.[item.id];
  openDeploymentApp(app);
}

let deploymentFiles = new Map();
let deploymentActiveFile;
let deploymentEnvTemplate = false;
const deploymentEnvExample = `# service:
#   Listen: ":8080"  # 需要固定监听端口时启用
#   MaxUploadSize: 10485760  # 上传大小上限，10 MiB
#   SessionRedis: default  # 多实例共享 Session
#   NoLogInput: true  # 请求体有敏感内容时启用
#   NoLogOutput: true  # 响应体有敏感内容时启用
# 文档 https://github.com/api-go/service/
#
# log:
#   Sensitive: "phone,password,secret,token,accessToken,authorization,idCard"  # 默认脱敏字段加业务字段
# 文档 https://github.com/api-go/log/
#
# redis:
#   default: "redis://127.0.0.1:6379/0"  # 换成实际连接地址
# 文档 https://github.com/api-go/redis/
#
# db:
#   default: "mysql://app@127.0.0.1:3306/app"  # 换成应用账号、地址和库名
# 文档 https://github.com/api-go/db/
`;

function renderDeploymentTargetChoices(ids) {
  const choices = $('deploymentTargetChoices');
  choices.hidden = true;
  $('deploymentTargets').setAttribute('aria-expanded', 'false');
  choices.replaceChildren();
  const nodes = Object.values(deploymentState.nodes || {});
  const direct=$('deploymentDirect').checked; if (!nodes.length) choices.textContent = '暂无宿主机';
  for (const node of nodes) {
    const label = document.createElement('label');
    const box = document.createElement('input');
    if(!direct&&node.fingerprint==='local-process')continue;
    box.type = direct?'radio':'checkbox';
    box.name='deploymentHostChoice';
    box.value = node.id;
    box.checked = ids.includes(node.id);
    box.onchange = () => {
      $('deploymentTargets').value = [...choices.querySelectorAll('input:checked')].map(input => input.value).join(', ');
    };
    label.append(box, document.createTextNode(node.name || node.id));
    choices.append(label);
  }
}

$('deploymentTargets').onclick = () => {
  const choices = $('deploymentTargetChoices');
  choices.hidden = !choices.hidden;
  $('deploymentTargets').setAttribute('aria-expanded', String(!choices.hidden));
};
$('deploymentTargets').onkeydown = event => {
  if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault();
    $('deploymentTargets').click();
  }
};

function renderDeploymentFiles() {
  const list = $('deploymentFileList');
  list.replaceChildren();
  for (const name of deploymentFiles.keys()) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = name;
    button.setAttribute('aria-pressed', String(name === deploymentActiveFile));
    button.onclick = () => { deploymentActiveFile = name; renderDeploymentFiles(); };
    list.append(button);
  }
  $('deploymentRemoveFile').disabled = !deploymentActiveFile;
  const extension=(deploymentActiveFile||'').split('.').pop().toLowerCase();
  const languages=new Map([['js','javascript'],['mjs','javascript'],['cjs','javascript'],['json','json'],['yml','yaml'],['yaml','yaml'],['sh','shell'],['bash','shell']]);
  codeInput($('deploymentFileContent'),languages.get(extension)||'plain');
  $('deploymentFileContent').disabled = !deploymentActiveFile;
  $('deploymentFileContent').value = deploymentFiles.get(deploymentActiveFile) ?? '';
  $('deploymentFileContent').setAttribute('aria-label', deploymentActiveFile || '配置文件内容');
}
$('deploymentFileContent').oninput = () => {
  if (!deploymentActiveFile) return;
  if (deploymentActiveFile === 'env.yaml') deploymentEnvTemplate = false;
  deploymentFiles.set(deploymentActiveFile, $('deploymentFileContent').value);
};
$('deploymentFileContent').onkeydown = event => {
  if (event.key !== 'Tab' || event.shiftKey || !/\.ya?ml$/i.test(deploymentActiveFile || '')) return;
  event.preventDefault();
  const editor = event.currentTarget;
  editor.setRangeText('  ', editor.selectionStart, editor.selectionEnd, 'end');
  editor.dispatchEvent(new Event('input', {bubbles:true}));
};
$('deploymentRemoveFile').onclick = async () => {
  const name = deploymentActiveFile;
  if (!name || !await confirmAction('删除配置文件', '保存并发布后实例将移除此文件。', name, '删除')) return;
  if (name === 'env.yaml') deploymentEnvTemplate = false;
  deploymentFiles.delete(name);
  deploymentActiveFile = deploymentFiles.keys().next().value;
  renderDeploymentFiles();
};
$('deploymentAddFile').onclick = () => {
  $('deploymentFileCreate').hidden = false;
  $('deploymentNewFileName').value = '';
  $('deploymentNewFileName').focus();
};
$('deploymentConfirmFile').onclick = () => {
  const path = $('deploymentNewFileName').value.trim();
  if (!path || path.split('/').some(part => !part || part === '.' || part === '..') || /[:\\]/.test(path)) {
    $('deploymentAppError').textContent = '请输入相对文件路径，例如 config/settings.yaml';
    return;
  }
  if (!deploymentFiles.has(path)) deploymentFiles.set(path, '');
  deploymentActiveFile = path;
  $('deploymentAppError').textContent = '';
  $('deploymentFileCreate').hidden = true;
  renderDeploymentFiles();
};

function quoteDeploymentArg(arg) {
  return /^[a-zA-Z0-9_./:@%+=,-]+$/.test(arg) ? arg : "'" + arg.replaceAll("'", "'\\''") + "'";
}

// Parse argv without running a shell or performing expansion.
function parseDeploymentCommand(input) {
  const args = [];
  let word = '', quote = '', started = false;
  for (let i = 0; i < input.length; i++) {
    const char = input[i];
    if (char === quote) {
      quote = '';
    } else if (char === '\\' && (!quote || quote === '"')) {
      if (i + 1 === input.length) throw Error('启动命令最后的反斜杠缺少转义字符');
      const next = input[++i];
      word += quote && !['"', '\\', '$', '`'].includes(next) ? '\\' + next : next;
    } else if (!quote && (char === '"' || char === "'")) {
      quote = char;
    } else if (!quote && /\s/.test(char)) {
      if (started) args.push(word);
      word = '';
      started = false;
      continue;
    } else {
      word += char;
    }
    started = true;
  }
  if (quote) throw Error('启动命令有未闭合的引号');
  if (started) args.push(word);
  return args;
}

$("deploymentHealthProtocol").onchange = updateDeploymentHealthFields;
function updateDeploymentHealthFields() {
  const tcp = deploymentField('HealthProtocol') === 'tcp';
  $('deploymentHealth').disabled = tcp;
  $('deploymentHealth').placeholder = tcp ? 'PING / PONG' : '/healthz';
}

function updateDeploymentRuntime(){
 const local=$('deploymentDirect').checked;
 $('processHint').hidden=!local;
 $('dockerImageField').hidden=local;
 $('deploymentImage').disabled=local;
 $('deploymentImage').required=!local;
 $('deploymentTargets').disabled=false;
 $('deploymentCommand').placeholder=local?'./server':'/app/server';
}
$('deploymentDirect').onchange=()=>{
 updateDeploymentRuntime();
 const local=$('deploymentDirect').checked;
 $('deploymentTargets').value=local?'gw-local':'';
 renderDeploymentTargetChoices(local?['gw-local']:[]);
 if(local){$('deploymentReplicas').value=1;$('deploymentMaxReplicas').value=1}
};
function openDeploymentApp(app = {}) {
  $('deploymentDirect').checked=app.image==='process';
  updateDeploymentRuntime();
  deploymentEditing = app.id || '';
  $('deploymentDelete').hidden = !deploymentEditing;
  $('deploymentDelete').dataset.revision = deploymentState.releases?.[deploymentEditing]?.app?.revision || '';
  const values = {
    AppID: app.id, Image: app.image==="process"?"":app.image, Tag: app.tag, Replicas: app.replicas ?? 1,
    MaxReplicas: app.maxReplicas || app.replicas || (app.id ? 0 : 1), Concurrency: app.concurrency || 0,
    StartTimeout: app.startTimeout || 60, DrainTimeout: app.drainTimeout || 30,
    CPUMilli: app.id ? app.cpuMilli ?? 0 : 1000, MemoryMiB: app.id ? app.memoryMiB ?? 0 : 2048,
    Targets: (app.nodes || []).join(', '), Health: app.healthURL,
    HealthProtocol: app.healthProtocol || 'http', HealthPort: app.healthPort || '',
    Ports: (app.ports || []).map(port => port.container ? port.host + ':' + port.container : String(port.host)).join(', '),
    Command: (app.command || []).map(quoteDeploymentArg).join(' '),
  };
  Object.entries(values).forEach(([id,value]) => {$('deployment'+id).value = value ?? '';});
  updateDeploymentHealthFields();
  $('deploymentAppID').readOnly = Boolean(app.id);
  $('deploymentReplicas').dataset.last = $('deploymentReplicas').value;
  renderDeploymentTargetChoices(app.nodes || []);
  const rule = app.logAlert || {};
  $('deploymentLogEnabled').checked = !rule.disabled;
  $('deploymentLogInterval').value = rule.interval || 60;
  $('deploymentLogErrors').value = rule.errors || 1;
  $('deploymentLogFailures').value = rule.failures || 3;
  $('deploymentLogRecoveries').value = rule.recoveries || 2;
  $('deploymentLogChannel').replaceChildren(new Option('仅展示',''),...(rule.channel ? [new Option(rule.channel,rule.channel)] : []));
  $('deploymentLogChannel').value = rule.channel || '';
  api('alerts').then(result => {
    $('deploymentLogChannel').replaceChildren(new Option('仅展示',''),...result.channels.map(channel=>new Option(channel.name,channel.id)));
    $('deploymentLogChannel').value = rule.channel || '';
  }).catch(error=>toast(error.message));
  $('deploymentHistory').open = false;
  $('deploymentFileCreate').hidden = true;
  const files = app.files || {};
  deploymentEnvTemplate = app.envTemplate || !Object.hasOwn(files, 'env.yaml');
  const env = files['env.yaml'];
  const sampleOnly = app.envTemplate && env?.split('\n').every(line => !line.trim() || line.trimStart().startsWith('#'));
  deploymentFiles = new Map([['env.yaml', sampleOnly ? deploymentEnvExample : env ?? deploymentEnvExample]]);
  for (const [name, content] of Object.entries(files)) {
    if (name !== 'env.yaml') deploymentFiles.set(name, content);
  }
  deploymentActiveFile = 'env.yaml';
  renderDeploymentFiles();
  deploymentCallerChecks('deploymentCallers',app.id,new Set(Object.keys(app.callers || {})));
  $('deploymentAppError').textContent = '';
  $('deploymentAppTitle').textContent = app.id ? '编辑 ' + app.id : '新建应用';
  $('deploymentAppInstances').innerHTML = app.id ? deploymentInstanceDetails(deploymentItems.find(item => item.id === app.id)) : '';
  renderDeploymentVersions(app.id);
  $('deploymentAppDialog').showModal();
}

$('deploymentGraphMode').onclick = () => {deploymentMode='graph';renderDeploymentView();};
$('deploymentListMode').onclick = () => {deploymentMode='list';renderDeploymentView();};
$('deploymentFullscreen').onclick = () => run(async () => {
  if (document.fullscreenElement === $('deploymentPage')) {
    await document.exitFullscreen();
  } else {
    await $('deploymentPage').requestFullscreen();
  }
});
document.addEventListener('fullscreenchange', () => {
  const fullscreen=document.fullscreenElement === $('deploymentPage');
  $('deploymentFullscreen').setAttribute('aria-pressed', String(fullscreen));
  $('deploymentFullscreen').textContent=fullscreen ? '退出全屏' : '全屏';
  if (fullscreen || !$('deploymentPage').classList.contains('hidden')) renderDeploymentView();
});
$('deploymentSearch').oninput = renderDeploymentView;
$('deploymentNew').onclick = () => {deploymentEditRequest++;openDeploymentApp();};
$('deploymentOpenArtifact').onclick = () => {
  const appID = $('deploymentAppID');
  if (!deploymentField('AppID')) {
    appID.focus();
    appID.reportValidity();
    return;
  }
  const dialog = $('deploymentArtifactDialog');
  dialog.dataset.app = deploymentField('AppID');
  $('deploymentArtifactTitle').textContent = '上传代码包 · ' + dialog.dataset.app;
  $('deploymentArtifactTag').value = deploymentField('Tag');
  const picker=$('deploymentPackage'), upload=$('deploymentArtifactFile');
  picker.replaceChildren(new Option('上传新 ZIP',''));
  upload.value=''; upload.disabled=false;
  picker.onchange=()=>{upload.disabled=!!picker.value;if(picker.value)$('deploymentArtifactTag').value=JSON.parse(picker.value).tag};
  api('deployment/versions?packages=1').then(data=>{for(const v of data.packages)picker.add(new Option(v.app+' / '+v.tag+' · '+v.chunks[0].slice(0,10),JSON.stringify(v)))}).catch(()=>{$('deploymentArtifactStatus').textContent='包列表不可用，仍可上传'});
  $('deploymentArtifactStatus').textContent = '';
  dialog.showModal();
};
$('deploymentRelationsForm').onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const callers = checkedDeploymentCallers('deploymentUnmanagedCallers');
    await deploymentPut('relations', {id:deploymentDetailID,callers});
    $('deploymentDetailDialog').close();
    await showDeployment();
  });
};
document.querySelectorAll('[data-close-deployment]').forEach(button => button.onclick = () => button.closest('dialog').close());
const deploymentLayoutObserver = new ResizeObserver(() => {
  if ($('deploymentPage').classList.contains('hidden') || $('deploymentGraph').hidden) return;
  const visible = new Set(Array.from($('deploymentCards').querySelectorAll('[data-card]'), card => card.dataset.card));
  requestAnimationFrame(() => drawDeploymentEdges(deploymentItems.filter(item => visible.has(item.id))));
});
deploymentLayoutObserver.observe($('deploymentStage'));
deploymentLayoutObserver.observe($('deploymentCards'));
function renderDeploymentVersions(id) {
  const versions = [...(deploymentState.versions?.[id] || [])].reverse().slice(0,10);
  $('deploymentVersions').innerHTML = versions.length ? versions.map((version,index) => {
    const started = version.started && version.started.slice(0,4)!=='0001' ? new Date(version.started).toLocaleString() : '—';
    const status = version.error ? '失败' : version.done ? '已发布' : '发布中';
    return '<tr><td>' + esc(version.tag || version.image || version.revision) + '</td><td>' +
      esc(started) + '</td><td>' + status + (version.error ? '<br>' + esc(version.error) : '') + '</td><td>' +
      (index && version.done && version.revision ? '<button type="button" data-rollback="' + esc(version.revision) + '">回滚</button>' : '—') +
      '</td></tr>';
  }).join('') : '<tr><td colspan="4">暂无版本</td></tr>';
  $('deploymentVersions').querySelectorAll('[data-rollback]').forEach(button => {
    button.onclick = () => run(async () => {
      if (!await confirmAction('回滚应用','将重新发布所选版本的配置和制品。','',id)) return;
      await api('deployment/publish',{id,rollback:button.dataset.rollback});
      $('deploymentAppDialog').close();
      await showDeployment();
    });
  });
}

const deploymentZoomInput=$('deploymentZoom');
const deploymentViewport=$('deploymentGraph');
function setDeploymentZoom(value) {
  const zoom=Math.max(Number(deploymentZoomInput.min),Math.min(Number(deploymentZoomInput.max),Math.round(value/5)*5));
  if ($('deploymentStage').dataset.zoom === String(zoom)) return;
  deploymentZoomInput.value=zoom;
  $('deploymentZoomValue').textContent=zoom+'%';
  $('deploymentStage').dataset.zoom=zoom;
  renderDeploymentView();
}
deploymentZoomInput.oninput=event=>setDeploymentZoom(Number(event.target.value));
document.addEventListener('keydown',event=>{
  if ($('app').dataset.page!=='deployment' || deploymentViewport.hidden ||
    document.querySelector('dialog[open]') || event.ctrlKey || event.metaKey || event.altKey ||
    event.target.closest('input,textarea,select,[contenteditable]')) return;
  const step=event.key==='-' ? -5 : ['=','+'].includes(event.key) ? 5 : 0;
  if (!step) return;
  event.preventDefault();
  setDeploymentZoom(Number(deploymentZoomInput.value)+step);
});
deploymentViewport.addEventListener('wheel',event=>{
  if (!event.ctrlKey) return;
  event.preventDefault();
  setDeploymentZoom(Number(deploymentZoomInput.value)+(event.deltaY<0 ? 5 : -5));
},{passive:false});
let deploymentPinch;
function deploymentTouchDistance(touches) {
  return Math.hypot(touches[0].clientX-touches[1].clientX,touches[0].clientY-touches[1].clientY);
}
deploymentViewport.addEventListener('touchstart',event=>{
  if (event.touches.length!==2) return;
  deploymentPinch={distance:deploymentTouchDistance(event.touches), zoom:Number(deploymentZoomInput.value)};
},{passive:true});
deploymentViewport.addEventListener('touchmove',event=>{
  if (event.touches.length!==2 || !deploymentPinch?.distance) return;
  if (event.cancelable) event.preventDefault();
  setDeploymentZoom(deploymentPinch.zoom*deploymentTouchDistance(event.touches)/deploymentPinch.distance);
},{passive:false});
for (const event of ['touchend','touchcancel']) {
  deploymentViewport.addEventListener(event,()=>{deploymentPinch=null;});
}
$('deploymentRefreshNodes').onclick = () => run(showDockerNodes);
$('installDialog').onclose=()=>{$('deploymentInstall').textContent=''};
$('deploymentCopyInstall').onclick = () => run(async () => {
  const result = await api('deployment/nodes/install', {});
  const command = $('deploymentInstall');
  command.textContent = result.install;
  $('installStatus').textContent='请复制命令到目标节点执行。';
  $('installDialog').showModal();
  try{
    await copyText(result.install);
    $('installStatus').textContent='安装命令已复制。';
  }catch{command.focus()}
});
$('deploymentReplicas').oninput = () => {
  const minimum = $('deploymentReplicas');
  const maximum = $('deploymentMaxReplicas');
  if (minimum.value === '0' || maximum.value === minimum.dataset.last) maximum.value = minimum.value;
  minimum.dataset.last = minimum.value;
};
$('deploymentDelete').onclick = () => run(async () => {
  const id = deploymentEditing;
  const button = $('deploymentDelete');
  const revision = button.dataset.revision;
  if (!id || button.disabled || $('deploymentPublish').disabled) return;
  const release = deploymentState.releases?.[id];
  const error = $('deploymentAppError');
  error.textContent = '';
  const fail = message => {
    error.textContent = message;
    error.scrollIntoView({block:'nearest'});
  };
  if (release?.scalePending || (release?.app?.revision && !release.done && !release.error)) {
    return fail('发布或扩缩容尚未完成，请稍后刷新重试');
  }
  if (!release?.error && (deploymentState.apps[id]?.replicas || release?.nodes?.length ||
      release?.previous?.length || release?.retired?.length)) {
    return fail('请先将最少和最多实例数均设为 0，保存并发布，等待实例停止后再删除');
  }
  const detail = [id, release?.error && '将先核实失败发布的节点上没有残留容器。'].filter(Boolean).join('\n');
  if (!await confirmAction('确认删除服务？',
    '将删除此应用的配置和发布记录，保留日志与代码包。不会停止运行中的实例，也不会删除共享的服务注册。此操作无法撤销。',
    detail, '删除服务')) return;
  if (deploymentEditing !== id || !$('deploymentAppDialog').open) return;
  button.disabled = $('deploymentPublish').disabled = true;
  try {
    await deploymentRequest('apps?' + new URLSearchParams({id,revision}), 'DELETE');
  } catch (e) {
    fail(e.message);
    return;
  } finally {
    button.disabled = $('deploymentPublish').disabled = false;
  }
  if (deploymentEditing === id) $('deploymentAppDialog').close();
  if (deploymentFocus === id) deploymentFocus = '';
  toast('已删除服务');
  await showDeployment();
  await updateOperationalStatus();
});

$('deploymentAppForm').onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const ports = deploymentField('Ports').split(',').filter(value => value.trim()).map(value => {
      const parts=value.trim().split(':').map(part=>part.trim());
      if (parts.length>2 || parts.some(part=>!/^\d+$/.test(part) || Number(part)<1 || Number(part)>65535)) {
        throw Error('端口格式为 8080 或 8080:80');
      }
      return {host:Number(parts[0]), container:parts.length===2 ? Number(parts[1]) : 0};
    });
    if (Number(deploymentField('MaxReplicas')) < Number(deploymentField('Replicas'))) {
      $('deploymentAppError').textContent = '最多实例数不能小于最少实例数';
      return;
    }
    let command;
    try {
      command = parseDeploymentCommand($('deploymentCommand').value);
    } catch (error) {
      $('deploymentAppError').textContent = error.message;
      return;
    }
    const previous = deploymentState.apps?.[deploymentEditing];
    const selectedNodes = deploymentField('Targets').split(',').map(value => value.trim()).filter(Boolean);
    const app = {
      callers: checkedDeploymentCallers('deploymentCallers',deploymentState.apps?.[deploymentEditing]?.callers),
      id: deploymentField('AppID'), image: $('deploymentDirect').checked?'process':deploymentField('Image'), tag: deploymentField('Tag'),
      replicas: Number(deploymentField('Replicas')), ports,
      maxReplicas: Number(deploymentField('Replicas'))===0 ? 0 : Number(deploymentField('MaxReplicas')), concurrency: Number(deploymentField('Concurrency')),
      startTimeout: Number(deploymentField('StartTimeout')), drainTimeout: Number(deploymentField('DrainTimeout')),
      cpuMilli: Number(deploymentField('CPUMilli')), memoryMiB: Number(deploymentField('MemoryMiB')),
      nodes: selectedNodes,
      healthProtocol: deploymentField('HealthProtocol'),
      healthURL: deploymentField('HealthProtocol') === 'tcp' ? '' : deploymentField('Health'), service: previous ? previous.service || '' : deploymentField('AppID'),
      healthPort: Number(deploymentField('HealthPort')), mounts: previous?.mounts || [],
      command,
      files: Object.fromEntries([...deploymentFiles].filter(([name]) => name !== 'env.yaml' || !deploymentEnvTemplate || !previous || previous.envTemplate)),
      envTemplate: deploymentEnvTemplate && (!previous || Boolean(previous.envTemplate)),
      logAlert:{disabled:!$('deploymentLogEnabled').checked,channel:$('deploymentLogChannel').value,
        interval:Number(deploymentField('LogInterval')),errors:Number(deploymentField('LogErrors')),
        failures:Number(deploymentField('LogFailures')),recoveries:Number(deploymentField('LogRecoveries'))},
      autoRestart: true, pinned: selectedNodes.length === 1 && Boolean(previous?.mounts?.some(mount=>!mount.readOnly)),
    };
    if(app.image==='process'){if(selectedNodes.length!==1)throw Error('直接运行请选择一台宿主机');app.pinned=true;app.service=previous?.service||app.id;if(app.envTemplate)delete app.files['env.yaml'];app.envTemplate=false}
    const button = $('deploymentPublish');
    button.disabled = true;
    $('deploymentAppError').textContent = '';
    try {
      await api('deployment/publish', {id:app.id,app});
    } catch (error) {
      $('deploymentAppError').textContent = error.message;
      return;
    } finally {
      button.disabled = false;
    }
    $('deploymentAppDialog').close();
    await showDeployment();
  });
};

$('deploymentArtifactForm').onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const app = $('deploymentArtifactDialog').dataset.app;
    const tag = deploymentField('ArtifactTag');
    const form = $('deploymentArtifactForm');
    const submit = form.querySelector('button');
    const file = $('deploymentArtifactFile').files[0];
    const progress = $('deploymentArtifactStatus');
    const partSize = 5 * 1024 * 1024;
    const selected=JSON.parse($('deploymentPackage').value||'null');
    if (!selected && (!file?.size || file.size > 8 * 1024 * 1024 * 1024)) throw Error('请选择不超过 8 GiB 的 ZIP 文件');
    const chunks = selected?.chunks || [];
    submit.disabled = true;
    try {
      for (let offset = 0; !selected && offset < file.size; offset += partSize) {
        const blob = file.slice(offset, offset + partSize);
        const response = await fetch('/api/deployment/chunks/', {
          method: 'PUT',
          credentials: 'same-origin',
          headers: {'Content-Type': 'application/octet-stream', 'X-CSRF-Token': session?.csrf || ''},
          body: blob,
        });
        if (!response.ok) throw Error(await response.text());
        chunks.push((await response.json()).digest);
        progress.textContent = '已上传 ' + chunks.length + '/' + Math.ceil(file.size / partSize) + ' 片';
      }
      await deploymentPut('versions', {app, tag, chunks, fullArchive: true});
      let state = await api('deployment/versions?' + new URLSearchParams({app, tag}));
      progress.textContent = state.ready ? '版本已就绪' : '正在同步完整版本';
      for (let attempt = 0; !state.ready && attempt < 60; attempt++) {
        await new Promise(resolve => setTimeout(resolve, 2000));
        state = await api('deployment/versions?' + new URLSearchParams({app, tag}));
        progress.textContent = state.ready ? '版本已就绪' : '完整版本副本 ' + state.replicas + '/' + state.required;
      }
      if (state.ready) {
        $('deploymentTag').value = tag;
      }
    } finally {
      submit.disabled = false;
    }
  });
};

let deploymentGraphDragged = false;
$('deploymentGraph').addEventListener('click', event => {
  if (deploymentGraphDragged || event.target.closest('.deployment-card')) return;
  const canvas = $('deploymentEdges');
  const bounds = canvas.getBoundingClientRect();
  const context = canvas.getContext('2d');
  if (bounds.width && bounds.height && context) {
    context.save();
    const x = (event.clientX-bounds.left)*canvas.width/bounds.width;
    const y = (event.clientY-bounds.top)*canvas.height/bounds.height;
    const hits = deploymentEdgePaths.filter(({path, caller, called, edge}) => {
      if (deploymentFocus && caller !== deploymentFocus && called !== deploymentFocus) return false;
      context.lineWidth = deploymentCallWidth(edge) + 12;
      return context.isPointInStroke(path, x, y);
    }).sort((a,b) => Number(deploymentCallLevel(b.edge) === 'error') - Number(deploymentCallLevel(a.edge) === 'error'));
    context.restore();
    if (hits.length) {
      const title = hits.length === 1 ? hits[0].caller+' → '+hits[0].called : hits.length+' 条调用连线';
      deploymentCallDetails(title, hits.map(({caller, called, edge}) => [caller, called, edge]));
      return;
    }
  }
  if (deploymentFocus) {
    deploymentFocus = '';
    renderDeploymentView();
  }
});
$('deploymentGraph').addEventListener('pointerdown', event => {
  deploymentGraphDragged = false;
  if (event.pointerType !== 'mouse' || event.button !== 0 || event.target.closest('button, .deployment-card')) return;
  const viewport = event.currentTarget;
  const {clientX,clientY,pointerId} = event;
  const left = viewport.scrollLeft, top = viewport.scrollTop;
  viewport.setPointerCapture(pointerId);
  viewport.classList.add('deployment-panning');
  const move = next => {
    if (!deploymentGraphDragged && Math.hypot(next.clientX - clientX, next.clientY - clientY) < 4) return;
    deploymentGraphDragged = true;
    viewport.scrollLeft = left + clientX - next.clientX;
    viewport.scrollTop = top + clientY - next.clientY;
  };
  const stop = () => {
    viewport.removeEventListener('pointermove',move);
    viewport.classList.remove('deployment-panning');
  };
  viewport.addEventListener('pointermove',move);
  viewport.addEventListener('lostpointercapture',stop,{once:true});
});
