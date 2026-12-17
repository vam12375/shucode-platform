export interface ChartDatum {
  label: string;
  [key: string]: string | number | null;
}

export interface ChartSeries {
  key: string;
  label: string;
  color: string;
  kind: "bar" | "line" | "area";
  axis?: "left" | "right";
  /** Tooltip 使用的完整格式。 */
  format?: (value: number) => string;
  /** 坐标轴刻度使用的紧凑格式（避免长单位撑出绘图区）。 */
  axisFormat?: (value: number) => string;
}
