export interface OpsSeriesPoint {
  bucketStart: string;
  requests: number;
  errors: number;
  creditsMicro: number;
  p50LatencyMs?: number | null;
  p95LatencyMs: number | null;
}

function bucketKey(timestamp: number): string {
  return new Date(timestamp + 8 * 3_600_000).toISOString().slice(0, 19);
}

export function opsEventBand(points: OpsSeriesPoint[], createdAt: string): [number, number] | undefined {
  // 展示时间以空格分隔，直接比较会把同一天所有 T 分隔的桶都判作事件之后。
  const time = Date.parse(createdAt);
  if (!Number.isFinite(time)) return undefined;
  const start = bucketKey(Math.floor(time / 300_000) * 300_000);
  const index = points.findIndex((row) => row.bucketStart >= start);
  return index < 0 ? undefined : [index, points.length - 1];
}

export function fillOpsSeries(points: OpsSeriesPoint[], hours: number, now: number): OpsSeriesPoint[] {
  const returned = new Map(points.map((point) => [point.bucketStart, point]));
  const first = Math.floor((now - hours * 3_600_000) / 300_000) * 300_000;
  const last = Math.floor(now / 300_000) * 300_000;
  const buckets: OpsSeriesPoint[] = [];
  for (let time = first; time <= last; time += 300_000) {
    // API 的桶键是带 T 的上海墙钟；使用空格键会丢失真实非零桶，把所有流量误补为 0。
    const bucketStart = bucketKey(time);
    buckets.push(returned.get(bucketStart) ?? { bucketStart, requests: 0, errors: 0, creditsMicro: 0, p50LatencyMs: null, p95LatencyMs: null });
  }
  return buckets;
}
