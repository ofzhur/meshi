// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import { encode } from 'uqr';
import { describe, expect, it } from 'vitest';
import { TotpQr } from './TotpQr';

const URI = 'otpauth://totp/meshi:alice?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=meshi';

/** The dark modules a path of "M x y h w v1 h-w z" runs paints. */
function painted(d: string, size: number): boolean[][] {
  const grid = Array.from({ length: size }, () => Array<boolean>(size).fill(false));
  for (const m of d.matchAll(/M(\d+) (\d+)h(\d+)v1h-\d+z/g)) {
    const [x, y, w] = [Number(m[1]), Number(m[2]), Number(m[3])];
    for (let i = x; i < x + w; i++) grid[y]![i] = true;
  }
  return grid;
}

describe('TotpQr', () => {
  it('draws every module of the QR code, with the quiet zone, as inline SVG', () => {
    render(<TotpQr uri={URI} />);
    const svg = screen.getByRole('img', { name: 'QR code for your authenticator app' });
    const want = encode(URI, { ecc: 'M', border: 4 });
    expect(svg.getAttribute('viewBox')).toBe(`0 0 ${want.size} ${want.size}`);
    const d = svg.querySelector('path')?.getAttribute('d') ?? '';
    expect(painted(d, want.size)).toEqual(want.data);
    // The quiet zone stays white.
    expect(want.data[0]!.every((m) => !m)).toBe(true);
    // The secret is in no attribute: only the modules carry it.
    expect(svg.outerHTML).not.toContain('JBSW');
  });

  it('draws only otpauth URIs', () => {
    render(<TotpQr uri="https://example.com/?secret=x" />);
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
    expect(screen.getByText('The QR code cannot be shown. Type the secret below into your app.')).toBeInTheDocument();
  });
});
