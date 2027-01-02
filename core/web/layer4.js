'use strict';
const loadLayer4 = (() => {
 const field=name=>document.getElementById('l4'+name);
 let rules={},nodes={},selected='',dirty=false,busy=false;
 const key=()=>field('Protocol').value+'/'+Number(field('Listen').value);
 const binding=(id,dest)=>id.toUpperCase()+(dest&&dest!==id?' → '+dest.toUpperCase():'');
 const listening=id=>Object.values(nodes).filter(list=>list?.some(b=>b.key===id)).length;
 const target=r=>r?.target?(r.socksUDP&&!r.target.includes('://')&&/:\d+$/.test(r.target)?'socks5://'+r.target:r.target):[r?.app,r?.port].filter(Boolean).join(':');
 const status=(text,bad=false)=>{
  field('Status').textContent=text;
  field('Status').className='small '+(bad?'text-danger':'text-body-secondary');
 };
 function drawList(){
  const list=field('List'),q=field('Find').value.trim().toLowerCase();
  list.replaceChildren();
  for(const id of Object.keys(rules).sort()){
   const r=rules[id],d=r.draft;
   const title=binding(id,r.draftKey)+(d?.label?' '+d.label:'');
   const note=(r.version!==r.revision?'草稿':r.current?.enabled?'已发布':'已停用')+' · '+target(d);
   if(![title,note].join(' ').toLowerCase().includes(q))continue;
   const button=document.createElement('button');
   button.className='list-group-item list-group-item-action text-break'+(selected===id?' active':'');
   button.textContent=title;
   const detail=document.createElement('small');detail.textContent=note;button.append(detail);
   button.onclick=()=>choose(id);list.append(button);
  }
  if(!list.childElementCount)list.textContent='暂无匹配项';
 }
 function drawPorts(){
  const protocol=field('Protocol').value;
  const ports=new Set();
  for(const list of Object.values(nodes)){
   for(const b of list||[])if(b.key.startsWith(protocol+'/'))ports.add(b.key.split('/')[1]);
  }
  field('Ports').replaceChildren(...[...ports].sort((a,b)=>a-b).map(p=>new Option(p,p)));
  field('Target').placeholder='orders、orders:rpc 或 '+protocol+'://192.0.2.10:80';
 }
 function sources(allow=[]){
  return allow.length===2&&allow.includes('0.0.0.0/0')&&allow.includes('::/0')?['*']:allow;
 }
 function controls(){
  const rec=rules[selected];
  field('Form').inert=busy;
  field('History').inert=busy;
  for(const name of ['New','Refresh','Preview','Delete'])field(name).disabled=busy;
  field('Draft').disabled=busy||!dirty;
  field('Publish').disabled=busy||!dirty&&(!rec||rec.revision===rec.version);
 }
 function drawType(){
  const affinity=field('Affinity').value==='sourceIP';
  const fixed=field('Target').value.includes('://')||/:\d+$/.test(field('Target').value);
  field('Algorithm').disabled=affinity||fixed;
  field('Affinity').disabled=fixed;
  field('Hint').textContent=fixed?'固定地址不参与实例调度。':affinity?'相同来源 IP 优先使用同一健康实例，实例不可用时自动切换。':'Discover 自动选择提供目标端口的实例。每条 TCP 连接或 UDP 会话固定到一个实例。';
 }
 function open(id){
  selected=id;dirty=false;
  const rec=rules[id],r=rec?.draft||{},[network,port]=(rec?.draftKey||id).split('/');
  field('Title').textContent=rec?binding(id,rec.draftKey):'新建规则';
  field('Version').textContent=rec?.version?'当前发布修订 '+rec.version+' · 网关配置变更时统一编号':'';
  field('Protocol').value=network||'tcp';field('Listen').value=port||'';
  field('Enabled').checked=!!r.enabled;
  field('Target').value=target(r);
  field('Affinity').value=r.affinity||'off';
  field('Algorithm').value=r.algorithm||'roundRobin';
  field('Allow').value=rec?sources(r.allow||[]).join('\n'):'*';
  field('Allow').setCustomValidity('');
  field('Options').open=false;
  field('Dial').value=r.dialSeconds||5;field('Idle').value=r.idleSeconds||(network==='udp'?60:300);
  field('Limit').value=r.limit||1024;
  field('Delete').hidden=!rec||!!rec.current?.enabled;
  const history=field('History');history.replaceChildren();
  for(const v of rec?.history||[]){
   const btn=document.createElement('button');btn.className='btn btn-sm btn-outline-secondary m-1';
   btn.textContent='回滚至修订 '+v.version+' · '+(v.key||id).toUpperCase()+' · '+target(v.rule)+(v.rule.enabled?'':'（停用）');
   btn.onclick=()=>change('rollback',v.version);history.append(btn);
  }
  if(!history.children.length)history.textContent='暂无可回滚版本';
  drawType();drawPorts();drawList();controls();
  status(rec?.current?'当前转发 · '+(rec.current.enabled?target(rec.current):'停用')+(rec.version!==rec.revision?' · 有未发布的草稿':''):'发布前不会转发流量');
 }
 function choose(id){if(mayLeave())open(id)}
 async function load(id=selected){
  if(busy)return;
  busy=true;controls();
  try{
   const data=await api('layer4');
   rules=data.rules||{};nodes=data.nodes||{};
   open(rules[id]?id:Object.keys(rules)[0]||'');
  }finally{busy=false;controls()}
  api('services').then(list=>field('Apps').replaceChildren(...list.map(s=>new Option(s.name,s.name)))).catch(()=>{});
 }
 function values(){
  const prior=rules[selected]?.draft||{};
  const name=field('Target').value.trim();
  return {enabled:field('Enabled').checked,target:name,algorithm:field('Algorithm').value,
   affinity:field('Affinity').disabled?'off':field('Affinity').value,
   ...(prior.label?{label:prior.label}:{}),
   ...(field('Protocol').value==='tcp'&&prior.socksUDP&&target(prior)===name&&!name.includes('://')?{socksUDP:true}:{}),
   limit:+field('Limit').value,idleSeconds:+field('Idle').value,dialSeconds:+field('Dial').value,
   allow:field('Allow').value.split(/[\s,，、]+/).filter(Boolean)};
 }
 function valid(rule){
  const error=rule.allow.includes('*')&&rule.allow.length>1?'全部来源 * 需单独填写':rule.enabled&&!rule.allow.length?'请填写来源 IP、网段或 *':'';
  field('Allow').setCustomValidity(error);
  if(field('Options').querySelector(':invalid'))field('Options').open=true;
  return field('Form').reportValidity();
 }
 function confirmChange(action,id,dest,rule){
  const title={rollback:'回滚并发布',delete:'删除',publish:'保存并发布'}[action];
  if(!title)return true;
  const allow=rule?.allow||[];
  const wide=allow.includes('*')||allow.some(a=>a.endsWith('/0'));
  const warning=sources(allow).includes('*')?'允许所有 IPv4 和 IPv6 来源。':'来源包含全部地址的网段 '+allow.join('、')+'。';
  const unbound=action!=='delete'&&rule?.enabled&&!listening(dest);
  return confirm(title+' '+binding(id,dest)+'？'+(unbound?'\n暂无节点监听 '+dest+'，发布不会新增监听。':'')+(action!=='delete'&&rule?.enabled&&wide?'\n'+warning:''));
 }
 async function change(action,version=0){
  if(busy)return;
  const rec=rules[selected],id=rec?selected:key(),rule=values();
  const editing=action!=='rollback'&&action!=='delete';
  if(editing&&!valid(rule))return;
  const prior=action==='rollback'?rec.history.find(v=>v.version===version):null;
  const dest=editing?key():(prior?.key||id);
  if(action!=='delete'&&Object.entries(rules).some(([other,r])=>other!==selected&&(other===dest||r.draftKey===dest))){
   return status('该协议和端口已被其他规则或草稿占用。',true);
  }
  if(!confirmChange(action,id,dest,prior?.rule||rule))return;
  busy=true;controls();
  try{
   const submit=(operation,revision)=>api('layer4',{key:id,rule,revision,action:operation,version,
    ...(editing&&dest!==id?{draftKey:dest}:{})});
   let rev=rec?.revision||0;
   if(action==='publish'&&(dirty||!rec)){
    const draft=await submit('draft',rev);rev=draft.revision;rules[id]=draft;open(id);
   }
   const result=await submit(action,rev);
   if(action==='preview'){
    nodes=(await api('layer4')).nodes||{};drawPorts();
    const count=listening(dest);
    status('校验通过 · '+(count?count+' 个节点已监听':'暂无节点监听')+' · '+dest+' → '+(rule.enabled?target(rule):'停用'),!count);return;
   }
   const saved=action==='draft'?id:dest;
   if(action==='delete'||saved!==id)delete rules[id];
   if(action!=='delete')rules[saved]=result;
   open(action==='delete'?Object.keys(rules)[0]||'':saved);
  }catch(e){status(e.message,true)}finally{busy=false;controls()}
 }
 const mayLeave=()=>!busy&&(!dirty||confirm('放弃未保存的修改？'));
 field('Form').onsubmit=e=>e.preventDefault();
 field('Form').oninput=()=>{
  dirty=true;field('Allow').setCustomValidity('');
  drawType();controls();status('有未保存的修改');
 };
 field('Protocol').onchange=()=>{
  const udp=field('Protocol').value==='udp';
  if(+field('Idle').value===(udp?300:60))field('Idle').value=udp?60:300;
  drawPorts();
 };
 field('Find').oninput=drawList;field('New').onclick=()=>choose('');
 field('Refresh').onclick=()=>{if(mayLeave())run(()=>load())};
 for(const id of ['Draft','Preview','Publish','Delete'])field(id).onclick=()=>change(id.toLowerCase());
 window.addEventListener('beforeunload',e=>{
  if((dirty||busy)&&field('Form').closest('#layer4Page:not(.hidden)')){e.preventDefault();e.returnValue=''}
 });
 return Object.assign(()=>load(),{mayLeave});
})();
