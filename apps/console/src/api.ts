import { scopedPath } from "./permissions.js";

interface PendingRead {
  controller: AbortController;
  promise: Promise<unknown>;
  readers: number;
}

const pendingReads = new Map<string, PendingRead>();
let selectedTeamId = "";
export function setApiTeamScope(teamId: string): void {
  // 应用新会话也会走这里，即使新旧团队 ID 相同也不能跨身份共享。
  pendingReads.clear();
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

// 读数条和页面可能同时读取同一份数据。仅共享显式选用的 GET，成功或失败都不保留结果。
export async function sharedGet<T>(path: string, { signal }: Pick<RequestInit, "signal"> = {}): Promise<T> {
  signal?.throwIfAborted();
  const key = apiUrl(path);
  let pending = pendingReads.get(key);
  if (!pending) {
    const controller = new AbortController();
    const promise = api<T>(path, { signal: controller.signal }).finally(() => {
      if (pendingReads.get(key)?.controller === controller) pendingReads.delete(key);
    });
    pending = { controller, promise, readers: 0 };
    pendingReads.set(key, pending);
  }
  const read = pending;
  read.readers++;
  if (!signal) return read.promise as Promise<T>;
  return new Promise<T>((resolve, reject) => {
    // 一个面板卸载不能取消其他面板的读取，最后一个调用方离开才中止底层请求。
    const abort = () => {
      reject(signal.reason);
      if (--read.readers === 0) {
        if (pendingReads.get(key) === read) pendingReads.delete(key);
        read.controller.abort();
      }
    };
    signal.addEventListener("abort", abort, { once: true });
    read.promise.then(value => resolve(value as T), reject).finally(() => signal.removeEventListener("abort", abort));
  });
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
  // 写入后紧接着的刷新必须读到最新状态，不能并入写入前启动的读取。
  if ((init.method ?? "GET").toUpperCase() !== "GET" || response.status === 401) pendingReads.clear();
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
