// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Badge } from '../../components/ui/Badge';
import { useMultiNamespace } from '../../lib/namespace';

/**
 * Says that the principal may look at what (hosts, accounts) in
 * namespace, not change it; the title names the namespace only where the
 * UI shows namespaces.
 */
export function ReadOnlyBadge({ what, namespace }: { what: string; namespace: string }) {
  const multi = useMultiNamespace();
  return (
    <Badge tone="warning" title={`You may not change ${what}${multi && namespace ? ` in namespace ${namespace}` : ''}`}>
      read-only
    </Badge>
  );
}
