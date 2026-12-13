// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Link } from 'react-router';
import { Mascot } from '../components/Mascot';
import { EmptyState } from '../components/ui/misc';

export function NotFoundPage() {
  return (
    <EmptyState
      illustration={<Mascot mood="not-found" />}
      title="Nothing here"
      description="This page does not exist. Benihime sniffed everywhere."
      action={
        <Link to="/" className="text-sm font-medium text-accent-text hover:underline">
          Go to the hosts
        </Link>
      }
    />
  );
}
