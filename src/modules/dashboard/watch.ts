/**
 * Live data over the shared /api/events stream instead of client polling.
 *
 * A client names "topics": GET paths it would otherwise poll, such as
 * /api/server/overview. The runtime keeps one collector per topic while at
 * least one stream watches it, runs the same handler the HTTP route uses,
 * and pushes the result as a `watch.data` event, only when it changed.
 * Nothing runs for a topic nobody is watching, and every client watching it
 * shares one collection.
 */
import { subscribeDashboardEvents, type DashboardEventType } from "./events";

type Send = (event: string, data: unknown) => void;

interface Rule {
  /** Matches the topic path (without query). */
  path: RegExp;
  /** How often the collector runs, in milliseconds. */
  every: number;
  /** Events that make the collector run at once instead of waiting. */
  refreshOn?: DashboardEventType[];
}

/** Only these paths can be watched: the read-only ones the apps used to poll. */
const RULES: Rule[] = [
  { path: /^\/api\/dashboard$/, every: 5_000, refreshOn: ["approval.created", "approval.updated", "approval.cleared", "tool_call.created", "process.updated"] },
  { path: /^\/api\/server\/overview$/, every: 5_000 },
  { path: /^\/api\/server\/processes$/, every: 3_000 },
  { path: /^\/api\/server\/ports$/, every: 10_000 },
  { path: /^\/api\/server\/schedule$/, every: 30_000 },
  { path: /^\/api\/server\/disk$/, every: 30_000 },
  { path: /^\/api\/processes$/, every: 3_000, refreshOn: ["process.updated"] },
  { path: /^\/api\/processes\/memory$/, every: 10_000, refreshOn: ["process.updated"] },
  { path: /^\/api\/tunnels$/, every: 5_000 },
  { path: /^\/api\/upstream$/, every: 10_000 },
  { path: /^\/api\/logs$/, every: 15_000, refreshOn: ["tool_call.created", "tool_call.updated"] },
  { path: /^\/api\/mcp\/connections$/, every: 10_000 },
  { path: /^\/api\/remote-desktop$/, every: 10_000 },
  { path: /^\/api\/workspace\/git-status$/, every: 15_000 },
];

const MAX_TOPICS_PER_STREAM = 16;
const MAX_COLLECTORS = 48;
const MAX_TOPIC_LENGTH = 1_000;

interface Collector {
  topic: string;
  rule: Rule;
  watchers: Set<Stream>;
  timer?: ReturnType<typeof setInterval>;
  busy: boolean;
  again: boolean;
  /** Last payload sent, as JSON, to skip unchanged results. */
  last?: string;
  lastEvent?: unknown;
}

interface Stream {
  id: string;
  send: Send;
  topics: Set<string>;
}

const streams = new Map<string, Stream>();
const collectors = new Map<string, Collector>();
let unsubscribeEvents: (() => void) | undefined;

export class WatchError extends Error {
  constructor(message: string, readonly status = 400) {
    super(message);
  }
}

/** The topic in a canonical form (sorted query), or an error for paths that cannot be watched. */
export function normalizeTopic(topic: string): { topic: string; rule: Rule } {
  if (typeof topic !== "string" || !topic.startsWith("/") || topic.length > MAX_TOPIC_LENGTH) throw new WatchError("Topik tidak valid");
  const url = new URL(topic, "http://runtime.local");
  const rule = RULES.find((candidate) => candidate.path.test(url.pathname));
  if (!rule) throw new WatchError(`Topik tidak bisa dipantau: ${url.pathname}`);
  url.searchParams.sort();
  const query = url.searchParams.toString();
  return { topic: url.pathname + (query ? "?" + query : ""), rule };
}

export function openStream(send: Send): Stream {
  const stream: Stream = { id: crypto.randomUUID(), send, topics: new Set() };
  streams.set(stream.id, stream);
  return stream;
}

export function closeStream(stream: Stream) {
  for (const topic of stream.topics) leave(stream, topic);
  streams.delete(stream.id);
}

/** Replace the topics a stream watches. Returns the canonical topics now watched. */
export function setTopics(streamId: string, topics: unknown): string[] {
  const stream = streams.get(streamId);
  if (!stream) throw new WatchError("Stream tidak ditemukan, sambungkan ulang", 404);
  if (!Array.isArray(topics) || topics.length > MAX_TOPICS_PER_STREAM) throw new WatchError(`Topik harus array (maksimal ${MAX_TOPICS_PER_STREAM})`);
  const wanted = new Map(topics.map((topic) => {
    const normalized = normalizeTopic(topic as string);
    return [normalized.topic, normalized.rule] as const;
  }));
  for (const topic of [...stream.topics]) if (!wanted.has(topic)) leave(stream, topic);
  for (const [topic, rule] of wanted) if (!stream.topics.has(topic)) join(stream, topic, rule);
  return [...stream.topics];
}

function join(stream: Stream, topic: string, rule: Rule) {
  let collector = collectors.get(topic);
  if (!collector) {
    if (collectors.size >= MAX_COLLECTORS) throw new WatchError("Terlalu banyak topik yang dipantau", 429);
    collector = { topic, rule, watchers: new Set(), busy: false, again: false };
    collectors.set(topic, collector);
    const current = collector;
    current.timer = setInterval(() => void collect(current), rule.every);
    current.timer.unref?.();
    void collect(current);
    ensureEventHook();
  } else if (collector.lastEvent !== undefined) {
    // A late joiner gets the current value right away.
    stream.send("watch.data", collector.lastEvent);
  }
  collector.watchers.add(stream);
  stream.topics.add(topic);
}

function leave(stream: Stream, topic: string) {
  stream.topics.delete(topic);
  const collector = collectors.get(topic);
  if (!collector) return;
  collector.watchers.delete(stream);
  if (collector.watchers.size) return;
  clearInterval(collector.timer);
  collectors.delete(topic);
  if (!collectors.size) {
    unsubscribeEvents?.();
    unsubscribeEvents = undefined;
  }
}

function ensureEventHook() {
  if (unsubscribeEvents) return;
  unsubscribeEvents = subscribeDashboardEvents((event) => {
    for (const collector of collectors.values()) {
      if (collector.rule.refreshOn?.includes(event.type)) void collect(collector);
    }
  });
}

async function collect(collector: Collector) {
  if (collector.busy) {
    collector.again = true;
    return;
  }
  collector.busy = true;
  try {
    const { handleDashboardRequest } = await import("./index");
    const response = await handleDashboardRequest(new Request("http://runtime.local" + collector.topic));
    const text = await response.text();
    if (!collectors.has(collector.topic)) return;
    const key = response.status + " " + text;
    if (key === collector.last) return;
    collector.last = key;
    let data: unknown = text;
    try { data = JSON.parse(text); } catch { /* not JSON: send the text */ }
    const event = response.ok
      ? { topic: collector.topic, data, at: new Date().toISOString() }
      : { topic: collector.topic, error: { status: response.status, data }, at: new Date().toISOString() };
    collector.lastEvent = event;
    for (const stream of collector.watchers) stream.send("watch.data", event);
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    if (collector.last === "error " + message) return;
    collector.last = "error " + message;
    const event = { topic: collector.topic, error: { status: 500, data: { error: message } }, at: new Date().toISOString() };
    collector.lastEvent = event;
    for (const stream of collector.watchers) stream.send("watch.data", event);
  } finally {
    collector.busy = false;
    if (collector.again && collectors.has(collector.topic)) {
      collector.again = false;
      void collect(collector);
    }
  }
}

/** For tests and diagnostics. */
export function watchStats() {
  return { streams: streams.size, collectors: [...collectors.values()].map((c) => ({ topic: c.topic, watchers: c.watchers.size })) };
}
