// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Link } from 'react-router';
import { useMultiNamespace, withNamespace } from '../lib/namespace';
import { Badge } from './ui/Badge';

/**
 * A host's account: a link to the hosts of the account, or, where the
 * account was deleted (an archived host outlives it), its name without
 * a link and a "deleted" badge.
 */
export function AccountLink({ namespace, account, exists }: { namespace: string; account: string; exists: boolean }) {
  // With one namespace in use, the link leaves it out.
  const multi = useMultiNamespace();
  if (!exists) {
    return (
      <span className="inline-flex items-center gap-1.5" data-testid="account-deleted">
        <span>{account}</span>
        <Badge tone="neutral" title="The account was deleted; its archived hosts stay">
          deleted
        </Badge>
      </span>
    );
  }
  const param = `account=${encodeURIComponent(account)}`;
  return (
    <Link to={multi ? `${withNamespace('/', namespace)}&${param}` : `/?${param}`} className="text-accent-text hover:underline">
      {account}
    </Link>
  );
}
