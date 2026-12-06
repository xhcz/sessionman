import {spawnSync} from 'node:child_process'
import {mkdtemp,mkdir,copyFile,readFile,readdir,writeFile,rm} from 'node:fs/promises'
import {existsSync,writeFileSync} from 'node:fs'
import {createRequire} from 'node:module'
import {tmpdir} from 'node:os'
import {dirname,join,resolve} from 'node:path'
import {fileURLToPath,pathToFileURL} from 'node:url'
import {isDeepStrictEqual} from 'node:util'

const binary=resolve(process.argv[2]??'bin/ax')
const protocolDir=process.argv[3]??''
const fixtures=join(dirname(fileURLToPath(import.meta.url)),'fixtures','transcript-fidelity')
const home=await mkdtemp(join(tmpdir(),'sessionman-transcript-fidelity-'))
// Every session store and the pi resume dir are derived from HOME (os.UserHomeDir), so a temp HOME isolates them all.
const env={...process.env,HOME:home,AX_SUBAGENT_HOME:home}
for(const name of ['CLAUDE_CONFIG_DIR','CODEX_HOME','PI_CODING_AGENT_DIR','XDG_STATE_HOME','XDG_DATA_HOME','XDG_CONFIG_HOME'])delete env[name]

const log=[]
function ax(...args){const result=spawnSync(binary,args,{cwd:home,env,encoding:'utf8'});log.push({argv:['ax',...args],status:result.status,stdout:result.stdout,stderr:result.stderr});if(result.status!==0)fail('cli',`ax ${args.join(' ')} exited ${result.status}`);return result.stdout}
function axBytes(args,input){
  const result=spawnSync(binary,args,{cwd:home,env,input,maxBuffer:32*1024*1024})
  const prefix=join(home,`native-call-${log.length+1}`)
  writeFileSync(prefix+'-input.bin',Buffer.from(input??''));writeFileSync(prefix+'-stdout.bin',result.stdout??Buffer.alloc(0));writeFileSync(prefix+'-stderr.txt',result.stderr??Buffer.alloc(0))
  log.push({argv:['ax',...args],status:result.status,evidence:prefix,error:result.error?.message})
  if(result.error||result.status!==0)fail('convert',`ax ${args.join(' ')} failed: ${result.error?.message??result.status}`)
  return result.stdout
}
function fail(provider,message){writeFileSync(join(home,'cli-log.json'),JSON.stringify(log,null,2));console.error(JSON.stringify({passed:false,provider,failure:message,home,cli:log},null,2));process.exit(1)}
const check=(provider,item,value,detail='')=>{if(!value)fail(provider,`${item}${detail?': '+detail:''}`)}
const same=(provider,item,actual,expected)=>check(provider,item,isDeepStrictEqual(actual,expected),`expected ${JSON.stringify(expected)} got ${JSON.stringify(actual)}`)
const jsonl=async path=>(await readFile(path,'utf8')).split('\n').filter(Boolean).map(line=>JSON.parse(line))
const pick=(records,provider,item,predicate)=>{const found=records.filter(predicate);check(provider,item,found.length===1,`expected exactly one record, found ${found.length}`);return found[0]}

const thinkText=text=>`<think>\n${text}\n</think>`
const thinkingBlocks=transcript=>transcript.messages.flatMap(m=>m.content??[]).filter(b=>b.type==='thinking')
function checkUnsignedNative(provider,records){
  const visit=value=>{
    if(!value||typeof value!=='object')return
    check(provider,'native output has no typed thinking or ciphertext blocks',!['thinking','reasoning','redacted_thinking'].includes(value.type),JSON.stringify(value))
    for(const [key,child] of Object.entries(value)){
      check(provider,'native output has no thinking signature fields',!['signature','thinkingSignature','encrypted_content'].includes(key),key)
      visit(child)
    }
  }
  visit(records)
}
function unsignedMessages(messages){
  return structuredClone(messages).map(m=>{
    if(m.content)m.content=m.content.flatMap(b=>{
      if(b.type!=='thinking')return [b]
      return b.text?[{type:'thinking',text:b.text}]:[]
    })
    return m
  }).filter(m=>m.role!=='assistant'||m.content?.length)
}

let validate=null,schema='skipped: no sessionman-protocol module dir'
if(protocolDir){
  const require=createRequire(join(protocolDir,'package.json'))
  try{
    const Ajv2020=require('ajv/dist/2020.js'),addFormats=require('ajv-formats')
    const ajv=new (Ajv2020.default??Ajv2020)({strict:false,allErrors:true});(addFormats.default??addFormats)(ajv)
    validate=ajv.compile(JSON.parse(await readFile(join(protocolDir,'spec','schema','unified-transcript.schema.json'),'utf8')))
    schema='validated against '+join(protocolDir,'spec','schema','unified-transcript.schema.json')
  }catch(error){schema=`skipped: ajv not resolvable from ${protocolDir} (${error.code??error.message})`}
}

async function roundTrip(provider,id,nativePath,locate){
  await mkdir(dirname(join(home,nativePath)),{recursive:true})
  const fixturePath=join(fixtures,provider+'.jsonl'),original=await readFile(fixturePath)
  await copyFile(fixturePath,join(home,nativePath))
  const exported=ax('--json','session','export',id,'--source',provider)
  const transcript=JSON.parse(exported)
  if(validate&&!validate(transcript))fail(provider,'export violates unified-transcript schema: '+JSON.stringify(validate.errors))
  check(provider,'export id',transcript.id===id&&transcript.provider===provider,`${transcript.id}/${transcript.provider}`)
  const file=join(home,provider+'-transcript.json')
  await writeFile(file,exported)
  const imported=JSON.parse(ax('--json','session','import',provider,file))
  check(provider,'import agent',imported.agent===provider,JSON.stringify(imported))
  const written=await locate(imported.session)
  check(provider,'import landed inside isolated HOME',written?.startsWith(home+'/'),String(written))
  same(provider,'original fixture read-only',await readFile(fixturePath),original)
  same(provider,'native input read-only',await readFile(join(home,nativePath)),original)
  const output=await jsonl(written)
  checkUnsignedNative(provider,output)
  return {source:await jsonl(join(home,nativePath)),transcript,output,written}
}

async function findFile(root,suffix){
  if(!existsSync(root))return undefined
  for(const entry of await readdir(root,{recursive:true}))if(entry.endsWith(suffix))return join(root,entry)
}

const results={}
const ws='/tmp/sessionman-fidelity-ws'

{
  const P='claude',id='5f0c1e2a-7b3d-4c8e-9a1f-2d3e4f5a6b7c'
  // Claude import writes a fresh session id into the project dir derived from the transcript workspace.
  const {source,transcript,output,written}=await roundTrip(P,id,`.claude/projects/${ws.replaceAll('/','-')}/${id}.jsonl`,token=>findFile(join(home,'.claude','projects'),token+'.jsonl'))
  same(P,'export roles (attachment dropped, system kept)',transcript.messages.map(m=>m.role),['user','assistant','tool','assistant','tool','user','system','assistant'])
  const blocks=records=>records.filter(r=>r.type==='assistant').flatMap(r=>r.message.content)
  const results_=records=>records.filter(r=>r.type==='user'&&Array.isArray(r.message.content)).flatMap(r=>r.message.content).filter(b=>b.type==='tool_result')
  const srcThinking=blocks(source).find(b=>b.type==='thinking')
  same(P,'native input retains readable thinking and signature',thinkingBlocks(transcript),[{type:'thinking',text:srcThinking.thinking,signature:srcThinking.signature}])
  same(P,'tool_use blocks',blocks(output).filter(b=>b.type==='tool_use'),blocks(source).filter(b=>b.type==='tool_use'))
  const [srcStructured,srcBare]=results_(source),[outStructured,outBare]=results_(output)
  check(P,'tool_result structured content stays an array',Array.isArray(outStructured?.content),JSON.stringify(outStructured))
  same(P,'tool_result structured content',outStructured,srcStructured)
  check(P,'tool_result bare string content stays a string',typeof outBare?.content==='string',JSON.stringify(outBare))
  same(P,'tool_result bare string content',outBare,srcBare)
  const image=records=>records.filter(r=>r.type==='user'&&Array.isArray(r.message.content)).flatMap(r=>r.message.content).filter(b=>b.type==='image')
  same(P,'user image source',image(output),image(source))
  const textOf=records=>records.filter(r=>r.type==='user'&&Array.isArray(r.message.content)).flatMap(r=>r.message.content).filter(b=>b.type==='text')
  same(P,'user text beside image',textOf(output),textOf(source))
  same(P,'user string prompt',output.filter(r=>r.type==='user'&&typeof r.message.content==='string').map(r=>r.message.content),source.filter(r=>r.type==='user'&&typeof r.message.content==='string').map(r=>r.message.content))
  const srcSystem=pick(source,P,'source system record',r=>r.type==='system'),outSystem=pick(output,P,'system informational record',r=>r.type==='system')
  same(P,'system record subtype and text',{subtype:outSystem.subtype,content:outSystem.content},{subtype:'informational',content:srcSystem.content})
  check(P,'attachment dropped by design',!output.some(r=>r.type==='attachment'))
  same(P,'readable thinking becomes marker-suffixed text and final text stays intact',blocks(output).filter(b=>b.type==='text'),blocks(source).flatMap(b=>b.type==='thinking'?[{type:'text',text:`${b.thinking}\n※`}]:b.type==='text'?[b]:[]))
  results[P]={written,records:output.length}
}

{
  const P='codex',id='01a15000-1111-7222-8333-944455556666'
  const {source,transcript,output,written}=await roundTrip(P,id,`.codex/sessions/2026/10/20/rollout-2026-10-20T11-00-00-${id}.jsonl`,token=>findFile(join(home,'.codex','sessions'),token+'.jsonl'))
  same(P,'export roles (event_msg dropped, developer is system)',transcript.messages.map(m=>m.role),['system','user','assistant','tool','assistant','tool','assistant'])
  const items=records=>records.filter(r=>r.type==='response_item').map(r=>r.payload)
  const src=items(source),out=items(output)
  const one=(list,item,predicate)=>pick(list.map(payload=>({payload})),P,item,r=>predicate(r.payload)).payload
  const srcDev=one(src,'source developer message',p=>p.type==='message'&&p.role==='developer'),outDev=one(out,'developer message',p=>p.type==='message'&&p.role==='developer')
  same(P,'developer message content',outDev.content,srcDev.content)
  const srcReasoning=one(src,'source reasoning',p=>p.type==='reasoning')
  same(P,'native input retains opaque reasoning and ID',thinkingBlocks(transcript),[{type:'thinking',signature:srcReasoning.encrypted_content,id:srcReasoning.id}])
  check(P,'pure ciphertext reasoning is dropped',!out.some(p=>p.type==='reasoning')&&!JSON.stringify(output).includes(srcReasoning.encrypted_content))
  // Exercise readable signed native input without changing the opaque-only fixture.
  const readableSource=structuredClone(source)
  readableSource.find(r=>r.payload?.type==='reasoning').payload.summary=[{type:'summary_text',text:'Readable Codex fidelity thought.'}]
  const readableUnified=JSON.parse(axBytes(['--json','convert','from',P],Buffer.from(readableSource.map(r=>JSON.stringify(r)).join('\n')+'\n')).toString())
  same(P,'native input retains readable summary, ciphertext and ID',thinkingBlocks(readableUnified),[{type:'thinking',text:'Readable Codex fidelity thought.',signature:srcReasoning.encrypted_content,id:srcReasoning.id}])
  const readableOutput=axBytes(['convert','to',P],Buffer.from(JSON.stringify(readableUnified))).toString().split('\n').filter(Boolean).map(line=>JSON.parse(line))
  checkUnsignedNative(P,readableOutput)
  check(P,'readable signed summary projects to developer channel',items(readableOutput).some(p=>p.type==='message'&&p.role==='developer'&&p.content?.some(c=>c.type==='input_text'&&c.text==='Readable Codex fidelity thought.')),'missing developer thought')
  same(P,'readable signed summary not wrapped in assistant think text',items(readableOutput).filter(p=>p.type==='message'&&p.role==='assistant').flatMap(p=>p.content),out.filter(p=>p.type==='message'&&p.role==='assistant').flatMap(p=>p.content))
  const srcFn=one(src,'source function_call',p=>p.type==='function_call'),outFn=one(out,'function_call',p=>p.type==='function_call')
  same(P,'function_call name/call_id',{name:outFn.name,call_id:outFn.call_id},{name:srcFn.name,call_id:srcFn.call_id})
  same(P,'function_call arguments (JSON-equal)',JSON.parse(outFn.arguments),JSON.parse(srcFn.arguments))
  const srcFnOut=one(src,'source function_call_output',p=>p.type==='function_call_output'),outFnOut=one(out,'function_call_output',p=>p.type==='function_call_output')
  same(P,'function_call_output',{call_id:outFnOut.call_id,output:outFnOut.output},{call_id:srcFnOut.call_id,output:srcFnOut.output})
  const srcCustom=one(src,'source custom_tool_call',p=>p.type==='custom_tool_call'),outCustom=one(out,'custom_tool_call record type',p=>p.type==='custom_tool_call')
  check(P,'custom_tool_call not rewritten as function_call',!out.some(p=>p.type==='function_call'&&p.call_id===srcCustom.call_id))
  same(P,'custom_tool_call exec freeform input',{name:outCustom.name,call_id:outCustom.call_id,input:outCustom.input},{name:'exec',call_id:srcCustom.call_id,input:srcCustom.input})
  const srcCustomOut=one(src,'source custom_tool_call_output',p=>p.type==='custom_tool_call_output'),outCustomOut=one(out,'custom_tool_call_output record type',p=>p.type==='custom_tool_call_output')
  check(P,'custom_tool_call_output output stays an array',Array.isArray(outCustomOut.output),JSON.stringify(outCustomOut))
  same(P,'custom_tool_call_output input_text array',{call_id:outCustomOut.call_id,output:outCustomOut.output},{call_id:srcCustomOut.call_id,output:srcCustomOut.output})
  same(P,'user and assistant messages',out.filter(p=>p.type==='message'&&p.role!=='developer').map(p=>[p.role,p.content]),src.filter(p=>p.type==='message'&&p.role!=='developer').map(p=>[p.role,p.content]))
  // The serializer emits its own turn events; the source task_started/task_complete must not leak through.
  check(P,'event_msg dropped by design',!output.some(r=>r.type==='event_msg'&&['task_started','task_complete'].includes(r.payload.type)))
  results[P]={written,records:output.length}
}


{
  const P='codex-paginated',id='01a15000-3333-7444-8555-966677778888'
  const threads=[id,'01a15000-4444-7555-8666-977788889999','01a15000-5555-7666-8777-988899990000']
  const dir=join(home,'.codex','sessions','2026','11','29')
  await mkdir(dir,{recursive:true})
  const paths=threads.map((thread,i)=>join(dir,`rollout-2026-11-29T0${i}-00-00-${i?id+'_':''}${thread}.jsonl`))
  const encode=records=>records.map(r=>JSON.stringify(r)).join('\n')+'\n'
  const meta=(i,base)=>({type:'session_meta',timestamp:`2026-11-29T0${i}:00:00Z`,payload:{id,session_id:id,cwd:ws,timestamp:`2026-11-29T0${i}:00:00Z`,history_mode:'paginated',...(base?{history_base:base}:{})}})
  const messages=(start,count)=>Array.from({length:count},(_,j)=>[
    {type:'response_item',timestamp:'2026-11-29T02:00:00Z',payload:{type:'message',id:`page-user-${start+j}`,role:'user',content:[{type:'input_text',text:`Paginated prompt ${start+j} — 完整历史`}]}},
    {type:'response_item',timestamp:'2026-11-29T02:00:01Z',payload:{type:'message',id:`page-answer-${start+j}`,role:'assistant',content:[{type:'output_text',text:`Paginated answer ${start+j}`}]}},
  ]).flat()
  let base,ordinal=0
  const originals=[]
  for(const [i,count] of [1,23,3].entries()){
    const prefix=encode([meta(i,base),...messages(i===0?1:i===1?2:25,count)])
    // Each ancestor has a valid but unreferenced fork tail; concatenating entire files yields 29.
    const bytes=prefix+(i<2?encode(messages(100+i,1)):'')
    await writeFile(paths[i],bytes);originals.push(bytes)
    ordinal+=1+count*2
    base={thread_id:threads[i],end_ordinal_exclusive:ordinal,end_byte_offset:Buffer.byteLength(prefix)}
  }
  const exported=JSON.parse(ax('--json','session','export',id,'--source','codex'))
  same(P,'history follows byte-bounded chain, not latest page or complete ancestor files',exported.messages.filter(m=>m.role==='user').map(m=>m.id),Array.from({length:27},(_,i)=>`page-user-${i+1}`))
  same(P,'leaf identity and source',[exported.id,exported.source],[id,paths[2]])
  const listed=JSON.parse(ax('--json','session','list','--source','codex','--all'))
  const entries=Array.isArray(listed)?listed:listed.sessions
  same(P,'logical session listed once',entries.filter(x=>x.id===id).length,1)
  same(P,'summary reads complete referenced history',entries.find(x=>x.id===id).messageCount,54)
  for(const [i,path] of paths.entries())same(P,'native pages unchanged',await readFile(path,'utf8'),originals[i])
  const forkID='01a15000-6666-7777-8888-999900001111'
  const fork=originals[2].trimEnd().split('\n').map(line=>JSON.parse(line))
  fork[0].payload.id=forkID;fork[0].payload.session_id=forkID
  await writeFile(paths[2],encode(fork))
  const forkExport=JSON.parse(ax('--json','session','export',forkID,'--source','codex'))
  same(P,'ancestor metadata cannot replace leaf identity',forkExport.id,forkID)
  same(P,'cross-identity history is complete',forkExport.messages.filter(m=>m.role==='user').length,27)
  await writeFile(paths[2],originals[2])
  for(const [label,change] of [
    ['missing ancestor',m=>{m.payload.history_base.thread_id='missing-page'}],
    ['out-of-range ancestor',m=>{m.payload.history_base.end_byte_offset=99999999}],
    ['split record',m=>{m.payload.history_base.end_byte_offset-=1}],
    ['cyclic history',m=>{m.payload.history_base.thread_id=threads[2];m.payload.history_base.end_byte_offset=1}],
  ]){
    const records=originals[2].trimEnd().split('\n').map(line=>JSON.parse(line));change(records[0]);await writeFile(paths[2],encode(records))
    const result=spawnSync(binary,['--json','session','export',id,'--source','codex'],{cwd:home,env,encoding:'utf8'})
    log.push({argv:['session','export',id],case:label,status:result.status,stdout:result.stdout,stderr:result.stderr})
    check(P,label+' fails instead of returning partial history',result.status!==0)
  }
  await writeFile(paths[2],originals[2])
  results[P]={pages:3,userTurns:27,excludedForkTurns:2}
}

{
  const P='pi',id='01a15000-2222-7333-8444-955566667777'
  // Pi import writes a fresh-UUID .jsonl into Pi's native per-workspace session store and returns that path.
  const nativeDir=join(home,'.pi','agent','sessions',`--${ws.slice(1).replaceAll('/','-')}--`)
  const {source,transcript,output,written}=await roundTrip(P,id,`.pi/agent/sessions/--${ws.slice(1).replaceAll('/','-')}--/2026-10-20T12-00-00-000Z_${id}.jsonl`,async token=>{check('pi','import path in pi native store',token.startsWith(nativeDir)&&token.endsWith('.jsonl')&&!token.includes(id),token);return token})
  same(P,'export roles (compaction dropped)',transcript.messages.map(m=>m.role),['user','assistant','tool','tool','assistant'])
  check(P,'no synthetic pi-N ids in export',!transcript.messages.some(m=>/^pi-\d+$/.test(m.id)),JSON.stringify(transcript.messages.map(m=>m.id)))
  const msgs=records=>records.filter(r=>r.type==='message')
  const src=msgs(source),out=msgs(output)
  same(P,'record id/parentId chain',out.map(r=>[r.id,r.parentId]),src.map(r=>[r.id,r.parentId]))
  check(P,'no synthetic pi-N ids in native output',!out.some(r=>/^pi-\d+$/.test(r.id)))
  src.forEach(r=>check(P,'fixture message.timestamp differs from record timestamp',new Date(r.message.timestamp).toISOString()!==r.timestamp,r.id))
  same(P,'message.timestamp epoch millis',out.map(r=>r.message.timestamp),src.map(r=>r.message.timestamp))
  const assistant=records=>records.filter(r=>r.message.role==='assistant')
  same(P,'assistant stopReason',assistant(out).map(r=>r.message.stopReason),['toolUse','stop'])
  const calls=records=>assistant(records).flatMap(r=>r.message.content).filter(b=>b.type==='toolCall')
  check(P,'toolCall arguments stay objects',calls(out).length===2&&calls(out).every(b=>b.arguments!==null&&typeof b.arguments==='object'&&!Array.isArray(b.arguments)),JSON.stringify(calls(out)))
  same(P,'toolCall blocks',calls(out),calls(src))
  same(P,'native input retains readable thinking and signature',thinkingBlocks(transcript),assistant(src).flatMap(r=>r.message.content).filter(b=>b.type==='thinking').map(b=>({type:'thinking',text:b.thinking,signature:b.thinkingSignature})))
  same(P,'readable thinking becomes think text and other text stays intact',assistant(out).map(r=>r.message.content.filter(b=>b.type!=='toolCall')),assistant(src).map(r=>r.message.content.flatMap(b=>b.type==='thinking'?[{type:'text',text:thinkText(b.thinking)}]:b.type!=='toolCall'?[b]:[])))
  const toolResults=records=>records.filter(r=>r.message.role==='toolResult').map(r=>({toolCallId:r.message.toolCallId,toolName:r.message.toolName,content:r.message.content,isError:r.message.isError}))
  same(P,'toolResult content arrays and isError',toolResults(out),toolResults(src))
  check(P,'toolResult isError:true present',toolResults(out).some(r=>r.isError===true))
  same(P,'user content',out.filter(r=>r.message.role==='user').map(r=>r.message.content),src.filter(r=>r.message.role==='user').map(r=>r.message.content))
  check(P,'compaction dropped by design',!output.some(r=>r.type==='compaction'))
  results[P]={written,records:output.length}
}

{
  const P='agy',id='b8fca045-fc8c-4b4b-aa28-31fef76b46e1'
  const fixture=join(dirname(fileURLToPath(import.meta.url)),'../../internal/sessions/testdata/agy/native-fidelity-v1.5.8.db')
  const sourcePath=join(home,'.gemini','antigravity-cli','conversations',id+'.db')
  await mkdir(dirname(sourcePath),{recursive:true})
  const original=await readFile(fixture),source=Buffer.from(original),placeholder=Buffer.from('file:///'+'X'.repeat(232))
  const uriPrefix=pathToFileURL(join(home,'agy-offload-')).href
  check(P,'offload fixture URI fits fixed-width field',uriPrefix.length<240)
  const offloadURI=uriPrefix+'x'.repeat(240-uriPrefix.length)
  const offloadPath=fileURLToPath(offloadURI)
  const fullResult='Complete native tool result.\n'+('Untruncated payload with exact bytes.\n'.repeat(120))+'FULL_OUTPUT_END_MARKER\n'
  await writeFile(offloadPath,fullResult)
  const markerOffset=source.indexOf(placeholder)
  check(P,'fixture has one external result reference',markerOffset>=0&&source.indexOf(placeholder,markerOffset+placeholder.length)<0)
  Buffer.from(offloadURI).copy(source,markerOffset)
  await writeFile(sourcePath,source)
  const exported=ax('--json','session','export',id,'--source',P),transcript=JSON.parse(exported)
  if(validate&&!validate(transcript))fail(P,'export violates unified-transcript schema: '+JSON.stringify(validate.errors))
  same(P,'source provider and ID',[transcript.provider,transcript.id],[P,id])
  same(P,'source roles',transcript.messages.map(m=>m.role),['user','assistant','tool','assistant','assistant'])
  same(P,'workspace',transcript.workspace,'/tmp/agentx-fidelity-ws')
  same(P,'created timestamp',transcript.startedAt,'2026-11-13T09:20:00.123456789Z')
  const thinking=transcript.messages.flatMap(m=>m.content??[]).filter(b=>b.type==='thinking')
  const signatureBytes=Buffer.from([0,255,66,128,...Buffer.from('native-bytes')])
  same(P,'native typed readable thinking and signature bytes',thinking,[
    {type:'thinking',text:'Native readable thought with bytes signature.',signature:'agy:bytes:'+signatureBytes.toString('base64')},
    {type:'thinking',text:'Native readable thought with deprecated string signature.',signature:'native-string-signature+/=='},
    {type:'thinking',text:'Raw-only readable native thinking.\nRAW_THINKING_END_MARKER',signature:'raw-only-string-signature'},
  ])
  const image=transcript.messages[0].content.find(b=>b.type==='image')
  same(P,'native inline image MIME',image?.source?.media_type,'image/png')
  check(P,'native image bytes',Buffer.from(image?.source?.data??'','base64').subarray(0,8).equals(Buffer.from([137,80,78,71,13,10,26,10])))
  const call=transcript.messages[1].content.find(b=>b.type==='tool_use'),tool=transcript.messages[2]
  same(P,'native tool call',{id:call?.id,name:call?.name,input:call?.input},{id:'agy-fidelity-tool',name:'mcp_removed_tool',input:{query:'full output'}})
  same(P,'native tool link',[tool.toolUseId,tool.toolName],[call.id,call.name])
  same(P,'hydrated complete tool result',tool.result,fullResult)
  const convertedFrom=JSON.parse(axBytes(['--json','convert','from',P],source).toString())
  same(P,'SQLite bytes input semantics',{...convertedFrom,source:undefined},{...transcript,source:undefined})
  const nativeBytes=axBytes(['convert','to',P],Buffer.from(exported))
  check(P,'convert emits SQLite bytes',nativeBytes.subarray(0,16).equals(Buffer.from('SQLite format 3\0')))
  const signatures=[signatureBytes,Buffer.from('native-string-signature+/=='),Buffer.from('raw-only-string-signature')]
  const checkNative=(bytes,withThinkTag=true)=>{
    for(const signature of signatures)check(P,'native output drops signature bytes and strings',!bytes.includes(signature),signature.toString('base64'))
    for(const b of thinking){
      const expected=withThinkTag?thinkText(b.text):b.text
      check(P,'native output retains readable thought',bytes.includes(Buffer.from(expected)),b.text)
    }
  }
  checkNative(nativeBytes,false)
  check(P,'native output removes source URI reference',!nativeBytes.includes(Buffer.from(offloadURI)))
  const file=join(home,'agy-transcript.json');await writeFile(file,exported)
  const imported=JSON.parse(ax('--json','session','import',P,file))
  check(P,'fresh native session identity',imported.agent===P&&imported.session!==id&&!imported.session.includes('/'),JSON.stringify(imported))
  const written=join(dirname(sourcePath),imported.session+'.db')
  const importedBytes=await readFile(written)
  checkNative(importedBytes,true)
  same(P,'original database fixture read-only',await readFile(fixture),original)
  check(P,'import writes native SQLite',importedBytes.subarray(0,16).equals(Buffer.from('SQLite format 3\0')))
  check(P,'import has no external result dependency',!importedBytes.includes(Buffer.from(offloadURI)))
  check(P,'import has no source session identity dependency',!importedBytes.includes(Buffer.from(id)))
  same(P,'source database read-only',await readFile(sourcePath),source)
  same(P,'source external result read-only',await readFile(offloadPath,'utf8'),fullResult)
  await rm(sourcePath);await rm(offloadPath)
  const output=JSON.parse(ax('--json','session','export',imported.session,'--source',P))
  const projected=JSON.parse(axBytes(['--json','convert','from',P],nativeBytes).toString())
  // Tagged thoughts require separate native steps, so generated message IDs and boundaries can change.
  const semantics=messages=>messages.flatMap(({id,parentId,...m})=>m.role==='assistant'&&m.content?.length?m.content.map(b=>({...m,content:[b]})):[m])
  const expected=semantics(unsignedMessages(transcript.messages))
  const expectedProjected=expected.map(m=>m.role==='assistant'&&m.content?.[0]?.type==='thinking'?{role:'system',content:[{type:'text',text:m.content[0].text}],timestamp:m.timestamp}:m)
  same(P,'ordered thoughts, text, images, tool links, complete results and timestamps after source removal',semantics(output.messages),expected)
  same(P,'native SQLite byte conversion preserves ordered message semantics',semantics(projected.messages),expectedProjected)
  same(P,'session time bounds',[output.startedAt,output.updatedAt],[transcript.startedAt,transcript.updatedAt])
  same(P,'workspace roundtrip',output.workspace,transcript.workspace)
  const unsignedThinking=thinking.map(({text})=>({type:'thinking',text}))
  same(P,'reparsed readable thinking has no signatures',thinkingBlocks(output),unsignedThinking)
  same(P,'converted readable thinking projects to system channel without signatures',thinkingBlocks(projected),[])
  same(P,'import ID survives source removal',output.id,imported.session)
  results[P]={written,records:output.messages.length,nativeBytes:nativeBytes.length,sourceIndependent:true,unsignedThinkText:true,inlineImage:true,completeToolResult:true}
}

await writeFile(join(home,'cli-log.json'),JSON.stringify(log,null,2))
console.log(JSON.stringify({passed:true,test:'transcript round-trip fidelity: native fixture -> ax session export -> ax session import -> native output drops thinking signatures and ciphertext while preserving readable thoughts, tools and images',schema,home,results},null,2))
