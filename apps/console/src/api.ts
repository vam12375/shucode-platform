import { scopedPath } from "./permissions.js";

let selectedTeamId = "";
export function setApiTeamScope(teamId: string): void {
  selectedTeamId = teamId;
}
export function apiUrl(path: string): string {
  return `/console/api${scopedPath(path, selectedTeamId)}`;
}

export interface ApiError extends Error {
  code?: number;
  reason?: string;
  retryAfter?: number;
}

/** /console/api 客户端：携带会话 cookie，统一解包 { code, data, msg } 信封。 */
export async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  return (await apiWithResponse<T>(path, init)).data;
}

export async function apiWithResponse<T>(
  path: string,
  init: RequestInit = {},
): Promise<{ data: T; response: Response }> {
  const initHeaders = init.headers as Record<string, string> | undefined;
  const response = await fetch(apiUrl(path), {
    ...init,
    credentials: "include",
    headers: { "content-type": "application/json", ...initHeaders },
  });
  const body = (await response.json().catch(() => null)) as {
    code?: number;
    data?: T;
    msg?: string;
    details?: { reason?: string };
  } | null;
  if (!response.ok || (body?.code !== undefined && body.code !== 0)) {
    if (response.status === 401 && path !== "/auth/login") {
      window.dispatchEvent(new Event("console-session-expired"));
    }
    const error = new Error(
      body?.msg ?? `请求失败 (${response.status})`,
    ) as ApiError;
    error.code = body?.code ?? response.status;
    if (typeof body?.details?.reason === "string") error.reason = body.details.reason;
    const retryAfter = Number.parseInt(
      response.headers.get("retry-after") ?? "",
      10,
    );
    if (Number.isFinite(retryAfter) && retryAfter > 0) {
      error.retryAfter = retryAfter;
    }
    throw error;
  }
  return { data: (body?.data ?? undefined) as T, response };
}

export function navigate(path: string): void {
  window.location.hash = path.startsWith("#") ? path : `#${path}`;
}
