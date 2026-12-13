// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Badge } from '../../components/ui/Badge';

/** Says that the principal may look at what (hosts, accounts) in namespace, not change it. */
export function ReadOnlyBadge({ what, namespace }: { what: string; namespace: string }) {
  return (
    <Badge tone="warning" title={`You may not change ${what} in namespace ${namespace}`}>
      read-only
    </Badge>
  );
}
