// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { PencilLine } from 'lucide-react';
import type { Host } from '../../api/types';
import { formatPrice } from '../../lib/format';
import { priceHelp } from '../../lib/price';

/** A host's price; a pencil marks one set by hand, which wins over the ISP's. */
export function PriceCell({ host }: { host: Host }) {
  const yours = host.price?.source === 'manual';
  return (
    <span className="inline-flex items-center gap-1 whitespace-nowrap tabular" title={priceHelp(host) || undefined} data-testid="price-cell">
      {yours && <PencilLine className="size-3 text-accent-text" aria-hidden />}
      <span>{formatPrice(host.price)}</span>
      {yours && <span className="sr-only"> (yours)</span>}
    </span>
  );
}
