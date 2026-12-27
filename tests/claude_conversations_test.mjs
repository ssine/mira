import assert from "node:assert/strict";
import test from "node:test";
import fs from "node:fs/promises";
import vm from "node:vm";
import { claudeTrace, ClaudeRuntime, claudeHistoryAcknowledgementRequired } from "../server/public/claude.js";
import { antigravityTrace, summarizeSteps } from "../server/public/antigravity.js";
import { conversationPageReader } from "../server/public/conversation-pages.js";
import { isNativeEngine } from "../server/public/engines.js";
import { accountGroups, accountNode } from "../server/public/codex-accounts.js";
import { AccountSpend } from "../server/public/account-spend.js";

test("API errors in success-shaped results show the provider error text", () => {
 const rows = [{seq:1,turnId:"turn",payload:{type:"result",subtype:"success",is_error:true,
  result:"API Error: Request rejected (429) · No available OAuth accounts in pool"}}];
 const error = claudeTrace(rows,{activeTurn:"turn"}).trace.find(item=>item.kind==="error");
 assert.match(error.body,/429.*No available OAuth accounts/);
 assert.notEqual(error.body,"success");
});

test("turn-end forkability marks completed/interrupted turns forkable and excludes failed turns", () => {
  const claudeRows = [
    { seq: 1, turnId: "t1", payload: { type: "assistant", message: { id: "m1", content: [{ type: "text", text: "Done 1" }] } } },
    { seq: 2, turnId: "t1", payload: { type: "mira_completed" } },
    { seq: 3, turnId: "t2", payload: { type: "assistant", message: { id: "m2", content: [{ type: "text", text: "Partial 2" }] } } },
    { seq: 4, turnId: "t2", payload: { type: "mira_completed", failed: true } },
    { seq: 5, turnId: "t3", payload: { type: "assistant", message: { id: "m3", content: [{ type: "text", text: "Stopped 3" }] } } },
    { seq: 6, turnId: "t3", payload: { type: "mira_execution_stopped", message: "stopped" } },
  ];
  const ct = claudeTrace(claudeRows).trace.filter((i) => i.kind === "assistant");
  assert.deepEqual(ct.map((i) => [i.turnId, i.turnForkable]), [["t1", true], ["t2", false], ["t3", false]]);

  const agyRows = [
    { seq: 1, turnId: "a1", createdAt: "2026-12-08T10:00:00Z", payload: { type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "OK 1" } } } },
    { seq: 2, turnId: "a1", createdAt: "2026-12-08T10:00:05Z", payload: { type: "finished", status: "completed" } },
    { seq: 3, turnId: "a2", createdAt: "2026-12-08T10:01:00Z", payload: { type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Cut 2" } } } },
    { seq: 4, turnId: "a2", createdAt: "2026-12-08T10:01:05Z", payload: { type: "finished", status: "interrupted" } },
    { seq: 5, turnId: "a3", createdAt: "2026-12-08T10:02:00Z", payload: { type: "acp", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Bad 3" } } } },
    { seq: 6, turnId: "a3", createdAt: "2026-12-08T10:02:05Z", payload: { type: "finished", status: "failed", error: "boom" } },
  ];
  const at = antigravityTrace(agyRows).trace.filter((i) => i.kind === "assistant");
  assert.deepEqual(at.map((i) => [i.turnId, i.turnForkable]), [["a1", true], ["a2", true], ["a3", false]]);
});

test("history acknowledgement is conservative for older Servers and distinct from historical completeness", () => {
  assert.equal(claudeHistoryAcknowledgementRequired({ persistence: "incomplete" }), true);
  assert.equal(claudeHistoryAcknowledgementRequired({ persistence: "incomplete", historyAcknowledgementRequired: false }), false);
  assert.equal(claudeHistoryAcknowledgementRequired({ persistence: "incomplete", historyAcknowledgementRequired: true }), true);
  assert.equal(claudeHistoryAcknowledgementRequired({ persistence: "saved" }), false);
});

test("same account name stays separated by engine, including expense endpoints", () => {
 const node = { nodeId: "wsl", codexAccounts: [{ name: "Mafia", nodeAccountId: "c" }], claudeAccounts: [{ engine:"claude", name:"Mafia", nodeAccountId:"a", configured:true }] };
 const groups = accountGroups([node]); assert.equal(groups.length,2); assert.notEqual(groups[0].key,groups[1].key);
 assert.equal(accountNode(node,"a").engine,"claude");
 for (const g of groups) assert.match(AccountSpend.prototype.urlFor(g.key,"7d"), new RegExp(`/v1/${g.engine}/accounts/cost-history\\?name=Mafia`));
});

test("native projections replace stream prose, merge tool results, and retain native questions", () => {
 const rows = [
 {type:"mira_user",text:"hello"},
 {type:"stream_event",event:{type:"message_start",message:{id:"m"}}},
 {type:"stream_event",event:{type:"content_block_delta",index:0,delta:{type:"text_delta",text:"part"}}},
 {type:"assistant",uuid:"final",timestamp:"2026-09-30T01:02:03.456Z",message:{id:"m",content:[{type:"text",text:"full"},{type:"tool_use",id:"t",name:"Read",input:{path:"a"}}]}},
 {type:"user",message:{content:[{type:"tool_result",tool_use_id:"t",content:"output"}]}},
 {type:"assistant",parent_tool_use_id:"t",message:{content:[{type:"text",text:"child only"}]}},
 {type:"mira_question",questionId:"q",questions:[{question:"Choose"}]},
 {type:"result",duration_ms:100,total_cost_usd:1}
 ].map((payload,seq)=>({seq,payload,turnId:"turn"}));
 const view=claudeTrace(rows,{activeTurn:"turn"});
 assert.deepEqual(view.trace.filter(x=>x.kind==="assistant"&&x.body).map(x=>x.body),["full"]);
 assert.equal(view.trace.find(x=>x.kind==="assistant"&&x.body).completedAt,"2026-09-30T01:02:03.456Z");
 assert.equal(view.trace.find(x=>x.kind==="assistant"&&x.body).timingScope,"recorded");
 assert.equal(view.trace.filter(x=>x.kind==="tool").length,1);assert.match(view.trace.find(x=>x.kind==="tool").body,/output/);
 assert.equal(view.questions.size,1);
 assert.equal(claudeTrace([...rows,{seq:99,payload:{type:"mira_answer",questionId:"q",answers:{a:"yes"}}}]).questions.size,0);
});

test("questions remain visible outside tool groups and expire with their owning turn", () => {
 const question={seq:1,turnId:"turn",payload:{type:"mira_question",questionId:"q",questions:[{question:"Choose a target"}]}};
 const pending=claudeTrace([question],{activeTurn:"turn"});
 assert.equal(pending.trace[0].kind,"question");
 assert.equal(pending.trace[0].body,"Choose a target");
 assert.equal(pending.trace[0].questionState,"pending");
 assert.equal(pending.questions.size,1);
 for(const activeTurn of [null,"next-turn"]) {
  const ended=claudeTrace([question],{activeTurn});
  assert.equal(ended.questions.size,0);
  assert.equal(ended.trace[0].questionState,"cancelled");
 }
 for(const type of ["mira_completed","mira_interrupt_requested","mira_execution_stopped"]) {
  const ended=claudeTrace([question,{seq:2,turnId:"turn",payload:{type}}],{activeTurn:"turn"});
  assert.equal(ended.questions.size,0,"terminal events override a stale session snapshot");
 }
 const answered=claudeTrace([question,{seq:2,turnId:"turn",payload:{type:"mira_answer",questionId:"q",answers:{"Choose a target":"WSL"}}}]);
 assert.equal(answered.questions.size,0);
 assert.equal(answered.trace[0].questionState,"answered");
 assert.equal(answered.trace[0].body,"Choose a target\nWSL");
});

test("confirmed worker exit explains incomplete history in the transcript", () => {
 const view=claudeTrace([{seq:1,turnId:"turn",payload:{type:"mira_execution_stopped",degraded:true,message:"执行进程已退出，未收到完整的结束记录。"}}]);
 assert.equal(view.trace[0].kind,"error");
 assert.equal(view.trace[0].title,"执行已停止");
 assert.match(view.trace[0].body,/未收到完整的结束记录/);
});

test("reloading an unknown Claude or Antigravity turn retains its input reservation", async () => {
 const app=await fs.readFile(new URL("../server/public/app.js",import.meta.url),"utf8");
 const start=app.indexOf("function acceptThreadActivity(");
 const agent={persistedActivity:new Map(),activeTurns:new Map(),turnThreads:new Map(),threads:[]};
 const context=vm.createContext({agent,isNativeEngine,acceptThreadTokenUsage(){},rememberThreadCost(){},
  $:()=>({querySelector:()=>null}),threadActivity:id=>agent.persistedActivity.get(id)});
 vm.runInContext(app.slice(start,app.indexOf("\nfunction renderThreadStates",start)),context);
 context.acceptThreadActivity({threadId:"claude",engine:"claude",activity:{state:"unknown",turnId:"turn",generation:1,itemCount:5}});
 assert.equal(agent.activeTurns.get("claude"),"turn");
 assert.equal(agent.persistedActivity.get("claude").state,"unknown");
 context.acceptThreadActivity({threadId:"agy",engine:"antigravity",activity:{state:"unknown",turnId:"agy-turn",generation:1,itemCount:5}});
 assert.equal(agent.activeTurns.get("agy"),"agy-turn");
 context.acceptThreadActivity({threadId:"codex",engine:"codex",activity:{state:"unknown",turnId:"other",generation:1,itemCount:5}});
 assert.equal(agent.activeTurns.has("codex"),false);
});

test("tool calls carry readable activities, keep their images, and omit sub-agent task events", () => {
 const png = {type:"image",source:{type:"base64",media_type:"image/png",data:"AAAA"}};
 const use = (id,name,input,timestamp) => ({type:"assistant",uuid:`a-${id}`,timestamp,message:{id:`m-${id}`,content:[{type:"tool_use",id,name,input}]}});
 const done = (id,content,timestamp,extra={}) => ({type:"user",uuid:`u-${id}`,timestamp,...extra,message:{content:[{type:"tool_result",tool_use_id:id,content}]}});
 const rows = [
 {type:"system",subtype:"init",cwd:"/work/repo/"},
 {type:"mira_user",text:"go"},
 use("bash","Bash",{command:"go test ./...",description:"Run tests"},"2026-09-30T01:00:00Z"),
 done("bash","ok","2026-09-30T01:00:38Z"),
 use("edit","Edit",{file_path:"/work/repo/app.js",old_string:"a",new_string:"b"}),
 done("edit","updated",undefined,{tool_use_result:{filePath:"/work/repo/app.js",structuredPatch:[{lines:[" x","-a","+b","+c"]}]}}),
 use("write","Write",{file_path:"/elsewhere/new.md",content:"one\ntwo\n"}),
 done("write","created",undefined,{toolUseResult:{type:"create",content:"one\ntwo\n",structuredPatch:[]}}),
 use("shot","Read",{file_path:"/work/repo/shot.png"}),
 done("shot",[png,{type:"text",text:"image"}]),
 use("agent","Agent",{description:"调查超时",prompt:"…",subagent_type:"general-purpose"}),
 {type:"system",subtype:"task_started",task_id:"x",description:"调查超时"},
 {type:"system",subtype:"task_notification",task_id:"x",status:"completed",summary:"done"},
 done("agent","report"),
 use("mcp","mcp__home_nodes__process",{action:"list"}),
 {type:"assistant",uuid:"think",message:{id:"m-think",content:[{type:"thinking",thinking:"**Checking** the result"}]}},
 use("grep","Grep",{pattern:"TODO",path:"/work/repo/src"}),
 ].map((payload,seq)=>({seq,payload,turnId:"turn"}));
 const view = claudeTrace(rows,{activeTurn:"turn"});
 const tools = Object.fromEntries(view.trace.filter(x=>x.kind==="tool").map(x=>[x.key.slice(5),x.activity]));
 assert.deepEqual(tools.bash,{status:"completed",durationMs:38000,actions:[{kind:"run",label:"go test ./...",title:"Run tests"}]});
 assert.deepEqual(tools.edit.actions,[{kind:"edit",label:"app.js",added:2,removed:1}]);
 assert.deepEqual(tools.write.actions,[{kind:"create",label:"/elsewhere/new.md",added:2,removed:0}]);
 assert.deepEqual(tools.shot.actions,[{kind:"read",label:"shot.png"}]);
 assert.deepEqual(tools.agent.actions,[{kind:"agent",label:"调查超时"}]);
 assert.deepEqual(tools.mcp,{status:"running",durationMs:null,actions:[{kind:"tool",label:"home_nodes · process"}]});
 assert.deepEqual(tools.grep.actions,[{kind:"search",label:"“TODO”（src）"}]);
 // Output images follow their tool as Codex-style image cards.
 const keys = view.trace.map(x=>x.key), shot = view.trace.find(x=>x.kind==="image");
 assert.deepEqual(shot.image,{url:"data:image/png;base64,AAAA"});
 assert.equal(shot.turnId,"turn");
 assert.ok(keys.indexOf(shot.key) > keys.indexOf("tool:shot"));
 assert.equal(view.trace.find(x=>x.key==="tool:shot").body.includes("AAAA"),false);
 assert.equal(view.trace.some(x=>x.title==="子任务"),false);
 assert.equal(view.trace.find(x=>x.kind==="reasoning").body,"**Checking** the result");
 // The turn ended without these results.
 const ended = claudeTrace(rows).trace.filter(x=>x.activity?.status==="interrupted").map(x=>x.key);
 assert.deepEqual(ended,["tool:mcp","tool:grep"]);
});

test("Claude block completion keeps streaming identity until the whole message stops", async () => {
 for (const reloaded of [false,true]) {
  let seq=0, data=[];
  const runtime=new ClaudeRuntime(async()=>({data,cursor:seq,earliest:1,session:{}}));
  const poll=async(...payloads)=>{
   data=payloads.map(payload=>({seq:++seq,turnId:"turn",payload}));
   return (await runtime.history({threadId:"s",sessionId:"s"},{poll:true})).trace;
  };
  const stream=event=>({type:"stream_event",event});
  const prose=trace=>trace.filter(item=>item.kind==="assistant").map(item=>item.body);
  const saved=(uuid,type,value)=>({type:"assistant",uuid,message:{id:"m",content:[{type,[type=== "thinking"?"thinking":"text"]:value}]}});
  if (!reloaded) await poll(stream({type:"message_start",message:{id:"m"}}));
  await poll(saved("thinking","thinking","Consider the question"));
  await poll(stream({type:"content_block_stop",index:0}),stream({type:"content_block_start",index:1,content_block:{type:"text",text:""}}));
  assert.deepEqual(prose(await poll(stream({type:"content_block_delta",index:1,delta:{type:"text_delta",text:"Hello"}}))),["Hello"],"body remains live after the thinking block is saved");
  assert.deepEqual(prose(await poll(stream({type:"content_block_delta",index:1,delta:{type:"text_delta",text:" world"}}))),["Hello world"]);
  assert.deepEqual(prose(await poll(saved("text","text","Hello world"))),["Hello world"],"saved text replaces the transient body before message_stop");
  const final=await poll(stream({type:"content_block_stop",index:1}),stream({type:"message_stop"}),{type:"result",duration_ms:50});
  assert.deepEqual(prose(final),["Hello world"]);
  assert.equal(final.find(item=>item.kind==="assistant").turnElapsedMs,50);
  assert.equal([...runtime.rows.values()].some(row=>row.payload.type==="stream_event"),false,"stopped message deltas are released");
  assert.deepEqual(prose(await poll({type:"assistant",uuid:"another-answer",message:{id:"another-message",content:[{type:"text",text:"Hello world"}]}})),["Hello world","Hello world"],"different messages with identical prose remain distinct");
 }
});

test("a child message ending between parent deltas does not clear the parent stream", async () => {
 let seq=0,data=[];
 const runtime=new ClaudeRuntime(async()=>({data,cursor:seq,session:{}}));
 const poll=async(...payloads)=>{
  data=payloads.map(payload=>({seq:++seq,turnId:"turn",payload}));
  return (await runtime.history({threadId:"s",sessionId:"s"},{poll:true})).trace;
 };
 const stream=(event,parent_tool_use_id=null)=>({type:"stream_event",event,parent_tool_use_id});
 await poll(stream({type:"message_start",message:{id:"parent"}}),stream({type:"content_block_delta",index:0,delta:{type:"text_delta",text:"First "}}));
 await poll(stream({type:"message_start",message:{id:"child"}},"tool"),stream({type:"content_block_delta",index:0,delta:{type:"text_delta",text:"Child text"}},"tool"));
 await poll({type:"assistant",parent_tool_use_id:"tool",message:{id:"child",content:[{type:"text",text:"Child text"}]}},stream({type:"message_stop"},"tool"));
 const live=await poll(stream({type:"content_block_delta",index:0,delta:{type:"text_delta",text:"answer"}}));
 assert.deepEqual(live.filter(item=>item.kind==="assistant").map(item=>item.body),["First answer"]);
 const final=await poll({type:"assistant",message:{id:"parent",content:[{type:"text",text:"First answer"}]}},stream({type:"message_stop"}));
 assert.deepEqual(final.filter(item=>item.kind==="assistant").map(item=>item.body),["First answer"]);
 assert.equal([...runtime.rows.values()].some(row=>row.payload.type==="stream_event"),false);
});

test("mixed pagination keeps both cursors, all projects, and does not restart an exhausted engine", async () => {
 const calls=[];
 const reader=conversationPageReader(async url=>{
  const u=new URL(url,"https://example.test"),engine=u.pathname.split("/")[2],cursor=u.searchParams.get("cursor");calls.push([engine,cursor]);
  return {paged:true,projects:[{key:"same",count:engine==="claude"?70:engine==="antigravity"?3:2}],data:[{threadId:engine+(cursor||"head"),updatedAt:"2026-01-01"}],nextCursor:engine==="claude"&&!cursor?"next":null};
 },()=>"claude");
 const first=await reader(new URLSearchParams({view:"roots"}));assert.equal(first.paged,true);assert.equal(first.projects[0].count,75);assert.equal(first.data.length,3);
 const second=await reader(new URLSearchParams({view:"roots",cursor:first.nextCursor}));assert.equal(second.paged,true);assert.deepEqual(second.data.map(x=>x.threadId),["claudenext"]);assert.equal(second.nextCursor,null);assert.equal(second.projects[0].count,75);
 assert.deepEqual(calls,[["codex",null],["claude",null],["antigravity",null],["claude","next"]]);
});

test("project directories are ordered by latest activity across engines", async () => {
 const reader=conversationPageReader(async url=>url.startsWith("/v1/antigravity/") ? {} : url.startsWith("/v1/claude/")
  ?{paged:true,data:[],projects:[{key:"claude-only",count:1,updatedAt:"2026-10-01T09:00:00Z"},{key:"shared",count:1,updatedAt:"2026-10-01T08:00:00Z"}]}
  :{paged:true,data:[],projects:[{key:"shared",count:2,updatedAt:"2026-09-30T00:00:00Z"},{key:"codex-only",count:1,updatedAt:"2026-10-01T08:30:00Z"}]},()=>"codex");
 const page=await reader(new URLSearchParams({view:"roots"}));
 assert.deepEqual(page.projects.map(p=>[p.key,p.count,p.updatedAt]),[["claude-only",1,"2026-10-01T09:00:00Z"],["codex-only",1,"2026-10-01T08:30:00Z"],["shared",3,"2026-10-01T08:00:00Z"]]);
});

test("lost native turn response reuses exactly the same request and account",async()=>{
 const requests=[];const runtime=new ClaudeRuntime(async (_url,options)=>{requests.push(JSON.parse(options.body));if(requests.length===1)throw new Error("lost");return{turnId:"ok"};});
 await assert.rejects(runtime.send({sessionId:"s"},{text:"one",nodeAccountId:"A"}));
 await runtime.send({sessionId:"s"},{text:"two",nodeAccountId:"B"});assert.deepEqual(requests[0],requests[1]);
});

test("added messages render where Claude read them and report unread ones", () => {
 const steer=(id,text)=>({type:"mira_steer",steerId:id,text,message:{role:"user",content:[{type:"text",text}]}});
 const lifecycle=(id,state)=>({type:"command_lifecycle",command_uuid:id,state});
 const reply=(id,text)=>({type:"assistant",uuid:id,message:{id,content:[{type:"text",text}]}});
 const rows=[
  {type:"mira_user",text:"start"},steer("read","read me"),lifecycle("read","queued"),steer("rejected","resent"),{type:"mira_steer_rejected",steerId:"rejected"},
  steer("waiting","later"),lifecycle("waiting","queued"),reply("a","first"),lifecycle("read","started"),reply("b","second"),
 ].map((payload,seq)=>({seq,payload,turnId:"turn"}));
 const users=view=>view.trace.filter(x=>x.kind==="user"||x.kind==="assistant").map(x=>[x.body,x.steerState]);
 assert.deepEqual(users(claudeTrace(rows,{activeTurn:"turn"})),[["start",undefined],["first",undefined],["read me","inserted"],["second",undefined],["later","queued"]]);
 // A stop cancels a waiting message; one never started by a turn that ended is also unread.
 assert.equal(claudeTrace(rows).trace.find(x=>x.key==="steer:waiting").steerState,"cancelled");
 const stopped=[...rows,{seq:20,turnId:"turn",payload:lifecycle("waiting","cancelled")},{seq:21,turnId:"turn",payload:reply("c","stopped")}];
 assert.deepEqual(users(claudeTrace(stopped,{activeTurn:"turn"})).slice(-2),[["later","cancelled"],["stopped",undefined]]);
 // A result that names the message places it when no start was recorded.
 const listed=[...rows,{seq:20,turnId:"turn",payload:{type:"result",user_message_uuids:["waiting"]}}];
 assert.equal(claudeTrace(listed).trace.find(x=>x.key==="steer:waiting").steerState,"inserted");
});

test("lost steer response retries the same request, and a finished turn clears it",async()=>{
 const requests=[];let fail=true;
 const runtime=new ClaudeRuntime(async (url,options)=>{requests.push([url,JSON.parse(options.body)]);if(fail){fail=false;throw new Error("lost");}return{accepted:true};});
 await assert.rejects(runtime.steer({sessionId:"s"},{expectedTurnId:"t",text:"one"}));
 await runtime.steer({sessionId:"s"},{expectedTurnId:"t",text:"two"});
 assert.deepEqual(requests[0],requests[1]);assert.equal(requests[0][0],"/v1/claude/sessions/s/steer");
 assert.equal(runtime.steerRequests.size,0);
 for(const code of ["turn_not_steerable","execution_unknown"]) {
  const finished=new ClaudeRuntime(async()=>{throw Object.assign(new Error("rejected"),{status:409,code});});
  await assert.rejects(finished.steer({sessionId:"s"},{expectedTurnId:"t",text:"one"}));assert.equal(finished.steerRequests.size,0);
 }
});

test("reconciled Claude fallback uses the refreshed history acknowledgement", async () => {
 const app=await fs.readFile(new URL("../server/public/app.js",import.meta.url),"utf8");
 const start=app.indexOf("async function sendClaudeMessage(");
 let current={threadId:"s",sessionId:"s",persistence:"pending"},focused=false;
 const context=vm.createContext({
  currentAgentThread:()=>current,agent:{activeTurns:new Map([["s","t"]])},
  claudeRuntime:{turnRequests:new Map(),steerRequests:new Map()},
  async steerClaudeTurn(){current={...current,persistence:"incomplete",historyAcknowledgementRequired:true};return {text:"draft",attachments:[]};},
  claudeHistoryAcknowledgementRequired,$:()=>({checked:false,focus(){focused=true;}}),
  selectedAccountNode(){assert.fail("must not start another turn before acknowledgement");},
 });
 context.nativeRuntime = () => context.claudeRuntime; context.conversationEngine = () => "claude";
 vm.runInContext(app.slice(start,app.indexOf('\n$("#claudeReconcile")',start)),context);
 await assert.rejects(context.sendClaudeMessage("draft",[],{}),/已知晓，使用已保存的记录继续/);
 assert.equal(focused,true);
});

test("Claude rejected input only falls back after verified completion", async () => {
 const app=await fs.readFile(new URL("../server/public/app.js",import.meta.url),"utf8");
 const start=app.indexOf("async function steerClaudeTurn(");
 const source=app.slice(start,app.indexOf("\nasync function sendClaudeMessage(",start));
 // Scenarios: steer verdict, reconcile results in order (then "unknown" or "stopped" repeats), turn end.
 const scenarios={
  unknown:{steer:"unknown",probes:["unknown"],active:()=>"t"},
  lost_while_finishing:{steer:"finishing",probes:["unknown"],active:()=>"t"},
  different_turn:{steer:"finishing",probes:["stopped"],active:()=>"other"},
  finished:{steer:"finishing",probes:["stopped"],active:()=>null},
  recovered:{steer:"finishing",probes:["stopped"]},
  slow_probe:{steer:"finishing",probes:["unknown","unknown","stopped"],endsAfter:3},
  unknown_then_finished:{steer:"unknown",probes:["unknown","stopped"],endsAfter:2},
 };
 for (const [scenario,plan] of Object.entries(scenarios)) {
  const phases=[],calls=[],attachments=[{path:"/uploaded.png"}];
  let reads=0,uploads=0,reloads=0,probes=0,clock=0;
  const unknown=()=>Object.assign(new Error("无法确认上一轮是否已停止"),{status:409,code:"execution_unknown"});
  const context=vm.createContext({
   agent:{activeTurns:new Map([["s","t"]])},dashboardNodes:new Map(),
   claudeRuntime:{steerRequests:new Map(),cursor:10,
    async steer(){throw plan.steer==="unknown"?unknown():Object.assign(new Error("finishing"),{status:409,code:"turn_not_steerable"});},
    async call(path,body){
     calls.push(path);
     if(path.endsWith("/reconcile")) {
      assert.deepEqual(Object.keys(body),[]);
      const result=plan.probes[Math.min(probes++,plan.probes.length-1)];
      if(result==="unknown")throw unknown();
      return {state:result};
     }
     reads++;
     if(plan.active)return {activeTurn:plan.active()};
     return {activeTurn:reads>(plan.endsAfter??1)?null:"t"};
    }},
   async prepareTurnInput(){uploads++;return {nativeAttachments:attachments};},
   updateReplyProgress(_progress,value){phases.push(value.phase);},
   async loadClaudeTranscript(){reloads++;},setTimeout:(callback,delay)=>{clock+=delay;callback();},
   Date:{now:()=>clock},
  });
  context.nativeRuntime = () => context.claudeRuntime;
  vm.runInContext(source,context);
  const sending=context.steerClaudeTurn({threadId:"s",sessionId:"s"},"draft",[],{});
  if(["finished","recovered","slow_probe","unknown_then_finished"].includes(scenario)) {
   const input=await sending;
   assert.equal(input.text,"draft",scenario);assert.equal(input.attachments,attachments);
   assert.equal(reloads,1,"refresh history acknowledgement before sending a new turn");
  } else {
   await assert.rejects(sending,error=>scenario==="different_turn"?/另一轮/.test(error.message):error.code==="execution_unknown"&&/消息未发送/.test(error.message));
   assert.equal(reloads,0);
  }
  assert.equal(uploads,1);
  assert.equal(phases.some(phase=>phase.includes("已结束")),false);
  // An execution that stays unknown is never treated as stopped; it fails
  // within the short confirmation window instead of waiting two minutes.
  if(["unknown","lost_while_finishing"].includes(scenario))assert.ok(clock>15_000&&clock<20_000,`${scenario} waited ${clock} ms`);
 }
});

test("empty native pages preserve the legacy Codex full-tree contract", async () => {
 const rows=[{threadId:"root"},{threadId:"child",parentThreadId:"root",activity:{state:"running"}}];
 const reader=conversationPageReader(async url=>url.startsWith("/v1/codex/")?{data:rows}:{paged:true,data:[],projects:[],nextCursor:"native-next"},()=>"codex");
 const page=await reader(new URLSearchParams({view:"roots"}));
 assert.equal(page.paged,false);assert.equal(page.nextCursor,null);assert.deepEqual(page.data,rows);
});

test("sending or reselecting during a native history read starts a fresh poll", async () => {
 const app=await fs.readFile(new URL("../server/public/app.js",import.meta.url),"utf8");
 const start=app.indexOf("async function loadClaudeTranscript(");
 const reads=[],timers=[];
 const context=vm.createContext({agent:{threadId:"s",selectionEpoch:1,threads:[{threadId:"s"}],activeTurns:new Map()},claudeHistoryJob:null,claudePollTimer:null,claudeLive:null,
  claudeRuntime:{history:()=>new Promise(resolve=>reads.push(resolve))},clearTimeout(){},setTimeout:callback=>timers.push(callback),document:{body:{dataset:{view:"agentView"}}}});
 context.nativeRuntime = () => context.claudeRuntime;
 vm.runInContext(app.slice(start,app.indexOf("\nfunction claudeQuestionForm",start)),context);
 const old=context.loadClaudeTranscript("s");
 context.agent.selectionEpoch++;
 const current=context.loadClaudeTranscript("s");
 assert.equal(reads.length,2,"new selection must not join an obsolete read");
 reads[0](null);await old;assert.equal(timers.length,0);
 reads[1](null);await current;assert.equal(timers.length,1,"current selection keeps polling");
});

test("account model IDs borrow effort levels from the SDK alias and expose the account default effort", async () => {
 const efforts=["low","medium","high","xhigh","max"];
 const catalog=[{value:"default",resolvedModel:"claude-opus-5-5[1m]",displayName:"Default",supportedEffortLevels:efforts},
  {value:"opus",resolvedModel:"claude-opus-5-5",displayName:"Opus 5.5",supportedEffortLevels:efforts},
  {value:"legacy",resolvedModel:"claude-legacy",displayName:"Legacy",supportsEffort:false}];
 const runtime=new ClaudeRuntime(async url=>url.endsWith("/describe")?{models:catalog}:{status:"ready"});
 const node=provider=>({nodeId:"wsl",nodeAccountId:"a",reportedAppServer:{provider}});
 const configured=await runtime.models(node({model:"claude-opus-5-5",effort:"xhigh"}));
 assert.equal(configured.defaultModel,"claude-opus-5-5");assert.equal(configured.configuredReasoningEffort,"xhigh");
 assert.deepEqual(configured.models[0],{model:"claude-opus-5-5",displayName:"Opus 5.5",description:"账号默认模型",supportedReasoningEfforts:efforts.map(reasoningEffort=>({reasoningEffort}))});
 const longContext=await runtime.models(node({model:"claude-opus-5-5[1m]"}));
 assert.equal(longContext.models[0].displayName,"Default");assert.equal(longContext.models[0].supportedReasoningEfforts.length,5);
 assert.equal(longContext.configuredReasoningEffort,null);
 assert.equal((await runtime.models(node({model:"opus"}))).models.length,3,"catalog values are not duplicated");
 const unknown=await runtime.models(node({model:"claude-unknown"}));
 assert.deepEqual(unknown.models[0].supportedReasoningEfforts,[]);
 assert.equal((await runtime.models(node({model:"legacy"}))).models.length,3);
});

test("Claude user input shows the recorded model-facing message", () => {
 const png = {type:"image",source:{type:"base64",media_type:"image/png",data:"AAAA"}};
 const sent = "看图\n\n已附加文件（暂存在当前运行节点）：\n- `a.png`：`/tmp/a.png`";
 const rows = [
  // Current workers send attachment paths as text; the agent opens the files itself.
  {seq:1,turnId:"turn",payload:{type:"mira_user",text:"看图",attachments:[{name:"a.png",path:"/tmp/a.png"}],
   message:{role:"user",content:[{type:"text",text:sent}]}}},
  // Older records carried inline images; they still render as image cards.
  {seq:2,turnId:"turn",payload:{type:"mira_steer",steerId:"s",text:"再看",message:{role:"user",content:[{type:"text",text:"再看"},png]}}},
  {seq:3,turnId:"turn",payload:{type:"command_lifecycle",command_uuid:"s",state:"started"}},
  // Records without a message fall back to the request fields.
  {seq:4,turnId:"turn",payload:{type:"mira_user",text:"旧",attachments:[{name:"b.txt",path:"/tmp/b.txt"}]}},
 ];
 const trace = claudeTrace(rows,{activeTurn:"turn"}).trace;
 assert.deepEqual(trace.map(x=>[x.kind,x.image?.url ?? x.body]),[
  ["user",sent],
  ["user","再看"],["image","data:image/png;base64,AAAA"],
  ["user","旧\n附件：b.txt"],
 ]);
 // Unsupported or non-inline sources are not rendered.
 const other = claudeTrace([{seq:1,payload:{type:"mira_user",text:"x",message:{content:[{type:"image",source:{type:"url",url:"https://x"}}]}}}]).trace;
 assert.equal(other.some(x=>x.kind==="image"),false);
});

test("Claude compaction renders like Codex with its summary", () => {
 const row = (seq,payload,turnId="turn") => ({seq,turnId,payload});
 const boundary = {type:"system",subtype:"compact_boundary",uuid:"b",timestamp:"2026-10-02T18:47:00Z",
  compact_metadata:{trigger:"auto",pre_tokens:167625,post_tokens:5554,preserved_messages:{anchor_uuid:"sum"}}};
 const summary = {type:"user",uuid:"sum",isSynthetic:true,message:{role:"user",content:[{type:"text",text:"Summary:\n1. 发版"}]}};
 const running = claudeTrace([row(1,{type:"mira_user",text:"继续"}),row(2,{type:"system",subtype:"status",status:"compacting"})],{activeTurn:"turn"}).trace;
 assert.deepEqual(running.at(-1).kind,"compaction");
 assert.match(running.at(-1).body,/正在压缩/);
 const rows = [row(1,{type:"mira_user",text:"继续"}),row(2,{type:"system",subtype:"status",status:"compacting"}),
  row(3,{type:"system",subtype:"status",status:"compacting",uuid:"again"}),
  row(4,{type:"system",subtype:"status",status:null,compact_result:"success"}),row(4.5,boundary),row(5,summary),
  row(6,{type:"assistant",uuid:"a",message:{id:"m",content:[{type:"text",text:"好的"}]}})];
 const trace = claudeTrace(rows,{activeTurn:"turn"}).trace;
 assert.deepEqual(trace.map(x=>x.kind),["user","compaction","assistant"]);
 const card = trace[1];
 assert.equal(card.title,"上下文自动压缩");
 assert.equal(card.body,"较早的上下文已自动压缩（167,625 → 5,554 tokens）。");
 assert.equal(card.compactionSummary,"Summary:\n1. 发版");
 // Native sub-agent history marks the summary instead of linking it.
 const child = claudeTrace([row(1,{type:"system",subtype:"compact_boundary",uuid:"b",compactMetadata:{trigger:"manual",preTokens:9000}}),
  row(2,{type:"user",uuid:"s",isCompactSummary:true,message:{role:"user",content:"摘要"}})],{child:true}).trace;
 assert.deepEqual(child.map(x=>[x.kind,x.title,x.body,x.compactionSummary]),[["compaction","上下文压缩","较早的上下文已压缩（压缩前 9,000 tokens）。","摘要"]]);
 // A compaction cut off with its turn leaves no running notice.
 assert.equal(claudeTrace(rows.slice(0,2)).trace.some(x=>x.kind==="compaction"),false);
});

test("root history asks for scoped rows, continues past omitted pages and reports poll backlog", async () => {
 const urls=[];const pages=[
  {data:[],cursor:900,earliest:500,more:true,session:{}},            // only omitted subagent rows
  {data:[{seq:10,turnId:"t",payload:{type:"mira_user",text:"hi"}}],cursor:10,earliest:10,more:false,session:{}},
  {data:[],cursor:2900,earliest:0,more:true,session:{}}];
 const runtime=new ClaudeRuntime(async url=>{urls.push(url);return pages.shift();});
 const thread={threadId:"s",sessionId:"s"};
 const latest=await runtime.history(thread);
 assert.match(urls[0],/scope=root/);
 assert.equal(latest.nextCursor,500,"an empty scoped page still advances the older-history cursor");
 const older=await runtime.history(thread,{older:true});
 assert.match(urls[1],/before=500/);
 assert.equal(older.nextCursor,null,"more:false marks the beginning");
 const poll=await runtime.history(thread,{poll:true});
 assert.match(urls[2],/after=900/);
 assert.equal(poll.more,true);
 const child=new ClaudeRuntime(async url=>{urls.push(url);return {data:[],cursor:0,earliest:0,session:{}};});
 await child.history({threadId:"c",sessionId:"s",subpath:"subagents/a"});
 assert.doesNotMatch(urls.at(-1),/scope=root/);
});

test("live deltas render after their durable position, yield to saved blocks and stay out of the cache", async () => {
 const session={activeTurn:"t"};
 const pages=[{data:[{seq:5,turnId:"t",payload:{type:"mira_user",text:"hi"}}],cursor:5,earliest:5,more:false,session}];
 const runtime=new ClaudeRuntime(async()=>pages.shift()??{data:[],cursor:5,earliest:0,more:false,session});
 const thread={threadId:"s",sessionId:"s"};
 await runtime.history(thread);
 const delta=(id,text,extra={})=>({id,turnId:"t",afterSeq:5,payload:{type:"stream_event",event:{type:"content_block_delta",index:0,delta:{type:"text_delta",text}},...extra}});
 assert.equal(runtime.acceptLive("s",[{id:1,turnId:"t",afterSeq:5,payload:{type:"stream_event",event:{type:"message_start",message:{id:"m"}}}},delta(2,"Hel"),delta(3,"lo")]),true);
 assert.equal(runtime.acceptLive("other",[delta(4,"x")]),false,"another conversation's stream is ignored");
 assert.equal(runtime.acceptLive("s",[{id:5,turnId:"t",afterSeq:5,payload:{type:"system",subtype:"thinking_tokens"}}]),false);
 let trace=runtime.current(thread).trace;
 assert.deepEqual(trace.map(i=>[i.kind,i.body]),[["user","hi"],["assistant","Hello"]]);
 assert.equal(runtime.liveCursor,5);
 assert.equal(runtime.snapshot().rows.length,1,"ephemeral rows are never cached");
 // The durable block arrives through a poll; the partial text is replaced, not duplicated.
 pages.push({data:[{seq:9,turnId:"t",payload:{type:"assistant",uuid:"a",message:{id:"m",content:[{type:"text",text:"Hello"}]}}}],cursor:9,session});
 await runtime.history(thread,{poll:true});
 runtime.acceptLive("s",[{id:6,turnId:"t",afterSeq:9,payload:{type:"stream_event",event:{type:"message_stop"}}}]);
 trace=runtime.current(thread).trace;
 assert.deepEqual(trace.map(i=>[i.kind,i.body]),[["user","hi"],["assistant","Hello"]]);
 assert.equal([...runtime.rows.values()].filter(r=>r.live).length,0,"completed streams are pruned");
 // Partial output of an ended turn is dropped; a reset clears what remains.
 runtime.acceptLive("s",[delta(7,"stale")]);
 runtime.session={activeTurn:null};
 assert.ok(!runtime.current(thread).trace.some(i=>i.body==="stale"));
 runtime.session=session; runtime.acceptLive("s",[delta(8,"more")]); runtime.resetLive();
 assert.equal([...runtime.rows.values()].filter(r=>r.live).length,0);
});

test("a Claude command shows its own description like the terminal, while counts stay by kind", async () => {
 const { activitySummary, summarizeActivities } = await import("../server/public/trace-activity.js");
 const rows=[{seq:1,turnId:"t",payload:{type:"assistant",uuid:"a",message:{id:"m",content:[
  {type:"tool_use",id:"b1",name:"Bash",input:{command:"sed -n 1,80p docs/thread-list-pagination.md",description:"Read pagination doc"}},
  {type:"tool_use",id:"b2",name:"Bash",input:{command:"ls"}}]}}}];
 const [described, plain] = claudeTrace(rows,{activeTurn:"t"}).trace.filter(x=>x.kind==="tool").map(x=>x.activity);
 assert.equal(activitySummary(described),"Read pagination doc");
 assert.equal(activitySummary(plain),"正在执行 ls");
 assert.equal(activitySummary({...described,status:"failed"}),"Read pagination doc · 失败");
 assert.equal(summarizeActivities([described,plain]),"执行 × 2");
});

test("each Claude item records the Node and working directory it was written on", () => {
 const text=(uuid,value)=>({type:"assistant",uuid,message:{id:`m-${uuid}`,content:[{type:"text",text:value}]}});
 const rows=[
  {type:"mira_user",text:"first"}, text("a","before any init: see README.md"),
  {type:"system",subtype:"init",cwd:"/work/repo/"}, text("b","in the repository: src/app.js"),
  {type:"system",subtype:"init",cwd:"/work/other"}, text("c","after cd: docs/guide.md"),
 ].map((payload,seq)=>({seq,payload,turnId:"turn"}));
 const origin=key=>claudeTrace(rows,{activeTurn:"turn",source:{nodeId:"node-1",cwd:"/session"}}).trace.find(item=>item.key===`claude:${key}:0`).sourceContext;
 // The session's own directory applies until the SDK reports one.
 assert.deepEqual(origin("a"),{nodeId:"node-1",cwd:"/session"});
 assert.deepEqual(origin("b"),{nodeId:"node-1",cwd:"/work/repo"});
 assert.deepEqual(origin("c"),{nodeId:"node-1",cwd:"/work/other"});
 // Callers that give no origin (titles, tests) get items without one.
 assert.equal(claudeTrace(rows,{activeTurn:"turn"}).trace.some(item=>"sourceContext" in item),false);
 // The runtime supplies the session's Node and directory.
 const runtime=new ClaudeRuntime(async()=>({}));
 runtime.restore("session",{rows:rows.map(row=>({...row})),cursor:rows.length,earliest:null});
 const viaRuntime=runtime.trace({runtimeNodeId:"node-2",cwd:"/session"},"turn").trace.find(item=>item.key==="claude:b:0");
 assert.deepEqual(viaRuntime.sourceContext,{nodeId:"node-2",cwd:"/work/repo"});
});

test("a finished turn reports its output rate outside tool execution, only when the whole turn is loaded", async () => {
 const { formatOutputRate } = await import("../server/public/trace-activity.js");
 const at=second=>`2026-11-01T00:00:${String(second).padStart(2,"0")}.000Z`;
 const turn=[
 {type:"mira_user",text:"go"},
 {type:"assistant",uuid:"a1",timestamp:at(10),message:{id:"m1",content:[{type:"tool_use",id:"t1",name:"Bash",input:{}},{type:"tool_use",id:"t2",name:"Bash",input:{}}]}},
 {type:"user",timestamp:at(30),message:{content:[{type:"tool_result",tool_use_id:"t1",content:"one"}]}},
 {type:"user",timestamp:at(40),message:{content:[{type:"tool_result",tool_use_id:"t2",content:"two"}]}},
 {type:"assistant",uuid:"a2",timestamp:at(50),message:{id:"m2",content:[{type:"text",text:"done"}]}},
 {type:"result",duration_ms:50000,usage:{output_tokens:1000}}
 ].map((payload,seq)=>({seq,payload,turnId:"turn"}));
 const reply=rows=>claudeTrace(rows).trace.find(item=>item.kind==="assistant"&&item.body);
 // Two overlapping tools cover 30 s of the 50 s turn once.
 assert.deepEqual(reply(turn).turnOutputRate,{outputTokens:1000,activeMs:20000});
 assert.equal(formatOutputRate(reply(turn).turnOutputRate),"50 tok/s");
 // A page that starts inside the turn cannot know its tool time.
 assert.equal(reply(turn.slice(2)).turnOutputRate,undefined);
 assert.equal(reply([...turn.slice(0,5),{seq:9,turnId:"turn",payload:{type:"result",duration_ms:50000}}]).turnOutputRate,undefined);
 // A steered turn has one result per SDK turn: the rate follows the latest
 // result and only subtracts tools that ran since the previous one.
 const steered=[...turn,
 {type:"assistant",uuid:"a3",timestamp:at(52),message:{id:"m3",content:[{type:"tool_use",id:"t3",name:"Bash",input:{}}]}},
 {type:"user",timestamp:at(56),message:{content:[{type:"tool_result",tool_use_id:"t3",content:"three"}]}},
 {type:"assistant",uuid:"a4",timestamp:at(58),message:{id:"m4",content:[{type:"text",text:"more"}]}},
 {type:"result",duration_ms:8000,usage:{output_tokens:100}}
 ].map((row,seq)=>row.payload?{...row,seq}:{seq,payload:row,turnId:"turn"});
 const rated=claudeTrace(steered).trace.filter(item=>item.turnOutputRate);
 assert.deepEqual(rated.map(item=>[item.body,item.turnOutputRate]),[["more",{outputTokens:100,activeMs:4000}]]);
 assert.equal(formatOutputRate({outputTokens:1234,activeMs:10000}),"123 tok/s");
 assert.equal(formatOutputRate({outputTokens:55,activeMs:10000}),"5.5 tok/s");
 for (const rate of [null,{outputTokens:0,activeMs:5000},{outputTokens:10,activeMs:900}]) assert.equal(formatOutputRate(rate),"");
});

test("Antigravity preserves account identity, streamed replies, ACP tools and questions", async () => {
  const node = { nodeId: "n", codexAccounts: [{ nodeAccountId:"c", name:"same" }],
    claudeAccounts: [{ engine:"claude", nodeAccountId:"l", name:"same" }],
    antigravityAccounts: [{ engine:"antigravity", nodeAccountId:"a", name:"same", authType:"google" }] };
  assert.equal(accountNode(node,"a").engine, "antigravity");
  assert.equal(accountGroups([node]).length, 3);
  const acp = update => ({ type:"acp", update });
  const events = [{ type:"user",text:"hello" },
    acp({sessionUpdate:"agent_message_chunk",content:{type:"text",text:"one"}}),
    acp({sessionUpdate:"agent_message_chunk",content:{type:"text",text:" two"}}),
    acp({sessionUpdate:"tool_call",toolCallId:"f",title:"Edit",rawInput:{path:"a"}}),
    acp({sessionUpdate:"tool_call_update",toolCallId:"f",status:"completed",content:[{type:"diff",path:"a",oldText:"before",newText:"after"}]}),
    {type:"question",questionId:"q",method:"session/request_permission",params:{options:[{optionId:"allow",name:"Allow once"}]}}];
  const rows=events.map((payload,i)=>({payload,seq:i+1,turnId:"t"}));
  const runtime=new ClaudeRuntime(async url=>{
    assert.match(url,/^\/v1\/antigravity\/sessions\/s\/events\?/);
    return {data:rows,cursor:rows.length,more:false,session:{activeTurn:"t"}};
  },"antigravity");
  const {trace,questions}=await runtime.history({threadId:"s",sessionId:"s"});
  assert.equal(trace[1].body,"one two");
  assert.equal(trace[1].rowSeq,2);
  assert.equal(trace.filter(i=>i.title==="Edit").length,1);
  assert.match(trace[2].body,/before[\s\S]*after/);
  assert.equal(questions.get("q").questions[0].options[0].value,"allow");
});

test("Antigravity update_steps, ACP plan updates, and Claude TodoWrite project into live workflow steps", () => {
  const acp = update => ({ type: "acp", update });
  const rows = [
    { seq: 1, turnId: "t1", payload: { type: "user", text: "refactor portal" } },
    { seq: 2, turnId: "t1", payload: acp({ sessionUpdate: "tool_call", toolCallId: "s1", title: "Run update_steps", rawInput: { steps: [
      { status: "in_progress", title: "Inspect layout" },
      { status: "pending", title: "Update CSS" },
      { status: "pending", title: "Run tests" },
    ] } }) },
    { seq: 3, turnId: "t1", payload: acp({ sessionUpdate: "tool_call_update", toolCallId: "s1", status: "completed", rawOutput: {} }) },
    { seq: 4, turnId: "t1", payload: { type: "user", text: "also test mobile", steer: true } },
    { seq: 5, turnId: "t1", payload: acp({ sessionUpdate: "tool_call", toolCallId: "s2", title: "Run update_steps", rawInput: JSON.stringify({ steps: [
      { status: "done", title: "Inspect layout" },
      { status: "skipped", title: "Update CSS" },
      { status: "in_progress", title: "Run tests" },
    ] }) }) },
  ];
  const first = antigravityTrace(rows.slice(0, 3), { activeTurn: "t1" });
  assert.equal(first.steps.turnId, "t1");
  assert.deepEqual(first.steps.items.map(s => [s.status, s.title]), [
    ["in_progress", "Inspect layout"], ["pending", "Update CSS"], ["pending", "Run tests"],
  ]);
  assert.equal(first.trace[1].title, "更新步骤（0/3）");
  assert.match(first.trace[1].body, /▶ Inspect layout/);
  assert.match(first.trace[1].activity.actions[0].label, /更新步骤 · 0\/3 · Inspect layout/);

  // A steer keeps the running turn's steps; the next update_steps replaces them.
  const steered = antigravityTrace(rows.slice(0, 4), { activeTurn: "t1" });
  assert.equal(steered.steps.items.length, 3);
  const updated = antigravityTrace(rows, { activeTurn: "t1" });
  assert.deepEqual(summarizeSteps(updated.steps.items), {
    total: 3, done: 1, skipped: 1, failed: 0, inProgress: ["Run tests"], complete: false,
    current: "Run tests", count: "1/3 · 1 跳过",
  });

  // ACP standard plan updates also populate steps; a fresh primary turn resets them.
  const planned = antigravityTrace([...rows, { seq: 6, turnId: "t1", payload: acp({ sessionUpdate: "plan", entries: [
    { content: "Step A", status: "completed" }, { content: "Step B", status: "failed" },
  ] }) }], { activeTurn: "t1" });
  assert.deepEqual(planned.steps.items, [{ title: "Step A", status: "done" }, { title: "Step B", status: "failed" }]);
  assert.equal(summarizeSteps(planned.steps.items).count, "1/2 · 1 失败");
  const nextTurn = antigravityTrace([...rows, { seq: 7, turnId: "t2", payload: { type: "user", text: "unrelated question" } }], { activeTurn: "t2" });
  assert.equal(nextTurn.steps, null);

  // Claude TodoWrite uses the same normalized step structure.
  const claude = claudeTrace([
    { seq: 1, turnId: "c1", payload: { type: "mira_user", text: "do work" } },
    { seq: 2, turnId: "c1", payload: { type: "assistant", uuid: "a1", message: { id: "m1", content: [
      { type: "tool_use", id: "todo", name: "TodoWrite", input: { todos: [
        { content: "Read code", status: "completed" },
        { content: "Patch bug", status: "in_progress" },
      ] } },
    ] } } },
  ], { activeTurn: "c1" });
  assert.deepEqual(claude.steps.items, [{ title: "Read code", status: "done" }, { title: "Patch bug", status: "in_progress" }]);
});

test("antigravityTrace projects turn elapsed time, output rate, and lazy or inline tool images", () => {
  const acp = update => ({ type: "acp", update });
  const t0 = "2026-12-06T12:00:00.000Z";
  const t2 = "2026-12-06T12:00:02.000Z";
  const t12 = "2026-12-06T12:00:12.000Z";
  const t28 = "2026-12-06T12:00:28.000Z";
  const t30 = "2026-12-06T12:00:30.000Z";
  const t32 = "2026-12-06T12:00:32.000Z";
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
  const rows = [
    { seq: 1, turnId: "t1", createdAt: t0, payload: { type: "user", text: "Read screenshots" } },
    { seq: 2, turnId: "t1", createdAt: t2, payload: acp({ sessionUpdate: "tool_call", toolCallId: "img1", kind: "read", title: "File a.png" }) },
    { seq: 3, turnId: "t1", createdAt: t12, payload: acp({
      sessionUpdate: "tool_call_update", toolCallId: "img1", status: "completed",
      rawOutput: "Showing binary file of type image/png",
      content: [
        { type: "content", content: { type: "text", text: "Showing binary file of type image/png" } },
        { type: "content", content: { type: "image", mimeType: "image/png", href: "/v1/antigravity/sessions/s1/image?seq=3&index=0" } },
      ],
    }) },
    // Repeated update with the same image href must not duplicate the image card.
    { seq: 4, turnId: "t1", createdAt: t12, payload: acp({
      sessionUpdate: "tool_call_update", toolCallId: "img1", status: "completed",
      content: [{ type: "content", content: { type: "image", mimeType: "image/png", href: "/v1/antigravity/sessions/s1/image?seq=3&index=0" } }],
    }) },
    { seq: 5, turnId: "t1", createdAt: t28, payload: acp({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Saw the screenshot." } }) },
    { seq: 6, turnId: "t1", createdAt: t28, payload: acp({ sessionUpdate: "agent_message_chunk", content: { type: "image", mimeType: "image/jpg", data: png } }) },
    { seq: 7, turnId: "t1", createdAt: t30, payload: { type: "result", result: { stopReason: "end_turn", usage: { inputTokens: 1000, cachedReadTokens: 2000, outputTokens: 2400 } } } },
    { seq: 8, turnId: "t1", createdAt: t32, payload: { type: "finished", status: "completed" } },
  ];
  const { trace } = antigravityTrace(rows, { activeTurn: null });
  const images = trace.filter(item => item.kind === "image");
  assert.equal(images.length, 2);
  assert.deepEqual(images[0].image, { href: "/v1/antigravity/sessions/s1/image?seq=3&index=0" });
  assert.equal(images[0].key, "agy:3:img:0");
  assert.equal(images[1].image.url, `data:image/jpeg;base64,${png}`);
  const tool = trace.find(item => item.kind === "tool");
  assert.doesNotMatch(tool.body, /"type":\s*"image"/);
  const assistant = trace.find(item => item.kind === "assistant");
  assert.equal(assistant.turnElapsedMs, 30000);
  assert.equal(assistant.turnCompletedAt, t30);
  assert.deepEqual(assistant.turnOutputRate, { outputTokens: 2400, activeMs: 20000 });
});

test("antigravityTrace omits output rate when a steered turn misses steer results and sums when complete", () => {
  const acp = update => ({ type: "acp", update });
  const at = s => `2026-12-06T13:00:${String(s).padStart(2, "0")}.000Z`;
  const missingSteerResult = [
    { seq: 1, turnId: "t1", createdAt: at(0), payload: { type: "user", text: "first" } },
    { seq: 2, turnId: "t1", createdAt: at(10), payload: { type: "user", text: "steer", steer: true } },
    { seq: 3, turnId: "t1", createdAt: at(10), payload: { type: "steer_ack", requestId: "s1" } },
    { seq: 4, turnId: "t1", createdAt: at(45), payload: acp({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Done." } }) },
    { seq: 5, turnId: "t1", createdAt: at(50), payload: { type: "result", result: { stopReason: "end_turn", usage: { outputTokens: 300 } } } },
    { seq: 6, turnId: "t1", createdAt: at(51), payload: { type: "finished", status: "completed" } },
  ];
  const partialAssistant = antigravityTrace(missingSteerResult, { activeTurn: null }).trace.find(i => i.kind === "assistant");
  assert.equal(partialAssistant.turnElapsedMs, 50000);
  assert.equal(partialAssistant.turnCompletedAt, at(50));
  assert.equal(partialAssistant.turnOutputRate, undefined);

  const completeSteer = [
    ...missingSteerResult.slice(0, 4),
    { seq: 5, turnId: "t1", createdAt: at(12), payload: acp({ sessionUpdate: "tool_call", toolCallId: "tc1", title: "Run" }) },
    { seq: 6, turnId: "t1", createdAt: at(22), payload: acp({ sessionUpdate: "tool_call_update", toolCallId: "tc1", status: "completed" }) },
    { seq: 7, turnId: "t1", createdAt: at(50), payload: { type: "result", steer: true, result: { stopReason: "end_turn", usage: { outputTokens: 3700 } } } },
    { seq: 8, turnId: "t1", createdAt: at(50), payload: { type: "result", result: { stopReason: "end_turn", usage: { outputTokens: 300 } } } },
    { seq: 9, turnId: "t1", createdAt: at(51), payload: { type: "finished", status: "completed" } },
  ];
  const completeAssistant = antigravityTrace(completeSteer, { activeTurn: null }).trace.find(i => i.kind === "assistant");
  assert.equal(completeAssistant.turnElapsedMs, 50000);
  assert.deepEqual(completeAssistant.turnOutputRate, { outputTokens: 4000, activeMs: 40000 });
});

test("Antigravity list rows populate sidebar tokens and cost directly via acceptThreadActivity with zero lazy refetches", async () => {
  const app = await fs.readFile(new URL("../server/public/app.js", import.meta.url), "utf8");
  const acceptUsageSrc = app.slice(app.indexOf("function acceptThreadTokenUsage("), app.indexOf("\nfunction threadTokenDisplay(", app.indexOf("function acceptThreadTokenUsage(")));
  const acceptActivitySrc = app.slice(app.indexOf("function acceptThreadActivity("), app.indexOf("\nfunction renderThreadStates(", app.indexOf("function acceptThreadActivity(")));
  const costSrc = app.slice(app.indexOf("function rememberThreadCost("), app.indexOf("\nfunction acceptThreadReadState(", app.indexOf("function rememberThreadCost(")));
  const keySrc = app.slice(app.indexOf("function conversationCostKey("), app.indexOf("\nfunction renderConversationCost(", app.indexOf("function conversationCostKey(")));

  const threads = [
    {
      threadId: "agy-root", engine: "antigravity", generation: 1, itemCount: 10, subagentCount: 1, hasSubagents: true,
      updatedAt: "2026-12-14T00:00:00.000Z", activeTurn: null,
      activity: { state: "idle", generation: 1, itemCount: 10 },
      tokenUsage: { inputTokens: 40000, cachedInputTokens: 20000, outputTokens: 3000, status: "complete" },
      costEstimate: { amount: 0.11, status: "complete", includesSubagents: true, subagentCount: 1 },
      tokenUsageSummary: {
        total: { inputTokens: 40000, cachedInputTokens: 20000, outputTokens: 3000, status: "complete" },
        self: { inputTokens: 30000, cachedInputTokens: 15000, outputTokens: 2000, status: "complete" },
        subagents: { inputTokens: 10000, cachedInputTokens: 5000, outputTokens: 1000, status: "complete" },
        includesSubagents: true, subagentCount: 1, scope: "antigravity_session",
      },
    },
    {
      threadId: "agy-sub", engine: "antigravity", subpath: "subagent/00000000-0000-4000-8000-000000000009",
      generation: 1, itemCount: 4, subagentCount: 0, hasSubagents: false,
      updatedAt: "2026-12-14T00:00:00.000Z",
      activity: { state: "idle", generation: 1, itemCount: 4 },
      tokenUsage: { inputTokens: 10000, cachedInputTokens: 5000, outputTokens: 1000, status: "complete" },
      costEstimate: { amount: 0.03, status: "complete" },
      tokenUsageSummary: {
        total: { inputTokens: 10000, cachedInputTokens: 5000, outputTokens: 1000, status: "complete" },
        self: { inputTokens: 10000, cachedInputTokens: 5000, outputTokens: 1000, status: "complete" },
        includesSubagents: false, scope: "antigravity_subagent",
      },
    },
  ];
  const rows = threads.map(t => ({
    dataset: { threadRow: t.threadId },
    closest: () => null,
    getBoundingClientRect: () => ({ top: 10, bottom: 50, height: 40 }),
  }));
  const fetched = [];
  const snapshots = new Map();
  const agent = {
    threads,
    tokenUsages: new Map(),
    costEstimates: new Map(),
    costRequests: new Map(),
    costRetryAfter: new Map(),
    costFrame: null,
    persistedActivity: new Map(),
    activeTurns: new Map(),
    turnThreads: new Map(),
    readStates: new Map(),
    threadId: null,
  };
  const context = vm.createContext({
    AbortSignal,
    agent,
    agentThreadDrawerOpen: true,
    document: { hidden: false, body: { dataset: { view: "agentView" } } },
    $: () => ({
      getBoundingClientRect: () => ({ top: 0, bottom: 500 }),
      querySelector: () => null,
      querySelectorAll: () => rows,
    }),
    isNativeEngine: engine => engine === "claude" || engine === "antigravity",
    threadActivity: id => agent.persistedActivity.get(id) ?? { state: "idle" },
    acceptThreadReadState: () => {},
    clientCache: { writeSnapshot: (name, value) => snapshots.set(name, value) },
    readConversation: async id => { fetched.push(id); return {}; },
    renderThreadStates: () => {},
    requestAnimationFrame: cb => cb(),
  });
  vm.runInContext(`${acceptUsageSrc}\n${acceptActivitySrc}\n${keySrc}\n${costSrc}`, context);

  for (const thread of threads) context.acceptThreadActivity(thread);
  assert.equal(agent.costEstimates.get("agy-root").estimate.amount, 0.11);
  assert.equal(agent.costEstimates.get("agy-root").tokenUsageSummary.includesSubagents, true);
  assert.equal(agent.tokenUsages.get("agy-root").usage.inputTokens, 40000);
  assert.equal(agent.costEstimates.get("agy-sub").estimate.amount, 0.03);
  assert.equal(agent.tokenUsages.get("agy-sub").usage.outputTokens, 1000);
  assert.ok(snapshots.has("costs"));

  // Sidebar lazy cost loader must skip rows whose list payload already supplied costEstimate.
  context.loadVisibleSidebarCosts();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(fetched, [], "Antigravity list rows with projected costs must not trigger per-row sidebar fetches");
});

test("bounded Android snapshots retain newest durable events and the exclusive older cursor", async () => {
  for (const engine of ["claude", "antigravity"]) {
    const thread = { threadId: "t", sessionId: "s" };
    const runtime = new ClaudeRuntime(async url => {
      assert.equal(new URL(url, "https://example.test").searchParams.get("before"), "7");
      return { data: [{ seq: 4, payload: {} }], cursor: 4, earliest: 4, more: false, session: {} };
    }, engine);
    runtime.reset("t");
    runtime.cursor = 12;
    for (const seq of [7, 12, 4]) runtime.rememberRow({ seq, payload: {} });
    runtime.rememberRow({ seq: 13, payload: {}, live: true });
    const snapshot = runtime.snapshot(2);
    assert.deepEqual(snapshot.rows.map(item => item.seq), [7, 12]);
    assert.equal(snapshot.cursor, 12);
    assert.equal(snapshot.earliest, 7);
    assert.equal(runtime.snapshot().rows.length, 3);
    runtime.restore("t", snapshot);
    await runtime.history(thread, { older: true, trace: false });
    assert.equal(runtime.earliest, null);
    assert.equal(runtime.rows.size, 3);
    runtime.restored = false;
    runtime.session = { activeTurn: "active" };
    assert.equal(runtime.trimHistory(2), false);
    runtime.session.activeTurn = null;
    assert.equal(runtime.trimHistory(2), true);
    assert.equal(runtime.earliest, 7);
    assert.deepEqual([...runtime.rows.keys()], [7, 12]);
  }
});
