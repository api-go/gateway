'use strict';
// Keep native fields as the form model, including while the editor bundle loads.
const codeInput = (() => {
 let bundle;
 const load = src => new Promise((resolve,reject)=>{
  const script=document.createElement('script');
  script.src=src;
  script.onload=resolve;
  script.onerror=()=>{script.remove();reject(Error('编辑器加载失败，仍可使用文本框'))};
  document.head.append(script);
 });
 const ready=()=>bundle??=(async()=>{
  if(!globalThis.Editor)await load('/ui/utilities/Editor.min.js');
  if(!globalThis.CodeMirror)await load('/ui/libraries/CodeMirror.min.js');
  await load('/ui/components/editor/CodeEditor.min.js');
 })().catch(error=>{bundle=null;throw error});
 const mounted=new WeakMap();
 const native=Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,'value');
 const visible=new IntersectionObserver(entries=>{
  for(const {target, isIntersecting} of entries){
   if(isIntersecting&&target.isConnected&&!target.disabled&&!target.hidden){
    visible.unobserve(target);
    mount(target).catch(error=>{target.hidden=false;toast(error.message)});
   }
  }
 });
 async function mount(input){
  await ready();
  if(mounted.has(input))return;
  if(!input.isConnected||input.hidden||input.disabled||!input.getClientRects().length){
   if(input.isConnected&&!input.hidden)visible.observe(input);
   return;
  }
  const editor=document.createElement('codeeditor');
  editor.className='gateway-code';
  editor.setAttribute('data-no-translate','');
  editor.setAttribute('lang',input.dataset.code);
  editor.setAttribute('wrap','');
  editor.setAttribute('toolbar','');
  editor.setAttribute('placeholder',input.placeholder);
  editor.setAttribute('aria-label',input.getAttribute('aria-label')||input.parentElement.firstChild?.textContent?.trim()||'代码');
  mounted.set(input,editor);
  input.after(editor);
  await Promise.resolve();
  if(!editor.isConnected||mounted.get(input)!==editor)return;
  if(!editor.view){mounted.delete(input);editor.remove();throw Error('编辑器初始化失败，仍可使用文本框')}
  editor.value=input.value;
  editor.addEventListener('change',()=>{
   if(mounted.get(input)!==editor)return;
   native.set.call(input,editor.value);
   input.dispatchEvent(new Event('input',{bubbles:true}));
   input.dispatchEvent(new Event('change',{bubbles:true}));
  });
  editor.addEventListener('input',e=>e.stopPropagation());
  const focused=document.activeElement===input;
  input.hidden=true;
  if(focused)editor.view.focus();
 }
 function attach(input,lang){
  if(!input.dataset.code){
   // Replacing the document also drops undo history from the previous file or host.
   Object.defineProperty(input,'value',{configurable:true,get:native.get,set(value){
    native.set.call(this,value);
    mounted.get(this)?.remove();
    mounted.delete(this);
    this.hidden=false;
    visible.observe(this);
   }});
  }
  input.dataset.code=lang;
  visible.observe(input);
 }
 for(const id of ['monitorCheckScript','alertChannelScript'])attach($(id),'javascript');
 for(const id of ['monitorHeaders','previewHeaders','previewCookies'])attach($(id),'json');
 return attach;
})();
