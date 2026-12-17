// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { OSProfile } from '../../api/types';
import { Badge } from '../../components/ui/Badge';

/** What ump says of a profile of your own: "checking…" until meshi checked the YAML it has now. */
export function ValidBadge({ profile: p }: { profile: Pick<OSProfile, 'checked' | 'valid'> }) {
  if (!p.checked) return <Badge dot>checking…</Badge>;
  switch (p.valid.status) {
    case 'True':
      return (
        <Badge tone="success" dot>
          valid
        </Badge>
      );
    case 'False':
      return (
        <Badge tone="danger" dot>
          not valid
        </Badge>
      );
    default:
      return (
        <Badge tone="warning" dot>
          unknown
        </Badge>
      );
  }
}
