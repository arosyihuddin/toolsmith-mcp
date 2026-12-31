import { handleTunnelApi } from "../tunnels/manager";
import { handleProcessesApi } from "./processes-api";
import { handleWorkspaceApi } from "./workspace-api";
import { handleEventsApi } from "./events-api";
import { handleTerminalApi } from "./terminal-api";
import { handleToolsApi } from "./tools-api";
import { handleUpstreamApi } from "./upstream-api.js";
import { handleOverviewApi } from "./overview-api";
import { handleRootCommandsApi } from "./root-commands-api";
import { handleApprovalsApi } from "./approvals-api";
import { handleWorkspaceFilesApi } from "./workspace-files-api";
import { handleCredentialsApi } from "./credentials-api";
import { handleRemoteDesktopApi } from "./remote-desktop-api";
import { handleProjectsApi } from "./projects-api";
import { handleSkillsApi } from "./skills-api";
import { handleShortcutsApi } from "./shortcuts-api";
import { handleConnectionsApi } from "./connections-api";

export async function handleDashboardRequest(request: Request): Promise<Response> {
  const url = new URL(request.url);

  if (url.pathname.startsWith("/api/server/")) {
    // Server Mode is loaded the first time the console opens it.
    const { handleServerApi } = await import("../server");
    const serverResponse = await handleServerApi(request, url);
    if (serverResponse) return serverResponse;
  }

  const processResponse = await handleProcessesApi(request, url);
  if (processResponse) return processResponse;

  const tunnelResponse = await handleTunnelApi(request, url);
  if (tunnelResponse) return tunnelResponse;

  const workspaceResponse = await handleWorkspaceApi(request, url);
  if (workspaceResponse) return workspaceResponse;

  const eventsResponse = await handleEventsApi(request, url);
  if (eventsResponse) return eventsResponse;

  const terminalResponse = await handleTerminalApi(request, url);
  if (terminalResponse) return terminalResponse;

  const toolsResponse = await handleToolsApi(request, url);
  if (toolsResponse) return toolsResponse;

  const upstreamResponse = await handleUpstreamApi(request, url);
  if (upstreamResponse) return upstreamResponse;

  const overviewResponse = await handleOverviewApi(request, url);
  if (overviewResponse) return overviewResponse;

  const rootCommandsResponse = await handleRootCommandsApi(request, url);
  if (rootCommandsResponse) return rootCommandsResponse;

  const approvalsResponse = await handleApprovalsApi(request, url);
  if (approvalsResponse) return approvalsResponse;

  const workspaceFilesResponse = await handleWorkspaceFilesApi(request, url);
  if (workspaceFilesResponse) return workspaceFilesResponse;

  const credentialsResponse = await handleCredentialsApi(request, url);
  if (credentialsResponse) return credentialsResponse;

  const remoteDesktopResponse = await handleRemoteDesktopApi(request, url);
  if (remoteDesktopResponse) return remoteDesktopResponse;

  const skillsResponse = await handleSkillsApi(request, url);
  if (skillsResponse) return skillsResponse;

  const shortcutsResponse = await handleShortcutsApi(request, url);
  if (shortcutsResponse) return shortcutsResponse;

  const projectsResponse = await handleProjectsApi(request, url);
  if (projectsResponse) return projectsResponse;

  const connectionsResponse = await handleConnectionsApi(request, url);
  if (connectionsResponse) return connectionsResponse;

  if (url.pathname === "/" || url.pathname === "/dashboard") {
    return Response.json({
      service: "toolsmith",
      message:
        "The dashboard UI is provided by the standalone Toolsmith Console project.",
      apiBase: "/api",
    });
  }

  return Response.json({ error: "Not found" }, { status: 404 });
}
