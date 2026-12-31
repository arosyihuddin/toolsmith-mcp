/**
 * Wire protocol between the Toolsmith server and the Toolsmith browser
 * extension (see toolsmith-extension). The extension opens a WebSocket to
 * GET /browser/ws and authenticates with its OAuth bearer token in the
 * first message, because browser WebSockets cannot set an Authorization
 * header. After auth the server pushes commands and the extension replies
 * with correlated results.
 */

export type BrowserMethod =
  | "tabs.list"
  | "tabs.new"
  | "tabs.group"
  | "tabs.close"
  | "tabs.select"
  | "navigate"
  | "snapshot"
  | "inspect"
  | "click"
  | "hover"
  | "drag"
  | "dialog"
  | "upload"
  | "downloads"
  | "type"
  | "press_key"
  | "screenshot"
  | "wait"
  | "back"
  | "forward"
  | "reload"
  | "scroll"
  | "select_option"
  | "wait_for"
  | "get_text"
  | "fill_credential"
  | "done";

export type BrowserClientInfo = {
  clientId: string;
  label: string;
  version: string;
  connectedAt: string;
};

/**
 * Structural subset of Bun.ServerWebSocket the manager depends on, so unit
 * tests can drive it with a fake socket.
 */
export interface BrowserSocket {
  send(data: string): unknown;
  close(code?: number, reason?: string): void;
}

export type BrowserDispatchOptions = {
  /** Extension clientId or label; defaults to the most recently connected client. */
  client?: string;
  /** Per-command timeout override in milliseconds. */
  timeoutMs?: number;
  /** The MCP client that issued the tool call, shown in the browser overlay. */
  caller?: BrowserCaller;
};

/** Display identity of the MCP client driving the browser (from MCP clientInfo). */
export type BrowserCaller = {
  name: string;
  title?: string;
  version?: string;
  /** https URL or data:image URL declared by the client in clientInfo.icons. */
  icon?: string;
};
