const fs=require('fs'),vm=require('vm'),assert=require('node:assert/strict');
const path=require('node:path');
const source=fs.readFileSync(path.join(__dirname,'../../internal/web/static/app.js'),'utf8');
const start=source.indexOf('  async function runAccountTask(');
const end=source.indexOf("  $('btnTriggerKeepalive')",start);
assert(start>=0&&end>start);
async function check(overview,expectedCalls,expectedMessage){
 const calls=[],toasts=[];
 const context={state:{overview},api:async(...args)=>{calls.push(args);return {msg:'任务已启动'}},toast:(...args)=>toasts.push(args),refreshOverview:async()=>{}};
 vm.createContext(context);vm.runInContext(source.slice(start,end),context);
 await context.runAccountTask('all','daily');
 assert.equal(calls.length,expectedCalls);
 if(expectedMessage)assert(toasts.some(t=>t[0].includes(expectedMessage)&&t[1]==='err'));
}
(async()=>{await check({accounts:[]},0,'暂无华为云账号');await check({accounts:[{id:'test'}]},1);await check(null,1);console.log('PASS: empty accounts send no API request; populated/unknown state still uses backend validation');})().catch(e=>{console.error(e);process.exitCode=1});