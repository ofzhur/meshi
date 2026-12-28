// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { SquareTerminal } from 'lucide-react';
import type { HostDetail } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button, ButtonLink } from '../../components/ui/Button';
import { hasTerminal, terminalPath, terminalReason } from '../../lib/ssh';
import { objectKey } from '../../lib/util';
import { press } from '../../terminal/pressed';

/**
 * Leads to the host's terminal, in a tab of its own: leaving this page ends no
 * shell then. Only for whoever may have one, while meshi gives any; grey where
 * none can work.
 */
export function TerminalLink({ host }: { host: HostDetail }) {
  const { info, can } = useAuth();
  if (info.terminal !== true || !can('hosts.shell', host.namespace) || !hasTerminal(host)) return null;
  const reason = terminalReason(host, can('hosts.update', host.namespace));
  const icon = <SquareTerminal className="size-3.5" aria-hidden />;
  if (reason !== null) {
    return (
      <Button size="sm" icon={icon} disabled title={reason}>
        Terminal
      </Button>
    );
  }
  return (
    <ButtonLink
      size="sm"
      icon={icon}
      href={terminalPath(host)}
      target="_blank"
      rel="noopener"
      title="Opens a shell on this server, in a new tab"
      // The second is the middle button of the mouse.
      onClick={() => press(objectKey(host))}
      onAuxClick={() => press(objectKey(host))}
    >
      Terminal
    </ButtonLink>
  );
}
