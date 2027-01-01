// Small line chart of the latest samples of one or more values with a common scale, drawn as inline
// SVG without a library.
//
// Data flow: the caller passes the samples; the chart draws them right-aligned, so that new ones
// enter at the right edge while the history fills up. The current values are shown by the caller as
// text, so nothing depends on hovering.
import { Flex, Typography } from 'antd';
import { useId, useState } from 'react';
import type { PointerEvent } from 'react';
import { useI18n } from '../i18n';

export interface SparkSeries {
  label: string;
  color: string;
  /** One value per time. Null if there was no measurement, which leaves a gap. */
  values: (number | null)[];
}

interface SparklineProps {
  /** Describes the chart to screen readers. */
  label: string;
  /** Time of each sample in milliseconds since the epoch. */
  times: number[];
  /** More than one series gets a legend. */
  series: SparkSeries[];
  /** Number of samples across the full width. */
  capacity: number;
  /** Upper end of the scale. Without it, the scale follows the peak, but is at least 1. */
  max?: number;
  format: (value: number) => string;
  height?: number;
}

// Told apart by people with any color vision, and visible on the dark cards.
export const PRIMARY_COLOR = '#0891b2';
export const SECONDARY_COLOR = '#d97706';
const SURFACE_COLOR = '#141414';
/** Room above the highest and below the lowest value, so that the line is not cut in half. */
const PADDING = 4;

interface Point {
  x: number;
  y: number;
}

/** Shows the course of values; hovering reveals single samples. */
export function Sparkline({ label, times, series, capacity, max, format, height = 72 }: SparklineProps) {
  const { t, locale } = useI18n();
  // Gradients are found by their ID in the whole document, so two charts must not share one.
  const gradient = useId();
  const [hovered, setHovered] = useState<number | null>(null);

  const peakOf = ({ values }: SparkSeries) =>
    values.reduce<number | null>((peak, value) => (value === null ? peak : Math.max(peak ?? 0, value)), null);
  const top = max ?? Math.max(1, ...series.map((item) => peakOf(item) ?? 0));
  const text = (value: number | null | undefined) => (value == null ? '—' : format(value));

  // A server with another setting could send more samples than announced.
  const slots = Math.max(capacity, times.length, 2);
  /** Horizontal position in percent. */
  const x = (index: number) => ((slots - times.length + index) / (slots - 1)) * 100;
  const y = (value: number) => height - PADDING - (Math.min(value, top) / top) * (height - 2 * PADDING);

  // One run per uninterrupted stretch: a line across a gap would invent measurements.
  const runsOf = (values: (number | null)[]) => {
    const runs: Point[][] = [];
    let open = false;
    values.forEach((value, index) => {
      if (value !== null) {
        if (!open) runs.push([]);
        runs[runs.length - 1].push({ x: x(index), y: y(value) });
      }
      open = value !== null;
    });
    return runs;
  };
  const line = (run: Point[]) => run.map((point) => `${point.x},${point.y}`).join(' L');

  const handleMove = (event: PointerEvent<HTMLDivElement>) => {
    const { left, width } = event.currentTarget.getBoundingClientRect();
    const slot = Math.round(((event.clientX - left) / width) * (slots - 1));
    const index = slot - (slots - times.length);
    setHovered(index >= 0 && index < times.length ? index : null);
  };

  const last = times.length - 1;
  // The history may have become shorter since, after a restart of the panel.
  const marked = hovered !== null && hovered <= last ? hovered : null;
  const shown = marked ?? last;
  const clock = (time: number | undefined) => (time === undefined ? '' : new Date(time).toLocaleTimeString(locale));
  // Time at the left edge, which lies before the first sample until the history is full.
  const start = last > 0 ? times[last] - ((times[last] - times[0]) / last) * (slots - 1) : undefined;

  return (
    <div>
      {series.length > 1 && (
        <Flex wrap gap="middle" style={{ marginBottom: 4 }}>
          {series.map((item) => (
            <Flex key={item.label} align="center" gap={6}>
              <span aria-hidden style={{ width: 12, height: 3, borderRadius: 2, background: item.color }} />
              <Typography.Text type="secondary">{item.label}</Typography.Text>
            </Flex>
          ))}
        </Flex>
      )}
      <div
        role="img"
        aria-label={[
          label,
          ...series.map((item) =>
            t('{label}: now {current}, peak {peak}', {
              label: item.label,
              current: text(item.values[last]),
              peak: text(peakOf(item)),
            }),
          ),
        ].join('. ')}
        style={{ position: 'relative', height }}
        onPointerMove={handleMove}
        onPointerLeave={() => setHovered(null)}
      >
        {/* The drawing is stretched to the width of the card; only the strokes keep their width. */}
        <svg
          aria-hidden
          width="100%"
          height={height}
          viewBox={`0 0 100 ${height}`}
          preserveAspectRatio="none"
          style={{ display: 'block' }}
        >
          <defs>
            <linearGradient id={gradient} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor={series[0]?.color} stopOpacity="0.3" />
              <stop offset="1" stopColor={series[0]?.color} stopOpacity="0.04" />
            </linearGradient>
          </defs>
          <path d={`M0,${height - 0.5} H100`} stroke="rgba(255, 255, 255, 0.15)" vectorEffect="non-scaling-stroke" />
          {series.map((item) =>
            runsOf(item.values).map((run) => (
              <g key={`${item.label} ${run[0].x}`}>
                {/* Overlapping areas would hide each other. */}
                {series.length === 1 && (
                  <path
                    d={`M${run[0].x},${height} L${line(run)} L${run[run.length - 1].x},${height} Z`}
                    fill={`url(#${gradient})`}
                  />
                )}
                <path
                  d={`M${line(run)}`}
                  fill="none"
                  stroke={item.color}
                  strokeWidth={2}
                  strokeLinejoin="round"
                  strokeLinecap="round"
                  vectorEffect="non-scaling-stroke"
                />
              </g>
            )),
          )}
        </svg>
        {marked !== null && (
          <div
            aria-hidden
            style={{
              position: 'absolute',
              top: 0,
              bottom: 0,
              left: `${x(marked)}%`,
              borderLeft: '1px solid rgba(255, 255, 255, 0.35)',
            }}
          />
        )}
        {/* Not part of the SVG, whose stretching would turn the circles into ellipses. */}
        {series.map((item) => {
          const value = item.values[shown] ?? null;
          return (
            value !== null && (
              <div
                key={item.label}
                aria-hidden
                style={{
                  position: 'absolute',
                  left: `${x(shown)}%`,
                  top: y(value),
                  width: 8,
                  height: 8,
                  borderRadius: '50%',
                  transform: 'translate(-50%, -50%)',
                  background: item.color,
                  boxShadow: `0 0 0 2px ${SURFACE_COLOR}`,
                }}
              />
            )
          );
        })}
      </div>
      {/* The covered period, or the sample under the pointer. Always one line, so nothing jumps. */}
      <Flex justify="space-between" gap="small" style={{ marginTop: 4, fontSize: 12 }}>
        <Typography.Text type="secondary" style={{ fontSize: 'inherit' }}>
          {clock(marked === null ? start : times[marked])}
        </Typography.Text>
        {marked === null ? (
          <Typography.Text type="secondary" style={{ fontSize: 'inherit' }}>
            {last > 0 && clock(times[last])}
          </Typography.Text>
        ) : (
          <Typography.Text style={{ fontSize: 'inherit' }}>
            {series
              .map((item) => (series.length > 1 ? `${item.label}: ` : '') + text(item.values[marked]))
              .join(' · ')}
          </Typography.Text>
        )}
      </Flex>
    </div>
  );
}
