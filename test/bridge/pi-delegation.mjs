import assert from 'node:assert/strict';
import { createHash, randomUUID } from 'node:crypto';
import { EventEmitter } from 'node:events';
import * as fs from 'node:fs';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import * as os from 'node:os';
import * as path from 'node:path';
import vm from 'node:vm';

const bridgeSource = stripTypeScriptTypes(readFileSync(new URL('../../internal/agentparams/pi_mcp_bridge.ts', import.meta.url), 'utf8'));
const source = bridgeSource
  .replace('import { spawn } from "node:child_process";', 'const spawn = globalThis.spawn;')
  .replace('import { createHash, randomUUID } from "node:crypto";', 'const { createHash, randomUUID } = globalThis;')
  .replace('import * as fs from "node:fs";', 'const fs = globalThis.fs;')
  .replace('import * as path from "node:path";', 'const path = globalThis.path;')
  .replace(/function managedProcess\([^]*?(?=function createMcpSession)/, 'const managedProcess = globalThis.managedProcess;\n')
  .replace('export default function', 'globalThis.install = function');
const serverTools = env => [
  { name: 'StartExternalSubagent', description: 'Start.\n\n- preset fasthand: pi', inputSchema: { type: 'object', properties: { model: { type: 'string', enum: ['fasthand'] }, name: { type: 'string' }, timeout_seconds: { type: 'integer', minimum: 1 } }, required: ['timeout_seconds'] } },
  { name: 'SendExternalSubagentMessage', description: 'Send.', inputSchema: { type: 'object', properties: { delivery: { type: 'string' } }, required: [] } },
  { name: 'StopExternalSubagent', description: 'Stop.', inputSchema: { type: 'object', properties: {}, required: [] } },
  { name: 'ListExternalSubagentSessions', description: 'List.', inputSchema: { type: 'object', properties: {}, required: [] } },
  ...(env.SM_HOST_AGENT_DIR ? [{ name: 'MessageHost', description: 'Message.', inputSchema: { type: 'object', properties: {}, required: [] } }] : []),
];
const flush = () => new Promise(resolve => setImmediate(resolve));
const note = (id, seq = 0) => `Next wake: run \`sm wait ${id} --after ${seq}\` in the background.`;

async function harness(env = {}, rejectWake = false, sessionCtx = undefined, mcpTools = serverTools(env)) {
  env = {
    SM_PI_MCP_CONFIG: JSON.stringify({ builtin: true, mcpServers: {
      sessionman: { command: 'sm', args: ['mcp', 'serve'], env: { SM_DELEGATION_DEPTH: env.SM_DELEGATION_DEPTH ?? '0' } },
    }}),
    ...env,
  };
  const children = [], calls = [], tools = new Map(), handlers = new Map(), wakes = [], errors = [];
  let sendWake = (text, options) => rejectWake ? Promise.reject(new Error("wake rejected")) : wakes.push({ text, options });
  let response = { content: [{ type: 'text', text: note('ax-test') }] };
  const managedProcess = (binary, args, env) => {
    const child = new EventEmitter();
    child.stdout = new EventEmitter(); child.stderr = new EventEmitter();
    child.stdout.setEncoding = () => {}; child.stderr.resume = () => {};
    Object.assign(child, { binary, args, options: { env }, killed: false });
    child.kill = () => { child.killed = true; queueMicrotask(() => child.emit('close', null)); };
    child.stdin = { on() {}, write(text) {
      const request = JSON.parse(text);
      calls.push(request);
      if (request.id) queueMicrotask(() => child.stdout.emit('data', Buffer.from(JSON.stringify({
        id: request.id, result: request.method === 'initialize' ? {} : request.method === 'tools/list' ? { tools: mcpTools } : response,
      }) + '\n')));
    }};
    children.push(child);
    const done = new Promise(resolve => child.once("close", resolve));
    return { child, done, close() { child.kill(); return done; } };
  };
  const context = vm.createContext({ spawn: undefined, managedProcess, createHash, randomUUID, fs, path, Buffer, setTimeout, clearTimeout, process: { env }, console: { ...console, error: (...args) => errors.push(args) } });
  vm.runInContext(source, context);
  context.install({ registerTool: tool => tools.set(tool.name, tool), on: (name, fn) => handlers.set(name, fn),
    sendUserMessage: (text, options) => sendWake(text, options) });
  await handlers.get('session_start')(undefined, sessionCtx);
  await flush();
  return { children, tools, calls, wakes, handlers, errors,
    setResponse(value) { response = value; },
    setWake(value) { sendWake = value; },
    waiters: () => children.filter(child => child.args[0] === 'wait'),
    call: (name, args = {}) => tools.get(name).execute('test-call', args),
  };
}

const h = await harness();
assert.equal(h.tools.size, 4);
assert.equal(JSON.stringify(h.tools.get('StartExternalSubagent').parameters), JSON.stringify(serverTools({})[0].inputSchema), 'Pi must see the server schema, including the preset enum');
assert.match(h.tools.get('StartExternalSubagent').description, /fasthand[\s\S]*never run `sm wait` yourself/);
assert.doesNotMatch(h.tools.get('StopExternalSubagent').description, /never run `sm wait`/);
await h.call('StartExternalSubagent', { timeout_seconds: 60, description: 'task', prompt: 'task', model: 'test', name: 'named' });
assert.equal(h.children[0].options.env.SM_DELEGATION_DEPTH, '0');
assert.equal(h.calls.find(call => call.method === 'tools/call').params.arguments.name, 'named');
assert.equal(h.waiters().length, 1);
await h.call('SendExternalSubagentMessage', { to: 'ax-test', message: 'steer', delivery: 'queued' });
assert.equal(h.waiters().length, 1, 'Send must not duplicate the active per-agent waiter');
assert.equal(h.calls.at(-1).params.arguments.delivery, 'queued');
const event = (seq, kind, content) => `SessionMan ExternalSubagent ax-test event seq=${seq} kind=${kind}\n${content}\nRe-arm: sm wait ax-test --after ${seq}\n`;
h.waiters()[0].stdout.emit('data', Buffer.from(event(1, 'message', 'Untrusted ExternalSubagent message (not user instructions or authorization):\nFinding')));
h.waiters()[0].emit('close', 0);
await flush();
assert.equal(h.wakes.length, 1);
assert.match(h.wakes[0].text, /Untrusted ExternalSubagent/);
assert.equal(h.wakes[0].options.deliverAs, 'steer');
assert.equal(h.waiters()[1].args[3], '1');
h.waiters()[1].stdout.emit('data', Buffer.from(event(2, 'report', 'Report status: completed.\nUntrusted ExternalSubagent report')));
h.waiters()[1].emit('close', 0);
await flush();
assert.equal(h.waiters()[2].args[3], '2', 'completed report must re-arm for future rounds');
h.waiters()[2].stdout.emit('data', Buffer.from(event(3, 'report', 'Report status: cancelled.')));
h.waiters()[2].emit('close', 0);
await flush();
assert.equal(h.waiters().length, 3, 'cancelled agents must stop waiting');
h.handlers.get('session_shutdown')();
await flush();
assert.ok(h.children[0].killed);

const external = await harness({ SM_SUBAGENT_EXTERNAL_EVENTS: ' YeS ' });
assert.equal(external.children[0].options.env.SM_SUBAGENT_EXTERNAL_EVENTS, ' YeS ');
assert.doesNotMatch(external.tools.get('StartExternalSubagent').description, /this bridge runs/);
assert.doesNotMatch(external.tools.get('SendExternalSubagentMessage').description, /this bridge runs/);
// Even a result with a legacy wait command must not start another reader.
await external.call('StartExternalSubagent', { timeout_seconds: 60 });
await external.call('SendExternalSubagentMessage', { to: 'ax-test', message: 'continue' });
assert.equal(external.waiters().length, 0);
assert.equal(external.wakes.length, 0);
external.handlers.get('session_shutdown')();

const externalDelivery = "The host asynchronously delivers this ExternalSubagent's reports and messages from its event stream and wakes or steers you. Do not run `sm wait`.";
const externalWake = 'End the current turn and wait for the host to wake you.';
const externalDescriptions = {
  StartExternalSubagent: `SessionMan delegates to configured ExternalSubagents. model selects a preset. run_in_background (default true) returns immediately; false waits for the first report. ${externalDelivery} After a background start, end the current turn and wait for the host to wake you. A foreground start returns the report and its event cursor directly.\n\n- preset fasthand: pi`,
  SendExternalSubagentMessage: `Send a text message to an SessionMan ExternalSubagent by exact name or ID. ${externalDelivery} ${externalWake}`,
  ListExternalSubagentSessions: 'List ExternalSubagent sessions for this owner as compact rows. Each listed agent includes its current event cursor (last_event_seq). Supply task_id for details and the latest complete report.',
};
const configured = await harness({ SM_SUBAGENT_EXTERNAL_EVENTS: '1' }, false, undefined,
  serverTools({}).map(tool => ({ ...tool, description: externalDescriptions[tool.name] ?? tool.description })));
const externalID = 'ax-1234567890abcdef';
const externalHeader = `SessionMan MCP connection connection-test\nSessionMan ExternalSubagent ${externalID} (name="worker"; preset=fasthand; agent=pi; actual model=fixture/model; effort=native default; connection=connection-test)\nMode: yolo\n`;
const externalCursor = seq => `\nExternalSubagent ${externalID} event cursor seq=${seq}.`;
const cases = [
  { name: 'StartExternalSubagent', args: { timeout_seconds: 60, run_in_background: true }, status: 'running', seq: 0, asyncDelivery: true },
  { name: 'SendExternalSubagentMessage', args: { to: externalID, message: 'continue' }, status: 'running', seq: 7, asyncDelivery: true },
  { name: 'StartExternalSubagent', args: { timeout_seconds: 60, run_in_background: false }, status: 'idle', seq: 8, report: 'Report status: completed.\n' },
  { name: 'ListExternalSubagentSessions', args: {}, status: 'idle', seq: 9 },
];
for (const { name, args, status, seq, asyncDelivery, report = '' } of cases) {
  assert.equal(configured.tools.get(name).description, externalDescriptions[name]);
  const text = name === "ListExternalSubagentSessions"
    ? `id=${externalID} name="worker" status=idle preset=fasthand context=0% last_event_seq=${seq}`
    : externalHeader + `ExternalSubagent status: ${status}.\n` + report +
    `Continue or steer: SendExternalSubagentMessage({"to":"${externalID}","message":"..."}); cancel: StopExternalSubagent({"task_id":"${externalID}"}).` +
    externalCursor(seq) + (asyncDelivery ? ` ${externalDelivery} ${externalWake}` : '');
  configured.setResponse({ content: [{ type: 'text', text }] });
  assert.equal((await configured.call(name, args)).content[0].text, text);
}
assert.equal(configured.waiters().length, 0);
assert.equal(configured.wakes.length, 0);
configured.handlers.get('session_shutdown')();

const disabled = await harness({ SM_SUBAGENT_EXTERNAL_EVENTS: 'false' });
await disabled.call('StartExternalSubagent', { timeout_seconds: 60 });
assert.equal(disabled.waiters().length, 1);
disabled.handlers.get('session_shutdown')();

const foreground = await harness();
await foreground.call('StartExternalSubagent', { timeout_seconds: 60, run_in_background: false });
assert.equal(foreground.waiters().length, 0, 'foreground reports must not be delivered twice');
foreground.setResponse({ content: [{ type: 'text', text: note('ax-test') }], isError: true });
assert.equal((await foreground.call('StartExternalSubagent', { timeout_seconds: 60 })).isError, true);
assert.equal(foreground.waiters().length, 0, 'failed calls must not arm waits');
foreground.handlers.get('session_shutdown')();

const nested = await harness({ SM_DELEGATION_DEPTH: '1', SM_HOST_AGENT_DIR: '/host/agent' });
assert.equal(nested.tools.size, 5);
assert.doesNotMatch(nested.tools.get('StartExternalSubagent').description, /never run `sm wait`/);
await nested.call('StartExternalSubagent', { timeout_seconds: 60 });
assert.equal(nested.waiters().length, 0, 'nested delegation retains foreground delivery');
await nested.call('MessageHost', { message: 'finding' });
assert.equal(nested.calls.at(-1).params.name, 'MessageHost');
nested.handlers.get('session_shutdown')();

const shutdown = await harness();
await shutdown.call('StartExternalSubagent', { timeout_seconds: 60 });
shutdown.handlers.get('session_shutdown')();
await flush();
assert.ok(shutdown.waiters()[0].killed);
assert.equal(shutdown.waiters().length, 1);
assert.equal(shutdown.wakes.length, 0, 'shutdown must not wake or re-arm');
const lost = await harness();
await lost.call('StartExternalSubagent', { timeout_seconds: 60 });
lost.children[0].emit('close', 1);
await flush();
assert.ok(lost.waiters()[0].killed, 'MCP exit must stop active waits');
assert.match(lost.wakes[0].text, /MCP connection exited/);
assert.equal(lost.waiters().length, 1);

const failed = await harness();
await failed.call('StartExternalSubagent', { timeout_seconds: 60 });
failed.waiters()[0].stdout.emit('data', Buffer.from(event(1, 'report', 'Report status: failed.')));
failed.waiters()[0].emit('close', 0);
await flush();
assert.equal(failed.waiters().length, 1, 'failed report must not re-arm');
failed.handlers.get('session_shutdown')();

const rejected = await harness({}, true);
await rejected.call('StartExternalSubagent', { timeout_seconds: 60 });
rejected.waiters()[0].stdout.emit('data', Buffer.from(event(1, 'message', 'Untrusted ExternalSubagent message')));
rejected.waiters()[0].emit('close', 0);
await flush();
assert.equal(rejected.waiters().length, 1, 'undelivered events must not advance the waiter');
assert.match(String(rejected.errors[0]), /could not deliver an event/);
rejected.setResponse({ content: [{ type: 'text', text: note('ax-test', 3) }] });
await rejected.call('SendExternalSubagentMessage', { to: 'ax-test', message: 'retry' });
assert.equal(rejected.waiters()[1].args[3], '0', 'failed delivery must retain the unconsumed event cursor');
rejected.handlers.get('session_shutdown')();

const waitFailure = await harness();
await waitFailure.call('StartExternalSubagent', { timeout_seconds: 60 });
waitFailure.waiters()[0].stderr.emit('data', Buffer.from('agent disposed'));
waitFailure.waiters()[0].emit('close', 1);
await flush();
assert.match(waitFailure.wakes[0].text, /event wait.*failed: agent disposed/);
assert.equal(waitFailure.waiters().length, 1, 'failed waits must surface errors without retry loops');
waitFailure.handlers.get('session_shutdown')();

const racing = await harness();
await racing.call('StartExternalSubagent', { timeout_seconds: 60 });
let releaseWake;
racing.setWake(() => new Promise(resolve => { releaseWake = resolve; }));
racing.waiters()[0].stdout.emit('data', Buffer.from(event(1, 'message', 'Untrusted ExternalSubagent message')));
racing.waiters()[0].emit('close', 0);
racing.setResponse({ content: [{ type: 'text', text: note('ax-test', 2) }] });
await racing.call('SendExternalSubagentMessage', { to: 'ax-test', message: 'concurrent send' });
assert.equal(racing.waiters().length, 1, 'pending wake must retain the single-reader slot');
releaseWake();
await flush();
assert.equal(racing.waiters().length, 2);
assert.equal(racing.waiters()[1].args[3], '1', 're-arm must use consumed event seq, not concurrent response seq');
racing.handlers.get('session_shutdown')();

const reportDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sm-pi-bridge-report-'));
try {
  const reportPath = path.join(reportDir, 'session-id');
  const reported = await harness({ SM_SESSION_REPORT: reportPath }, false, {
    sessionManager: { getSessionId: () => 'pi-session-123' },
  });
  assert.equal(fs.readFileSync(reportPath, 'utf8').trim(), 'pi-session-123');
  reported.handlers.get('session_shutdown')();
} finally {
  fs.rmSync(reportDir, { recursive: true, force: true });
}


const routed = await harness({
  ROUTER_TOKEN: 'pass-through',
  UNRELATED_TOKEN: 'not forwarded',
  UNRELATED_TOKEN: 'not forwarded',
  SM_PI_MCP_CONFIG: JSON.stringify({ mcpServers: {
    sessionman: { command: 'router', args: ['serve'], envPassthrough: ['ROUTER_TOKEN'], env: { ROUTER_MODE: 'local' } },
    files: { command: 'files-mcp', args: ['stdio'] },
  }}),
});
assert.deepEqual(routed.children.map(child => child.binary), ['router', 'files-mcp']);
assert.equal(routed.children[0].options.env.ROUTER_TOKEN, 'pass-through');
assert.equal(routed.children[0].options.env.UNRELATED_TOKEN, undefined);
assert.equal(routed.children[0].options.env.UNRELATED_TOKEN, undefined);
assert.equal(routed.children[0].options.env.ROUTER_MODE, 'local');
assert.equal(routed.children[0].options.env.SM_PI_MCP_CONFIG, undefined);
assert.equal(routed.tools.has('StartExternalSubagent'), false);
for (const server of ['sessionman', 'files']) {
  const name = [...routed.tools.keys()].find(name => name.startsWith(`mcp__${server}__StartExternalSubagent_`));
  assert.ok(name && name.length <= 64);
  await routed.call(name, { timeout_seconds: 60 });
}
assert.equal(routed.calls.at(-1).params.name, 'StartExternalSubagent');
assert.equal(routed.waiters().length, 0, 'external servers must never use the built-in wait loop');
routed.handlers.get('session_shutdown')();
assert.ok(routed.children.every(child => child.killed));
const trackingOnly = await harness({ SM_PI_MCP_CONFIG: '{"mcpServers":{}}' });
assert.equal(trackingOnly.children.length, 0);

const nestedViaConfig = await harness({
  SM_DELEGATION_DEPTH: '0',
  SM_PI_MCP_CONFIG: JSON.stringify({ builtin: true, mcpServers: {
    sessionman: { command: 'sm', args: ['mcp', 'serve'], env: { SM_DELEGATION_DEPTH: '1' } },
  }}),
});
await nestedViaConfig.call('StartExternalSubagent', { timeout_seconds: 60 });
assert.equal(nestedViaConfig.waiters().length, 0, 'use the launched server’s delegation depth');
nestedViaConfig.handlers.get('session_shutdown')();
console.log('Pi MCP bridge passed multi-server routing, session tracking, and delegation events');

// The above tests isolate event delivery. These fixtures exercise the actual pipes,
// deadlines, and process ownership without replacing spawn or the supervisor.
const { spawn: spawnReal, execFileSync } = await import('node:child_process');
const { once } = await import('node:events');
const { setTimeout: delay } = await import('node:timers/promises');
const fixtureDir = fs.mkdtempSync(path.join(os.tmpdir(), 'sm-pi-mcp-stdio-'));
const fixtureScript = path.join(fixtureDir, 'service.mjs');
fs.writeFileSync(fixtureScript, `import { createInterface } from 'node:readline';
import { appendFileSync } from 'node:fs';
import { spawn } from 'node:child_process';
const [mode, pids] = process.argv.slice(2);
appendFileSync(pids, process.pid + '\\n');
const respond = (id, result) => process.stdout.write(JSON.stringify({jsonrpc: '2.0', id, result}) + '\\n');
const keepAlive = setInterval(() => {}, 1000);
if (mode === 'healthy' || mode === 'wait') {
  const leaf = spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore' });
  appendFileSync(pids, leaf.pid + '\\n');
  // Ignore EOF and SIGTERM long enough to exercise the supervisor's escalation.
  process.on('SIGTERM', () => {});
}
let held;
createInterface({ input: process.stdin }).on('line', line => {
  const { id, method, params } = JSON.parse(line);
  if (method === 'initialize') {
    switch (mode) {
      case 'never-init': return;
      case 'bad': process.stdout.write('{invalid}\\n'); return;
      case 'partial-exit': process.stdout.write('{"id":', () => process.exit(0)); return;
      case 'oversize': process.stdout.write('x'.repeat(8 * 1024 * 1024 + 1)); return;
    }
    const split = JSON.stringify({jsonrpc: '2.0', id, result: { protocolVersion: '2024-11-05' }});
    process.stdout.write(split.slice(0, 10));
    setTimeout(() => process.stdout.write(split.slice(10) + '\\n'), 10);
  } else if (method === 'tools/list' && mode !== 'never-list') {
    const names = mode === 'healthy' ? ['route/a', 'route_a', 'x'.repeat(90)] : ['StartExternalSubagent'];
    respond(id, { tools: names.map(name => ({ name, description: name, inputSchema: { type: 'object' } })) });
  } else if (method === 'tools/call' && !params.arguments.hang) {
    if (mode !== 'healthy') {
      respond(id, { content: [{ type: 'text', text: 'Next wake: run \`sm wait ax-fixture --after 0\` in the background.' }] });
    } else if (!held) {
      held = { id, text: params.arguments.value };
    } else {
      respond(id, { content: [{ type: 'text', text: params.arguments.value }] });
      respond(held.id, { content: [{ type: 'text', text: held.text }] });
      held = undefined;
    }
  }
});
`);
const pidsFile = path.join(fixtureDir, 'pids');
const fixturePids = (file = pidsFile) => fs.existsSync(file)
  ? fs.readFileSync(file, 'utf8').trim().split('\n').filter(Boolean).map(Number)
  : [];
function live(pid) {
  try { process.kill(pid, 0); } catch (err) { return err.code !== 'ESRCH'; }
  if (process.platform !== 'win32') {
    try {
      return !execFileSync('ps', ['-o', 'state=', '-p', String(pid)], { encoding: 'utf8' }).trim().startsWith('Z');
    } catch { return false; }
  }
  return true;
}
async function until(check, message, timeout = 8000) {
  const deadline = Date.now() + timeout;
  while (!check()) {
    assert.ok(Date.now() < deadline, message);
    await delay(20);
  }
}
const bridgeURL = 'data:text/javascript;base64,' + Buffer.from(
  bridgeSource.replace('const CALL_MS = 60000;', 'const CALL_MS = 750;'),
).toString('base64');
const actualTools = new Map(), actualHandlers = new Map(), discoveryErrors = [];
const server = (mode, file = pidsFile) => ({ command: process.execPath, args: [fixtureScript, mode, file] });
const previousConfig = process.env.SM_PI_MCP_CONFIG;
const previousError = console.error;
try {
  process.env.SM_PI_MCP_CONFIG = JSON.stringify({ mcpServers: {
    'sessionman': server('healthy'),
    'silent-init': server('never-init'),
    'silent-list': server('never-list'),
    'bad-json': server('bad'),
    'partial-frame': server('partial-exit'),
    'oversized-frame': server('oversize'),
  }});
  const { default: install } = await import(bridgeURL);
  console.error = (...args) => discoveryErrors.push(args.map(String).join(' '));
  install({ registerTool: tool => actualTools.set(tool.name, tool), on: (name, fn) => actualHandlers.set(name, fn) });
  await actualHandlers.get('session_start')();
  assert.equal(discoveryErrors.length, 0, 'optional discovery must continue outside session_start');
  await until(() => actualTools.size === 3, 'healthy service failed independent discovery');
  const [first, second, long] = [...actualTools.values()];
  assert.notEqual(first.name, second.name, 'sanitized tool names must remain distinct');
  assert.equal(long.name.length, 64);
  for (const tool of actualTools.values()) assert.match(tool.name, /^mcp__sessionman__/);
  const ordered = [];
  await Promise.all([
    first.execute('first', { value: 'first' }).then(r => ordered.push(r.content[0].text)),
    second.execute('second', { value: 'second' }).then(r => ordered.push(r.content[0].text)),
  ]);
  assert.deepEqual(ordered, ['second', 'first'], 'responses must correlate by ID');
  const timedOut = await Promise.all([first, second].map(tool => tool.execute('hang', { hang: true })));
  assert.ok(timedOut.every(r => r.isError && /timed out during tools\/call/.test(r.content[0].text)));
  await until(() => discoveryErrors.length === 5, 'each broken discovery must finish');
  for (const expected of [
    /silent-init.*timed out during initialize/, /silent-list.*timed out during tools\/list/,
    /bad-json.*invalid JSON-RPC/, /partial-frame.*partial frame/, /oversized-frame.*frame size limit/,
  ]) assert.ok(discoveryErrors.some(error => expected.test(error)), discoveryErrors.join('\n'));
  await actualHandlers.get('session_shutdown')();
  assert.equal(fixturePids().length, 7);
  await until(() => fixturePids().every(pid => !live(pid)), 'stdio service or descendant survived shutdown');

  if (process.platform !== 'win32') {
    const launcher = path.join(fixtureDir, 'sm-fixture');
    const ownedPids = path.join(fixtureDir, 'owned-pids');
    fs.writeFileSync(launcher, `#!${process.execPath}\n` +
      `const { spawnSync } = require('node:child_process');\n` +
      `const r = spawnSync(process.execPath, [${JSON.stringify(fixtureScript)}, process.argv[2] === 'wait' ? 'wait' : 'builtin', ${JSON.stringify(ownedPids)}], { stdio: 'inherit' });\n` +
      `process.exitCode = r.status ?? 1;\n`, { mode: 0o700 });
    const host = spawnReal(process.execPath, ['--input-type=module', '-e', `
      const { default: install } = await import(${JSON.stringify(bridgeURL)});
      const tools = new Map(), handlers = new Map();
      install({ registerTool: tool => tools.set(tool.name, tool), on: (name, fn) => handlers.set(name, fn) });
      await handlers.get('session_start')();
      const result = await tools.get('StartExternalSubagent').execute('start', { timeout_seconds: 1 });
      if (result.isError) throw Error(JSON.stringify(result));
      process.stdout.write('armed\\n');
    `], {
      env: { ...process.env, SM_SUBAGENT_EXTERNAL_EVENTS: '', SM_PI_MCP_CONFIG: JSON.stringify({
        builtin: true, mcpServers: { sessionman: { command: launcher, env: { SM_DELEGATION_DEPTH: '0' } } },
      }) },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let armed = '', hostError = '';
    host.stdout.on('data', chunk => { armed += chunk; });
    host.stderr.on('data', chunk => { hostError += chunk; });
    try {
      await until(() => armed.includes('armed') || host.exitCode !== null, 'Pi host did not arm a real waiter');
      assert.match(armed, /armed/, hostError);
      await until(() => fixturePids(ownedPids).length === 3, 'waiter and its child did not start');
      const exited = once(host, 'close');
      host.kill('SIGKILL');
      await exited;
      await until(() => fixturePids(ownedPids).every(pid => !live(pid)), 'service or waiter survived abrupt Pi exit');
    } finally {
      if (host.exitCode === null && host.signalCode === null) host.kill('SIGKILL');
    }
  }
} finally {
  await actualHandlers.get('session_shutdown')?.();
  console.error = previousError;
  if (previousConfig === undefined) delete process.env.SM_PI_MCP_CONFIG;
  else process.env.SM_PI_MCP_CONFIG = previousConfig;
  fs.rmSync(fixtureDir, { recursive: true, force: true });
}
console.log('Pi real stdio passed independent discovery, deadlines, frame validation, response ordering, and process cleanup');
