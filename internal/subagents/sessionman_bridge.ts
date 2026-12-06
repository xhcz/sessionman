import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";

const SM_BINARY = process.env.SM_BINARY ?? "sm";
const SM_DELEGATION_DEPTH = process.env.SM_DELEGATION_DEPTH ?? "0";

function debug(...values: any[]) {
  if (process.env.SM_LOG === "debug") console.error("sessionman bridge:", ...values);
}

interface JsonRpcResponse {
  id: number;
  result?: any;
  error?: { code: number; message: string; data?: any };
}

function createMcpSession(binary: string, onClose: () => void) {
  const child = spawn(binary, ["mcp", "serve"], {
    stdio: ["pipe", "pipe", "pipe"],
    env: { ...process.env, SM_DELEGATION_DEPTH },
  });

  debug("spawn", binary, ["mcp", "serve"]);
  child.stderr.on("data", (chunk: Buffer) => debug("mcp stderr", chunk.toString()));
  let closed = false;
  let nextId = 1;
  let buffer = "";
  const pending = new Map<number, { resolve: (v: JsonRpcResponse) => void; reject: (e: Error) => void }>();

  child.stdout.on("data", (chunk: Buffer) => {
    buffer += chunk.toString();
    let newline: number;
    while ((newline = buffer.indexOf("\n")) !== -1) {
      const line = buffer.slice(0, newline).trim();
      buffer = buffer.slice(newline + 1);
      if (!line) continue;
      debug("mcp stdout", line);
      try {
        const msg: JsonRpcResponse = JSON.parse(line);
        if (msg.id != null && pending.has(msg.id)) {
          pending.get(msg.id)!.resolve(msg);
          pending.delete(msg.id);
        }
      } catch {}
    }
  });

  child.on("error", (err: Error) => {
    debug("mcp error", err);
    for (const [, p] of pending) p.reject(err);
    pending.clear();
  });

  child.on("close", () => {
    closed = true;
    const err = new Error("sm mcp serve exited");
    for (const [, p] of pending) p.reject(err);
    pending.clear();
    onClose();
  });

  return {
    request(method: string, params?: any): Promise<JsonRpcResponse> {
      if (closed) return Promise.reject(new Error("sm mcp serve exited"));
      const id = nextId++;
      const msg = JSON.stringify({ jsonrpc: "2.0", id, method, params: params ?? {} });
      debug("mcp stdin", msg);
      return new Promise((resolve, reject) => {
        pending.set(id, { resolve, reject });
        child.stdin.write(msg + "\n");
      });
    },
    notify(method: string, params?: any) {
      const msg = JSON.stringify({ jsonrpc: "2.0", method, params: params ?? {} });
      debug("mcp stdin", msg);
      child.stdin.write(msg + "\n");
    },
    close() {
      try { child.kill(); } catch {}
    },
  };
}

function mcpResult(resp: JsonRpcResponse): { content: [{ type: "text"; text: string }]; details: undefined; isError?: boolean } {
  if (resp.error) {
    return { content: [{ type: "text", text: resp.error.message }], details: undefined, isError: true };
  }
  const content = resp.result?.content;
  const text = Array.isArray(content)
    ? content.map((c: any) => c.text ?? "").join("\n")
    : JSON.stringify(resp.result);
  const isError = resp.result?.isError === true;
  return { content: [{ type: "text", text }], details: undefined, ...(isError ? { isError } : {}) };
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
  let session: ReturnType<typeof createMcpSession> | null = null;
  let ready: Promise<boolean> | null = null;
  let shuttingDown = false;
  let delegated = false;
  const waiters = new Map<string, ReturnType<typeof spawn>>();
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
    for (const child of waiters.values()) child.kill();
    waiters.clear();
    cursors.clear();
  }

  function armWait(id: string, after: number) {
    if (shuttingDown || !session || waiters.has(id)) return;
    after = cursors.get(id) ?? after;
    cursors.set(id, after);
    const owner = session;
    const child = spawn(SM_BINARY, ["wait", id, "--after", String(after)], {
      stdio: ["ignore", "pipe", "pipe"],
      env: process.env,
    });
    debug("spawn", SM_BINARY, ["wait", id, "--after", String(after)]);
    waiters.set(id, child);
    let stdout = "";
    let stderr = "";
    child.stdout!.on("data", (chunk: Buffer) => { stdout += chunk.toString(); });
    child.stderr!.on("data", (chunk: Buffer) => { stderr += chunk.toString(); });
    child.on("error", (err: Error) => { stderr += err.message; });
    child.on("close", async (code: number | null) => {
      debug("wait exit", id, code, { stdout, stderr });
      if (waiters.get(id) !== child) return;
      if (shuttingDown) return;
      if (code !== 0) {
        waiters.delete(id);
        wake(`SessionMan event wait for ${id} failed: ${stderr || `exit ${code}`}`);
        return;
      }
      const header = stdout.match(/^SessionMan ExternalSubagent (\S+) event seq=(\d+) kind=(report|message)\n/);
      if (!header || header[1] !== id || Number(header[2]) <= after) {
        waiters.delete(id);
        wake(`SessionMan event wait for ${id} returned an invalid event.`);
        return;
      }
      const delivered = await wake(stdout);
      if (session !== owner || waiters.get(id) !== child) return;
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

  async function ensureSession(): Promise<ReturnType<typeof createMcpSession>> {
    if (session && ready) {
      await ready;
      return session!;
    }
    delegated = false;
    session = createMcpSession(SM_BINARY, () => {
      closeWaiters();
      session = null;
      ready = null;
      // A connection that never delegated has no agents to report as disposed.
      if (!shuttingDown && delegated) void wake("SessionMan MCP connection exited; its delegated agents were disposed. Start a new delegation to reconnect.");
    });
    ready = session.request("initialize", {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: "sessionman-bridge", version: "1.0.0" },
    }).then((resp) => {
      if (resp.error) throw new Error(`initialize failed: ${resp.error.message}`);
      session!.notify("notifications/initialized");
      return true;
    });
    await ready;
    return session!;
  }

  pi.on("session_shutdown", () => {
    shuttingDown = true;
    closeWaiters();
    if (session) { session.close(); session = null; ready = null; }
  });

  // In Pi the bridge itself runs each event wait, unlike other MCP hosts.
  const bridgeWaitNote = "\n\nIn Pi this bridge runs that `sm wait` for you and delivers each report and message event into your conversation; never run `sm wait` yourself.";

  function registerTool(tool: { name: string; description: string; inputSchema: any }) {
    const arms = SM_DELEGATION_DEPTH === "0" &&
      (tool.name === "StartExternalSubagent" || tool.name === "SendExternalSubagentMessage");
    pi.registerTool({
      name: tool.name,
      label: tool.name,
      description: tool.description + (arms ? bridgeWaitNote : ""),
      parameters: tool.inputSchema,
      async execute(_toolCallId: string, params: any) {
        try {
          const s = await ensureSession();
          delegated = true;
          const result = mcpResult(await s.request("tools/call", { name: tool.name, arguments: params }));
          if (!result.isError && arms && (tool.name === "SendExternalSubagentMessage" || params.run_in_background !== false)) {
            watchResult(result.content[0].text);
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
    const s = await ensureSession();
    const resp = await s.request("tools/list");
    if (resp.error) throw new Error(`SessionMan tools/list failed: ${resp.error.message}`);
    for (const tool of resp.result.tools) registerTool(tool);
  });
}
