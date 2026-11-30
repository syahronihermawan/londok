// DevDock records the state of an opencode session it started. DevDock writes
// this file and loads it for its own sessions only, through
// OPENCODE_CONFIG_CONTENT; it is not part of your opencode configuration.
//
// Each record is one line of JSON appended to DEVDOCK_AGENT_EVENTS, a file
// DevDock created. Records hold event names, session IDs, and tool or
// permission names, never prompts or output.
import { constants, closeSync, openSync, writeSync } from "node:fs";

const FILE = process.env.DEVDOCK_AGENT_EVENTS;
// An opencode started by the session's own tools inherits the environment.
// The first opencode to load this plugin claims the session, so nested ones
// do not record into its file.
const OWNER = "DEVDOCK_OPENCODE_OWNER";
const owner = String(process.pid);
if (FILE && !process.env[OWNER]) process.env[OWNER] = owner;
const active = Boolean(FILE) && process.env[OWNER] === owner;

// Sessions opencode starts for subagents: their events do not describe the
// main session.
const children = new Set();

function record(fields) {
  if (!active) return;
  try {
    const line = JSON.stringify({ v: 1, ...fields }) + "\n";
    // No O_CREAT: only DevDock creates event files.
    const fd = openSync(FILE, constants.O_WRONLY | constants.O_APPEND);
    try {
      writeSync(fd, line);
    } finally {
      closeSync(fd);
    }
  } catch {
    // Recording must never disturb the session.
  }
}

function session(id, fields) {
  if (typeof id !== "string" || !id) return;
  record({ session: id, subagent: children.has(id), ...fields });
}

function text(s, n) {
  return typeof s === "string" ? s.slice(0, n) : undefined;
}

export const DevDock = async () => {
  if (!active) return {};
  record({ event: "ready" });
  return {
    "chat.message": async (input) => session(input?.sessionID, { event: "prompt" }),
    "tool.execute.before": async (input) => session(input?.sessionID, { event: "tool.before", tool: text(input?.tool, 100) }),
    "tool.execute.after": async (input) => session(input?.sessionID, { event: "tool.after", tool: text(input?.tool, 100) }),
    event: async ({ event }) => {
      const p = event?.properties ?? {};
      const id = p.sessionID;
      switch (event?.type) {
        case "session.created":
          if (p.info?.parentID) children.add(p.info.id);
          session(id, { event: event.type });
          break;
        case "session.status": {
          const status = typeof p.status === "string" ? p.status : p.status?.type;
          // A retry says why, such as a model's rate limit.
          const why = status === "retry" ? text(p.status?.message, 200) : undefined;
          session(id, { event: event.type, status: text(status, 40), message: why });
          break;
        }
        case "session.idle":
        case "question.asked":
        case "question.replied":
        case "question.rejected":
          session(id, { event: event.type });
          break;
        case "session.error":
          session(id, { event: event.type, error: text(p.error?.name, 100) });
          break;
        case "permission.asked":
          session(id, {
            event: event.type,
            permission: text(p.permission, 100),
            target: Array.isArray(p.patterns) ? text(p.patterns.join(", "), 200) : undefined,
          });
          break;
        case "permission.replied":
          session(id, { event: event.type, reply: text(p.reply, 40) });
          break;
      }
    },
  };
};
