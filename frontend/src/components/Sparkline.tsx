// Small area chart of the latest samples of one value, drawn as inline SVG without a library.
//
// Data flow: the caller owns the samples; the chart draws them right-aligned, so that new ones enter
// at the right edge while the buffer fills up. Current value and peak are shown as text, so nothing
// depends on hovering.
import { Flex, Typography } from 'antd';
import { useId, useState } from 'react';
import type { PointerEvent } from 'react';
import { useI18n } from '../i18n';

export interface SparkPoint {
  /** Milliseconds since the epoch. */
  at: number;
  /** Null if there was no measurement, which leaves a gap. */
  value: number | null;
}

interface SparklineProps {
  label: string;
  points: SparkPoint[];
  /** Number of samples across the full width. */
  capacity: number;
  /** Upper end of the scale. Without it, the scale follows the peak, but is at least 1. */
  max?: number;
  format: (value: number) => string;
}

const LINE_COLOR = '#22d3ee';
const FILL_COLOR = '#2563eb';
const HEIGHT = 72;
/** Room above the highest and below the lowest value, so that the line is not cut in half. */
const PADDING = 4;

/** Shows the course of a value with its peak; hovering reveals single samples. */
export function Sparkline({ label, points, capacity, max, format }: SparklineProps) {
  const { t, locale } = useI18n();
  // Gradients are found by their ID in the whole document, so two charts must not share one.
  const gradient = useId();
  const [hovered, setHovered] = useState<number | null>(null);

  const values = points.flatMap(({ value }) => (value === null ? [] : [value]));
  const peak = values.length > 0 ? Math.max(...values) : null;
  const current = points.at(-1)?.value ?? null;
  const top = max ?? Math.max(peak ?? 0, 1);

  /** Horizontal position in percent. */
  const x = (index: number) => ((capacity - points.length + index) / (capacity - 1)) * 100;
  const y = (value: number) => HEIGHT - PADDING - (Math.min(value, top) / top) * (HEIGHT - 2 * PADDING);

  // One run per uninterrupted stretch: a line across a gap would invent measurements.
  const runs: { x: number; y: number }[][] = [];
  let open = false;
  points.forEach(({ value }, index) => {
    if (value === null) {
      open = false;
      return;
    }
    if (!open) runs.push([]);
    open = true;
    runs[runs.length - 1].push({ x: x(index), y: y(value) });
  });
  const line = (run: { x: number; y: number }[]) => run.map((point) => `${point.x},${point.y}`).join(' L');

  const handleMove = (event: PointerEvent<HTMLDivElement>) => {
    const { left, width } = event.currentTarget.getBoundingClientRect();
    const slot = Math.round(((event.clientX - left) / width) * (capacity - 1));
    const index = slot - (capacity - points.length);
    setHovered(index >= 0 && index < points.length ? index : null);
  };

  const marked = hovered !== null ? points[hovered] : undefined;
  const markedIndex = marked && hovered !== null ? hovered : points.length - 1;
  const markedValue = points[markedIndex]?.value ?? null;

  return (
    <div>
      <div
        role="img"
        aria-label={t('{label}: now {current}, peak {peak}', {
          label,
          current: current === null ? '—' : format(current),
          peak: peak === null ? '—' : format(peak),
        })}
        style={{ position: 'relative', height: HEIGHT }}
        onPointerMove={handleMove}
        onPointerLeave={() => setHovered(null)}
      >
        {/* The drawing is stretched to the width of the card; only the strokes keep their width. */}
        <svg
          aria-hidden
          width="100%"
          height={HEIGHT}
          viewBox={`0 0 100 ${HEIGHT}`}
          preserveAspectRatio="none"
          style={{ display: 'block' }}
        >
          <defs>
            <linearGradient id={gradient} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stopColor={LINE_COLOR} stopOpacity="0.3" />
              <stop offset="1" stopColor={FILL_COLOR} stopOpacity="0.04" />
            </linearGradient>
          </defs>
          <path
            d={`M0,${HEIGHT - 0.5} H100`}
            stroke="rgba(255, 255, 255, 0.15)"
            vectorEffect="non-scaling-stroke"
          />
          {runs.map((run) => (
            <g key={run[0].x}>
              <path
                d={`M${run[0].x},${HEIGHT} L${line(run)} L${run[run.length - 1].x},${HEIGHT} Z`}
                fill={`url(#${gradient})`}
              />
              <path
                d={`M${line(run)}`}
                fill="none"
                stroke={LINE_COLOR}
                strokeWidth={2}
                strokeLinejoin="round"
                strokeLinecap="round"
                vectorEffect="non-scaling-stroke"
              />
            </g>
          ))}
        </svg>
        {marked && (
          <div
            aria-hidden
            style={{
              position: 'absolute',
              top: 0,
              bottom: 0,
              left: `${x(markedIndex)}%`,
              borderLeft: '1px solid rgba(255, 255, 255, 0.35)',
            }}
          />
        )}
        {/* Not part of the SVG, whose stretching would turn the circle into an ellipse. */}
        {markedValue !== null && (
          <div
            aria-hidden
            style={{
              position: 'absolute',
              left: `${x(markedIndex)}%`,
              top: y(markedValue),
              width: 8,
              height: 8,
              borderRadius: '50%',
              transform: 'translate(-50%, -50%)',
              background: LINE_COLOR,
              boxShadow: '0 0 0 2px #141414',
            }}
          />
        )}
      </div>
      <Flex justify="space-between" gap="small" style={{ marginTop: 4 }}>
        <Typography.Text type="secondary">
          {t('Peak: {value}', { value: peak === null ? '—' : format(peak) })}
        </Typography.Text>
        {marked && (
          <Typography.Text>
            {marked.value === null ? '—' : format(marked.value)}{' '}
            <Typography.Text type="secondary">{new Date(marked.at).toLocaleTimeString(locale)}</Typography.Text>
          </Typography.Text>
        )}
      </Flex>
    </div>
  );
}
