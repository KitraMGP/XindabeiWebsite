'use strict';
const root = document.documentElement;
try {root.dataset.theme = localStorage.theme || (matchMedia('(prefers-color-scheme:dark)').matches ? 'dark':'light')} catch {}

const HUBS={'/races':'竞赛报名','/':'竞赛报名','/boards':'排行榜','/submissions':'成绩提交'};
const loadedScripts = new Set();
let sheetCleanup = null;
let sheetBaseUrl = null;
let sheetBaseTitle = null;
let sheetTabsData = [];

function busy(el){
 if(!el)return;
 el.setAttribute('aria-busy','true');
 setTimeout(()=>el.removeAttribute('aria-busy'),30000);
}
function feedback(message){
 const dialog=document.getElementById('feedback');
 if(!dialog?.showModal){alert(message);return}
 document.getElementById('feedback-text').textContent=message;
 if(!dialog.open)dialog.showModal();
}

const pad2=n=>String(Math.max(0,Math.floor(n))).padStart(2,'0');
const cstFmt=(()=>{try{return new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',hour12:false,hour:'2-digit',minute:'2-digit',second:'2-digit'})}catch{return null}})();

function syncTelemetry(){
 const clock=document.getElementById('sys-clock');
 if(clock&&cstFmt)clock.textContent=cstFmt.format(new Date());
 const now=Date.now()/1000;
 document.querySelectorAll('.window-bar[data-window-start]').forEach(bar=>{
  const s=Number(bar.dataset.windowStart), e=Number(bar.dataset.windowEnd);
  const meter=bar.querySelector('progress');
  if(!meter||!s||!e||e<=s)return;
  if(now<s)meter.value=0;
  else if(now>=e)meter.value=100;
  else meter.value=Math.min(100,Math.max(2,Math.round(((now-s)/(e-s))*100)));
 });
 document.querySelectorAll('.clock-digits[data-countdown-start]').forEach(box=>{
  const s=Number(box.dataset.countdownStart), e=Number(box.dataset.countdownEnd);
  const lbl=document.getElementById('hero-clock-label');
  let diff=0;
  if(now<s){
   diff=s-now;
   if(lbl)lbl.textContent='距报名开始';
  }else if(now<e){
   diff=e-now;
   if(lbl)lbl.textContent='报名倒计时';
  }else{
   diff=0;
   if(lbl)lbl.textContent='报名已截止';
  }
  const d=Math.floor(diff/86400), h=Math.floor((diff%86400)/3600), m=Math.floor((diff%3600)/60), sec=Math.floor(diff%60);
  const set=(k,v)=>{const el=box.querySelector('[data-cd="'+k+'"]');if(el)el.textContent=v};
  set('d',pad2(d));set('h',pad2(h));set('m',pad2(m));set('s',pad2(sec));
 });
}

function syncNavGlide(instant=false){
 const nav=document.querySelector('.mainnav');
 const glide=nav?.querySelector('.nav-glide');
 const active=nav?.querySelector('a[aria-current]');
 if(!nav||!glide)return;
 if(!active){glide.style.opacity='0';return}
 const nr=nav.getBoundingClientRect(), ar=active.getBoundingClientRect();
 if(instant)glide.classList.add('no-anim');
 glide.style.width=Math.round(ar.width)+'px';
 glide.style.transform='translateX('+Math.round(ar.left-nr.left)+'px)';
 glide.style.opacity='1';
 if(instant)requestAnimationFrame(()=>glide.classList.remove('no-anim'));
}

function syncSmartBack(scope=document){
 const path=location.pathname;
 if(HUBS[path] && scope===document){
  try{
   sessionStorage.scOriginPath=path==='/'?'/races':path;
   sessionStorage.scOriginLabel=HUBS[path];
  }catch{}
 }
 let targetPath='', targetLabel='';
 try{
  if(document.referrer){
   const ref=new URL(document.referrer);
   if(ref.origin===location.origin && HUBS[ref.pathname]){
    targetPath=ref.pathname==='/'?'/races':ref.pathname;
    targetLabel=HUBS[ref.pathname];
    sessionStorage.scOriginPath=targetPath;
    sessionStorage.scOriginLabel=targetLabel;
   }
  }
  if(!targetPath && sessionStorage.scOriginPath && sessionStorage.scOriginLabel){
   targetPath=sessionStorage.scOriginPath;
   targetLabel=sessionStorage.scOriginLabel;
  }
 }catch{}
 if(!targetPath)return;
 scope.querySelectorAll('a[data-smart-back]').forEach(a=>{
  a.setAttribute('href',targetPath);
  a.textContent='‹ 返回'+targetLabel;
 });
}

function ensureStyles(doc){
 const existing=new Set(Array.from(document.querySelectorAll('link[rel=stylesheet]'),l=>l.getAttribute('href')));
 const loads=[];
 doc.querySelectorAll('link[rel=stylesheet]').forEach(l=>{
  const href=l.getAttribute('href');
  if(!href||existing.has(href))return;
  const link=document.createElement('link');
  link.rel='stylesheet';
  link.href=href;
  loads.push(new Promise(r=>{link.onload=link.onerror=r}));
  document.head.append(link);
 });
 return Promise.all(loads);
}

function ensureScripts(doc){
 const promises=[];
 doc.querySelectorAll('script[src]').forEach(s=>{
  const src=s.getAttribute('src');
  if(!src || src.includes('site.js') || src.includes('browser.js'))return;
  if(loadedScripts.has(src) || document.querySelector('script[src="'+src+'"]')){
   loadedScripts.add(src);
   return;
  }
  loadedScripts.add(src);
  promises.push(new Promise(r=>{
   const el=document.createElement('script');
   el.src=src;
   el.onload=el.onerror=r;
   document.head.append(el);
  }));
 });
 return Promise.all(promises);
}

function initModules(container){
 const fns=[];
 if(window.scInitTiming)window.scInitTiming(container);
 if(window.scInitVideo)window.scInitVideo(container);
 if(window.scInitRace){
  const c=window.scInitRace(container);
  if(typeof c==='function')fns.push(c);
 }
 bindPasswordChecks(container);
 bindAdminRole(container);
 return ()=>fns.forEach(fn=>fn());
}

function bindAdminRole(scope){
 const fields=scope.querySelectorAll('[data-admin-only]');
 if(!fields.length)return;
 const role=scope.querySelector('select[name=role]');
 const update=()=>{
  for(const field of fields){
   field.hidden=role.value!=='admin';
   field.querySelector('select').disabled=field.hidden;
  }
 };
 role.addEventListener('change',update);
 update();
}

function bindPasswordChecks(scope=document){
 const repeat=scope.querySelector('input[name=confirm]');
 if(repeat && !repeat.dataset.bound){
  repeat.dataset.bound='1';
  repeat.form.addEventListener('submit',e=>{
   if(repeat.value!==repeat.form.elements.password.value){
    e.preventDefault();repeat.focus();repeat.select();
    feedback('两次输入的新密码不一致');
   }
  });
 }
 const old=scope.querySelector('input[name=old]');
 if(old && !old.dataset.bound){
  old.dataset.bound='1';
  const next=old.form.elements.password;
  old.form.addEventListener('submit',e=>{
   if(next.value && next.value===old.value){
    e.preventDefault();next.focus();next.select();
    feedback('新密码不能与当前密码相同');
   }
  });
 }
}

// Fluid single-canvas navigation between top-level Poster hubs (/races, /submissions, /boards)
async function switchCanvas(url, push=true){
 const target=new URL(url,location.href);
 if(target.origin!==location.origin){location.assign(target);return}
 closeSheet(false);
 try{
  const res=await fetch(target,{headers:{'X-Canvas':'1'},mode:'same-origin'});
  if(res.redirected){
   const redir=new URL(res.url);
   if(!HUBS[redir.pathname]){location.assign(res.url);return}
  }
  const html=await res.text();
  const doc=new DOMParser().parseFromString(html,'text/html');
  const nextMain=doc.querySelector('main');
  const nextHeader=doc.querySelector('header');
  if(!res.ok || !nextMain || !nextHeader){location.assign(res.redirected ? res.url : target);return}
  await ensureStyles(doc);
  await ensureScripts(doc);

  const apply=()=>{
   document.querySelector('main').replaceWith(nextMain);
   // Update active nav state smoothly without destroying the gliding indicator
   const curLinks=document.querySelectorAll('.mainnav a');
   const newLinks=nextHeader.querySelectorAll('.mainnav a');
   curLinks.forEach((a,i)=>{
    if(newLinks[i]?.hasAttribute('aria-current'))a.setAttribute('aria-current','page');
    else a.removeAttribute('aria-current');
   });
   document.title=doc.title;
   if(push)history.pushState({canvas:res.url},'',res.url);
   window.scrollTo({top:0,behavior:'instant'});
   syncNavGlide(false);
   syncTelemetry();
   syncSmartBack(document);
   initAdminNav();
   initModules(document.querySelector('main'));
  };

  if(document.startViewTransition && !matchMedia('(prefers-reduced-motion:reduce)').matches){
   document.startViewTransition(apply);
  }else{
   apply();
  }
 }catch{
  location.assign(target);
 }
}

function collectTrackTabs(triggerEl, doc, activePath){
 const tabs=[];
 const seen=new Set();
 const addTab=(href,label)=>{
  if(!href||!label)return;
  const u=new URL(href,location.href);
  if(seen.has(u.pathname))return;
  seen.add(u.pathname);
  tabs.push({href:u.pathname+u.search,path:u.pathname,label:label.trim()});
 };
 // Collect sibling links from clicked track group on canvas
 const group=triggerEl?.closest?.('[data-track-group]');
 if(group){
  group.querySelectorAll('a[data-sheet][data-tab-label]').forEach(a=>addTab(a.getAttribute('href'),a.dataset.tabLabel));
 }
 // Also merge contextual links from the fetched page's own .track-switch if present
 doc?.querySelectorAll('.track-switch a, .track-switch .is-active').forEach(el=>{
  if(el.tagName==='A')addTab(el.getAttribute('href'),el.textContent);
  else addTab(activePath,el.textContent);
 });
 return tabs;
}

function renderSheetTabs(tabs, activePath){
 const wrap=document.getElementById('sheet-tabs');
 if(!wrap)return;
 wrap.textContent='';
 if(tabs.length<=1)return;
 tabs.forEach(t=>{
  const btn=document.createElement('button');
  btn.type='button';
  btn.className='sheet-tab'+(t.path===activePath?' is-active':'');
  btn.textContent=t.label;
  btn.setAttribute('role','tab');
  btn.setAttribute('aria-selected',String(t.path===activePath));
  btn.onclick=()=>{if(t.path!==activePath)openSheet(t.href,null,true,tabs)};
  wrap.append(btn);
 });
}

// Organic unfolding Poster Curtain Sheet (keeps main canvas alive behind it!)
async function openSheet(url, triggerEl=null, replaceState=false, keepTabs=null){
 const sheet=document.getElementById('stage-sheet');
 const veil=document.getElementById('stage-veil');
 const body=document.getElementById('sheet-body');
 const full=document.getElementById('sheet-full');
 const prog=document.getElementById('sheet-progress');
 if(!sheet||!veil||!body){location.assign(url);return}

 const target=new URL(url,location.href);
 if(target.origin!==location.origin){location.assign(url);return}

 const wasOpen=!sheet.hidden;
 if(!wasOpen){
  sheetBaseUrl=location.href;
  sheetBaseTitle=document.title;
  sheetTabsData=keepTabs||collectTrackTabs(triggerEl,null,target.pathname);
 }else if(keepTabs){
  sheetTabsData=keepTabs;
 }

 // Open curtain immediately with subtle top progress bar so response feels instantaneous
 sheet.hidden=false;
 veil.hidden=false;
 prog?.classList.add('is-loading');
 if(!wasOpen){
  void sheet.offsetWidth;
  document.body.classList.add('sheet-open');
 }
 full.setAttribute('href',target.pathname+target.search);
 renderSheetTabs(sheetTabsData,target.pathname);

 try{
  const res=await fetch(target,{headers:{'X-Sheet':'1'},mode:'same-origin'});
  const finalUrl=new URL(res.url,location.href);
  const html=await res.text();
  const doc=new DOMParser().parseFromString(html,'text/html');
  const main=doc.querySelector('main > .workspace') || doc.querySelector('main');
  if(!res.ok || !main){
   closeSheet(false);
   location.assign(finalUrl);
   return;
  }
  await ensureStyles(doc);
  await ensureScripts(doc);

  // Clean up any previous live SSE stream inside sheet
  if(sheetCleanup){sheetCleanup();sheetCleanup=null}

  // Merge any additional contextual tabs discovered inside the fetched view
  const merged=collectTrackTabs(triggerEl,doc,finalUrl.pathname);
  if(merged.length>sheetTabsData.length)sheetTabsData=merged;
  renderSheetTabs(sheetTabsData,finalUrl.pathname);
  full.setAttribute('href',finalUrl.pathname+finalUrl.search);

  // Swap sheet content with subtle directional transition
  body.classList.add('is-swapping');
  const inner=document.createElement('div');
  inner.className='sheet-inner stack';
  while(main.firstChild)inner.append(main.firstChild);
  body.textContent='';
  body.append(inner);
  body.scrollTop=0;
  requestAnimationFrame(()=>body.classList.remove('is-swapping'));

  sheetCleanup=initModules(body);
  syncTelemetry();
  document.title=doc.title;

  if(replaceState || wasOpen){
   history.replaceState({sheet:finalUrl.href,base:sheetBaseUrl},'',finalUrl.href);
  }else{
   history.pushState({sheet:finalUrl.href,base:sheetBaseUrl},'',finalUrl.href);
  }
 }catch{
  closeSheet(false);
  location.assign(target);
 }finally{
  prog?.classList.remove('is-loading');
 }
}

function closeSheet(syncHistory=true){
 const sheet=document.getElementById('stage-sheet');
 const veil=document.getElementById('stage-veil');
 const body=document.getElementById('sheet-body');
 if(!sheet || sheet.hidden)return;
 if(sheetCleanup){sheetCleanup();sheetCleanup=null}
 document.body.classList.remove('sheet-open');
 const base=sheetBaseUrl, title=sheetBaseTitle;
 sheetBaseUrl=null;sheetBaseTitle=null;sheetTabsData=[];
 if(title)document.title=title;
 if(syncHistory && base && location.href!==base){
  history.replaceState({canvas:base},'',base);
 }
 setTimeout(()=>{
  if(!document.body.classList.contains('sheet-open')){
   sheet.hidden=true;
   if(veil)veil.hidden=true;
   if(body)body.textContent='';
  }
 },340);
}

// Unified click handler: theme, top-level soft canvas switch, unfolding stage sheet, busy states
document.addEventListener('click', e=>{
 if(e.target.closest('#theme')){
  root.dataset.theme = root.dataset.theme==='dark'?'light':'dark';
  try {localStorage.theme=root.dataset.theme} catch {}
  return;
 }
 if(e.target.closest('#sheet-close') || e.target.id==='stage-veil'){
  closeSheet(true);
  return;
 }
 if(e.defaultPrevented || e.button!==0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey)return;

 const sheetSwitch=e.target.closest('a[data-sheet-switch]');
 if(sheetSwitch && sheetSwitch.closest('#stage-sheet')){
  e.preventDefault();
  openSheet(sheetSwitch.getAttribute('href'),null,true,sheetTabsData);
  return;
 }
 const sheetLink=e.target.closest('a[data-sheet]');
 if(sheetLink && !sheetLink.target && !sheetLink.download){
  e.preventDefault();
  openSheet(sheetLink.getAttribute('href'),sheetLink,false);
  return;
 }
 const navLink=e.target.closest('a[data-nav]');
 if(navLink && !navLink.target && !navLink.download){
  const u=new URL(navLink.getAttribute('href'),location.href);
  if(u.pathname===location.pathname && u.search===location.search && !document.body.classList.contains('sheet-open'))return;
  e.preventDefault();
  switchCanvas(u.href,true);
  return;
 }
 const link=e.target.closest('a.btn');
 if(link && !link.target && !link.download) busy(link);
});

document.addEventListener('keydown',e=>{
 if(e.key==='Escape' && document.body.classList.contains('sheet-open')){
  const dlg=document.getElementById('feedback');
  if(!dlg?.open)closeSheet(true);
 }
});

window.addEventListener('popstate',e=>{
 if(e.state?.sheet){
  openSheet(e.state.sheet,null,true);
 }else if(document.body.classList.contains('sheet-open')){
  closeSheet(false);
 }else if(HUBS[location.pathname]){
  switchCanvas(location.href,false);
 }
});

window.addEventListener('resize',()=>syncNavGlide(true),{passive:true});

function showTemporaryPassword(password){
 const dialog=document.getElementById('reset-result');
 const field=dialog.querySelector('input');
 const status=dialog.querySelector('[role=status]');
 field.value=password;
 status.hidden=true;
 dialog.querySelector('button[type=button]').onclick=async()=>{
  try{
   await navigator.clipboard.writeText(field.value);
   status.textContent='临时密码已复制';
  }catch{
   field.select();
   status.textContent='无法自动复制，请手动复制临时密码。';
  }
  status.hidden=false;
 };
 const clear=()=>{
  field.value='';
  dialog.close();
  window.removeEventListener('pagehide',clear);
 };
 dialog.onclose=clear;
 window.addEventListener('pagehide',clear);
 dialog.showModal();
}

// Async form submission (works both on standalone pages AND seamlessly inside unfolded Stage Sheets!)
document.addEventListener('submit',async e=>{
 const form=e.target;
 if(e.defaultPrevented || form.method==='dialog')return;
 const btn=e.submitter || form.querySelector('button');
 if(!btn)return;
 if(form.dataset.pending || btn.hasAttribute('aria-busy')){e.preventDefault();return}
 if(btn.dataset.confirm && !confirm(btn.dataset.confirm)){e.preventDefault();return}
 if(form.method!=='post'){busy(btn);return}
 e.preventDefault();
 const inSheet=Boolean(form.closest('#stage-sheet'));
 const data=new FormData(form);
 if(btn.name)data.append(btn.name,btn.value);
 form.dataset.pending='1';
 busy(btn);
 try{
  const body=form.enctype==='multipart/form-data'?data:new URLSearchParams(data);
  const actionUrl=form.getAttribute('action') || (inSheet ? document.getElementById('sheet-full')?.getAttribute('href') : location.href) || location.href;
  const response=await fetch(actionUrl,{method:'POST',body,headers:{'X-Form':'1'},mode:'same-origin'});
  const next=response.headers.get('X-Next');
  if(next){
   const target=new URL(next,location.href);
   if(target.origin!==location.origin)throw Error();
   // If submitted inside a sheet and redirecting to a hub or back to canvas, fold sheet & refresh canvas!
   if(inSheet && HUBS[target.pathname]){
    const loggedInChanged=actionUrl.includes('/login') || actionUrl.includes('/logout');
    if(loggedInChanged){location.assign(target);return}
    closeSheet(false);
    await switchCanvas(target.href,true);
    return;
   }
   if(inSheet && target.pathname.startsWith('/tracks/')){
    await openSheet(target.href,null,true,sheetTabsData);
    return;
   }
   if(target.pathname===location.pathname && target.search===location.search && target.hash){
    history.replaceState(null,'',target);
    location.reload();
   }else location.assign(target);
   return;
  }
  const text=await response.text();
  if(response.headers.has('X-Form-Error')){feedback(text.trim());return}
  if(response.ok && form.hasAttribute('data-password-reset') && response.headers.get('Content-Type')?.startsWith('text/plain')){
   showTemporaryPassword(text);return;
  }
  const page=new DOMParser().parseFromString(text,'text/html');
  const error=page.querySelector('[role=alert]');
  if(error){
   const challenge=page.querySelector('[name=challenge]');
   if(challenge && form.elements.challenge){
    form.elements.challenge.value=challenge.value;
    form.querySelector('.auth-image img').src=page.querySelector('.auth-image img').src;
    form.elements.answer.value='';
   }
   feedback(error.textContent);
   return;
  }
  if(!response.ok || !page.querySelector('main')){feedback('提交失败，请稍后重试');return}
  if(inSheet){
   const sheetBody=document.getElementById('sheet-body');
   const inner=document.createElement('div');
   inner.className='sheet-inner stack';
   const m=page.querySelector('main > .workspace') || page.querySelector('main');
   while(m.firstChild)inner.append(m.firstChild);
   sheetBody.textContent='';
   sheetBody.append(inner);
   initModules(sheetBody);
  }else{
   for(const tag of ['header','main'])document.querySelector(tag).replaceWith(page.querySelector(tag));
   document.title=page.title;
   syncNavGlide(true);
   syncTelemetry();
   initAdminNav();
   initModules(document);
  }
 }catch{feedback('连接中断，请确认提交结果后再试')}
 finally{delete form.dataset.pending;btn.removeAttribute('aria-busy')}
});
window.addEventListener('pageshow',()=>document.querySelectorAll('[aria-busy]').forEach(el=>el.removeAttribute('aria-busy')));

function initAdminNav(){
 const toggle=document.getElementById('ops-toggle');
 if(!toggle)return;
 const nav=toggle.closest('nav');
 const params=new URLSearchParams(location.search);
 let path=location.pathname.replace(/^\/admin\/users\/.+$/, '/admin/users');
 const section=path.split('/')[1];
 if(section==='docs'||section==='tech'){
  if(path==='/docs/new' && params.get('announcement')==='1')path+='?announcement=1';
  else path='/'+section+(params.get('view')==='review'?'?view=review':'');
 }else if(path==='/' || /^\/(races\/\d+\/edit|tracks\/\d+\/(entries|score|signup))$/.test(path)){
  path='/races';
 }
 const active=Array.from(nav.querySelectorAll('a')).find(link=>link.getAttribute('href')===path);
 if(active)active.setAttribute('aria-current','page');
 toggle.onclick=()=>toggle.setAttribute('aria-expanded',String(toggle.getAttribute('aria-expanded')!=='true'));
 nav.addEventListener('keydown',event=>{
  if(event.key==='Escape'&&toggle.getAttribute('aria-expanded')==='true'){
   toggle.setAttribute('aria-expanded','false');
   toggle.focus();
  }
 });
}

document.addEventListener('DOMContentLoaded',()=>{
 initAdminNav();
 syncNavGlide(true);
 syncSmartBack(document);
 syncTelemetry();
 bindPasswordChecks(document);
 bindAdminRole(document);
 setInterval(syncTelemetry,1000);
 const alertText=document.getElementById('feedback-text')?.textContent;
 if(alertText)feedback(alertText);
});
