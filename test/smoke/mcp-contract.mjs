import {spawn} from 'node:child_process'
import {mkdtemp} from 'node:fs/promises'
import {tmpdir} from 'node:os'
import {join,resolve} from 'node:path'

const home=await mkdtemp(join(tmpdir(),'sessionman-mcp-contract-'))
const binary=resolve(process.env.SM_MCP_BINARY??process.argv[2]??'bin/sm')
const child=spawn(binary,['mcp','serve'],{env:{...process.env,SM_SUBAGENT_HOME:home,SM_HOST_AGENT_DIR:'',SM_DELEGATION_DEPTH:'0'},stdio:['pipe','pipe','pipe']})
let next=0,pending='',stderr=''
const requests=new Map()
child.stderr.on('data',chunk=>stderr+=chunk)
child.stdout.on('data',chunk=>{pending+=chunk;let end;while((end=pending.indexOf('\n'))>=0){const line=pending.slice(0,end);pending=pending.slice(end+1);const event=JSON.parse(line);if(event.id!==undefined){const request=requests.get(event.id);requests.delete(event.id);event.error?request.reject(Error(JSON.stringify(event.error))):request.resolve(event.result)}}})
child.on('close',()=>{for(const request of requests.values())request.reject(Error(`MCP process closed: ${stderr}`));requests.clear()})
function rpc(method,params={}){return new Promise((resolve,reject)=>{const id=++next;requests.set(id,{resolve,reject});child.stdin.write(JSON.stringify({jsonrpc:'2.0',id,method,params})+'\n')})}
function assert(value,message){if(!value)throw Error(message)}
const timer=setTimeout(()=>child.kill('SIGTERM'),10000)
try{
 const init=await rpc('initialize',{protocolVersion:'2024-11-05',capabilities:{},clientInfo:{name:'deterministic-contract-check',version:'1'}})
 assert(init.serverInfo.name==='SessionMan'&&init.protocolVersion==='2024-11-05','server/protocol identity changed')
 child.stdin.write(JSON.stringify({jsonrpc:'2.0',method:'notifications/initialized'})+'\n')
 const {tools}=await rpc('tools/list')
 const expected=['StartExternalSubagent','SendExternalSubagentMessage','StopExternalSubagent','ListExternalSubagentSessions','TrimExternalSubagent']
 assert(JSON.stringify(tools.map(tool=>tool.name))===JSON.stringify(expected),'tools/list did not expose exactly five expected tools')
 assert(JSON.stringify(Object.keys(tools[0].inputSchema.properties).sort())===JSON.stringify(['description','prompt','timeout_seconds','model','run_in_background','name','isolation','team_name','mode'].sort()),'ExternalSubagent input keys changed')
 const props=tools[0].inputSchema.properties
 for(const [tool,required] of [[tools[0],true],[tools[1],false]]){
  const schema=tool.inputSchema
  const timeout=schema.properties.timeout_seconds
  assert(timeout?.type==='integer'&&timeout.minimum===1&&timeout.maximum===86400&&schema.required.includes('timeout_seconds')===required,tool.name+' timeout_seconds contract changed')
 }
 for(const [tool,args] of [[tools[0],{description:'Check timeout range',prompt:'No execution expected'}],[tools[1],{to:'missing',message:'No execution expected'}]]){
  const result=await rpc('tools/call',{name:tool.name,arguments:{...args,timeout_seconds:86401}})
  assert(result.isError===true&&result.content.some(part=>part.text?.includes('timeout_seconds')),tool.name+' accepted an oversized timeout')
 }
 const missingTimeout=await rpc('tools/call',{name:tools[0].name,arguments:{description:'Check required timeout',prompt:'No execution expected'}})
 assert(missingTimeout.isError===true&&missingTimeout.content.some(part=>part.text?.includes('timeout_seconds')),'start without timeout_seconds was accepted')
 assert(props.mode.type==='string'&&!Object.hasOwn(props.mode,'default')&&props.mode.description.includes("preset's mode")&&JSON.stringify(props.mode.enum)===JSON.stringify(['normal','yolo'])&&!tools[0].inputSchema.required.includes('mode'),'mode parameter changed')
 for(const old of ['Agent','SendMessage','TaskStop','ListAgents']){
  const result=await rpc('tools/call',{name:old,arguments:{}})
  assert(result.isError===true&&result.content.some(part=>part.text?.includes('unknown tool')),`${old} remained accepted`)
 }
 const listTool=tools.find(tool=>tool.name==='ListExternalSubagentSessions')
 assert(listTool.inputSchema.required.length===0,'list must accept optional task_id')
 for(const tool of tools.slice(2)){
  const id=tool.inputSchema.properties.task_id
  assert(id?.type==='string'&&id.minLength===1,tool.name+' must specify a nonempty task_id')
 }
 const listed=await rpc('tools/call',{name:listTool.name})
 assert(!listed.isError&&listed.content.some(part=>part.text?.includes('No SessionMan ExternalSubagents for this owner.')),'new session listing did not return the empty owner state')
 for(const id of ['missing', '', null, 12]){
  const detail=await rpc('tools/call',{name:listTool.name,arguments:{task_id:id}})
  assert(detail.isError,'list details accepted invalid or unknown task_id: '+id)
 }
 for(const entry of ['serve','__agy_serve']){
  const nested=spawn(binary,['mcp',entry],{
   env:{...process.env,SM_SUBAGENT_HOME:home,SM_HOST_AGENT_DIR:home,SM_DELEGATION_DEPTH:'1',SM_MCP_CWD:home,SM_DISABLE_BUILTIN_MCP:'1'},
   stdio:['pipe','pipe','pipe'],
  })
  const nestedOutput=[]
  nested.stdout.on('data',chunk=>nestedOutput.push(chunk))
  nested.stdin.end(JSON.stringify({jsonrpc:'2.0',id:1,method:'tools/list',params:{}})+'\n')
  await new Promise((resolve,reject)=>{nested.on('error',reject);nested.on('close',code=>code===0?resolve():reject(Error(entry+' exited '+code)))})
  const nestedTools=JSON.parse(Buffer.concat(nestedOutput).toString()).result.tools
  assert(JSON.stringify(nestedTools.map(tool=>tool.name))===JSON.stringify([...expected,'MessageHost']),entry+' must expose MessageHost as its sixth tool')
 }
 console.log(JSON.stringify({passed:true,binary,tools:expected,nestedTool:'MessageHost',explicitAgyServeWithBuiltinDisabled:true,oldNamesRejected:true,noWorkCreated:true,server:'SessionMan',protocol:init.protocolVersion,evidence:home}))
}finally{clearTimeout(timer);child.stdin.end();await new Promise(resolve=>child.once('close',resolve))}
