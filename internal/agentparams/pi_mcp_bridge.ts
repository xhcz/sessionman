import { spawn } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";

interface McpServer {
  command: string;
  args?: string[];
  env?: Record<string, string>;
  envPassthrough?: string[];
}
type McpConfig = { mcpServers?: Record<string, McpServer>; builtin?: boolean };
let config: McpConfig;
try {
  config = JSON.parse(process.env.SM_PI_MCP_CONFIG ?? "{}");
} catch {
  throw new Error("Invalid Pi MCP configuration");
}
const builtin = config.builtin ? config.mcpServers?.sessionman : undefined;
const SM_DELEGATION_DEPTH = builtin?.env?.SM_DELEGATION_DEPTH ?? process.env.SM_DELEGATION_DEPTH ?? "0";
const externalEvents = ["1", "true", "on", "yes"].includes(
  (process.env.SM_SUBAGENT_EXTERNAL_EVENTS ?? "").trim().toLowerCase(),
);

function debug(...values: any[]) {
  if (process.env.SM_LOG === "debug") console.error("sessionman bridge:", ...values);
}

interface JsonRpcResponse {
  id: number;
  result?: any;
  error?: { code: number; message: string; data?: any };
}

const MAX_FRAME_BYTES = 8 * 1024 * 1024;
const DISCOVERY_MS = 5000;
const CALL_MS = 60000;

// The supervisor's stdin is also its lifetime pipe. It observes EOF even if Pi
// is killed, closes the service's stdin, and owns the service's process group.
const supervise = `
  const { spawn, spawnSync } = require("node:child_process");
  const [command, ...args] = process.argv.slice(1);
  const windows = process.platform === "win32";
  const { SM_PI_MCP_SERVICE_NODE_OPTIONS: nodeOptions, ...env } = process.env;
  if (nodeOptions !== undefined) env.NODE_OPTIONS = nodeOptions;
  const service = spawn(command, args, {
    detached: !windows, windowsHide: true, stdio: ["pipe", "inherit", "inherit"], env,
  });
  let stopping = false;
  let timer;
  function signal(kind) {
    if (!service.pid) return;
    try {
      if (!windows) process.kill(-service.pid, kind);
      else if (kind === "SIGKILL") {
        spawnSync("taskkill.exe", ["/PID", String(service.pid), "/T", "/F"], { stdio: "ignore", windowsHide: true });
      }
    } catch {}
  }
  function stop() {
    if (stopping) return;
    stopping = true;
    service.stdin.end();
    timer = setTimeout(() => {
      signal("SIGTERM");
      timer = setTimeout(() => signal("SIGKILL"), 250);
    }, 250);
  }
  function finish(code) {
    clearTimeout(timer);
    signal("SIGKILL");
    process.stdin.destroy();
    process.exitCode = code;
  }
  process.stdin.on("error", stop);
  process.stdin.on("end", stop);
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  service.stdin.on("error", stop);
  service.once("error", () => finish(1));
  service.once("exit", (code) => finish(code ?? 1));
  process.stdin.pipe(service.stdin, { end: false });
`;

function managedProcess(command: string, args: string[], env: Record<string, string | undefined>) {
  const child = spawn(process.execPath, ["-e", supervise, "--", command, ...args], {
    stdio: ["pipe", "pipe", "pipe"], windowsHide: true,
    env: { ...env, SM_PI_MCP_SERVICE_NODE_OPTIONS: env.NODE_OPTIONS, NODE_OPTIONS: undefined },
  });
  const done = new Promise<void>(resolve => child.once("close", () => resolve()));
  return { child, done, close: () => { child.stdin.end(); return done; } };
}

function createMcpSession(name: string, server: McpServer, onClose: () => void) {
  const env: Record<string, string | undefined> = server === builtin ? { ...process.env } : {};
  const defaultEnv = [
    "APPDATA", "HOME", "HOMEDRIVE", "HOMEPATH", "LANG", "LOCALAPPDATA", "LOGNAME",
    "PATH", "PROGRAMFILES", "SHELL", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "TERM",
    "TMP", "TMPDIR", "USER", "USERNAME", "USERPROFILE",
  ];
  for (const key of [...defaultEnv, ...(server.envPassthrough ?? [])]) {
    if (process.env[key] !== undefined) env[key] = process.env[key];
  }
  Object.assign(env, server.env);
  delete env.SM_PI_MCP_CONFIG;
  const managed = managedProcess(server.command, server.args ?? [], env);
  const { child } = managed;
  child.stderr.resume(); // Server diagnostics can contain private configuration.
  debug("spawn", name);
  let closed = false;
  let nextId = 1;
  let frame: Buffer[] = [];
  let frameBytes = 0;
  const pending = new Map<number, {
    resolve: (v: JsonRpcResponse) => void; reject: (e: Error) => void; timer: ReturnType<typeof setTimeout>;
  }>();

  function take(id: number) {
    const request = pending.get(id);
    if (request) {
      pending.delete(id);
      clearTimeout(request.timer);
    }
    return request;
  }

  function fail(err: Error) {
    if (closed) return;
    closed = true;
    for (const id of pending.keys()) take(id)?.reject(err);
    frame = [];
    frameBytes = 0;
    void managed.close();
  }

  child.stdout.on("data", (chunk: Buffer) => {
    if (closed) return;
    let offset = 0;
    while (offset < chunk.length) {
      const newline = chunk.indexOf(10, offset);
      const end = newline < 0 ? chunk.length : newline;
      frameBytes += end - offset;
      if (frameBytes > MAX_FRAME_BYTES) {
        fail(new Error(`MCP server ${name} exceeded the frame size limit`));
        return;
      }
      if (end > offset) frame.push(chunk.subarray(offset, end));
      if (newline < 0) return;
      const line = Buffer.concat(frame, frameBytes).toString("utf8").trim();
      frame = [];
      frameBytes = 0;
      offset = newline + 1;
      if (!line) continue;

      try {
        const msg: JsonRpcResponse = JSON.parse(line);
        if (!msg || typeof msg !== "object" || Array.isArray(msg)) throw new Error();
        if (typeof msg.id === "number" && ("result" in msg || "error" in msg)) {
          take(msg.id)?.resolve(msg);
        }
      } catch {
        fail(new Error(`MCP server ${name} sent invalid JSON-RPC`));
        return;
      }
    }
  });

  child.on("error", () => fail(new Error(`MCP server ${name} could not start`)));
  child.stdin.on("error", () => fail(new Error(`MCP server ${name} closed stdin`)));
  child.on("close", () => {
    const reason = frameBytes > 0 ? "exited with a partial frame" : "exited";
    fail(new Error(`MCP server ${name} ${reason}`));
    onClose();
  });

  return {
    request(method: string, params: any, timeout: number): Promise<JsonRpcResponse> {
      if (closed) return Promise.reject(new Error(`MCP server ${name} exited`));
      const id = nextId++;
      const msg = JSON.stringify({ jsonrpc: "2.0", id, method, params });
      debug(name, method);
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
          fail(new Error(`MCP server ${name} timed out during ${method}`));
        }, timeout);
        pending.set(id, { resolve, reject, timer });
        child.stdin.write(msg + "\n");
      });
    },
    notify(method: string) {
      if (!closed) child.stdin.write(JSON.stringify({ jsonrpc: "2.0", method }) + "\n");
    },
    close() {
      fail(new Error(`MCP server ${name} disconnected`));
      return managed.done;
    },
  };
}

function externalToolName(server: string, tool: string) {
  const suffix = createHash("sha256").update(JSON.stringify([server, tool])).digest("hex").slice(0, 16);
  const prefix = `mcp__${server}__${tool}`.replace(/[^a-zA-Z0-9_-]/g, "_").slice(0, 47);
  return `${prefix}_${suffix}`;
}

function mcpResult(resp: JsonRpcResponse): { content: any[]; details: unknown; isError?: boolean } {
  if (resp.error) {
    return { content: [{ type: "text", text: resp.error.message }], details: undefined, isError: true };
  }
  const blocks = resp.result?.content;
  const content = Array.isArray(blocks) && blocks.length > 0
    ? blocks.map((block: any) => block.type === "text" || block.type === "image"
      ? block : { type: "text", text: JSON.stringify(block) })
    : [{ type: "text", text: JSON.stringify(resp.result?.structuredContent ?? resp.result ?? {}) }];
  return { content, details: resp.result?.structuredContent, ...(resp.result?.isError ? { isError: true } : {}) };
}

function reportSessionStart(ctx: any) {
  const reportPath = process.env.SM_SESSION_REPORT?.trim();
  if (!reportPath) return;
  const sessionId = ctx?.sessionManager?.getSessionId?.();
  if (typeof sessionId !== "string" || !sessionId.trim()) return;
  const tmpPath = path.join(path.dirname(reportPath), `.session-id.${randomUUID()}`);
  try {
    fs.writeFileSync(tmpPath, `${sessionId.trim()}\n`, { mode: 0o600, flag: "wx" });
    fs.renameSync(tmpPath, reportPath);
  } catch {
    try { fs.rmSync(tmpPath, { force: true }); } catch {}
  }
}

export default function (pi: any) {
  type Session = ReturnType<typeof createMcpSession>;
  const sessions = new Map<string, { session: Session; ready: Promise<void> }>();
  let shuttingDown = false;
  let delegated = false;
  const waiters = new Map<string, ReturnType<typeof managedProcess>>();
  const registered = new Set<string>();
  let generation = 0;
  const cursors = new Map<string, number>();

  async function wake(text: string): Promise<boolean> {
    if (shuttingDown) return false;
    try {
      await pi.sendUserMessage(text, { deliverAs: "steer" });
      return true;
    } catch (err) {
      console.error("SessionMan could not deliver an event to Pi:", err);
      return false;
    }
  }

  function closeWaiters() {
    const done = [...waiters.values()].map(waiter => waiter.close());
    waiters.clear();
    cursors.clear();
    return done;
  }

  function armWait(id: string, after: number) {
    const owner = sessions.get("sessionman");
    if (!builtin || shuttingDown || !owner || waiters.has(id)) return;
    after = cursors.get(id) ?? after;
    cursors.set(id, after);
    const env = { ...process.env, ...builtin.env };
    delete env.SM_PI_MCP_CONFIG;
    const waiter = managedProcess(builtin.command, ["wait", id, "--after", String(after)], env);
    const { child } = waiter;
    waiters.set(id, waiter);
    let stdout = "";
    let stderr = "";
    let bytes = 0;
    child.stdout!.setEncoding("utf8");
    child.stdout!.on("data", (chunk: string) => {
      bytes += Buffer.byteLength(chunk);
      if (bytes <= MAX_FRAME_BYTES) stdout += chunk;
      else void waiter.close();
    });
    child.stderr!.on("data", (chunk: Buffer) => {
      if (stderr.length < 4096) stderr += chunk.toString().slice(0, 4096 - stderr.length);
    });
    child.stdin.on("error", () => {});
    child.on("error", () => { stderr = "could not start event wait"; });
    child.on("close", async (code: number | null) => {
      debug("wait exit", id, code);
      if (waiters.get(id) !== waiter) return;
      if (shuttingDown) return;
      if (code !== 0 || bytes > MAX_FRAME_BYTES) {
        waiters.delete(id);
        wake(`SessionMan event wait for ${id} failed: ${bytes > MAX_FRAME_BYTES ? "output exceeded the frame size limit" : stderr || `exit ${code}`}`);
        return;
      }
      const header = stdout.match(/^SessionMan ExternalSubagent (\S+) event seq=(\d+) kind=(report|message)\n/);
      if (!header || header[1] !== id || Number(header[2]) <= after) {
        waiters.delete(id);
        wake(`SessionMan event wait for ${id} returned an invalid event.`);
        return;
      }
      const delivered = await wake(stdout);
      if (sessions.get("sessionman") !== owner || waiters.get(id) !== waiter) return;
      waiters.delete(id);
      if (!delivered) return;
      cursors.set(id, Number(header[2]));
      if (!/^Report status: (failed|cancelled)\./.test(stdout.slice(header[0].length))) {
        try { armWait(id, Number(header[2])); }
        catch (err) { console.error("SessionMan could not re-arm an event wait:", err); }
      }
    });
  }

  function watchResult(text: string) {
    const notes = [...text.matchAll(/`sm wait (ax-[a-zA-Z0-9-]+) --after (\d+)`/g)];
    const note = notes.at(-1);
    if (note) armWait(note[1], Number(note[2]));
  }

  async function ensureSession(name: string, server: McpServer): Promise<Session> {
    if (shuttingDown) throw new Error("Pi MCP bridge is shutting down");
    let current = sessions.get(name);
    if (!current) {
      const session = createMcpSession(name, server, () => {
        if (sessions.get(name)?.session !== session) return;
        sessions.delete(name);
        if (server === builtin) {
          closeWaiters();
          if (!shuttingDown && delegated) {
            void wake("SessionMan MCP connection exited. Start a new delegation to reconnect.");
          }
          delegated = false;
        }
      });
      const ready = session.request("initialize", {
        protocolVersion: "2024-11-05",
        capabilities: {},
        clientInfo: { name: "sessionman-pi-mcp", version: "1.0.0" },
      }, DISCOVERY_MS).then((resp) => {
        if (resp.error) throw new Error(`initialize failed: ${resp.error.message}`);
        session.notify("notifications/initialized");
      }).catch(error => {
        session.close();
        throw error;
      });
      current = { session, ready };
      sessions.set(name, current);
    }
    await current.ready;
    return current.session;
  }

  pi.on("session_shutdown", async () => {
    shuttingDown = true;
    generation++;
    const closing = closeWaiters();
    for (const { session } of sessions.values()) closing.push(session.close());
    sessions.clear();
    delegated = false;
    await Promise.all(closing);
  });

  // In Pi the bridge itself runs each event wait, unlike other MCP hosts.
  const bridgeWaitNote = "\n\nIn Pi this bridge runs that `sm wait` for you and delivers each report and message event into your conversation; never run `sm wait` yourself.";

  function registerTool(name: string, server: McpServer, tool: { name: string; description: string; inputSchema: any }) {
    const arms = server === builtin && !externalEvents && SM_DELEGATION_DEPTH === "0" &&
      (tool.name === "StartExternalSubagent" || tool.name === "SendExternalSubagentMessage");
    const toolName = server === builtin ? tool.name : externalToolName(name, tool.name);
    if (registered.has(toolName)) return;
    registered.add(toolName);
    pi.registerTool({
      name: toolName,
      label: tool.name,
      description: tool.description + (arms ? bridgeWaitNote : ""),
      parameters: tool.inputSchema,
      async execute(_toolCallId: string, params: any) {
        try {
          const s = await ensureSession(name, server);
          if (server === builtin) delegated = true;
          // Built-in foreground starts can legitimately wait for the full turn and cancellation grace.
          const seconds = Number(params.timeout_seconds);
          const timeout = server === builtin && tool.name === "StartExternalSubagent" &&
            (SM_DELEGATION_DEPTH !== "0" || params.run_in_background === false) && seconds >= 1 && seconds <= 86400
            ? (seconds + 150) * 1000 : server === builtin ? 65000 : CALL_MS;
          const result = mcpResult(await s.request("tools/call", { name: tool.name, arguments: params }, timeout));
          if (!result.isError && arms && (tool.name === "SendExternalSubagentMessage" || params.run_in_background !== false)) {
            watchResult(result.content.filter(block => block.type === "text").map(block => block.text).join("\n"));
          }
          return result;
        } catch (err: any) {
          return { content: [{ type: "text" as const, text: `${tool.name} failed: ${err.message}` }], details: undefined, isError: true };
        }
      },
    });
  }

  // Tools come from the server so Pi sees the same preset index and schemas as every other host.
  pi.on("session_start", async (_event: any, ctx: any) => {
    reportSessionStart(ctx);
    shuttingDown = false;
    const started = ++generation;
    const discover = async (name: string, server: McpServer) => {
      let session: Session | undefined;
      try {
        const deadline = Date.now() + DISCOVERY_MS;
        session = await ensureSession(name, server);
        let cursor: string | undefined;
        do {
          if (started !== generation) return;
          const resp = await session.request("tools/list", cursor ? { cursor } : {}, Math.max(1, deadline - Date.now()));
          if (resp.error || !Array.isArray(resp.result?.tools)) throw new Error("invalid tools/list response");
          if (started !== generation) return;
          for (const tool of resp.result.tools) registerTool(name, server, tool);
          cursor = resp.result.nextCursor;
        } while (cursor && Date.now() < deadline);
      } catch (err) {
        if (started === generation) {
          console.error(`Pi MCP server ${name} could not list tools:`, err);
          void session?.close();
        }
      }
    };
    // Keep delegation available when the first prompt starts. Optional servers
    // discover tools independently and never hold up the session start.
    for (const [name, server] of Object.entries(config.mcpServers ?? {})) {
      if (server !== builtin) void discover(name, server);
    }
    if (builtin) await discover("sessionman", builtin);
  });
}
