'use strict';
const gatewayThemes=['system','light','dark'];
const gatewayLanguages=['zh-CN','en'];
const gatewayTitles={
  hosts:['Hosts','围绕一个 Host，管理路由、HTTPS 与请求额度。','Manage routes, HTTPS and request quotas.'],
  dns:['DNS','管理集群解析规则和受管应用的 DNS。','Manage cluster DNS and application resolvers.','DNS'],
  layer4:['四层代理','管理 TCP 和 UDP 端口转发。','Manage TCP and UDP forwarding rules.','Layer 4'],
  certificates:['证书','集中管理证书，每个域名自动选择有效证书。','Manage certificates and match them to domains.','Certificates'],
  events:['管理日志','查看变更记录，解释每一次限流决策。','Review changes and rate-limit decisions.','Audit log'],
  settings:['设置','查看节点、代理信任边界和管理员密码设置方式。','Review nodes, proxy trust and administrator password settings.','Settings'],
  keys:['API 接入','管理程序授权和接入说明。','Manage API credentials and integration.','API access'],
  registry:['服务发现','查看注册中心的服务、节点与心跳。','Inspect registered services, nodes and heartbeats.','Discovery'],
  monitor:['监控','查看定时检查历史，管理故障与恢复报警。','Review check history and manage alerts.','Monitoring'],
  nodes:['节点','查看节点、资源与容器。','Review nodes, resources and containers.','Nodes'],
  logs:['应用日志','查找受管应用的日志。','Search logs from managed applications.','Application logs'],
  deployment:['服务','查看调用关系、实例和发布状态。','Review service dependencies, instances and deployments.','Services'],
};
const gatewayEnglish={
  工作空间:'Workspace','退出登录 ↗':'Sign out ↗',节点管理:'Manage nodes',回收站:'Trash',导入:'Import',导出:'Export','＋ 新建 Host':'＋ New host',
  主题:'Theme',语言:'Language',自动主题:'System',浅色:'Light',深色:'Dark',
  内存:'Memory',文件句柄:'File handles',外网带宽:'Uplink',显存:'VRAM',磁盘空间:'Disk space','磁盘 I/O':'Disk I/O',
  上行:'Up',下行:'Down','查看历史 →':'View history →',等待首次采样:'Waiting for first sample',
};

function gatewayPreference(key,value) {
  const preferenceKey=key==='theme'?'gatewayTheme':'gatewayLanguage';
  if (value!==undefined) {
    LocalStorage[preferenceKey]=value;
    return;
  }
  try {
    return LocalStorage[preferenceKey] ?? localStorage.getItem('gateway.'+key);
  } catch {
    return null;
  }
}
function gatewayText(text) {
  return Lang[text] ?? text;
}
function updateGatewayHeading(name) {
  const [title,,,english]=gatewayTitles[name] || gatewayTitles.hosts;
  document.title=(document.documentElement.lang==='en'?english||title:title)+' · Gateway';
}
const gatewayThemeControl=document.getElementById('gatewayTheme');
const gatewayLanguageControl=document.getElementById('gatewayLanguage');
const gatewayColorScheme=matchMedia('(prefers-color-scheme: dark)');
function applyGatewayTheme() {
  const theme=gatewayThemeControl.value;
  const mode=theme==='system' ? (gatewayColorScheme.matches?'dark':'light') : theme;
  document.documentElement.dataset.theme=mode;
  document.documentElement.dataset.bsTheme=mode;
}
function applyGatewayLanguage() {
  const lang=gatewayLanguageControl.value;
  document.documentElement.lang=lang;
  Cookie.language=lang;
  for(const [source,english] of Object.entries(gatewayEnglish)) Lang[source]=lang==='en'?english:source;
  document.title=lang==='en'?'Gateway · Admin':'Gateway · 管理';
  const app=document.getElementById('app');
  updateGatewayHeading(app.dataset.page);
  const buttons={logout:'退出登录 ↗',openTrash:'回收站',import:'导入',export:'导出',newHost:'新建'};
  for (const [id,label] of Object.entries(buttons)) document.getElementById(id).textContent=gatewayText(label);
  gatewayThemeControl.setAttribute('aria-label',gatewayText('主题'));
  gatewayLanguageControl.setAttribute('aria-label',gatewayText('语言'));
  ['自动主题','浅色','深色'].forEach((label,i)=>gatewayThemeControl.options[i].text=gatewayText(label));
  applyInterfaceLanguage();
}
if (gatewayThemeControl && gatewayLanguageControl) {
  const savedTheme=gatewayPreference('theme');
  const savedLang=gatewayPreference('language');
  gatewayThemeControl.value=gatewayThemes.includes(savedTheme)?savedTheme:'system';
  gatewayLanguageControl.value=gatewayLanguages.includes(savedLang)?savedLang:'zh-CN';
  applyGatewayTheme();
  applyGatewayLanguage();
  gatewayColorScheme.addEventListener('change',applyGatewayTheme);
  gatewayThemeControl.addEventListener('change',()=>{
    gatewayPreference('theme',gatewayThemeControl.value);
    applyGatewayTheme();
  });
  gatewayLanguageControl.addEventListener('change',()=>{
    gatewayPreference('language',gatewayLanguageControl.value);
    applyGatewayLanguage();
    if(document.getElementById('app').dataset.page==='nodes')run(showNodeResources);
  });
}

function applyDensity(){
  for(const size of ['sm','lg'])document.body.classList.toggle('ui-'+size,LocalStorage.gatewayDensity===size);
}
LocalStorage.__watch('gatewayDensity',applyDensity);
applyDensity();
for(const control of [gatewayThemeControl,gatewayLanguageControl]){
  LocalStorage[control.id]=control.value;
  LocalStorage.__watch(control.id,()=>{
    if(control.value===LocalStorage[control.id])return;
    control.value=LocalStorage[control.id];
    control.dispatchEvent(new Event('change'));
    if(control===gatewayLanguageControl)buildGatewayNav();
  });
}
buildGatewayNav();
