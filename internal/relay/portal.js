'use strict';
const modal=$('#modal'), view=$('#view');
let profile={}, nextPair=false;
const originURL=location.origin;
function notice(message,bad=false){
  $('#notice').className=bad?'bad':'';
  $('#notice').textContent=message;
}
function page(title,body){
  notice('');
  view.innerHTML='<h2 id="modalTitle">'+esc(title)+'</h2>'+body;
  if(!modal.open)modal.showModal();
  modal.scrollTop=0;
}
modal.onclose=()=>{if(!modal.open){view.replaceChildren();notice('');nextPair=false}};
$('#dismiss').onclick=()=>modal.close();
function action(selector,fn){
  const button=$(selector);
  if(!button)return;
  button.onclick=async()=>{
    button.disabled=true;
    try{await fn()}catch(e){if(modal.open)notice(e.message,true);else toast(e.message,'bad')}
    finally{button.disabled=false}
  };
}
function submit(fn){
  const form=$('form',view);
  form.onsubmit=async e=>{
    e.preventDefault();
    const button=$('[type=submit]',form);
    if(button.disabled)return;
    button.disabled=true;
    try{await fn(Object.fromEntries(new FormData(form)))}
    catch(e){notice(e.message,true)}
    finally{button.disabled=false}
  };
}
function snippet(id,value,label='Скопировать'){
  return '<pre id="'+id+'">'+esc(value)+'</pre><button type="button" class="link" data-copy="'+id+'">'+label+'</button>';
}
view.addEventListener('click',async e=>{
  const id=e.target.dataset.copy;
  if(!id)return;
  try{await navigator.clipboard.writeText(document.getElementById(id).textContent);e.target.textContent='Скопировано ✓'}
  catch{notice('Выделите текст и скопируйте вручную.',true)}
});
async function request(path,data){
  const r=await fetch(path,{method:data?'POST':'GET',cache:'no-store',
    headers:{'X-RHelper':'web','Content-Type':'application/json',...(!hosted&&TOKEN?{Authorization:'Bearer '+TOKEN}:{})},
    body:data?JSON.stringify(data):undefined});
  const result=await r.json().catch(()=>null);
  if(!r.ok||result===null){
    if(r.status===401&&path.startsWith('/account/settings/'))leave();
    if(path==='/api/pair/claim'){
      if(r.status===404)throw Error('Проверьте код. Если прошло 10 минут, запросите новый код на устройстве.');
      if(r.status===409)throw Error('У вас уже есть устройство с таким именем.');
      if(r.status===429)throw Error('Слишком много попыток. Подождите минуту.');
    }
    if(path==='/api/login')throw Error('Не удалось войти. Проверьте логин и пароль.');
    throw Object.assign(Error(result?.error||'Не удалось выполнить запрос. Проверьте соединение и повторите.'),{status:r.status});
  }
  return result;
}
const auth=(method,data)=>request('/account/auth/'+method,data);
const settings=(method,data={})=>request('/account/settings/'+method,data);
function leave(){localStorage.removeItem('rh_token');clearInterval(timer);location.replace('/')}
function start(){
  if(!nextPair)modal.close();
  $('#settingsBtn').hidden=!hosted;
  if(hosted)$('#settingsBtn').title=profile.label;
  showApp();
  if(nextPair){nextPair=false;pairDevice()}
}
const factorField='<label>Код из приложения или резервный код<input name="code" autocomplete="one-time-code" required></label>';
const authIcons={
  back:'M14 5l-7 7 7 7', mail:'M5 4.5h14a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-11a2 2 0 0 1 2-2ZM3 7l9 6 9-6',
  lock:'M8 10V7a4 4 0 0 1 8 0v3M7 10h10q2 0 2 2v7q0 2-2 2H7q-2 0-2-2v-7q0-2 2-2ZM12 14v3',
  eye:'M2 12Q12-3 22 12Q12 27 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0',
  hide:'M3 3l18 18M5 8l-3 4q6 9 14 6M9 6q7-3 13 6l-3 4'
};
const glyph=name=>`<svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round"><path d="${authIcons[name]}"/></svg>`;

// The same letter lifts out of the envelope when the code is sent.
function authArt(kind){
  const bolt='<path d="M53 15 41 30h7l-2 10 13-16h-8Z"/>';
  const mail=`<path fill="#2444cd" d="M13 38 44 19q6-5 12 0l31 19v32H13Z"/>
    <g class="letter"><rect x="22" y="7" width="56" height="55" rx="8" fill="url(#paper)" stroke="#d4dcf0"/>
      <g fill="#3155ff">${bolt}</g></g>
    <path fill="url(#blue)" d="M13 37 50 58 87 37v31q0 8-8 8H21q-8 0-8-8Z"/>
    <path fill="url(#fold)" stroke="#ffffff42" d="M15 73 44 53q6-4 12 0l29 20q-2 3-7 3H22q-5 0-7-3Z"/>`;
  const lock=`<path class="shackle" d="M33 40V26a17 17 0 0 1 34 0v14" fill="none" stroke="url(#metal)" stroke-width="9"/>
    <rect x="20" y="32" width="60" height="46" rx="11" fill="url(#blue)"/>
    <path fill="white" d="M47 56a6 6 0 1 1 6 0l1 7q0 2-2 2h-4q-2 0-2-2Z"/>`;
  const mark=`<rect x="17" y="10" width="66" height="66" rx="20" fill="url(#blue)"/>
    ${kind==='done'?'<path class="tick" d="M34 43l11 11 22-24" fill="none" stroke="white" stroke-width="6" stroke-linecap="round" stroke-linejoin="round"/>':
      '<g fill="white" transform="translate(-25 2) scale(1.5)">'+bolt+'</g>'}`;
  return `<svg class="auth-art ${kind}" aria-hidden="true" viewBox="0 0 100 90">
    <defs>
      <linearGradient id="blue" x2="0" y2="1"><stop stop-color="#648aff"/><stop offset=".44" stop-color="#3d61ff"/><stop offset="1" stop-color="#1b38cc"/></linearGradient>
      <linearGradient id="fold" x2="0" y2="1"><stop stop-color="#6587ff"/><stop offset="1" stop-color="#2a4afe"/></linearGradient>
      <linearGradient id="paper" x2="0" y2="1"><stop stop-color="#fff"/><stop offset="1" stop-color="#e0e8ff"/></linearGradient>
      <linearGradient id="metal"><stop stop-color="#a1aec4"/><stop offset=".3" stop-color="#e7edfa"/><stop offset=".75" stop-color="#b5c3da"/><stop offset="1" stop-color="#8391ad"/></linearGradient>
    </defs>${kind==='lock'?lock:kind==='mail'||kind==='sent'?mail:mark}</svg>`;
}
function login(method,email='',grant=null,message=''){
  const reset=method==='reset', register=method==='register', factor=method==='factor';
  const flow=(register||reset)&&profile.email;
  const code=flow&&grant?.sent, password=flow&&grant?.proof, first=flow&&!grant;
  const signing=method==='login', mail=signing&&profile.email;
  let title={register:'Создать аккаунт',reset:'Восстановить доступ',login:'Войти в RHelper',factor:'Подтвердите вход'}[method];
  let hint='', button='Войти', icon='brand', fields='', foot='', providers='';
  const link=(id,text)=>`<button type="button" class="auth-link" id="${id}">${text}</button>`;
  const input=(icon,html,extra='')=>`<div class="auth-field">${glyph(icon)}<input required ${html}>${extra}</div>`;
  const otp=name=>input('lock',`name="${name}" autocomplete="one-time-code" aria-label="Код из приложения или резервный код" placeholder="Код или резервный код"`);
  const credentials=signing&&(!hosted||mail||profile.owner);
  const label=mail?(profile.owner?'Логин или почта':'Электронная почта'):'Логин';
  if(credentials){
    fields=input('mail',`type="text" name="login" maxlength="254" autocomplete="username" autocapitalize="none" spellcheck="false" aria-label="${label}" placeholder="${label}" value="${esc(email)}"`);
  }else if(first){
    fields=input('mail',`type="email" name="email" maxlength="254" autocomplete="email" autocapitalize="none" spellcheck="false" aria-label="Электронная почта" placeholder="Электронная почта" value="${esc(email)}"`);
  }
  if(first){
    icon='mail';
    hint=reset?'Пришлём код на почту вашего аккаунта':'Пришлём код подтверждения на почту';
    button='Получить код';
    if(register)foot='Уже есть аккаунт? '+link('back','Войти');
  }else if(code){
    icon='sent';
    title='Проверьте почту';
    hint=`Введите код из письма на<br><strong>${esc(email)}</strong>`;
    fields=`<div class="digits"><input name="code" autocomplete="one-time-code" inputmode="numeric" aria-label="Восемь цифр из письма" required>
      <div aria-hidden="true">${'<span></span>'.repeat(8)}</div></div>`;
    button='';
    foot=link('resend','Отправить ещё раз')+`<details class="mail-help"><summary>Не пришло письмо?</summary>
      <p>Проверьте адрес и папку «Спам». Код действует 10 минут. ${register?'Если аккаунт уже есть, '+link('existing','войдите')+'.':'Письмо придёт на почту, с которой вы регистрировались.'}</p>
    </details>`;
  }else if(password){
    icon='lock';
    title=reset?'Новый пароль':'Придумайте пароль';
    hint='Минимум 12 символов';
    fields=`<input type="hidden" name="email" autocomplete="username" value="${esc(email)}">`;
    button=reset?'Сохранить пароль':'Создать аккаунт';
  }else if(factor){
    icon='lock';
    hint='Введите код из приложения или резервный код';
    fields=otp('code');
  }
  if(password||credentials){
    const placeholder=password?'Новый пароль':'Пароль';
    fields+=input('lock',`type="password" name="password" autocomplete="${password?'new':'current'}-password" aria-label="${placeholder}" placeholder="${placeholder}"`,
      `<button type="button" id="reveal" aria-label="Показать пароль">${glyph('eye')}</button>`);
    if(password&&grant.factor)fields+=otp('factor');
  }
  if(mail){
    fields+=link('reset','Забыли пароль?');
    foot='Нет аккаунта? '+link('signup','Создать аккаунт');
  }
  if(signing||register&&!grant){
    if(profile.google)providers+='<a href="/account/oauth/google">Войти через Google</a>';
    if(profile.telegram)providers+='<a href="/account/oauth/telegram">Войти через Telegram</a>';
    if(!fields&&!providers)hint='Регистрация пока недоступна. Обратитесь к владельцу сервера.';
  }
  const step=first?1:code?2:3;
  const back=hosted&&(grant||reset||factor);
  const progress=flow?`<div class="auth-progress" role="img" aria-label="Шаг ${step} из 3">${[1,2,3].map(i=>`<i class="${step===i?'here':''}"></i>`).join('')}</div>`:'';
  notice('');
  view.innerHTML=`<section class="auth-screen">
    ${back?`<button type="button" id="previous" aria-label="${grant?'Изменить почту':'Назад ко входу'}">${glyph('back')}</button>`:''}
    ${progress}${authArt(icon)}
    <div class="auth-copy">
      <h2 id="modalTitle">${title}</h2>
      ${hint?`<p id="authHint">${hint}</p>`:''}
      <form novalidate>
        ${fields}
        <div id="authError" role="alert"></div>
        ${button&&fields?`<button class="auth-primary" type="submit" ${first?'id="send"':''}>${button}</button>`:''}
      </form>
      ${providers?`<div class="providers">${providers}</div>`:''}
      ${foot?`<footer>${foot}</footer>`:''}
    </div>
  </section>`;
  if(!modal.open)modal.showModal();
  modal.scrollTop=0;
  const form=$('form',view), error=$('#authError'), address=form.elements.login||form.elements.email, pass=form.elements.password;
  const field=$('input:not([type=hidden])',form);
  if(field&&hint)field.setAttribute('aria-describedby','authHint authError');
  field?.focus({preventScroll:true});
  if(message)notice(message);
  const current=()=>modal.open&&form.isConnected;
  let busy=false;
  function showError(text,target=field){
    error.textContent=text;
    if(target){
      target.setAttribute('aria-invalid','true');
      target.focus();
      if(code||factor)target.select();
    }
  }
  form.oninput=()=>{
    error.textContent='';
    form.querySelectorAll('[aria-invalid]').forEach(el=>el.removeAttribute('aria-invalid'));
  };
  function on(id,fn){
    const el=$('#'+id,view);
    if(el)el.onclick=()=>{if(!busy)fn()};
  }
  on('previous',()=>login(grant?method:'login',address?.value||email));
  on('back',()=>login('login',address.value));
  const currentEmail=()=>address.value.includes('@')?address.value:'';
  on('reset',()=>login('reset',currentEmail()));
  on('signup',()=>login('register',currentEmail()));
  on('existing',()=>login('login',email));
  on('reveal',()=>{
    const reveal=pass.type==='password';
    pass.type=reveal?'text':'password';
    $('#reveal').innerHTML=glyph(reveal?'hide':'eye');
    $('#reveal').setAttribute('aria-label',reveal?'Скрыть пароль':'Показать пароль');
    pass.focus();
  });
  view.querySelectorAll('.providers a').forEach(el=>el.onclick=()=>{
    if(nextPair)sessionStorage.setItem('rh-next','pair');
    else sessionStorage.removeItem('rh-next');
  });
  function setBusy(value){
    busy=value;
    form.setAttribute('aria-busy',String(value));
    form.querySelectorAll('input').forEach(el=>el.readOnly=value);
    view.querySelectorAll('button:not(#resend)').forEach(el=>el.disabled=value);
    if(code)$('#resend').disabled=value||Date.now()<grant.until;
  }
  async function send(to){
    await auth('code',{email:to,purpose:method});
    if(current())login(method,to,{sent:true,until:Date.now()+30000});
  }
  if(code){
    const resend=$('#resend'), cells=[...form.querySelectorAll('.digits span')];
    const countdown=()=>{
      if(!current())return;
      const seconds=Math.ceil((grant.until-Date.now())/1000);
      resend.disabled=busy||seconds>0;
      resend.textContent=seconds>0?`Повторная отправка через ${seconds} с`:'Отправить ещё раз';
      if(seconds>0)setTimeout(countdown,1000);
    };
    countdown();
    on('resend',()=>run(true));
    function paint(){
      const caret=Math.min(field.selectionStart,7);
      cells.forEach((cell,i)=>{
        cell.textContent=field.value[i]||'';
        cell.classList.toggle('active',i===caret);
      });
    }
    field.oninput=()=>{
      const value=field.value.replace(/\D/g,'').slice(0,8);
      if(field.value!==value)field.value=value;
      paint();
      if(field.value.length===8)form.requestSubmit();
    };
    field.onpaste=e=>{
      const digits=e.clipboardData.getData('text').replace(/\D/g,'');
      if(digits.length!==8||busy)return;
      e.preventDefault();
      field.value=digits;
      field.dispatchEvent(new Event('input',{bubbles:true}));
    };
    field.onkeyup=field.onselect=paint;
    field.onclick=e=>{
      if(!e.detail)return;
      const index=cells.findIndex(cell=>cell.getBoundingClientRect().right>=e.clientX);
      const pos=index<0?8:index;
      field.setSelectionRange(pos,pos+1);
      paint();
    };
    paint();
  }
  form.onsubmit=e=>{e.preventDefault();run(false)};
  async function run(resend){
    if(busy||!field)return;
    const data=Object.fromEntries(new FormData(form));
    if(credentials&&!data.login.trim())return showError('Заполните поле «'+label+'».',address);
    if(first&&(!address.validity.valid||!address.value.split('@')[1]?.includes('.')))
      return showError('Введите адрес в формате name@example.com.',address);
    if(password&&Array.from(pass.value).length<12)return showError('Нужно хотя бы 12 символов.',pass);
    if(password&&new TextEncoder().encode(pass.value).length>256)return showError('Пароль слишком длинный.',pass);
    if(!resend&&code&&field.value.length!==8)return showError('Введите все 8 цифр.');
    if(pass&&!pass.value)return showError('Введите пароль.',pass);
    if(factor&&!data.code||password&&grant.factor&&!data.factor)return showError('Введите код из приложения или резервный код.',form.elements.factor||field);
    error.textContent='';
    setBusy(true);
    try{
      if(first||resend)return await send(data.email||email);
      if(code){
        const result=await auth('verify',{email,purpose:method,code:data.code});
        if(current())login(method,email,result);
        return;
      }
      if(!hosted){
        const res=await request('/api/login',data);
        if(!current())return;
        TOKEN=res.token;localStorage.setItem('rh_token',TOKEN);return start();
      }
      if(password)data.proof=grant.proof;
      const result=await auth(method,data);
      if(!current())return;
      if(result.factor)return login('factor',data.login||data.email);
      if(reset)return login('login',email,null,'Пароль изменён. Войдите с новым паролем.');
      const info=await request('/account/info');
      if(!current())return;
      if(!info.label)throw Error('Для входа нужен HTTPS и разрешение на cookie.');
      profile=info;
      if(register){
        view.innerHTML=`<section class="auth-screen complete" role="status">${authArt('done')}<h2 id="modalTitle">Аккаунт создан</h2></section>`;
        const success=$('.complete',view);
        setTimeout(()=>{if(success.isConnected)start()},matchMedia('(prefers-reduced-motion: reduce)').matches?0:750);
      }else start();
    }catch(e){
      if(!current())return;
      if(e.status===401&&!code){
        if(password)return login(method,email,null,grant.factor?'Проверьте код из приложения и запросите новое письмо.':'Подтвердите почту ещё раз. Запросите новый код.');
        if(factor)return login('login',email,null,'Код не подошёл. Войдите ещё раз.');
        return showError('Проверьте логин и пароль.',pass);
      }
      showError(e instanceof TypeError?'Нет связи с сервером. Повторите попытку.':e.message,pass||field);
    }finally{
      if(current())setBusy(false);
    }
  }
}
function pairDevice(){
  page('Добавить устройство','<p>Запустите команду на компьютере, которым хотите управлять. Установщик запросит права администратора и добавит службу удалённого доступа. Используйте только доверенный сервер.</p>'+
    '<label>Система<select id="system"><option>Windows · PowerShell</option><option>Linux или macOS · терминал</option></select></label><div id="installer"></div>'+
    '<form><label>Код с экрана компьютера · 10 минут<input name="code" required inputmode="numeric" pattern="[0-9]{3}[- ]?[0-9]{3}" placeholder="000-000"></label>'+
    '<label>Название для ИИ<input name="name" required maxlength="64" placeholder="Например, Дом"></label><button class="cta" type="submit">Привязать к кабинету</button></form>');
  function command(){
    const cmd=installCommand($('#system').selectedIndex?'unix':'win');
    $('#installer').innerHTML=snippet('cmd',cmd,'Скопировать команду');
  }
  $('#system').selectedIndex=/Linux|Macintosh/.test(navigator.userAgent)?1:0;
  $('#system').onchange=command;command();
  submit(async data=>{
    const d=await request('/api/pair/claim',data);
    await load(true);
    page('Устройство добавлено','<p>«'+esc(d.name)+'» появится в сети, когда установщик завершит работу. Подключённые ИИ-агенты увидят устройство при следующем запросе списка.</p><button class="cta" id="more">Подключить ИИ</button>');
    action('#more',connectAI);
  });
}
// The link in the prompt identifies a request, never an active access key.
function connectAI(){
  if(!hosted)return manualAI();
  let id='', timeout, finished=false;
  const current=()=>modal.open&&view.contains(screen);
  const close=()=>{
    clearTimeout(timeout);
    modal.removeEventListener('close',close);
    if(id&&!finished)request('/account/link/cancel',{id}).catch(()=>{});
  };
  notice('');
  view.innerHTML=`<section class="auth-screen ai-link">
    <svg class="auth-art" aria-hidden="true" viewBox="0 0 96 84">
      <g transform="rotate(-10 41 39)"><rect x="9" y="12" width="61" height="46" rx="14" fill="#e1e9ff" stroke="#c7d6fc"/>
      <path d="M20 53v13l14-10" fill="#e1e9ff"/><path d="M22 27h29M22 36h16" stroke="#97ace9" stroke-width="4" stroke-linecap="round"/></g>
      <rect x="34" y="28" width="54" height="40" rx="12" fill="#284ffa"/><path fill="#284ffa" d="M78 64v13L64 66Z"/>
      <path fill="white" d="M64 34 50 51h9l-2 12 16-18H63Z"/>
    </svg>
    <div class="auth-copy">
      <h2 id="modalTitle">Подключить ИИ</h2>
      <p>Вставьте команду в чат с ИИ. Затем вернитесь сюда и подтвердите запрос.</p>
      <div id="aiPrompt" tabindex="0">Готовим команду…</div>
      <button id="copyAI" class="auth-primary" disabled>Скопировать команду</button>
      <small id="linkStatus" role="status">Нужен агент с доступом к терминалу.</small>
      <button id="manualAI" class="auth-link">Настроить вручную</button>
    </div>
  </section>`;
  const screen=$('.ai-link',view), copy=$('#copyAI',screen), prompt=$('#aiPrompt',screen);
  if(!modal.open)modal.showModal();
  modal.scrollTop=0;
  modal.addEventListener('close',close,{once:true});
  $('#manualAI').onclick=()=>{close();manualAI()};
  function expired(){
    if(!current())return;
    prompt.textContent='Срок действия команды истёк.';
    copy.disabled=false;
    copy.textContent='Получить новую команду';
    copy.onclick=()=>{close();connectAI()};
    $('#linkStatus').textContent='Отправьте новую команду агенту.';
  }
  function approve(info){
    notice('');
    $('.auth-copy',screen).innerHTML=`<h2 id="modalTitle">Разрешить доступ?</h2>
      <div class="link-client"><strong>${esc(info.name)}</strong><small>IP ${esc(info.ip)} · Запрос ${esc(info.code)}</small></div>
      <p>Клиент получит полный доступ ко всем вашим устройствам на 90 дней, включая те, которые вы добавите позже.</p>
      <p>Сверьте номер запроса с агентом. Если не узнаёте запрос, отклоните его.</p>
      <button id="allowAI" class="auth-primary">Разрешить на 90 дней</button>
      <button id="denyAI" class="auth-link">Отклонить</button>`;
    $('#denyAI').onclick=()=>modal.close();
    $('#denyAI').focus({preventScroll:true});
    action('#allowAI',async()=>{
      $('#denyAI').disabled=true;
      try{await settings('approve',{id,code:info.code})}
      catch(e){
        if(!current())return;
        $('#denyAI').disabled=false;
        if(e.status===400){
          $('#allowAI').textContent='Получить новую команду';
          $('#allowAI').onclick=()=>{close();connectAI()};
        }
        throw e;
      }
      finished=true;
      if(!current())return;
      $('.auth-copy',screen).innerHTML=`<h2 id="modalTitle">Доступ разрешён</h2>
        <p>Вернитесь в чат. Агент завершит настройку и покажет устройства.</p>
        <small>Доступ можно отозвать в кабинете в разделе «Ключи ИИ».</small>
        <button id="aiDone" class="auth-primary">Готово</button>`;
      $('#aiDone').onclick=()=>modal.close();
    });
  }
  async function poll(){
    if(!current())return;
    try{
      const info=await request('/account/link/status',{id});
      if(!current())return;
      notice('');
      if(info.name)return approve(info);
    }catch(e){
      if(!current())return;
      if(e.status===410||e.status===403)return expired();
      if(e.status===401)return leave();
      notice('Нет связи с сервером. Пробуем ещё раз…',true);
    }
    timeout=setTimeout(poll,2300);
  }
  async function prepare(){
    try{
      const data=await settings('invite');
      id=data.id;
      if(!current()){close();return}
      const text='Подключи к себе RHelper по инструкции и покажи мои устройства.';
      const url=originURL+'/connect/'+id;
      const command=text+'\n'+url;
      const address=document.createElement('span');
      address.textContent=url;
      prompt.replaceChildren(text,address);
      copy.disabled=false;
      copy.onclick=async()=>{
        try{
          await navigator.clipboard.writeText(command);
          if(!current()||!copy.isConnected)return;
          copy.textContent='Скопировано ✓';
          $('#linkStatus').textContent='Вставьте в чат с ИИ. Ждём запрос на доступ…';
        }catch{
          if(!current()||!copy.isConnected)return;
          prompt.textContent=command;
          window.getSelection().selectAllChildren(prompt);
          $('#linkStatus',screen).textContent='Скопируйте выделенную команду вручную.';
        }
      };
      $('#linkStatus').textContent='Ссылка действует 10 минут. Нужен ИИ с доступом к терминалу.';
      timeout=setTimeout(poll,2300);
    }catch(e){
      if(!current())return;
      prompt.textContent=e.message;
      copy.disabled=false;
      copy.textContent='Повторить';
      copy.onclick=()=>{copy.disabled=true;prepare()};
    }
  }
  prepare();
}

function manualAI(){
  page('Подключить ИИ','<p>Выполните эти шаги на компьютере с ИИ-клиентом. Один ключ даёт полный доступ ко всем вашим устройствам, включая будущие. Используйте его только в доверенном клиенте.</p>'+
    '<label>ИИ-клиент<select id="client"><option>Claude Code</option><option>Codex</option><option>Cursor</option><option>T3 Code</option><option>Другой MCP-клиент</option></select></label>'+
    '<label>Система<select id="platform"><option value="windows-amd64.exe">Windows x64</option><option value="windows-arm64.exe">Windows ARM64</option><option value="darwin-arm64">macOS Apple Silicon</option><option value="darwin-amd64">macOS Intel</option><option value="linux-amd64">Linux x64</option><option value="linux-arm64">Linux ARM64</option></select></label>'+
    '<div id="steps"></div>');
  const ua=navigator.userAgent;
  $('#platform').selectedIndex=ua.includes('Windows')?0:ua.includes('Macintosh')?2:ua.includes('Linux')?4:0;
  function instructions(){
    const client=$('#client').value, platform=$('#platform').value, win=platform.startsWith('windows');
    const file='rh-mcp-'+platform;
    const profileName=['claude','codex','cursor','t3','other'][$('#client').selectedIndex];
    const args=' serve --profile '+profileName;
    const dest=win?'$HOME\\.rhelper\\bin\\rh-mcp.exe':'$HOME/.rhelper/bin/rh-mcp';
    const setup=win?'New-Item -ItemType Directory -Force "$HOME\\.rhelper\\bin" | Out-Null\nCopy-Item ".\\'+file+'" "'+dest+'"\n& "'+dest+'" setup --profile '+profileName+' --relay "'+originURL+'"':
      'mkdir -p "$HOME/.rhelper/bin"\ninstall -m 755 ./'+file+' "'+dest+'"\n"'+dest+'" setup --profile '+profileName+' --relay "'+originURL+'"';
    const cmd=client==='Claude Code'?'claude mcp add rhelper -s user -- "'+dest+'"'+args:client==='Codex'?'codex mcp add rhelper -- "'+dest+'"'+args:JSON.stringify({mcpServers:{rhelper:{command:win?'C:\\Users\\USER\\.rhelper\\bin\\rh-mcp.exe' : (platform.startsWith('darwin')?'/Users':'/home')+'/USER/.rhelper/bin/rh-mcp',args:['serve','--profile',profileName]}}},null,2);
    $('#steps').innerHTML='<h3>1 · Установите мост для ИИ</h3><a download href="/dl/'+file+'">Скачать '+file+'</a>'+
      '<h3>2 · Подключите аккаунт</h3><p>Откройте '+(win?'PowerShell':'Bash')+' в папке загрузки. Выполните команды ниже. Когда программа запросит ключ, скопируйте его из кабинета и вставьте в терминал. Ввод скрыт. Повторная настройка заменит профиль выбранного клиента.</p>'+
      snippet('setup',setup)+'<div id="newKey"><button id="mint" class="cta">'+(hosted?'Выпустить ключ на 90 дней':'Скопировать токен владельца')+'</button></div>'+
      '<h3>3 · Добавьте RHelper в '+esc(client)+'</h3>'+(cmd.startsWith('{')?'<p>Выберите локальный сервер MCP (stdio) с именем rhelper. Укажите абсолютный путь к программе в вашей домашней папке и аргументы из поля args. Для JSON замените путь в примере.</p>':'')+snippet('config',cmd)+
      '<h3>4 · Начните разговор</h3><p>Перезапустите клиент, разрешите инструмент RHelper и отправьте в чат</p>'+snippet('first','Покажи мои устройства через RHelper. Какие из них сейчас в сети?');
    action('#mint',async()=>{
      if(!hosted){await navigator.clipboard.writeText(TOKEN);notice('Токен скопирован');return}
      const {token}=await settings('key',{name:client+' · '+platform});
      $('#newKey').innerHTML='<p>Скопируйте ключ сейчас. Повторно его посмотреть нельзя. Не отправляйте его в чат.</p>'+snippet('token',token,'Скопировать ключ');
    });
  }
  $('#client').onchange=instructions;$('#platform').onchange=instructions;instructions();
}

function when(date){return new Date(date).toLocaleString('ru-RU',{dateStyle:'short',timeStyle:'short'})}
function eventTitle(value){
  const labels={login:'Вход в кабинет',online:'В сети',offline:'Нет связи',key:'Создан ключ',revoke:'Отозван ключ','password.reset':'Пароль изменён','factor-enable':'Включена 2FA','factor-disable':'Отключена 2FA','factor.recovered':'Вход по резервному коду','logout-all':'Завершены все сеансы',share:'Открыт просмотр',unshare:'Просмотр закрыт','device.added':'Добавлено устройство','device.removed':'Устройство отвязано','device.renamed':'Новое имя устройства',screenshot:'Снимок экрана',sysinfo:'Сведения о системе',exec:'Команда',keyboard:'Клавиатура',mouse:'Мышь',web:'Кабинет',ok:'Готово',failed:'Ошибка'};
  return value.split(' · ').map(part=>Object.hasOwn(labels,part)?labels[part]:part).join(' · ');
}
async function account(active='security'){
  profile=await request('/account/info');
  if(!profile.label)return leave();
  const owned=devices.filter(d=>!d.shared);
  const title=id=>esc(devices.find(d=>d.id===id)?.name||id);
  const grants=profile.grants.map((g,i)=>'<div class="record"><b>'+title(g.Device)+'</b><br>Гость '+esc(g.Guest)+'<br>До '+when(g.Expires)+' <button id="unshare'+i+'">Закрыть доступ</button></div>').join('');
  const keys=profile.keys.map((k,i)=>'<div class="record"><b>'+esc(k.Name)+'</b><br><small>'+esc(k.ID)+' · До '+when(k.Expires)+'</small> <button id="revoke'+i+'">Отозвать</button></div>').join('');
  const events=(profile.events||[]).map(e=>'<div class="record"><small>'+when(e.At)+'</small><br>'+esc(eventTitle(e.Action))+' '+title(e.Device)+'</div>').join('');
  const tabs={security:'Защита',keys:'Ключи ИИ',guests:'Гости',history:'Журнал'};
  page('Мой кабинет','<p>'+esc(profile.label)+'</p><div class="accountNav">'+
    Object.entries(tabs).map(([id,name])=>'<button data-section="'+id+'">'+name+'</button>').join('')+'</div>'+
    '<section id="security"><h3>Двухфакторная защита</h3><p>'+(profile.factor?'При входе потребуется одноразовый код.':'Для дополнительной защиты подтверждайте вход кодом из приложения-аутентификатора.')+'</p>'+
    '<button id="mfa">'+(profile.factor?'Отключить':'Включить')+' 2FA</button>'+
    '<h3>Сеансы и ключи</h3><p>Если вы потеряли доступ к компьютеру, завершите все веб-сеансы и отзовите все личные ключи ИИ.</p><button id="logoutAll">Выйти на всех устройствах</button></section>'+
    '<section id="keys"><h3>Доступ для ИИ</h3><p>Ключ разрешает управлять всеми вашими устройствами. После отзыва клиенту понадобится новый ключ.</p>'+(keys||'<p>Пока нет активных ключей.</p>')+'<button class="cta" id="addKey">Подключить ИИ</button></section>'+
    '<section id="guests">'+(profile.id?'<h3>Мой ID</h3><p>Передайте этот ID владельцу устройства, чтобы получить доступ.</p>'+snippet('uid',profile.id,'Скопировать ID'):'')+
    '<h3>Временный просмотр</h3><p>Гость сможет запрашивать снимки экрана на Windows и сведения о системе через кабинет. На экране могут быть личные данные.</p>'+grants+
    (owned.length?'<form><label>Устройство<select name="device">'+owned.map(d=>'<option value="'+esc(d.id)+'">'+esc(d.name)+'</option>').join('')+'</select></label>'+
      '<label>ID гостя из его кабинета<input name="guest" pattern="[0-9a-f]{32}" required></label><label>Срок в минутах · до 1440<input name="minutes" type="number" value="15" min="1" max="1440" required></label><button class="cta" type="submit">Разрешить просмотр</button></form>':'<p>Для приглашения гостя добавьте своё устройство.</p>')+'</section>'+
    '<section id="history"><h3>Последние события</h3>'+(events||'<p>Пока нет событий</p>')+'</section>');
  function select(id){
    view.querySelectorAll('section').forEach(section=>{section.hidden=section.id!==id});
    view.querySelectorAll('[data-section]').forEach(button=>button.setAttribute('aria-pressed',String(button.dataset.section===id)));
    notice('');
  }
  view.querySelectorAll('[data-section]').forEach(button=>button.onclick=()=>select(button.dataset.section));
  select(active);
  action('#addKey',connectAI);
  action('#logoutAll',async()=>{if(confirm('Завершить все сеансы и отозвать все личные ключи ИИ?')){await settings('logout-all');leave()}});
  action('#mfa',setupFactor);
  profile.keys.forEach((k,i)=>action('#revoke'+i,async()=>{
    if(!confirm('Отозвать ключ «'+k.Name+'»?'))return;
    await settings('revoke',{id:k.ID});await account('keys');notice('Ключ отозван.');
  }));
  profile.grants.forEach((g,i)=>action('#unshare'+i,async()=>{await settings('unshare',{device:g.Device,guest:g.Guest});await account('guests');notice('Доступ закрыт.')}));
  if(owned.length)submit(async data=>{data.minutes=Number(data.minutes);await settings('share',data);await account('guests');notice('Просмотр разрешён.')});
}
async function setupFactor(){
  const enabled=profile.factor;
  const intro=enabled?'':'<p>Добавьте секрет в приложение-аутентификатор вручную. Выберите TOTP, 6 цифр, 30 секунд.</p>'+snippet('secret',(await settings('factor-start')).secret);
  page('Двухфакторная защита',intro+'<p>Это завершит остальные сеансы и отзовёт личные ключи ИИ.</p><form>'+factorField+'<button type="submit">'+(enabled?'Отключить':'Подтвердить')+'</button></form>');
  submit(async data=>{
    let result;
    try{result=await settings(enabled?'factor-disable':'factor-enable',data)}
    catch(e){await account();throw e}
    if(result.recovery)page('Сохраните резервный код','<p>Храните его отдельно от пароля. Если потеряете телефон, введите код вместо TOTP. Он отключит 2FA и отзовёт личные ключи.</p>'+snippet('recovery',result.recovery));
    else await account();
  });
}
action('#enter',()=>{nextPair=false;login('login')});
action('#begin',()=>{nextPair=true;login(profile.email?'register':'login')});
action('#pairBtn',pairDevice);
action('#aiBtn',connectAI);
action('#settingsBtn',account);
action('#refreshBtn',()=>load(true));
action('#logoutBtn',async()=>{if(hosted)await auth('logout',{});leave()});
async function boot(){
  if(!hosted){if(TOKEN)start();return}
  localStorage.removeItem('rh_token');
  $('#begin').disabled=$('#enter').disabled=true;
  try{profile=await request('/account/info')}
  finally{$('#begin').disabled=$('#enter').disabled=false}
  if(profile.email)$('#begin').textContent='Создать аккаунт';
  const query=new URLSearchParams(location.search);
  history.replaceState(null,'',location.pathname+location.hash);
  nextPair=sessionStorage.getItem('rh-next')==='pair';
  sessionStorage.removeItem('rh-next');
  if(query.has('factor'))return login('factor');
  if(query.has('login_error')){login('login');notice('Не удалось подтвердить вход. Повторите попытку.',true);return}
  if(profile.label)return start();
  if(location.pathname==='/signup'&&profile.email){nextPair=true;login('register')}
}
boot().catch(()=>toast('Кабинет недоступен. Обновите страницу.','bad'));

const examples=[
  ['Где хватит места для архива на 40 ГБ?', ['12 ГБ свободно','2 ТБ свободно','86 ГБ свободно'], 'Архив поместится на сервере и рабочем ПК.'],
  ['Какие устройства сейчас в сети?', ['Не в сети','В сети','В сети'], 'Сервер и рабочий ПК доступны. Ноутбук вне сети.'],
  ['Где лежит последняя версия отчёта?', ['Вчера, 18:20','Сегодня, 08:15','Сегодня, 10:40'], 'Самая свежая копия на рабочем ПК. Её сохранили в 10:40.']
];
let exampleIndex=0;
function example(step){
  exampleIndex=(exampleIndex+step+examples.length)%examples.length;
  const [question,labels,answer]=examples[exampleIndex];
  $('#question').textContent=question;
  $('.machines').querySelectorAll('small').forEach((el,i)=>{el.textContent=labels[i]});
  $('.markers').querySelectorAll('i').forEach((el,i)=>el.classList.toggle('current',exampleIndex===i));
  $('#answer').textContent=answer;
}
$('#prev').onclick=()=>example(-1);
$('#next').onclick=()=>example(1);
$('#multiAccess').hidden=!hosted;
$('a[href="#access"]').onclick=()=>{$('#access').open=true};

// Illustrative conversations only. No device requests or live account data.
const stories=$('.transcripts');
const storyButtons=document.querySelectorAll('.story-options button');
function playStory(){
  stories.classList.remove('playing');
  void stories.offsetWidth; // Replay even after all CSS animations have finished.
  stories.classList.add('playing');
}
storyButtons.forEach(button=>button.onclick=()=>{
  for(const item of storyButtons){
    item.setAttribute('aria-pressed',String(item===button));
    const story=document.getElementById(item.getAttribute('aria-controls'));
    if(item===button)story.removeAttribute('aria-hidden');
    else story.setAttribute('aria-hidden','true');
  }
  playStory();
});
$('#replayStory').onclick=playStory;
if('IntersectionObserver' in window){
  const firstView=new IntersectionObserver(entries=>{
    if(!entries.some(entry=>entry.isIntersecting))return;
    firstView.disconnect();
    if(!stories.classList.contains('playing'))playStory();
  },{rootMargin:"20px"});
  firstView.observe(stories);
}
