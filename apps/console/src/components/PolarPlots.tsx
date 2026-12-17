import { memo, useEffect, useId, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type MouseEvent, type ReactNode, type Ref, type RefObject } from "react";
import type { ChartDatum, ChartSeries } from "./chart-types.js";
import { entityColor } from "./polar-colors.js";
import { PolarTooltip, type PolarTooltipData } from "./PolarTooltip.js";
import "./polar-plots.css";

interface LocalTooltipHandle {
  show: (data: PolarTooltipData | null) => void;
}

/** 局部隔离式 Tooltip 宿主：rAF 合并悬浮移动且仅重渲染自身，避免宿主图表逐像素全量重渲染。 */
const LocalTooltipHost = memo(function LocalTooltipHost({ ref }: { ref: Ref<LocalTooltipHandle> }) {
  const [data, setData] = useState<PolarTooltipData | null>(null);
  const pendingRef = useRef<PolarTooltipData | null | undefined>(undefined);
  const rafRef = useRef(0);
  useEffect(() => () => { if (rafRef.current) cancelAnimationFrame(rafRef.current); }, []);
  useImperativeHandle(ref, () => ({
    show(next) {
      if (next === null) {
        if (rafRef.current) { cancelAnimationFrame(rafRef.current); rafRef.current = 0; }
        pendingRef.current = undefined;
        setData(null);
        return;
      }
      pendingRef.current = next;
      if (rafRef.current) return;
      rafRef.current = requestAnimationFrame(() => {
        rafRef.current = 0;
        if (pendingRef.current !== undefined) {
          setData(pendingRef.current);
          pendingRef.current = undefined;
        }
      });
    },
  }), []);
  return <PolarTooltip data={data} />;
});

export interface PolarPlotSeries extends ChartSeries {
  width?: number;
  dash?: string;
  area?: boolean;
  colorAt?: (index: number, value: number) => string;
}

interface ReferenceLine { value: number; label: string }
interface PlotProps {
  data: ChartDatum[];
  series: PolarPlotSeries[];
  height?: number;
  stacked?: boolean;
  emptyText?: string;
  ariaLabel?: string;
  showLegend?: boolean;
  yMin?: number;
  yMax?: number;
  reference?: ReferenceLine;
  band?: [number, number];
  tipTitle?: string;
  tipExtra?: (index: number) => PolarTooltipData["rows"];
}

type Point = [number, number];
const number = (value: number) => Math.round(value).toLocaleString("en-US");

export function polarCompact(value: number): string {
  return value >= 1e9 ? `${(value / 1e9).toFixed(2)}B`
    : value >= 1e6 ? `${(value / 1e6).toFixed(2)}M`
      : value >= 1e4 ? `${(value / 1e3).toFixed(1)}K` : number(value);
}

export function polarCredits(value: number, decimals = 2): string {
  return value.toLocaleString("en-US", { minimumFractionDigits: decimals, maximumFractionDigits: decimals });
}

function niceMax(value: number): number {
  if (!(value > 0)) return 1;
  const power = 10 ** Math.floor(Math.log10(value));
  const fraction = value / power;
  return ([1, 1.2, 1.6, 2, 2.4, 3.2, 4, 5, 6, 8, 10].find((step) => fraction <= step + 1e-9) ?? 10) * power;
}

function linePath(points: Point[]): string {
  return points.map(([x, y], index) => `${index ? "L" : "M"}${x.toFixed(1)},${y.toFixed(1)}`).join("");
}

function smoothPath(points: Point[]): string {
  if (points.length < 2) return linePath(points);
  let path = `M${points[0][0]},${points[0][1]}`;
  for (let index = 0; index < points.length - 1; index += 1) {
    const [x0, y0] = points[Math.max(0, index - 1)];
    const [x1, y1] = points[index];
    const [x2, y2] = points[index + 1];
    const [x3, y3] = points[Math.min(points.length - 1, index + 2)];
    path += ` C${x1 + (x2 - x0) * .18},${y1 + (y2 - y0) * .18} ${x2 - (x3 - x1) * .18},${y2 - (y3 - y1) * .18} ${x2},${y2}`;
  }
  return path;
}

function finite(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function usePlotWidth(minimum = 240): [RefObject<HTMLDivElement | null>, number] {
  const ref = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(minimum);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const measure = () => setWidth(Math.max(minimum, element.clientWidth));
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [minimum]);
  return [ref, width];
}

function Axes({ labels, width, height, left, right, top = 12, bottom = 26, yMin = 0, yMax, yFormat, x, ticks = 4, minGap = 64 }: {
  labels: string[]; width: number; height: number; left: number; right: number; top?: number; bottom?: number;
  yMin?: number; yMax: number; yFormat: (value: number) => string; x: (index: number) => number; ticks?: number; minGap?: number;
}) {
  const innerHeight = height - top - bottom;
  const innerWidth = width - left - right;
  const step = Math.max(1, Math.ceil(labels.length / Math.max(2, innerWidth / minGap)));
  const indices = Array.from({ length: Math.ceil(labels.length / step) }, (_, index) => index * step);
  const last = labels.length - 1;
  if (last % step >= step * .6) indices.push(last);
  return <>
    {Array.from({ length: ticks + 1 }, (_, index) => {
      const value = yMin + (yMax - yMin) * index / ticks;
      const y = top + innerHeight - innerHeight * index / ticks;
      return <g key={index}><line className="polar-plot-grid" x1={left} x2={width - right} y1={y} y2={y} /><text className="polar-plot-axis" x={left - 8} y={y + 3.5} textAnchor="end">{yFormat(value)}</text></g>;
    })}
    {indices.map((index) => <text key={index} className="polar-plot-axis" x={x(index)} y={height - 6}
      textAnchor={index === 0 ? "start" : index === last ? "end" : "middle"}>{labels[index]}</text>)}
  </>;
}

export function PolarLegend({ rows, percentages }: { rows: { key?: string; label: string; color?: string }[]; percentages?: number[] }) {
  return <div className="polar-plot-legend">{rows.map((row, index) => <span key={row.key ?? row.label}><i style={{ background: row.color ?? entityColor(row.key ?? row.label) }} />{row.label}{percentages ? <b>{percentages[index].toFixed(0)}%</b> : null}</span>)}</div>;
}

// 指针状态只属于命中层。移动时不再重算整张图，停在同一个桶内也无需重新格式化读数。
function PlotCursor({ count, left, top, width, height, bars, describe }: {
  count: number; left: number; top: number; width: number; height: number; bars?: boolean;
  describe: (index: number) => Pick<PolarTooltipData, "title" | "rows"> & { marker: ReactNode };
}) {
  const [hover, setHover] = useState<{ index: number; x: number; y: number } | null>(null);
  const index = Math.min(hover?.index ?? 0, count - 1);
  const current = useMemo(() => {
    const details = describe(index);
    const label = `${details.title} ${details.rows.map((row) => `${row.label} ${row.value}`).join("，")}`;
    return { ...details, label };
  }, [describe, index]);
  const frame = useRef<number | null>(null);
  const pointer = useRef({ x: 0, y: 0 });
  const cancelFrame = () => {
    if (frame.current !== null) cancelAnimationFrame(frame.current);
    frame.current = null;
  };
  useLayoutEffect(() => cancelFrame, [count]);
  const clear = () => {
    cancelFrame();
    setHover(null);
  };
  const move = (event: MouseEvent<SVGRectElement>) => {
    pointer.current = { x: event.clientX, y: event.clientY };
    if (frame.current !== null) return;
    const target = event.currentTarget;
    frame.current = requestAnimationFrame(() => {
      frame.current = null;
      const box = target.getBoundingClientRect();
      if (!box.width) return;
      const fraction = (pointer.current.x - box.left) / box.width;
      const selected = bars ? Math.floor(fraction * count) : Math.round(fraction * (count - 1));
      setHover({ index: Math.max(0, Math.min(count - 1, selected)), ...pointer.current });
    });
  };
  const focusIndex = (target: SVGRectElement, selected: number) => {
    cancelFrame();
    const box = target.getBoundingClientRect();
    const fraction = bars ? (selected + .5) / count : count === 1 ? .5 : selected / (count - 1);
    setHover({ index: selected, x: box.left + fraction * box.width, y: box.top });
  };
  const keyboard = (event: KeyboardEvent<SVGRectElement>) => {
    if (event.key === "Escape") { clear(); return; }
    let selected: number;
    switch (event.key) {
      case "Home": selected = 0; break;
      case "End": selected = count - 1; break;
      case "ArrowUp":
      case "ArrowRight": selected = Math.min(count - 1, index + 1); break;
      case "ArrowDown":
      case "ArrowLeft": selected = Math.max(0, index - 1); break;
      default: return;
    }
    event.preventDefault();
    focusIndex(event.currentTarget, selected);
  };
  return <>
    {hover ? current.marker : null}
    <rect className="polar-plot-hit" x={left} y={top} width={width} height={height} fill="transparent" tabIndex={0}
      role="slider" aria-label="悬停或按左右键查看分桶明细" aria-valuemin={1} aria-valuemax={count} aria-valuenow={index + 1}
      aria-valuetext={current.label}
      onMouseMove={move} onMouseLeave={clear} onFocus={(event) => { if (!hover) focusIndex(event.currentTarget, 0); }}
      onBlur={clear} onKeyDown={keyboard} />
    <PolarTooltip data={hover ? { title: current.title, rows: current.rows, x: hover.x, y: hover.y } : null} />
  </>;
}

export function PolarTrendChart({ data, series, height = 250, stacked = false, emptyText = "当前范围暂无数据。", ariaLabel, showLegend = series.length > 1, yMin = 0, yMax, reference, band, tipTitle, tipExtra, curve = false, area, fillOpacity = .88, gradTop = .32, endLabel, padL = 46, padR = 14, padT = 12 }: PlotProps & {
  curve?: boolean; area?: boolean; fillOpacity?: number; gradTop?: number; endLabel?: "value" | "dot"; padL?: number; padR?: number; padT?: number;
}) {
  if (series.length > 0 && series.every((item) => item.kind === "bar")) {
    return <PolarBarChart data={data} series={series} height={height} stacked={stacked} emptyText={emptyText} ariaLabel={ariaLabel} showLegend={showLegend} yMax={yMax} reference={reference} tipTitle={tipTitle} tipExtra={tipExtra} padL={padL} />;
  }
  return <PolarLinePlot data={data} series={series} height={height} stacked={stacked} emptyText={emptyText} ariaLabel={ariaLabel} showLegend={showLegend} yMin={yMin} yMax={yMax} reference={reference} band={band} tipTitle={tipTitle} tipExtra={tipExtra} curve={curve} area={area} fillOpacity={fillOpacity} gradTop={gradTop} endLabel={endLabel} padL={padL} padR={padR} padT={padT} />;
}

function PolarLinePlot({ data, series, height, stacked, emptyText, ariaLabel, showLegend, yMin = 0, yMax, reference, band, tipTitle, tipExtra, curve, area, fillOpacity, gradTop, endLabel, padL: left, padR: right, padT: top }: Required<Pick<PlotProps, "data" | "series" | "height" | "stacked" | "emptyText" | "showLegend">> & Omit<PlotProps, "data" | "series" | "height" | "stacked" | "emptyText" | "showLegend"> & {
  curve: boolean; area?: boolean; fillOpacity: number; gradTop: number; endLabel?: "value" | "dot"; padL: number; padR: number; padT: number;
}) {
  const [ref, width] = usePlotWidth();
  const id = useId().replaceAll(":", "");
  const labels = data.map((row) => row.label);
  const innerWidth = width - left - right;
  const innerHeight = height - top - 26;
  const cumulative = Array.from({ length: data.length }, () => 0);
  const layers = series.map((definition) => {
    const low = cumulative.slice();
    const values = data.map((row) => finite(row[definition.key]) ? row[definition.key] as number : null);
    const high = values.map((value, index) => value === null ? null : stacked ? (cumulative[index] += value) : value);
    return { definition, values, low, high };
  });
  const maximum = yMax ?? niceMax(Math.max(0, ...layers.flatMap((layer) => layer.high.filter(finite)), reference?.value ?? 0) * 1.08);
  const upper = maximum > yMin ? maximum : yMin + 1;
  const x = (index: number) => left + (data.length === 1 ? innerWidth / 2 : index * innerWidth / (data.length - 1));
  const y = (value: number) => top + innerHeight - (value - yMin) / (upper - yMin) * innerHeight;
  const formatter = series.find((item) => item.format)?.format ?? polarCompact;
  const axisFormat = series.find((item) => item.axisFormat)?.axisFormat ?? formatter;
  const path = curve ? smoothPath : linePath;
  const available = data.length > 0 && layers.some((layer) => layer.values.some(finite));
  const describe = (index: number) => ({
    title: `${tipTitle ? `${tipTitle} · ` : ""}${labels[index]}`,
    rows: [...layers].reverse().map<PolarTooltipData["rows"][number]>((layer) => ({ color: layer.definition.color, label: layer.definition.label, value: layer.values[index] === null ? "—" : (layer.definition.format ?? formatter)(layer.values[index]!) }))
      .concat(stacked && layers.length > 1 ? [{ color: "", label: "合计", value: formatter(layers.reduce((sum, layer) => sum + (layer.values[index] ?? 0), 0)) }] : [])
      .concat(tipExtra?.(index) ?? []),
    marker: <g className="polar-plot-cross"><line x1={x(index)} x2={x(index)} y1={top} y2={top + innerHeight} />{layers.map((layer) => finite(layer.high[index]) ? <circle key={layer.definition.key} cx={x(index)} cy={y(layer.high[index]!)} r={4.5} fill={layer.definition.color} stroke="var(--surface)" strokeWidth={2} /> : null)}</g>,
  });
  return <div ref={ref} className="polar-plot polar-trend">
    {!available ? <div className="polar-chart-empty" style={{ minHeight: height }}>{emptyText}</div> : <>
      <svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} role="group" aria-label={ariaLabel ?? series.map((item) => item.label).join("、")}>
        <defs>{layers.map((layer, layerIndex) => <linearGradient key={layer.definition.key} id={`${id}g${layerIndex}`} x1="0" x2="0" y1="0" y2="1"><stop offset="0" stopColor={layer.definition.color} stopOpacity={gradTop} /><stop offset="1" stopColor={layer.definition.color} stopOpacity={0} /></linearGradient>)}</defs>
        <Axes labels={labels} width={width} height={height} left={left} right={right} top={top} yMin={yMin} yMax={upper} yFormat={axisFormat} x={x} />
        {band ? <rect className="polar-plot-band" x={x(band[0])} y={top} width={x(band[1]) - x(band[0])} height={innerHeight} /> : null}
        {layers.map((layer, layerIndex) => {
          // 缺少 usage 或 prompt 的桶保持断点，不能连线把未知值暗示为实测读数。
          const groups: number[][] = [];
          layer.high.forEach((value, itemIndex) => {
            if (value === null) return;
            if (itemIndex === 0 || layer.high[itemIndex - 1] === null) groups.push([]);
            groups[groups.length - 1].push(itemIndex);
          });
          return <g key={layer.definition.key}>{groups.map((group, groupIndex) => {
            const points: Point[] = group.map((itemIndex) => [x(itemIndex), y(layer.high[itemIndex]!)]);
            const line = path(points);
            if (stacked) {
              const bottom = group.map<Point>((itemIndex) => [x(itemIndex), y(layer.low[itemIndex])]).reverse();
              return <path key={groupIndex} d={`${line}L${path(bottom).slice(1)}Z`} fill={layer.definition.color} fillOpacity={fillOpacity} stroke="var(--surface)" strokeWidth={1.5} className="polar-plot-in" style={{ "--d": `${layerIndex * 60}ms` } as CSSProperties} />;
            }
            return <g key={groupIndex}>
              {/* 原型折线默认带渐变面积；只有显式 area=false 才关闭，不能按 line 类型删掉阴影。 */}
              {layer.definition.area !== false && area !== false ? <path d={`${line}L${x(group[group.length - 1])},${y(yMin)}L${x(group[0])},${y(yMin)}Z`} fill={`url(#${id}g${layerIndex})`} className="polar-plot-in" /> : null}
              {/* 固定长度的 dash 会在长折线上重复留白，按每段路径的实际长度归一化入场动画。 */}
              <path d={line} pathLength={layer.definition.dash ? undefined : 1} fill="none" stroke={layer.definition.color} strokeWidth={layer.definition.width ?? 2} strokeLinejoin="round" strokeLinecap="round" className={`polar-plot-line${layer.definition.dash ? " dashed" : ""}`} style={layer.definition.dash ? { strokeDasharray: layer.definition.dash } : undefined} />
            </g>;
          })}{(() => {
            let last = layer.high.length - 1;
            while (last >= 0 && !finite(layer.high[last])) last -= 1;
            if (stacked || !endLabel || last < 0) return null;
            return <><circle cx={x(last)} cy={y(layer.high[last]!)} r={4} fill={layer.definition.color} stroke="var(--surface)" strokeWidth={2} />{endLabel === "value" ? <text className="polar-plot-end" x={x(last) - 8} y={y(layer.high[last]!) - 10} textAnchor="end">{(layer.definition.format ?? formatter)(layer.values[last]!)}</text> : null}</>;
          })()}</g>;
        })}
        {reference ? <><line className="polar-plot-ref" x1={left} x2={width - right} y1={y(reference.value)} y2={y(reference.value)} /><text className="polar-plot-ref-label" x={left + 6} y={y(reference.value) - 6}>{reference.label}</text></> : null}
        <PlotCursor count={data.length} left={left} top={top} width={innerWidth} height={innerHeight} describe={describe} />
      </svg>
      {showLegend ? <PolarLegend rows={series.map((item) => ({ key: item.key, label: item.label, color: item.color }))} /> : null}
    </>}
  </div>;
}

function roundTop(x: number, y: number, width: number, height: number, radius: number): string {
  if (height <= 0) return "";
  const r = Math.min(radius, width / 2, height);
  return `M${x},${y + height}V${y + r}Q${x},${y} ${x + r},${y}H${x + width - r}Q${x + width},${y} ${x + width},${y + r}V${y + height}Z`;
}

export function PolarBarChart({ data, series, height = 200, stacked = false, emptyText = "当前范围暂无数据。", ariaLabel, showLegend = series.length > 1, yMax, reference, tipTitle, tipExtra, ratio = .64, maxBar = 40, ticks = 4, minGap = 56, padL: left = 46 }: PlotProps & {
  ratio?: number; maxBar?: number; ticks?: number; minGap?: number; padL?: number;
}) {
  const [ref, width] = usePlotWidth();
  const right = 10, top = 12;
  const innerWidth = width - left - right, innerHeight = height - top - 26;
  const band = innerWidth / Math.max(1, data.length);
  // 密集时间桶的间距可能不足两像素，固定扣去两像素会让整列消失。
  const barWidth = Math.min(maxBar, band, Math.max(2, band * ratio));
  const totals = data.map((row) => stacked ? series.reduce((sum, item) => sum + (finite(row[item.key]) ? row[item.key] as number : 0), 0) : Math.max(0, ...series.map((item) => finite(row[item.key]) ? row[item.key] as number : 0)));
  const maximum = yMax ?? niceMax(Math.max(0, ...totals, reference?.value ?? 0) * 1.08);
  const y = (value: number) => top + innerHeight - value / maximum * innerHeight;
  const x = (index: number) => left + band * index + band / 2;
  const formatter = series.find((item) => item.format)?.format ?? polarCompact;
  const axisFormat = series.find((item) => item.axisFormat)?.axisFormat ?? formatter;
  const available = data.length > 0 && series.some((item) => data.some((row) => finite(row[item.key])));
  // 同色柱共用一条 SVG 路径，保留每桶原始位置和高度，不为每个桶挂载命中区和事件。
  const paths = new Map<string, string>();
  const column = (row: ChartDatum, index: number, target: Map<string, string>) => {
    const groupWidth = stacked ? barWidth : barWidth / series.length;
    const gap = stacked ? 0 : Math.min(2, groupWidth * .25);
    let accumulated = 0;
    series.forEach((item, seriesIndex) => {
      const value = row[item.key];
      if (!finite(value) || value <= 0) return;
      const isTop = !stacked || series.slice(seriesIndex + 1).every((remaining) => !row[remaining.key]);
      const bx = x(index) - barWidth / 2 + (stacked ? 0 : groupWidth * seriesIndex) + gap / 2;
      const by = y(accumulated + value);
      const barHeight = value / maximum * innerHeight;
      const h = stacked && accumulated > 0 ? Math.max(0, barHeight - 2) : barHeight;
      const color = item.colorAt?.(index, value) ?? item.color;
      if (stacked) accumulated += value;
      const shape = isTop && groupWidth > 2
        ? roundTop(bx, by, groupWidth - gap, h, 4)
        : `M${bx},${by}h${groupWidth - gap}v${h}H${bx}Z`;
      target.set(color, (target.get(color) ?? "") + shape);
    });
  };
  data.forEach((row, index) => column(row, index, paths));
  const draw = (columns: Map<string, string>) => Array.from(columns, ([color, path]) => <path key={color} d={path} fill={color} />);
  const describe = (index: number) => {
    const selected = new Map<string, string>();
    column(data[index], index, selected);
    return {
      title: `${tipTitle ? `${tipTitle} · ` : ""}${data[index].label}`,
      rows: [...series].reverse().map<PolarTooltipData["rows"][number]>((item) => {
        const value = data[index][item.key];
        return { color: item.colorAt?.(index, finite(value) ? value : 0) ?? item.color, label: item.label, value: finite(value) ? (item.format ?? formatter)(value) : "—" };
      }).concat(tipExtra?.(index) ?? []),
      marker: <g className="polar-plot-cross">{draw(selected)}</g>,
    };
  };
  return <div className="polar-plot" ref={ref}>{!available ? <div className="polar-chart-empty" style={{ minHeight: height }}>{emptyText}</div> : <>
    <svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} role="group" aria-label={ariaLabel ?? series.map((item) => item.label).join("、")}>
      <Axes labels={data.map((row) => row.label)} width={width} height={height} left={left} right={right} yMax={maximum} yFormat={axisFormat} x={x} ticks={ticks} minGap={minGap} />
      <g className="polar-plot-bars">{draw(paths)}</g>
      {reference ? <><line className="polar-plot-ref" x1={left} x2={width - right} y1={y(reference.value)} y2={y(reference.value)} /><text className="polar-plot-ref-label" x={left + 6} y={y(reference.value) - 6}>{reference.label}</text></> : null}
      <PlotCursor bars count={data.length} left={left} top={top} width={innerWidth} height={innerHeight} describe={describe} />
    </svg>
    {showLegend ? <PolarLegend rows={series.map((item) => ({ key: item.key, label: item.label, color: item.color }))} /> : null}
  </>}</div>;
}

export const PolarBars = memo(function PolarBars({ rows, format, rank = false, emptyText = "暂无排行数据。", max, unit = "数值", color = "var(--accent)" }: {
  rows: { key?: string; label: string; value: number; color?: string; detail?: string; swatch?: boolean }[];
  format: (value: number) => string; rank?: boolean; emptyText?: string; max?: number; unit?: string; color?: string;
}) {
  const tipRef = useRef<LocalTooltipHandle>(null);
  const maximum = max || Math.max(...rows.map((row) => row.value)) || 1;
  const show = (row: typeof rows[number], x: number, y: number) => tipRef.current?.show({ x, y, title: row.label, rows: [{ color: row.color ?? color, label: unit, value: format(row.value) }].concat(row.detail ? [{ color: "", label: "明细", value: row.detail }] : []) });
  if (!rows.length) return <div className="polar-chart-empty">{emptyText}</div>;
  return <div className="polar-hbars" onMouseLeave={() => tipRef.current?.show(null)}>{rows.map((row, index) => <div className="polar-hbar-row" key={row.key ?? row.label} tabIndex={0} aria-label={`${row.label}：${format(row.value)}`} onMouseMove={(event) => show(row, event.clientX, event.clientY)} onFocus={(event) => { const box = event.currentTarget.getBoundingClientRect(); show(row, box.right, box.top); }} onBlur={() => tipRef.current?.show(null)}>
    <span className="polar-hbar-label">{rank ? <em>{String(index + 1).padStart(2, "0")}</em> : null}{row.swatch ? <i style={{ background: row.color }} /> : null}{row.label}</span>
    <span className="polar-hbar-track"><span className="polar-hbar-fill" style={{ width: `${Math.max(.5, row.value / maximum * 100)}%`, background: row.color ?? color }} /></span>
    <span className="polar-hbar-value">{format(row.value)}</span>
  </div>)}<LocalTooltipHost ref={tipRef} /></div>;
});

export const PolarSegments = memo(function PolarSegments({ rows, format, showLegend = true, height = 12, ariaLabel = "消费构成" }: {
  rows: { key?: string; label: string; value: number; color?: string }[];
  format: (value: number) => string; showLegend?: boolean; height?: number; ariaLabel?: string;
}) {
  const tipRef = useRef<LocalTooltipHandle>(null);
  const total = rows.reduce((sum, row) => sum + Math.max(0, row.value), 0);
  const show = (row: typeof rows[number], x: number, y: number) => tipRef.current?.show({ x, y, title: row.label, rows: [{ color: row.color ?? entityColor(row.key ?? row.label), label: format(row.value), value: `${(row.value / total * 100).toFixed(1)}%` }] });
  if (total <= 0) return <div className="polar-chart-empty">暂无构成数据。</div>;
  return <div className="polar-segments-wrap"><div className="polar-segments" role="img" aria-label={ariaLabel} style={{ height }} onMouseLeave={() => tipRef.current?.show(null)}>{rows.map((row) => <span key={row.key ?? row.label} tabIndex={0} aria-label={`${row.label} · ${format(row.value)} · ${(row.value / total * 100).toFixed(1)}%`} style={{ flex: Math.max(0, row.value) / total, background: row.color ?? entityColor(row.key ?? row.label) }} onMouseMove={(event) => show(row, event.clientX, event.clientY)} onFocus={(event) => { const box = event.currentTarget.getBoundingClientRect(); show(row, box.right, box.top); }} onBlur={() => tipRef.current?.show(null)} />)}</div>
    {showLegend ? <PolarLegend rows={rows} percentages={rows.map((row) => row.value / total * 100)} /> : null}<LocalTooltipHost ref={tipRef} />
  </div>;
});

export const PolarSparkline = memo(function PolarSparkline({ values, width = 96, height = 28, color = "var(--accent)", area = false, zero = false, strokeWidth = 1.5 }: {
  values: (number | null)[]; width?: number; height?: number; color?: string; area?: boolean; zero?: boolean; strokeWidth?: number;
}) {
  const actual = values.filter(finite);
  if (!actual.length) return null;
  const maximum = Math.max(...actual), minimum = zero ? 0 : Math.min(...actual), range = maximum - minimum || 1;
  const points = values.map((value, index): Point | null => finite(value) ? [values.length === 1 ? width - 2 : index / (values.length - 1) * (width - 4) + 2, height - 3 - (value - minimum) / range * (height - 6)] : null);
  const groups: Point[][] = [];
  points.forEach((point, index) => { if (!point) return; if (index === 0 || !points[index - 1]) groups.push([]); groups[groups.length - 1].push(point); });
  const end = points[points.length - 1];
  return <svg className="polar-spark" width={width} height={height} viewBox={`0 0 ${width} ${height}`} aria-hidden="true">{groups.map((group, index) => <g key={index}>{area ? <path d={`${linePath(group)}L${group[group.length - 1][0]},${height}L${group[0][0]},${height}Z`} fill={color} fillOpacity={.14} /> : null}<path d={linePath(group)} fill="none" stroke={color} strokeWidth={strokeWidth} strokeLinejoin="round" /></g>)}{end ? <circle cx={end[0]} cy={end[1]} r={2.2} fill={color} /> : null}</svg>;
});

function parseHexRGB(hex: string): [number, number, number] {
  const clean = hex.replace("#", "");
  return [
    Number.parseInt(clean.slice(0, 2), 16),
    Number.parseInt(clean.slice(2, 4), 16),
    Number.parseInt(clean.slice(4, 6), 16),
  ];
}

function lerpRGB(first: [number, number, number], last: [number, number, number], ratio: number): string {
  const r = Math.round(first[0] + (last[0] - first[0]) * ratio).toString(16).padStart(2, "0");
  const g = Math.round(first[1] + (last[1] - first[1]) * ratio).toString(16).padStart(2, "0");
  const b = Math.round(first[2] + (last[2] - first[2]) * ratio).toString(16).padStart(2, "0");
  return `#${r}${g}${b}`;
}

export const PolarHeatmap = memo(function PolarHeatmap({ rows, values, from = "#101B25", to = "#8FE3FF", cellHeight = 24, gap = 3, radius = 3, ariaLabel = "星期与小时请求热力图", format = number, unit = "请求" }: {
  rows: string[]; values: number[][]; from?: string; to?: string; cellHeight?: number; gap?: number; radius?: number; ariaLabel?: string; format?: (value: number) => string; unit?: string;
}) {
  const [ref, width] = usePlotWidth(280);
  const tipRef = useRef<LocalTooltipHandle>(null);
  const columns = values[0]?.length ?? 24, labelWidth = 34, top = 16;
  const cellWidth = (width - labelWidth) / columns;
  const height = top + rows.length * cellHeight + 4;
  const { maximum, minimum, fromRGB, toRGB } = useMemo(() => {
    let maxVal = 0;
    let minVal = 0;
    for (const row of values) {
      for (const v of row) {
        if (v > maxVal) maxVal = v;
        if (v < minVal) minVal = v;
      }
    }
    return { maximum: maxVal, minimum: minVal, fromRGB: parseHexRGB(from), toRGB: parseHexRGB(to) };
  }, [values, from, to]);
  return <div className="polar-plot polar-heatmap-wrap" ref={ref}><svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} role="img" aria-label={ariaLabel} onMouseLeave={() => tipRef.current?.show(null)}>
    {Array.from({ length: Math.ceil(columns / 3) }, (_, index) => <text className="polar-plot-axis" key={index} x={labelWidth + index * 3 * cellWidth + cellWidth / 2} y={11} textAnchor="middle">{String(index * 3).padStart(2, "0")}</text>)}
    {rows.map((row, rowIndex) => <g key={row}><text className="polar-plot-axis" x={0} y={top + rowIndex * cellHeight + cellHeight / 2 + 4}>{row}</text>{(values[rowIndex] ?? []).map((value, column) => {
      // 全零网格的色阶分母也是零；此时使用最低色，保留真实的 0 请求提示。
      const ratio = maximum === minimum ? 0 : (value - minimum) / (maximum - minimum);
      const color = lerpRGB(fromRGB, toRGB, ratio ** .9);
      const show = (x: number, y: number) => tipRef.current?.show({ x, y, title: `${row} ${String(column).padStart(2, "0")}:00`, rows: [{ color, label: unit, value: format(value) }] });
      return <rect key={column} className="polar-heat-cell" x={labelWidth + column * cellWidth + gap / 2} y={top + rowIndex * cellHeight + gap / 2} width={cellWidth - gap} height={cellHeight - gap} rx={radius} fill={color} tabIndex={0} aria-label={`${row} ${String(column).padStart(2, "0")}:00 · ${format(value)} ${unit}`} onMouseMove={(event) => show(event.clientX, event.clientY)} onFocus={(event) => { const box = event.currentTarget.getBoundingClientRect(); show(box.right, box.top); }} onBlur={() => tipRef.current?.show(null)} />;
    })}</g>)}
  </svg><div className="polar-heat-scale"><span>低</span><i style={{ background: `linear-gradient(90deg,${from},${to})` }} /><span>高</span></div><LocalTooltipHost ref={tipRef} /></div>;
});

const WEEK_ROWS = ["周一", "周二", "周三", "周四", "周五", "周六", "周日"];

export const RecordHeatmap = memo(function RecordHeatmap({ records }: { records: { createdAt: string }[] }) {
  const values = useMemo(() => {
    const grid = Array.from({ length: 7 }, () => Array.from({ length: 24 }, () => 0));
    for (const record of records) {
      const parsed = Date.parse(record.createdAt);
      if (!Number.isFinite(parsed)) continue;
      const wall = new Date(parsed + 8 * 3_600_000);
      grid[(wall.getUTCDay() + 6) % 7][wall.getUTCHours()] += 1;
    }
    return grid;
  }, [records]);
  return <PolarHeatmap rows={WEEK_ROWS} values={values} ariaLabel="本页记录按上海墙钟星期和小时的请求数" />;
});

export const PolarStatusHexes = memo(function PolarStatusHexes({ items }: { items: { key: string; label: string; tone: "ok" | "warn" | "crit" | "idle"; detail: string }[] }) {
  const tipRef = useRef<LocalTooltipHandle>(null);
  return <div className="polar-status-hexes" onMouseLeave={() => tipRef.current?.show(null)}>{items.map((item) => {
    const show = (x: number, y: number) => tipRef.current?.show({ x, y, title: item.label, rows: [{ label: "状态", value: item.detail }] });
    return <span key={item.key} className={`polar-status-hex ${item.tone}`} tabIndex={0} aria-label={`${item.label} · ${item.detail}`} onMouseMove={(event) => show(event.clientX, event.clientY)} onFocus={(event) => { const box = event.currentTarget.getBoundingClientRect(); show(box.right, box.top); }} onBlur={() => tipRef.current?.show(null)} />;
  })}<LocalTooltipHost ref={tipRef} /></div>;
});

export const PolarFlowBars = memo(function PolarFlowBars({ rows, unit = "并发" }: { rows: { key: string; label: string; value: number | null; limit: number }[]; unit?: string }) {
  const tipRef = useRef<LocalTooltipHandle>(null);
  return <div className="polar-ops-flow-list" onMouseLeave={() => tipRef.current?.show(null)}>{rows.map((row) => {
    const ratio = row.limit > 0 && row.value !== null ? row.value / row.limit : 0;
    const tone = ratio > .9 ? "crit" : ratio > .75 ? "warn" : "ok";
    const color = tone === "ok" ? "var(--accent)" : `var(--${tone})`;
    const value = row.value === null ? "—" : row.value;
    const show = (x: number, y: number) => tipRef.current?.show({ x, y, title: row.label, rows: [{ color, label: unit, value: `${value} / ${row.limit > 0 ? row.limit : "不限"}` }] });
    return <div key={row.key} className="polar-ops-flow-row" tabIndex={0} aria-label={`${row.label} · ${value} ${unit} · 上限 ${row.limit > 0 ? row.limit : "不限"}`} onMouseMove={(event) => show(event.clientX, event.clientY)} onFocus={(event) => { const box = event.currentTarget.getBoundingClientRect(); show(box.right, box.top); }} onBlur={() => tipRef.current?.show(null)}><div><span>{row.label}</span><b>{value} / {row.limit > 0 ? row.limit : "不限"}{tone !== "ok" ? <i style={{ color }}>●</i> : null}</b></div><div className="polar-ops-flow-track"><span style={{ width: `${Math.min(100, ratio * 100)}%`, background: color }} /><i /></div></div>;
  })}<LocalTooltipHost ref={tipRef} /></div>;
});
