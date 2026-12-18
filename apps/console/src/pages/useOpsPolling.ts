import { useEffect, useRef, useState } from "react";

// 自动刷新在上一轮结束后再计时。切换窗口或写入后主动刷新则撤销旧请求，避免旧结果覆盖新状态。
export function useOpsPolling(read: (signal: AbortSignal) => Promise<void>, delay: number) {
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const refresh = useRef<() => Promise<void>>(async () => {});
  useEffect(() => {
    let pending: AbortController | undefined;
    let timer: number | undefined;
    const run = async () => {
      window.clearTimeout(timer);
      pending?.abort();
      const controller = new AbortController();
      pending = controller;
      setLoading(true);
      try {
        await read(controller.signal);
        if (!controller.signal.aborted) setError(null);
      } catch (cause) {
        if (!controller.signal.aborted) {
          controller.abort();
          setError(cause instanceof Error ? cause.message : "加载失败");
        }
      } finally {
        if (pending === controller) {
          pending = undefined;
          setLoading(false);
          timer = window.setTimeout(() => { timer = undefined; poll(); }, delay);
        }
      }
    };
    const poll = () => {
      if (!document.hidden && !pending && timer === undefined) void run();
    };
    refresh.current = run;
    setError(null);
    poll();
    document.addEventListener("visibilitychange", poll);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", poll);
      pending?.abort();
      pending = undefined;
      refresh.current = async () => {};
    };
  }, [read, delay]);
  return { loading, error, refresh };
}
