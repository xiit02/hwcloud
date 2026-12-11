const fs = require('node:fs');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '../../internal/web/static/app.js'), 'utf8');
const start = source.indexOf('  function renderBindBanner(');
const end = source.indexOf('  // ===== Unified Cruise Scheduler =====', start);
assert(start >= 0 && end > start);
const code = source.slice(start, end);
const tick = async () => { for (let i = 0; i < 16; i++) await Promise.resolve(); };
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, c => ({ '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;' }[c]));
function fixture({ saved = true, user = 'saved-user', apiSave, delayInitial = false } = {}) {
  const nodes = {}, calls = [], toasts = [], pending = [];
  const makeNode = (id) => nodes[id] ||= { id, value:'', textContent:'', innerHTML:'', disabled:false, placeholder:'', className:'', classList:{add(){},remove(){}}, addEventListener(){},focus(){},closest(){return {classList:{add(){},remove(){}}}} };
  const siteBtn = makeNode('mockOAuth'); siteBtn.dataset = { siteBind: 'aidev-bind' };
  const state = { overview:{ app:{ platform:'linux/amd64' } }, gcDetailCache:{}, sigs:{} };
  const acc = { id:'mock-account', gitcode_user:user, gitcode_pass_saved:saved, gitcode_bind_state:'bound', gitcode_bind_msg:'三站已绑定', gitcode_bind_detail:{hoh_bound:true,aidev_bound:true,harmony_bound:true} };
  const binding = () => ({ state:'bound',msg:'三站已绑定',all_done:true,hoh_bound:true,aidev_bound:true,harmony_bound:true,hoh_user:acc.gitcode_user,aidev_user:acc.gitcode_user,harmony_user:acc.gitcode_user });
  const context = { state, esc, console, document:{querySelectorAll(selector){return selector.includes('data-site-bind')?[siteBtn]:[]}}, $:makeNode, closeModal(){}, refreshOverview(){}, toast:(...args)=>toasts.push(args),
    openModal(title, html){
      for (const match of html.matchAll(/id="([^"]+)"/g)) makeNode(match[1]);
      nodes.gcUserInput.value = user; nodes.gcBindBox.innerHTML = html;
      nodes.gcSaveLoginBtn.textContent='验证并保存 GitCode';
    },
    api:async(url, options)=>{
      calls.push({url,options});
      if (url === '/api/accounts/gitcode') return apiSave ? apiSave(url,options) : {ok:true,credentials_verified:true,gitcode_username:'canonical-user'};
      if (url.includes('/bindstate')) {
        if (delayInitial && !context.initialReleased) { const stale=binding(); return new Promise(resolve => pending.push(()=>resolve(stale))); }
        return binding();
      }
      if (url.includes('/api/accounts/run')) return {ok:true,msg:'OAuth 绑定成功'};
      throw Error('unexpected endpoint');
    }
  };
  vm.createContext(context); vm.runInContext(code,context); context.openGitCodeModal(acc);
  return { context,acc,state,nodes,calls,toasts,siteBtn,pending };
}
(async()=>{
  {
    const {context}=fixture();
    const unbound=context.renderBindBanner('unbound','','',null);
    assert.equal((unbound.match(/data-site-bind=/g)||[]).length,3,'unbound state must expose all three existing OAuth actions');
    assert.equal((unbound.match(/>未绑定</g)||[]).length,3);
    const unknown=context.renderBindBanner('info','','',null);
    assert.equal((unknown.match(/>待核对</g)||[]).length,3,'unknown state must not claim a confirmed binding result');
    assert(!unknown.includes('data-site-bind='));
    const mixed=context.renderBindBanner('partial','','',{hoh_bound:true,hoh_user:'<unsafe>',aidev_bound:false,harmony_err:'<error>'});
    assert.match(mixed,/已绑定 · &lt;unsafe&gt;/);
    assert.match(mixed,/data-site-bind="aidev-bind"/);
    assert.match(mixed,/data-site-retry/);
    assert(!mixed.includes('<unsafe>'));
  }
  {
    const f=fixture({apiSave:()=>({error:'用户名或密码错误'})});await tick();f.calls.length=0;f.toasts.length=0;
    const green=f.nodes.gcBindBox.innerHTML;
    f.nodes.gcPassInput.value='mock-invalid-input';
    await f.nodes.gcSaveLoginBtn.onclick();
    assert.equal(f.calls.length,1);assert.equal(f.calls[0].url,'/api/accounts/gitcode');assert.equal(f.calls[0].options.timeoutMs,240000);
    assert.equal(f.acc.gitcode_user,'saved-user');assert.equal(f.nodes.gcBindBox.innerHTML,green);
    assert.match(f.nodes.gcActionMsg.textContent,/验证失败：用户名或密码错误，输入未保存；华为云三站绑定关系仍存在，但不代表 GitCode 当前可正常登录/);
    const failureMessage=f.nodes.gcActionMsg.textContent;await f.nodes.gcCheckBindBtn.onclick();
    assert.equal(f.nodes.gcActionMsg.textContent,failureMessage,'binding refresh must not hide credential failure');
    assert(!f.toasts.some(t=>t[1]==='ok'));assert.equal(f.nodes.gcSaveLoginBtn.disabled,false);assert.equal(f.nodes.gcSaveLoginBtn.textContent,'验证并保存 GitCode');
  }
  {
    const f=fixture();await tick();f.calls.length=0;
    f.nodes.gcUserInput.value='new-input-user';f.nodes.gcPassInput.value='mock-new-input';
    await f.nodes.gcSaveLoginBtn.onclick();
    assert.equal(f.calls.filter(c=>c.url==='/api/accounts/gitcode').length,1);
    assert.equal(f.calls.filter(c=>c.url.includes('/api/accounts/run')).length,0);
    assert.equal(f.acc.gitcode_user,'canonical-user');assert.equal(f.acc.gitcode_pass_saved,true);
    assert.equal(f.nodes.gcUserInput.value,'canonical-user');assert.equal(f.nodes.gcPassInput.value,'');assert.match(f.nodes.gcPassInput.placeholder,/已验证并保存/);
    assert(f.calls.filter(c=>c.url.includes('/bindstate')).length===3);
    assert.equal(f.acc.gitcode_bind_detail,null);assert.equal(f.acc.gitcode_bind_state,'');
  }
  {
    const f=fixture({apiSave:()=>({ok:true})});await tick();f.calls.length=0;
    await f.nodes.gcSaveLoginBtn.onclick();
    assert.equal(f.acc.gitcode_user,'saved-user');assert(!f.toasts.some(t=>t[1]==='ok'));
    assert.match(f.nodes.gcActionMsg.textContent,/尚未确认/);
  }
  {
    const f=fixture();await tick();f.calls.length=0;
    await f.siteBtn.onclick();
    assert.equal(f.calls.filter(c=>c.url==='/api/accounts/gitcode').length,0,'unchanged saved credentials must skip verification');
    assert.equal(f.calls.filter(c=>c.url.includes('name=aidev-bind')).length,1);
  }
  for (const change of ['password','username','unsaved']) {
    const f=fixture({saved:change!=='unsaved'});await tick();f.calls.length=0;
    if(change==='password')f.nodes.gcPassInput.value='mock-changed-input';
    if(change==='username')f.nodes.gcUserInput.value='changed-user';
    await f.siteBtn.onclick();
    assert.equal(f.calls[0].url,'/api/accounts/gitcode',change);
    assert.equal(f.calls.filter(c=>c.url.includes('name=aidev-bind')).length,1);
  }
  {
    const f=fixture({apiSave:()=>({error:'用户名或密码错误'})});await tick();f.calls.length=0;f.toasts.length=0;
    f.nodes.gcPassInput.value='mock-invalid-input';await f.siteBtn.onclick();
    assert.equal(f.calls.length,1);assert(!f.calls.some(c=>c.url.includes('/api/accounts/run')));
    assert.match(f.nodes.gcActionMsg.textContent,/输入未保存/);assert(!f.toasts.some(t=>t[1]==='ok'));
  }
  {
    const f=fixture({delayInitial:true});await tick();
    f.context.initialReleased=true;
    f.nodes.gcUserInput.value='new-input-user';f.nodes.gcPassInput.value='mock-new-input';
    await f.nodes.gcSaveLoginBtn.onclick();
    const refreshed=f.nodes.gcBindBox.innerHTML;
    f.pending.forEach(resolve=>resolve());await tick();
    assert.equal(f.nodes.gcBindBox.innerHTML,refreshed,'stale refresh must not replace verified credential state');
  }
  console.log('PASS: 10 GitCode UI scenarios; three-site states, verified save only, no second login run, failures stay errors, binding relationship preserved, OAuth conditional verification, stale refresh isolation.');
})().catch(e=>{console.error(e);process.exitCode=1});
