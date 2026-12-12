// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useMemo } from 'react';
import { encode } from 'uqr';

/** The SVG path of a QR code's dark modules: one rectangle per run of a row. */
function modulesPath(data: readonly (readonly boolean[])[]): string {
  const parts: string[] = [];
  data.forEach((row, y) => {
    let x = 0;
    while (x < row.length) {
      if (!row[x]) {
        x++;
        continue;
      }
      const start = x;
      while (x < row.length && row[x]) x++;
      parts.push(`M${start} ${y}h${x - start}v1h${start - x}z`);
    }
  });
  return parts.join('');
}

/**
 * The QR code of an otpauth:// URI, drawn in the browser as inline SVG:
 * nothing leaves the page, and the CSP needs no exception. Dark modules
 * on white whatever the theme, with the quiet zone of four modules that
 * readers need. The URI holds the TOTP secret: it is not repeated in any
 * attribute.
 */
export function TotpQr({ uri, size = 184 }: { uri: string; size?: number }) {
  const qr = useMemo(() => {
    if (!uri.startsWith('otpauth://')) return null;
    try {
      const q = encode(uri, { ecc: 'M', border: 4 });
      return { size: q.size, path: modulesPath(q.data) };
    } catch {
      return null;
    }
  }, [uri]);
  if (!qr) {
    return <p className="text-sm text-muted">The QR code cannot be shown. Type the secret below into your app.</p>;
  }
  return (
    <svg
      role="img"
      aria-label="QR code for your authenticator app"
      data-testid="totp-qr"
      viewBox={`0 0 ${qr.size} ${qr.size}`}
      width={size}
      height={size}
      shapeRendering="crispEdges"
      className="rounded-md ring-1 ring-border"
    >
      <rect width={qr.size} height={qr.size} fill="#ffffff" />
      <path d={qr.path} fill="#000000" />
    </svg>
  );
}
