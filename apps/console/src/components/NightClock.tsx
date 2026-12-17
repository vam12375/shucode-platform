import { memo, useEffect, useId, useMemo, useRef, useState } from "react";
import { formatShanghaiTime } from "../time.js";
import { PolarTooltipHost, type PolarTooltipHandle } from "./PolarTooltip.js";
import "./polar-signatures.css";

function arc(cx: number, cy: number, inner: number, outer: number, start: number, end: number): string {
  const point = (radius: number, angle: number) => [cx + radius * Math.sin(angle), cy - radius * Math.cos(angle)];
  const large = end - start > Math.PI ? 1 : 0;
  const [x0, y0] = point(outer, start), [x1, y1] = point(outer, end), [x2, y2] = point(inner, end), [x3, y3] = point(inner, start);
  return `M${x0},${y0}A${outer},${outer} 0 ${large} 1 ${x1},${y1}L${x2},${y2}A${inner},${inner} 0 ${large} 0 ${x3},${y3}Z`;
}

const integer = (value: number) => value.toLocaleString("en-US", { maximumFractionDigits: 0 });
const compact = (value: number) => value >= 1_000_000_000 ? `${(value / 1_000_000_000).toFixed(2)}B` : value >= 1_000_000 ? `${(value / 1_000_000).toFixed(2)}M` : value >= 10_000 ? `${(value / 1000).toFixed(1)}K` : integer(value);

export const NightClock = memo(function NightClock({ hours, now, todayRequests }: {
  hours: { hour: number; requests: number; credits?: number; periods?: string[] }[];
  now?: Date;
  todayRequests?: number;
}) {
  const container = useRef<HTMLDivElement>(null);
  const tipRef = useRef<PolarTooltipHandle>(null);
  const [width, setWidth] = useState(420);
  const id = useId().replace(/[^a-zA-Z0-9_-]/gu, "");
  useEffect(() => {
    const element = container.current;
    if (!element) return;
    const resize = () => setWidth(element.clientWidth);
    resize();
    const observer = new ResizeObserver(resize);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  const nowMs = now ? now.getTime() : Math.floor(Date.now() / 60_000) * 60_000;
  const size = Math.min(Math.max(width, 1), 300), center = size / 2, radius = center - 22, inner = radius * .38;
  const { sectors, total } = useMemo(() => {
    const refDate = new Date(nowMs);
    const wall = formatShanghaiTime(refDate.toISOString());
    const currentHour = Number(wall.slice(11, 13));
    const readings = new Map(hours.map((hour) => [hour.hour, hour]));
    const values = Array.from({ length: 24 }, (_, index) => {
      const hour = (currentHour + 1 + index) % 24;
      return { hour, requests: 0, credits: 0, ...readings.get(hour) };
    });
    const max = Math.max(1, ...values.map((hour) => hour.requests));
    const computedTotal = todayRequests ?? values.filter((hour) => hour.hour <= currentHour).reduce((sum, hour) => sum + hour.requests, 0);
    const yesterday = formatShanghaiTime(new Date(nowMs - 86_400_000).toISOString()).slice(5, 10);
    const built = values.map((hour, index) => {
      const start = hour.hour / 24 * Math.PI * 2 + .012, end = (hour.hour + 1) / 24 * Math.PI * 2 - .012;
      const outer = inner + (radius - inner) * hour.requests / max;
      const current = hour.hour === currentHour, previous = hour.hour > currentHour;
      const title = hour.periods?.length ? hour.periods.join(" / ") : `${previous ? yesterday : wall.slice(5, 10)} ${String(hour.hour).padStart(2, "0")}:00`;
      const rows = [{ color: "var(--accent)", label: "请求", value: integer(hour.requests) }, { label: "消耗 credit", value: (hour.credits ?? 0).toLocaleString("en-US", { maximumFractionDigits: 4 }) }];
      return {
        hour: hour.hour,
        requests: hour.requests,
        index,
        d: arc(center, center, inner, outer, start, end),
        current,
        fill: current ? "var(--accent)" : previous ? "color-mix(in srgb, var(--accent) 18%, transparent)" : "color-mix(in srgb, var(--accent) 55%, transparent)",
        title,
        rows,
      };
    });
    return { sectors: built, total: computedTotal };
  }, [hours, nowMs, todayRequests, center, inner, radius]);

  return <div className="night-clock" ref={container}>
    <svg width={width} height={size} viewBox={`${(size - width) / 2} 0 ${width} ${size}`} role="img" aria-label="近24小时请求极坐标图，扇形长度表示请求数" onMouseLeave={() => tipRef.current?.show(null)}>
      <defs><filter id={`night-clock-glow-${id}`}><feGaussianBlur stdDeviation={3} result="blur" /><feMerge><feMergeNode in="blur" /><feMergeNode in="SourceGraphic" /></feMerge></filter></defs>
      {[.25, .5, .75, 1].map((fraction) => <circle key={fraction} cx={center} cy={center} r={inner + (radius - inner) * fraction} fill="none" stroke="var(--grid)" />)}
      {sectors.map((sector) => (
        <path key={sector.hour} className="night-clock-sector" tabIndex={0} aria-label={`${sector.title} · ${integer(sector.requests)} 次请求`} d={sector.d}
          fill={sector.fill}
          filter={sector.current ? `url(#night-clock-glow-${id})` : undefined} style={{ animationDelay: `${sector.index * 25}ms` }}
          onMouseMove={(event) => tipRef.current?.show({ x: event.clientX, y: event.clientY, title: sector.title, rows: sector.rows })}
          onMouseLeave={() => tipRef.current?.show(null)}
          onFocus={(event) => { const bounds = event.currentTarget.getBoundingClientRect(); tipRef.current?.show({ x: bounds.right, y: bounds.top, title: sector.title, rows: sector.rows }); }}
          onBlur={() => tipRef.current?.show(null)} />
      ))}
      {[0, 6, 12, 18].map((hour) => {
        const angle = hour / 24 * Math.PI * 2;
        return <text key={hour} x={center + Math.sin(angle) * (radius + 12)} y={center - Math.cos(angle) * (radius + 12) + 4} textAnchor="middle" className="night-clock-axis">{String(hour).padStart(2, "0")}</text>;
      })}
      <text x={center} y={center - 4} textAnchor="middle" className="night-clock-total">{compact(total)}</text>
      <text x={center} y={center + 14} textAnchor="middle" className="night-clock-axis">今日请求</text>
    </svg>
    <PolarTooltipHost ref={tipRef} />
  </div>;
});
