import { timingSafeEqual } from "node:crypto";
import { verifyOAuthAccessToken } from "./http";
import { resolvePublicOrigin } from "./public-origin";


/** Protect HTTP endpoints with the internal Bearer token; MCP also accepts OAuth access tokens. */
export interface HttpAuthorizationResult {
  failure: Response | null;
  oauthClientId?: string;
}

export async function authorizeHttpRequest(request: Request, allowOAuth = false): Promise<HttpAuthorizationResult> {
  const resourcePath = process.env.MCP_HTTP_PATH ?? "/mcp";
  const publicOrigin = resolvePublicOrigin(request);
  const metadataUrl = publicOrigin
    ? new URL("/.well-known/oauth-protected-resource" + resourcePath, publicOrigin).href
    : "";
  const headers = { "cache-control": "no-store", "www-authenticate": metadataUrl ? 'Bearer resource_metadata="' + metadataUrl + '"' : "Bearer" };
  const authorization = request.headers.get("authorization") ?? "";
  const match = authorization.match(/^Bearer\s+(.+)$/i);
  const supplied = match?.[1]?.trim() ?? "";
  if (allowOAuth && supplied) {
    const verified = await verifyOAuthAccessToken(supplied, request);
    if (verified && verified.scopes.includes("mcp:tools")) return { failure: null, oauthClientId: verified.clientId };
  }
  const token = process.env.TOOLSMITH_API_TOKEN?.trim() ?? "";
  if (!token && allowOAuth) return { failure: Response.json({ error: "Unauthorized" }, { status: 401, headers }) };
  if (!token) return { failure: Response.json({ error: "HTTP API is disabled: TOOLSMITH_API_TOKEN is not configured." }, { status: 503, headers }) };
  if (!supplied) return { failure: Response.json({ error: "Unauthorized" }, { status: 401, headers }) };
  const expectedBytes = Buffer.from(token), suppliedBytes = Buffer.from(supplied);
  if (expectedBytes.length !== suppliedBytes.length || !timingSafeEqual(expectedBytes, suppliedBytes)) return { failure: Response.json({ error: "Unauthorized" }, { status: 401, headers }) };
  return { failure: null };
}


/** Validate the extension's first-message token using MCP OAuth or the internal API token. */
export async function authorizeBrowserToken(token: string, request: Request): Promise<boolean> {
  if (!token) return false;
  try {
    const verified = await verifyOAuthAccessToken(token, request);
    if (verified && verified.scopes.includes("mcp:tools")) return true;
  } catch {
    // Fall through to the internal token check; failures remain fail-closed.
  }
  const expected = process.env.TOOLSMITH_API_TOKEN?.trim() ?? "";
  if (!expected) return false;
  const expectedBytes = Buffer.from(expected);
  const suppliedBytes = Buffer.from(token);
  return expectedBytes.length === suppliedBytes.length && timingSafeEqual(expectedBytes, suppliedBytes);
}
