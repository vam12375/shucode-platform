import { memo, useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type Ref } from "react";
import { createPortal } from "react-dom";
import "./polar-signatures.css";

export interface PolarTooltipData {
  x: number;
  y: number;
  title: string;
  rows: { label: string; value: string; color?: string }[];
}

export interface PolarTooltipHandle {
  show: (data: PolarTooltipData | null) => void;
}

export const PolarTooltip = memo(function PolarTooltip({ data }: { data: PolarTooltipData | null }) {
  const ref = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ width: 210, height: 110 });
  useLayoutEffect(() => {
    if (!ref.current) return;
    const width = ref.current.offsetWidth;
    const height = ref.current.offsetHeight;
    // 尺寸未变时跳过 setSize，消除每次悬停标题变更后的无意义同步二次重渲染。
    setSize((prev) => (prev.width === width && prev.height === height ? prev : { width, height }));
  }, [data?.title, data?.rows.length]);
  if (!data) return null;
  const left = data.x + 14 + size.width > window.innerWidth - 8 ? data.x - size.width - 14 : data.x + 14;
  const top = data.y + 14 + size.height > window.innerHeight - 8 ? data.y - size.height - 14 : data.y + 14;
  return createPortal(<div ref={ref} className="polar-tip" role="tooltip" style={{ transform: `translate3d(${Math.max(8, left)}px, ${Math.max(8, top)}px, 0)` }}>
    <div className="polar-tip-head">{data.title}</div>
    {data.rows.map((row, index) => <div className="polar-tip-row" key={`${row.label}-${index}`}>
      {row.color ? <i style={{ background: row.color }} /> : null}<span>{row.label}</span><b>{row.value}</b>
    </div>)}
  </div>, document.body);
});

/**
 * 隔离式悬浮提示宿主：把鼠标每像素移动的 rAF 合并与状态更新完全收敛在本叶子组件内，
 * 避免宿主 SVG 图表（热力图、极坐标时钟、请求拓扑等）随鼠标移动整图重渲染。
 */
export const PolarTooltipHost = memo(function PolarTooltipHost({ ref }: { ref: Ref<PolarTooltipHandle> }) {
  const [data, setData] = useState<PolarTooltipData | null>(null);
  const pendingRef = useRef<PolarTooltipData | null | undefined>(undefined);
  const rafRef = useRef(0);

  useEffect(() => () => {
    if (rafRef.current) cancelAnimationFrame(rafRef.current);
  }, []);

  useImperativeHandle(ref, () => ({
    show(next) {
      if (next === null) {
        if (rafRef.current) {
          cancelAnimationFrame(rafRef.current);
          rafRef.current = 0;
        }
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
