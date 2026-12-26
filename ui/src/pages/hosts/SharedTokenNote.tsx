// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { KeyRound, X } from 'lucide-react';
import { useState } from 'react';
import { useAuth } from '../../auth/auth-context';
import { sharedTokenText } from '../../auth/principal';
import { HowPeopleSignIn } from '../../auth/SharedToken';
import { Button } from '../../components/ui/Button';
import { loadLocal, saveLocal } from '../../lib/util';

/** localStorage: somebody has read the note and closed it. */
export const TOKEN_NOTE_KEY = 'meshi.token-note.closed';

/**
 * Says to whoever is here with the shared admin token what it is, and how
 * people get accounts of their own. Once closed it does not come back in this
 * browser: a token can be the way that somebody has chosen. The badge with the
 * role, or the menu beside it, has the same text.
 */
export function SharedTokenNote({ onClosed }: { onClosed: () => void }) {
  const people = useAuth().info.auth?.people;
  const [closed, setClosed] = useState(() => loadLocal(TOKEN_NOTE_KEY, false));
  if (!people || closed) return null;
  return (
    <section
      className="flex items-start gap-3 rounded-xl border border-border bg-surface px-4 py-3 text-sm text-muted"
      aria-label="The shared admin token"
      data-testid="token-note"
    >
      <KeyRound className="mt-0.5 size-4 shrink-0" aria-hidden />
      <div className="min-w-0 flex-1 space-y-1">
        <p className="font-medium text-fg">{sharedTokenText('admin')}</p>
        <HowPeopleSignIn people={people} />
      </div>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label="Close, and do not show it again"
        title="Close, and do not show it again"
        icon={<X className="size-4" />}
        onClick={() => {
          saveLocal(TOKEN_NOTE_KEY, true);
          setClosed(true);
          onClosed();
        }}
      />
    </section>
  );
}
