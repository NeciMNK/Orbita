// The Orbita emblem: a planet with a tilted, glowing ring and a satellite on it.
//
// It is drawn inline, so that it needs no request and scales to any size. public/favicon.svg and
// the subscription page (internal/subserver/web.go) contain the same shapes; change them together.
import { Flex, Typography } from 'antd';
import { useId } from 'react';

interface OrbitaLogoProps {
  /** Edge length of the emblem in pixels. */
  size?: number;
  /** Also shows the name next to the emblem. */
  wordmark?: boolean;
}

/** Shows the emblem, optionally with the name of the product. */
export function OrbitaLogo({ size = 32, wordmark = false }: OrbitaLogoProps) {
  // Gradients are found by their ID in the whole document, so two logos must not share one.
  const id = useId();
  const emblem = (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      style={{ flex: 'none', display: 'block' }}
      // Next to the wordmark, screen readers would say the name twice.
      {...(wordmark ? { 'aria-hidden': true } : { role: 'img', 'aria-label': 'Orbita' })}
    >
      <defs>
        <radialGradient id={`${id}core`} cx=".35" cy=".3" r=".8">
          <stop offset="0" stopColor="#7dd3fc" />
          <stop offset=".45" stopColor="#2563eb" />
          <stop offset="1" stopColor="#0b1437" />
        </radialGradient>
        <radialGradient id={`${id}glow`}>
          <stop offset=".35" stopColor="#38bdf8" stopOpacity=".45" />
          <stop offset="1" stopColor="#38bdf8" stopOpacity="0" />
        </radialGradient>
        <linearGradient id={`${id}ring`} x1="0" y1="0" x2="1" y2="0">
          <stop offset="0" stopColor="#2563eb" />
          <stop offset="1" stopColor="#22d3ee" />
        </linearGradient>
      </defs>
      <circle cx="32" cy="32" r="28" fill={`url(#${id}glow)`} />
      <g transform="rotate(-28 32 32)" fill="none" stroke={`url(#${id}ring)`} strokeLinecap="round">
        {/* The ring has two halves, because one passes behind the planet and one in front of it. */}
        <path d="M4 32a28 10 0 0 1 56 0" strokeWidth="2.5" opacity=".45" />
        <circle cx="32" cy="32" r="14" fill={`url(#${id}core)`} stroke="none" />
        <path d="M4 32a28 10 0 0 0 56 0" strokeWidth="3.5" />
        <circle cx="52" cy="39" r="7" fill={`url(#${id}glow)`} stroke="none" />
        <circle cx="52" cy="39" r="4" fill="#e0f7ff" stroke="none" />
      </g>
    </svg>
  );
  if (!wordmark) return emblem;
  return (
    <Flex align="center" gap={Math.round(size * 0.3)}>
      {emblem}
      <Typography.Text strong style={{ fontSize: Math.round(size * 0.62), lineHeight: 1, letterSpacing: '0.02em' }}>
        Orbita
      </Typography.Text>
    </Flex>
  );
}
