const $ = (s,r=document)=>r.querySelector(s);
const el = (t,c,h)=>{const e=document.createElement(t);if(c)e.className=c;if(h!=null)e.innerHTML=h;return e;};
const hosted=document.documentElement.dataset.hosted==='1';
let TOKEN=hosted?'':localStorage.getItem('rh_token')||'';
let timer=null, devices=[], openId=null, openTab={};

/* ---------- api ---------- */
async function api(path,opts={}){
  const r = await fetch(path,{...opts,headers:{'X-RHelper':'web',...(hosted?{}:{'Authorization':'Bearer '+TOKEN}),
    ...(opts.body?{'Content-Type':'application/json'}:{}),...(opts.headers||{})}});
  if(r.status===401){leave();throw new Error('unauthorized');}
  if(!r.ok)throw Error(r.status===409?'Это имя уже занято. Выберите другое.':r.status===404?'Устройство недоступно. Обновите список.':'Запрос отклонён. Попробуйте ещё раз.');
  return r;
}
async function call(id,op,args,timeout_sec=30){
  const r = await api(`/api/devices/${encodeURIComponent(id)}/call`,
    {method:'POST',body:JSON.stringify({op,args:args||{},timeout_sec})});
  const j = await r.json();
  if(!j.ok){
    if(j.error==='offline')throw Error('Устройство вне сети.');
    if(j.error==='paused')throw Error('Доступ приостановлен на устройстве.');
    throw Error(j.error||'Не удалось выполнить действие.');
  }
  return j.result;
}

/* ---------- toast ---------- */
function toast(msg,kind){
  const t=el('div','toast'+(kind?' '+kind:''));t.textContent=msg;$('#toasts').appendChild(t);
  setTimeout(()=>{t.style.opacity='0';t.style.transition='opacity .3s';setTimeout(()=>t.remove(),300);},2600);
}

function showApp(){
  $('#login').classList.add('hidden');$('#app').classList.remove('hidden');
  load(true);clearInterval(timer);timer=setInterval(()=>load(false),5000);
}

/* ---------- helpers ---------- */
function relTime(iso){
  if(!iso)return 'не подключалось';
  const d=(Date.now()-new Date(iso).getTime())/1000;
  if(d<60)return 'только что';
  if(d<3600)return Math.floor(d/60)+' мин назад';
  if(d<86400)return Math.floor(d/3600)+' ч назад';
  return Math.floor(d/86400)+' дн назад';
}
function esc(s){return (s==null?'':String(s)).replace(/[&<>"]/g,c=>({'&':'&amp;','"':'&quot;','<':'&lt;','>':'&gt;'}[c]));}
function defaultShell(os){return os==='windows'?'powershell':'bash';}

/* ---------- load + render ---------- */
let latestLoad=0;
async function load(spin){
  const seq=++latestLoad;
  if(spin)$('#refreshBtn').classList.add('refreshing');
  try{
    const r=await api('/api/devices',{signal:AbortSignal.timeout(4500),cache:'no-store'});
    const fresh=await r.json();
    if(seq!==latestLoad)return;
    if(!Array.isArray(fresh))throw Error('Список недоступен');
    $('#syncError').hidden=true;
    devices=fresh;
    render();
    $('#rtext').textContent='Обновлено в '+new Date().toLocaleTimeString('ru-RU',{hour:'2-digit',minute:'2-digit'});
  }catch(e){
    if(seq!==latestLoad)return;
    $('#syncError').hidden=false;
    $('#rtext').textContent='Повторить';
    if(!devices.length)$('#fleetLabel').textContent='Нет данных';
  }finally{
    if(seq===latestLoad){
      $('#refreshBtn').title=$('#rtext').textContent+' · Обновить список';
      $('#refreshBtn').classList.remove('refreshing');
    }
  }
}
let activeFilter='all';
const filters=document.querySelectorAll('.filters button');
function setFilter(key){
  activeFilter=key;
  for(const button of filters){
    const selected=button.dataset.filter===key;
    button.setAttribute('aria-pressed',String(selected));
    if(selected&&button.parentNode.scrollWidth>button.parentNode.clientWidth)
      button.scrollIntoView({block:'nearest',inline:'nearest'});
  }
  filterRows();
}
for(const button of filters)button.onclick=()=>setFilter(button.dataset.filter);
document.addEventListener('keydown',e=>{
  if(e.key!=='/'||e.altKey||e.ctrlKey||e.metaKey||e.target.closest('input,textarea,select,[contenteditable]')||
     $('#app').classList.contains('hidden')||$('.toolbar').hidden||$('dialog[open],.live-ov'))return;
  e.preventDefault();
  if($('#toggleFind').offsetWidth)toggleSearch(true);
  $('#find').select();
});
function filterRows(){
  const q=$('#find').value.trim().toLocaleLowerCase();
  let matched=0;
  document.querySelectorAll('#roster .row').forEach(row=>{
    row.hidden=(activeFilter!=='all'&&row.dataset.state!==activeFilter)||!row.dataset.search.includes(q);
    if(!row.hidden)matched++;
  });
  $('#noMatch').hidden=matched>0||!devices.length;
}
$('#find').oninput=filterRows;
function toggleSearch(expanded){
  $('.toolbar').classList.toggle('expanded',expanded);
  $('#toggleFind').setAttribute('aria-expanded',String(expanded));
  if(expanded)$('#find').focus();
  else{$('#find').value='';filterRows();$('#toggleFind').focus()}
}
$('#toggleFind').onclick=()=>toggleSearch(!$('.toolbar').classList.contains('expanded'));
$('#find').onkeydown=ev=>{if(ev.key==='Escape'&&$('#toggleFind').offsetWidth){ev.preventDefault();toggleSearch(false)}};
matchMedia('(max-width:710px)').addEventListener('change',e=>{
  if(e.matches&&$('#find').value)toggleSearch(true);
});
$('#clearSearch').onclick=()=>{$('#find').value='';setFilter('all');$('#find').focus()};
const osName=os=>({windows:'Windows',linux:'Linux',darwin:'macOS'})[os]||os||'';
function render(){
  const ready=devices.filter(d=>d.online&&!d.paused).length;
  const paused=devices.filter(d=>d.online&&d.paused).length;
  const summary='Доступно '+ready+' из '+devices.length+(paused?' · На паузе '+paused:'');
  if($('#fleetLabel').textContent!==summary)$('#fleetLabel').textContent=summary;
  const root=$('#roster');
  $('.toolbar').hidden=!devices.length;
  const counts={all:devices.length,ready,paused,offline:devices.length-ready-paused};
  for(const button of filters){
    const key=button.dataset.filter;
    button.hidden=key==='paused'&&!paused;
    $('span',button).textContent=counts[key];
  }
  if(activeFilter!=='all'&&(!devices.length||activeFilter==='paused'&&!paused))setFilter('all');
  if(!devices.length){
    if($('.empty',root))return;
    openId=null;
    root.innerHTML='<div class="empty"><img width="460" alt=""><h3>Как назовём первое устройство?</h3><p>Введите код с компьютера. После привязки подключите ИИ и попросите его показать список устройств.</p><button class="cta">Добавить по коду</button></div>';
    $('.empty img',root).src=$('#deviceDiagram').src;
    $('button',root).onclick=pairDevice;filterRows();return;
  }
  $('.empty',root)?.remove();
  const current=new Map([...root.children].map(row=>[row.dataset.id,row]));
  const rank=d=>!d.online?2:d.paused?1:0;
  const sorted=[...devices].sort((a,b)=>rank(a)-rank(b)||a.name.localeCompare(b.name,'ru'));
  for(const [index,d] of sorted.entries()){
    let row=current.get(d.id);
    current.delete(d.id);
    // Keep an open console, output and focus intact across background updates.
    const signature=JSON.stringify([d.name,d.os,d.version,d.paused,d.online,d.shared]);
    if(row?.dataset.signature!==signature){
      const updated=renderRow(d);
      updated.dataset.signature=signature;
      updated.dataset.search=[d.name,d.os,osName(d.os)].join(' ').toLocaleLowerCase();
      if(row){
        if(row.dataset.platform===updated.dataset.platform && !d.shared){
          const panel=$('.panel',row);
          $('.panel',updated).replaceWith(panel);
          panel.inert=!d.online||!!d.paused;
          if(panel.inert)panel.classList.remove('open');
          else if(openId===d.id)panel.classList.add('open');
        }
        row.replaceWith(updated);
      }
      row=updated;
    }
    const last=$('.last',row);
    if(last)last.textContent=d.last_seen?relTime(d.last_seen):'Ожидает подключения';
    if(root.children[index]!==row)root.insertBefore(row,root.children[index]||null);
  }
  for(const row of current.values()){if(row.dataset.id===openId)openId=null;row.remove()}
  filterRows();
}
// All screens are illustrations. No screenshot requests are made for the list.
const wallpapers=[
  ['#1856e3','#98dfff','#94df51','#329338'],
  ['#4545ae','#ffb984','#f88575','#a53d74'],
  ['#3048b9','#9ce9fb','#67bdde','#3374ce'],
  ['#7232bc','#f9b9ff','#cd7af9','#782bcc'],
  ['#0e7997','#b8fbf8','#56d3ae','#08786d']
];
function deviceArt(d){
  const id='pc'+(++artID),display=d.online&&!d.paused;
  const [sky,horizon,hill,land]=wallpapers[[...d.id].reduce((n,c)=>(n*33+c.charCodeAt(0))%wallpapers.length,0)];
  const face=display?`<rect width="44" height="28" fill="url(#${id}s)"/>
    <circle cx="32" cy="8" r="3" fill="#ffffdd"/>
    <path d="M1 8Q3 5 6 6Q10 1 14 6Q17 5 20 8" fill="#fff" opacity=".8"/>
    <path d="M0 22Q14 19 24 15T44 12V28H0" fill="${hill}"/>
    <path d="M0 14Q13 13 27 19T44 22V28H0" fill="${land}"/>
    <path d="M0 15Q16 14 30 21Q10 17 0 25" fill="${hill}" opacity=".72"/>`:
    `<rect width="44" height="28" fill="url(#${id}z)"/><path fill="${d.online?'#ffc766':'#a0afc6'}" d="${d.online?'M17 8h3v12h-3zm7 0h3v12h-3z':'M12 12h7v2h-7zm13 0h7v2h-7zm-6 6h6v2h-6z'}"/>`;
  const defs=`<defs>
    <linearGradient id="${id}s" x2="0" y2="1"><stop stop-color="${sky}"/><stop offset=".68" stop-color="${horizon}"/></linearGradient>
    <linearGradient id="${id}m" x2=".24" y2="1"><stop stop-color="white"/><stop offset=".5" stop-color="#e6e9ef"/><stop offset="1" stop-color="#b9c1d0"/></linearGradient>
    <linearGradient id="${id}z" x2=".4" y2="1"><stop stop-color="#48536a"/><stop offset="1" stop-color="#192237"/></linearGradient>
    <clipPath id="${id}c"><rect width="44" height="28" rx="2.8"/></clipPath>
  </defs>`;
  const screen=`<g transform="translate(10 6)" clip-path="url(#${id}c)">${face}<path d="M0 0H25L4 28H0" fill="white" opacity=".09"/></g>`;
  const base=`<rect x="7" y="3" width="50" height="34" rx="5" fill="#182035" stroke="#647082"/>`;
  const body=d.os==='linux'?[6,19,32].map(y=>`<g transform="translate(9 ${y})">
    <rect width="46" height="12" rx="3" fill="#394158"/><rect width="46" height="10" rx="3" fill="url(#${id}z)"/>
    <path stroke="#181d2b" stroke-width="2" d="M6 3v5m4-5v5m4-5v5m4-5v5m4-5v5"/>
    <circle cx="39" cy="5.5" r="2" fill="${display?'#8affa3':'#abb5ca'}"/></g>`).join(''):
    d.os==='darwin'?`<g transform="translate(0 3)">${base}${screen}
    <path d="M2 37H62Q62 42 56 42H8Q2 42 2 37" stroke="#909cad" fill="url(#${id}m)"/><path d="M26 38h12" stroke="#9299a8" stroke-width="2"/></g>`:
    `<path d="M28 34h8l2 11h6v2H20v-2h6z" fill="url(#${id}m)" stroke="#97a1b1"/>
     <rect x="5" y="1" width="54" height="39" rx="6" fill="url(#${id}m)" stroke="#9099ae"/>
     ${base}${screen}<path d="M26 41h12" stroke="#969eb0"/>`;
  return `<svg class="computer" viewBox="0 0 64 50" aria-hidden="true">${defs}${body}</svg>`;
}
let artID=0;
const symbols={
  'Задача для ИИ':'M4 8h16v12H4zM12 4v4m-2-4h4M8 13v2m8-2v2M1 12v4m22-4v4',
  'Экран':'M5 4h14q2 0 2 2v10q0 2-2 2H5q-2 0-2-2V6q0-2 2-2ZM8 21h8m-4-3v3',
  'Управление':'M4 3l16 9-7 1.5L10 20Z M15 16l4 5',
  'Консоль':'M4 4h16q2 0 2 2v12q0 2-2 2H4q-2 0-2-2V6q0-2 2-2ZM6 9l3 3-3 3m7 0h4',
  'Сведения':'M12 11v5m0-9v.5M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0'
};
function renderRow(d){
  const ready=d.online&&!d.paused;
  const row=el('div','row'+(d.online?' online':'')+(d.online&&d.paused?' paused':''));
  row.setAttribute('role','group');
  row.setAttribute('aria-label',d.name);
  row.dataset.id=d.id;
  row.dataset.platform=String(d.os)+'/'+Boolean(d.shared);
  const title=ready?'В сети':d.online?'На паузе':'Не в сети';
  row.dataset.state=ready?'ready':d.online?'paused':'offline';
  const head=el('div','head',deviceArt(d)+
    '<div class="id-wrap"><div class="name">'+esc(d.name)+'</div><div class="meta">'+
    (d.os?'<span>'+esc(osName(d.os))+'</span>':'')+(d.shared?'<span>Только просмотр</span>':'')+'</div></div>'+
    '<div class="presence"><span class="dot" aria-hidden="true"></span>'+title+(!d.online?'<span class="last"></span>':'')+'</div>');
  const actions=el('div','actions');
  if(ready){
    if(!d.shared){
      const assign=mkAct('Задача для ИИ',false,()=>assignToAI(d));
      assign.classList.add('primary');actions.append(assign);
    }
    if(d.os==='windows'){
      actions.append(mkAct('Экран',false,()=>openPanel(d,'shot')));
      if(!d.shared)actions.append(mkAct('Управление',false,()=>openLive(d)));
    }
    actions.append(d.shared?mkAct('Сведения',false,()=>openPanel(d,'info')):mkAct('Консоль',false,()=>openPanel(d,'console')));
  }
  if(!d.shared)actions.append(mkMenu(d));
  head.appendChild(actions);
  row.appendChild(head);
  const panel=el('div','panel');panel.dataset.panel=d.id;row.appendChild(panel);
  return row;
}
function mkAct(label,disabled,fn){
  const b=el('button','act',`<svg viewBox="0 0 24 24" aria-hidden="true"><path d="${symbols[label]}"/></svg><span class="lbl">${label}</span>`);
  b.setAttribute('aria-label',label);
  b.disabled=disabled;if(!disabled)b.onclick=fn;return b;
}
function mkMenu(d){
  const wrap=el('div','menu-wrap');
  const btn=el('button','act icon','⋯');btn.setAttribute('aria-label','Меню устройства '+d.name);btn.setAttribute('aria-expanded','false');wrap.appendChild(btn);
  btn.onclick=e=>{e.stopPropagation();const o=wrap.querySelector('.menu');if(o){closeMenus();return;}
    closeMenus();
    const m=el('div','menu',`<button data-a="info">Информация</button>
      <button data-a="rename">Переименовать</button><div class="sep"></div>
      <button data-a="del" class="danger">Отвязать</button>`);
    if(!d.online||d.paused)m.querySelector('[data-a=info]').remove();
    m.onclick=ev=>{const a=ev.target.dataset.a;if(!a)return;closeMenus();
      if(a==='info')openPanel(d,'info');if(a==='rename')renameDev(d);if(a==='del')delDev(d);};
    wrap.appendChild(m);
    btn.setAttribute('aria-expanded','true');
    const box=m.getBoundingClientRect();
    if(box.bottom>innerHeight-8&&wrap.getBoundingClientRect().top>box.height+10)m.classList.add('above');
  };
  return wrap;
}
function closeMenus(){
  document.querySelectorAll('#roster .menu').forEach(m=>{
    m.previousElementSibling.setAttribute('aria-expanded','false');
    m.remove();
  });
}
document.addEventListener('click',closeMenus);
document.addEventListener('keydown',e=>{if(e.key==='Escape'){$('#roster .menu')?.previousElementSibling.focus();closeMenus()}});

/* ---------- expanding panel ---------- */
function openPanel(d,tab){
  const panel=document.querySelector('[data-panel="'+CSS.escape(d.id)+'"]');
  if(!panel||panel.inert)return;
  document.querySelectorAll('.panel.open').forEach(other=>other.classList.remove('open'));
  openId=d.id;
  openTab[d.id]=tab;
  if(!panel.childElementCount)buildPanel(d,panel);
  else switchTab(d.id,tab,panel);
  panel.classList.add('open');
  if(tab==='console')$('input',panel)?.focus();
}
function buildPanel(d,panel){
  const tabs=el('div','tabs');
  const defs=[['console','Консоль'],['shot','Экран'],['info','Информация']];
  if(d.os!=='windows')defs.splice(1,1);
  if(d.shared) defs.shift();
  defs.forEach(([k,l])=>{const t=el('button','tab'+(openTab[d.id]===k?' on':''),l);t.onclick=()=>switchTab(d.id,k);tabs.appendChild(t);});
  const closeT=el('button','tab','Свернуть');closeT.style.marginLeft='auto';
  closeT.onclick=()=>{openId=null;const p=document.querySelector(`[data-panel="${CSS.escape(d.id)}"]`);if(p){p.classList.remove('open');p.innerHTML='';}};
  tabs.appendChild(closeT);
  panel.appendChild(tabs);

  if(!d.shared)panel.appendChild(buildConsole(d));
  if(d.os==='windows')panel.appendChild(buildShot(d));
  panel.appendChild(buildInfo(d));
  switchTab(d.id,openTab[d.id]||'console',panel);
}
function switchTab(id,tab,panel){
  panel=panel||document.querySelector(`[data-panel="${CSS.escape(id)}"]`);if(!panel)return;
  openTab[id]=tab;
  panel.querySelectorAll('.tab').forEach(t=>t.classList.remove('on'));
  const names={console:'Консоль',shot:'Экран',info:'Информация'};
  [...panel.querySelectorAll('.tab')].find(t=>t.textContent===names[tab])?.classList.add('on');
  panel.querySelectorAll('.pane').forEach(p=>p.classList.toggle('on',p.dataset.pane===tab));
}

function buildConsole(d){
  const pane=el('div','pane');pane.dataset.pane='console';
  const bar=el('div','console');
  const sel=el('select');
  (d.os==='windows'?['powershell','cmd']:['bash','sh']).forEach(s=>{const o=el('option',null,s);o.value=s;sel.appendChild(o);});
  const inp=el('input');inp.placeholder='команда…';inp.spellcheck=false;
  const run=el('button','btn','Запустить');
  bar.append(sel,inp,run);
  const out=el('pre','out dim');out.textContent='Вывод команды появится здесь.';
  const go=async()=>{const cmd=inp.value.trim();if(!cmd||run.disabled)return;
    out.classList.add('dim');out.textContent='выполняю…';run.disabled=true;
    try{const r=await call(d.id,'exec',{shell:sel.value,command:cmd,timeout_sec:60},70);
      out.classList.remove('dim');
      let h=esc(r.stdout||'');
      if(r.stderr)h+=`<span class="e">${esc(r.stderr)}</span>`;
      h+=`\n<span class="dim">— код ${esc(r.exit_code)}${r.timed_out?', таймаут':''}${r.truncated?', обрезано':''}, ${esc(r.duration_ms)} мс</span>`;
      out.innerHTML=h||'(пусто)';
    }catch(e){out.classList.remove('dim');out.innerHTML=`<span class="e">${esc(e.message)}</span>`;}
    run.disabled=false;};
  run.onclick=go;inp.addEventListener('keydown',e=>{if(e.key==='Enter')go();});
  pane.append(bar,out);return pane;
}
function buildShot(d){
  const pane=el('div','pane');pane.dataset.pane='shot';
  const bar=el('div','shot-bar');
  const btn=el('button','act','Снять экран');
  const hint=el('span','hint','Скриншот текущего экрана устройства.');
  bar.append(btn,hint);
  const wrap=el('div','shot-wrap');
  btn.onclick=async()=>{btn.disabled=true;hint.textContent='снимаю…';
    try{const r=await call(d.id,'screenshot',{display:0,max_side:1600},40);
      const src='data:image/png;base64,'+r.png_b64;
      wrap.innerHTML='';const img=el('img');img.src=src;img.onclick=()=>openImg(src);
      wrap.appendChild(img);hint.textContent=r.width+'×'+r.height;
    }catch(e){hint.textContent='';wrap.innerHTML=`<pre class="out"><span class="e">${esc(e.message)}</span></pre>`;}
    btn.disabled=false;};
  pane.append(bar,wrap);return pane;
}
function buildInfo(d){
  const pane=el('div','pane');pane.dataset.pane='info';
  const box=el('div',null,'<span class="hint">Загружаю…</span>');
  pane.appendChild(box);
  pane._load=async()=>{try{const r=await call(d.id,'sysinfo',{},30);
    box.innerHTML=`<dl class="info-grid">
      <dt>Имя</dt><dd>${esc(r.hostname)}</dd>
      <dt>Система</dt><dd>${esc(r.os)} ${esc(r.arch)}</dd>
      <dt>Пользователь</dt><dd>${esc(r.user)}</dd>
      <dt>Аптайм</dt><dd>${esc(r.uptime)}</dd>
      <dt>Агент</dt><dd>${esc(r.version)}</dd>
      <dt>Экран/ввод</dt><dd>${r.desktop?'доступны':'нет'}</dd>
      <dt>ID</dt><dd>${esc(d.id)}</dd></dl>`;
    }catch(e){box.innerHTML=`<pre class="out"><span class="e">${esc(e.message)}</span></pre>`;}};
  return pane;
}
// load info lazily when its tab opens
const _switch=switchTab;
switchTab=function(id,tab,panel){_switch(id,tab,panel);
  if(tab==='info'){const p=panel||document.querySelector(`[data-panel="${CSS.escape(id)}"]`);
    const pane=p&&[...p.querySelectorAll('.pane')].find(x=>x.dataset.pane==='info');
    if(pane&&pane._load&&!pane._loaded){pane._loaded=true;pane._load();}}
};

/* ---------- actions ---------- */
function assignToAI(d){
  page('Задача для ИИ','<p>Сформулируйте задачу для устройства «'+esc(d.name)+'». Скопируйте запрос и отправьте его в свой ИИ-клиент с RHelper.</p>'+
    '<label>Что сделать?<textarea id="taskText" rows="3" maxlength="1600"></textarea></label><div id="promptText"></div>');
  const input=$('#taskText');
  input.value='Проверь, сколько свободного места на диске. Ничего не меняй.';
  input.oninput=()=>{
    $('#promptText').innerHTML=snippet('prompt','Через RHelper на устройстве «'+d.name+'» (ID '+d.id+'). '+input.value.trim(),'Скопировать запрос');
  };
  input.oninput();input.focus();input.select();
}
function renameDev(d){
  page('Переименовать устройство','<form><label>Новое имя<input name="name" required maxlength="64"></label><button class="cta" type="submit">Сохранить</button></form>');
  const input=$('[name=name]',view);
  input.value=d.name;input.focus();input.select();
  submit(async data=>{
    const name=data.name.trim();
    if(!name)throw Error('Введите имя устройства.');
    if(name!==d.name)await api('/api/devices/'+encodeURIComponent(d.id),{method:'PATCH',body:JSON.stringify({name})});
    modal.close();await load(true);
  });
}
function delDev(d){
  page('Отвязать устройство?','<p>«'+esc(d.name)+'» станет недоступно всем вашим ИИ-агентам и гостям. Служба останется на компьютере. Для повторного подключения понадобится новая привязка.</p><div class="line"><button id="cancelDelete">Отмена</button><button id="confirmDelete">Отвязать</button></div>');
  action('#cancelDelete',()=>modal.close());
  action('#confirmDelete',async()=>{
    await api('/api/devices/'+encodeURIComponent(d.id),{method:'DELETE'});
    modal.close();await load(true);toast('Устройство отвязано','ok');
  });
}
function openImg(src){
  const ov=el('dialog','overlay'),img=el('img');
  img.src=src;img.alt='Снимок экрана устройства';
  const x=el('button','x','×');x.setAttribute('aria-label','Закрыть снимок');
  ov.append(img,x);
  x.onclick=()=>ov.close();ov.onclick=e=>{if(e.target===ov)ov.close()};
  ov.onclose=()=>ov.remove();
  document.body.appendChild(ov);ov.showModal();
}
/* ---------- live view (поток кадров + управление) ---------- */
function sleep(ms){return new Promise(r=>setTimeout(r,ms));}
function mapKey(ev){
  const SP={Enter:'enter',Backspace:'backspace',Tab:'tab',Escape:'esc',Delete:'delete',
    ArrowUp:'up',ArrowDown:'down',ArrowLeft:'left',ArrowRight:'right',
    Home:'home',End:'end',PageUp:'pageup',PageDown:'pagedown',' ':'space',
    F1:'f1',F2:'f2',F3:'f3',F4:'f4',F5:'f5',F6:'f6',F7:'f7',F8:'f8',F9:'f9',F10:'f10',F11:'f11',F12:'f12'};
  const mods=[];
  if(ev.ctrlKey)mods.push('ctrl'); if(ev.altKey)mods.push('alt'); if(ev.metaKey)mods.push('win');
  const sp=SP[ev.key];
  if(sp){ if(ev.shiftKey)mods.push('shift'); return {keys:(mods.length?mods.join('+')+'+':'')+sp}; }
  if(ev.key && ev.key.length===1){
    if(ev.ctrlKey||ev.altKey||ev.metaKey) return {keys:mods.join('+')+'+'+ev.key.toLowerCase()};
    return {text:ev.key};
  }
  return null;
}
function openLive(d){
  const ov=el('div','live-ov');
  ov.innerHTML=`<div class="live-bar">
      <span class="live-name">${esc(d.name)}</span>
      <span class="live-stat" id="lStat">подключение…</span>
      <span style="flex:1"></span>
      <label class="live-sel">качество
        <select id="lQ"><option value="960">быстро</option><option value="1280" selected>норм</option><option value="1600">чётко</option></select>
      </label>
      <button class="live-x" id="lClose">Закрыть ✕</button>
    </div>
    <div class="live-stage" id="lStage" tabindex="0"><img id="lImg" draggable="false"></div>
    <div class="live-hint">Клик — ЛКМ · двойной — двойной клик · правый клик — ПКМ · колесо — прокрутка · набирай на клавиатуре (фокус на экране)</div>`;
  document.body.appendChild(ov);
  const img=ov.querySelector('#lImg'), stage=ov.querySelector('#lStage'), stat=ov.querySelector('#lStat');
  let running=true, maxSide=1280, lastMoveTs=0, pendingMove=null;
  ov.querySelector('#lQ').onchange=e=>{maxSide=+e.target.value;};
  function close(){ running=false; clearInterval(moveTimer); document.removeEventListener('keydown',onKey,true); ov.remove(); }
  ov.querySelector('#lClose').onclick=close;

  (async function loop(){
    let frames=0,t0=Date.now();
    while(running){
      try{
        const r=await call(d.id,'screenshot',{display:0,max_side:maxSide},20);
        if(!running) break;
        img.src='data:image/png;base64,'+r.png_b64; img._w=r.width; img._h=r.height;
        frames++; const dt=(Date.now()-t0)/1000;
        if(dt>=1){ stat.textContent=(frames/dt).toFixed(1)+' fps · '+r.width+'×'+r.height; frames=0; t0=Date.now(); }
      }catch(e){ if(running){stat.textContent='Нет связи с экраном';img.removeAttribute('src');img._w=0;await sleep(2000)} }
    }
  })();

  function toXY(ev){
    const r=img.getBoundingClientRect();
    if(!img._w||r.width===0) return null;
    const x=Math.round((ev.clientX-r.left)*(img._w/r.width));
    const y=Math.round((ev.clientY-r.top)*(img._h/r.height));
    if(x<0||y<0||x>img._w||y>img._h) return null;
    return {x,y};
  }
  function mouse(action,p,dy){ if(!p&&action!=='scroll')return; call(d.id,'mouse',{action,x:p?p.x:0,y:p?p.y:0,dy:dy||0},15).catch(()=>{}); }
  stage.addEventListener('mousemove',ev=>{ const p=toXY(ev); if(!p)return;
    const now=Date.now(); if(now-lastMoveTs<110){ pendingMove=p; return; } lastMoveTs=now; mouse('move',p); });
  stage.addEventListener('mousedown',()=>stage.focus());
  stage.addEventListener('click',ev=>{ const p=toXY(ev); if(p)mouse('click',p); });
  // A double click already emits two click events.
  stage.addEventListener('contextmenu',ev=>{ ev.preventDefault(); const p=toXY(ev); if(p)mouse('right',p); });
  stage.addEventListener('wheel',ev=>{ ev.preventDefault(); const p=toXY(ev); mouse('scroll',p,ev.deltaY<0?3:-3); },{passive:false});
  const moveTimer=setInterval(()=>{ if(pendingMove&&running){ const p=pendingMove; pendingMove=null; lastMoveTs=Date.now(); mouse('move',p);} },120);
  function onKey(ev){ if(!running)return; if(ev.key==='Escape'){ev.preventDefault();close();return} if(document.activeElement!==stage)return; const k=mapKey(ev); if(!k)return; ev.preventDefault();
    if(k.text!==undefined) call(d.id,'keyboard',{text:k.text},15).catch(()=>{});
    else if(k.keys) call(d.id,'keyboard',{keys:k.keys},15).catch(()=>{}); }
  document.addEventListener('keydown',onKey,true);
  stage.focus();
}

/* ---------- boot ---------- */
