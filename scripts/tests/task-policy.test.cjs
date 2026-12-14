const fs=require('node:fs'),path=require('node:path'),vm=require('node:vm'),assert=require('node:assert/strict');
const source=fs.readFileSync(path.join(__dirname,'../../internal/web/static/app.js'),'utf8');
const begin=source.indexOf('  // Account task selection;');const end=source.indexOf('  // ===== Unified Cruise Scheduler =====',begin);assert(begin>=0&&end>begin);
const keys=['daily_login','ai_devspace_try','hm_daily_case_view','hm_star_case_repo','ai_native_daily_case','star_practice_repo','issue_feedback_practice_repo','hm_weekly_case_experience','ai_native_weekly_issue','publish_work_gallery','codearts_daily_sign'];
const tasks=keys.map((key,i)=>({key,label:key,cycle:key==='codearts_daily_sign'||i<5?'daily':i<9?'weekly':'monthly',mode:'API',reward:'+10',gitcode:[3,5,6,8].includes(i)}));
const nodes=new Map();function $(id){if(!nodes.has(id))nodes.set(id,{value:'',textContent:'',innerHTML:'',disabled:false,className:'',classList:{toggle(){}},setAttribute(){},addEventListener(){},click(){}});return nodes.get(id)}
const presets=['sign','no-gitcode','all','custom'].map(name=>({dataset:{taskPolicyPreset:name}}));const tabs=['times','tasks'].map(name=>({dataset:{schedulerTab:name},classList:{toggle(){}},setAttribute(){}}));
let saved=null;const calls=[];let failedSave=false;
const context={$,console,esc:s=>String(s),state:{overview:{accounts:[{id:'fixture-a'},{id:'fixture-b'}]},sigs:{}},document:{querySelectorAll:s=>s==='[data-scheduler-tab]'?tabs:s==='[data-task-policy-preset]'?presets:[]},toast(){},refreshOverview:async()=>{},api:async(url,options={})=>{calls.push([url,options]);if(options.method==='POST'){if(failedSave)return{error:'保存失败'};saved=JSON.parse(options.body);return{ok:true}}return{id:'fixture-a',tasks,enabled:Object.fromEntries(keys.map(k=>[k,true]))}}};
vm.createContext(context);vm.runInContext(source.slice(begin,end),context);
(async()=>{
  context.syncTaskPolicyAccounts();await context.loadTaskPolicy();assert.equal($('taskPolicySave').disabled,false);assert.equal($('taskPolicyApplyAll').disabled,false);
  presets[0].onclick();assert.match($('taskPolicyEnabledSummary').textContent,/2 \/ 11/);await $('taskPolicySave').onclick();assert.equal(saved.id,'fixture-a');assert.equal(saved.apply_all,undefined);assert.equal(Object.values(saved.enabled).filter(Boolean).length,2);assert(saved.enabled.daily_login);assert(saved.enabled.codearts_daily_sign);
  presets[1].onclick();await $('taskPolicySave').onclick();for(const t of tasks){assert.equal(saved.enabled[t.key],!t.gitcode)}
  await $('taskPolicyApplyAll').onclick();assert.equal(saved.apply_all,true);assert.equal(saved.id,'fixture-a');for(const t of tasks){assert.equal(saved.enabled[t.key],!t.gitcode)}
  $('taskPolicyAccountSelect').value='fixture-b';await $('taskPolicyAccountSelect').onchange();await context.loadTaskPolicy();presets[0].onclick();await $('taskPolicySave').onclick();assert.equal(saved.id,'fixture-b');
  failedSave=true;await $('taskPolicySave').onclick();assert.equal($('taskPolicyMessage').className,'inline-alert error');assert.equal($('taskPolicySave').disabled,false);
  context.state.overview.accounts=[{id:'fixture-a'}];context.syncTaskPolicyAccounts();assert.equal($('taskPolicyApplyAll').disabled,true);
  context.state.overview.accounts=[];context.syncTaskPolicyAccounts();assert.equal($('taskPolicySave').disabled,true);assert.equal($('taskPolicyApplyAll').disabled,true);
  console.log('PASS: per-account policies, apply-all sync, sign-only preset, GitCode preset, errors and empty-account controls');
})().catch(e=>{console.error(e);process.exitCode=1});
