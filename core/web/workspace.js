'use strict';
// @api-go/ui 1.0.12, loaded directly to preserve the admin CSP.
const hostList = ListDataSource.create({auto:false});
const hostPager = document.getElementById('hostPager');
const [previousHosts,nextHosts] = hostPager.querySelectorAll('button');
previousHosts.onclick=()=>hostList.setPage(hostList.state.page-1);
nextHosts.onclick=()=>hostList.setPage(hostList.state.page+1);
hostPager.querySelector('select').onchange=e=>hostList.setPageSize(e.target.value);
document.getElementById('hostScope').onchange=()=>{
  hostList.setPage(1);
  renderHosts();
};
hostList.addEventListener('load',({detail})=>{
  const page=hostList.state.page;
  previousHosts.disabled=page===1;
  nextHosts.disabled=page===hostList.pageCount();
  hostPager.querySelector('span').textContent=detail.total+' 条 · '+page+' / '+hostList.pageCount();
  drawHosts(detail.rows.map(item=>hosts[item.index]));
  const searching=!!($('search').value.trim()||$('hostScope').value);
  $('emptyHosts').querySelector('h3').textContent=searching?'没有匹配的 Host':'从一个 Host 开始';
  $('emptyHosts').querySelector('p').textContent=searching?'请调整关键词或发布状态。':'添加域名，再配置转发目标与请求额度。';
});

const gatewayIcons={
  hosts:'globe2',layer4:'arrow-left-right',dns:'broadcast',deployment:'diagram-3',nodes:'hdd-network',monitor:'activity',
  certificates:'shield-check',logs:'terminal',events:'clock-history',keys:'key',settings:'gear'
};
const topNavigation=document.getElementById('topNav');
const narrowNavigation=matchMedia('(max-width:767px)');
function updateBrand(){
  State.gatewayBrand={icon:'router',label:narrowNavigation.matches?'':'Gateway'};
}
updateBrand();
narrowNavigation.addEventListener('change',updateBrand);
function buildGatewayNav(){
  const english=document.documentElement.lang==='en';
  const tr=(zh,en)=>english?en:zh;
  const option=(name,label,fallback,values)=>({
    name,label,bind:LocalStorage,fallback,options:values.map(([value,label])=>({value,label}))
  });
  State.gatewayNav=[
    ...Object.entries(gatewayIcons).map(([name,icon])=>{
      const [zh,,,en]=gatewayTitles[name];
      return {type:'button',name,icon,alertCount:0,label:english?en||zh:zh};
    }),
    {type:'fill'},
    {type:'dropdown',icon:'sliders2',caret:false,keepVisible:true,name:tr('显示设置','Display settings'),items:[
      option('gatewayTheme',tr('外观','Appearance'),'system',[
        ['system',tr('跟随系统','System')],['light',tr('浅色','Light')],['dark',tr('深色','Dark')]]),
      option('gatewayLanguage',tr('语言','Language'),'zh-CN',[['zh-CN','简体中文'],['en','English']]),
      option('gatewayDensity',tr('密度','Density'),'default',[
        ['sm',tr('紧凑','Compact')],['default',tr('默认','Default')],['lg',tr('宽松','Large')]]),
      {type:'button',name:'logout',icon:'box-arrow-right',label:tr('退出登录','Sign out'),noselect:true,closemenu:true}
    ]}
  ];
  refreshNavAlerts();
}
function refreshNavAlerts(){
  let changed=false;
  const list=(State.gatewayNav||[]).map(item=>{
    if(item.type!=='button')return item;
    const badge=document.querySelector('[data-nav-alert="'+item.name+'"]');
    const count=badge&&!badge.hidden?Number(badge.textContent.split(" ").pop())||0:0;
    if(item.alertCount===count)return item;
    changed=true;
    return {...item,alertCount:count};
  });
  if(changed)State.gatewayNav=list;
}
topNavigation.addEventListener('nav',({detail})=>{
  if(detail.name==='logout')$('logout').click();
  else if(detail.selected)run(()=>navigatePage(detail.name));
});
for(const badge of document.querySelectorAll('[data-nav-alert]')){
  new MutationObserver(refreshNavAlerts).observe(badge,{childList:true,attributes:true,attributeFilter:['hidden']});
}
function renderLogApps(){
  const select=$('logCollectorApp');
  const query=$('findLogApp').value.trim().toLowerCase();
  const list=$('logApps');
  list.replaceChildren();
  for(const option of select.options){
    if(![option.text,option.value].join(' ').toLowerCase().includes(query))continue;
    const button=document.createElement('button');
    button.className='list-group-item list-group-item-action text-truncate';
    button.classList.add('d-flex','align-items-center');
    const label=document.createElement('span');
    label.className='text-truncate flex-grow-1 text-start';
    label.textContent=option.text;
    button.append(label);
    button.insertAdjacentHTML('beforeend',alertBadge('logs',option.value));
    button.title=option.value;
    button.disabled=select.disabled;
    if(option.selected){
      button.classList.add('active');
      button.setAttribute('aria-current','true');
    }
    button.onclick=()=>{
      select.value=option.value;
      select.dispatchEvent(new Event('change'));
    };
    list.append(button);
  }
  if(!list.children.length)list.textContent='没有匹配的应用';
}
document.getElementById('findLogApp').oninput=renderLogApps;

// Keep the action bar outside the scrolling content for each view.
function panelWorkspace(id,labels,groups){
  const page=document.getElementById(id+'Page');
  const panels=Array.from(page.querySelectorAll(':scope > .panel:not([popover])'));
  const bar=page.querySelector('toolbar');
  const tabs=bar.querySelector('[slot=tools]');
  const commands=bar.querySelector('[slot=actions]');
  tabs.setAttribute('aria-label',labels.join(' / '));
  const body=document.createElement('div');
  body.className='workspace-scroll overflow-auto flex-fill p-2';
  page.prepend(bar,body);
  const actions=panels.map(panel=>{
    const header=panel.querySelector(':scope > .panel-bar');
    const tools=document.createElement('div');
    if(header){
      header.querySelector('h2')?.remove();
      tools.append(...header.childNodes);
      header.remove();
    }
    tools.className='workspace-actions';
    for(const button of tools.querySelectorAll('button')){
      const primary=button.classList.contains('primary')||button.id==='newAlertChannel';
      button.className='btn btn-sm text-nowrap '+(primary?'btn-primary':'btn-outline-secondary');
      if(button.id.startsWith('refresh')){
        button.title=button.textContent;
        button.setAttribute('aria-label',button.textContent);
        button.innerHTML='<i class="bi bi-arrow-clockwise"></i><span class="d-none d-md-inline"> 刷新</span>';
      }
    }
    for(const field of tools.querySelectorAll('select'))field.className='form-select form-select-sm w-auto';
    commands.append(tools);
    body.append(panel);
    return tools;
  });
  if(id==='certificates')panels[0].append(document.getElementById('certificateDeployment'));
  if(id==='monitor'){
    const hint=document.getElementById('monitorMatrixHint');
    hint.setAttribute('popover','auto');
    hint.className='border rounded shadow bg-body text-body p-3 small';
    const button=document.createElement('button');
    button.id='monitorHelp';
    button.type='button';
    button.className='btn btn-sm btn-outline-secondary';
    button.title='检查规则与图例';
    button.setAttribute('aria-label',button.title);
    button.setAttribute('popovertarget',hint.id);
    button.innerHTML='<i class="bi bi-lightbulb" aria-hidden="true"></i>';
    actions[0].querySelector('.actions').append(button);
    page.append(hint);
  }
  function switchTo(index){
    [...tabs.children].forEach((button,i)=>{
      button.classList.toggle('active',i===index);
      button.setAttribute('aria-pressed',String(i===index));
    });
    panels.forEach((panel,i)=>{
      const visible=groups[index].includes(i);
      panel.classList.toggle('d-none',!visible);
      actions[i].hidden=!(visible&&actions[i].childElementCount);
    });
    if(id==='monitor'){
      actions[0].hidden=index>1;
      document.getElementById('monitorMatrixHint').hidePopover();
      if(index<=1&&!page.classList.contains("hidden"))requestAnimationFrame(scrollMonitorToLatest);
    }
    body.scrollTop=0;
  }
  labels.forEach((label,i)=>{
    const button=document.createElement('button');
    button.className='btn btn-outline-primary text-nowrap';
    button.textContent=label;
    if(id==='monitor'){
      const icon=['globe2','hdd-network','activity','bell'][i];
      button.title=label;
      button.setAttribute('aria-label',label);
      button.innerHTML='<i class="bi bi-'+icon+' d-sm-none" aria-hidden="true"></i><span class="d-none d-sm-inline">'+label+'</span>';
    }
    button.onclick=()=>{
      switchTo(i);
      if(id==='monitor'){page.dataset.panel=String(i);run(showMonitor)}
    };
    tabs.append(button);
  });
  switchTo(0);
}
panelWorkspace('monitor',['Host','服务实例','应用请求','报警通道'],[[0],[1],[2],[3]]);
panelWorkspace('keys',['API Key','接入指引'],[[0],[1]]);
panelWorkspace('certificates',['证书库','自动签发'],[[0],[1]]);
panelWorkspace('settings',['Gateway 集群','运行设置','管理员密码'],[[0],[1],[2]]);
