// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import { useState } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button, ButtonLink } from '../../components/ui/Button';
import { loginProblem } from '../../lib/login';
import { hostPath } from '../../lib/namespace';
import { busyProblem } from '../../lib/power';
import { PROJECT_URL } from '../../lib/project';
import type { Way } from '../../terminal/said';
import { LoginDialog } from '../host/LoginDialog';

const HELP = `${PROJECT_URL}/blob/main/docs/troubleshooting.md#no-terminal-opens`;

/** The buttons for what a person can do after an end: the first one is what most people want. */
export function Ways({
  ways,
  host,
  againLabel,
  busy: again,
  onAgain,
  onLoginClosed,
}: {
  ways: readonly Way[];
  host: HostDetail;
  againLabel: string;
  /** It is being tried again. */
  busy: boolean;
  onAgain: () => void;
  /** The dialog for the host's login was closed: the login may be another one. */
  onLoginClosed: () => void;
}) {
  const { can } = useAuth();
  const canUpdate = can('hosts.update', host.namespace);
  const canOperate = can('hosts.operate', host.namespace);
  const [login, setLogin] = useState(false);
  const inspect = useHostAction();
  const noLogin = loginProblem(host);
  const busy = busyProblem(host);
  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        {ways.map((way, i) => {
          const variant = i === 0 ? 'primary' : 'secondary';
          switch (way) {
            case 'again':
              return (
                <Button key={way} variant={variant} loading={again} onClick={onAgain}>
                  {againLabel}
                </Button>
              );
            case 'reload':
              return (
                <Button key={way} variant={variant} onClick={() => window.location.reload()}>
                  Reload the page
                </Button>
              );
            case 'set-login':
              return canUpdate ? (
                <Button key={way} variant={variant} disabled={noLogin !== null} title={noLogin ?? undefined} onClick={() => setLogin(true)}>
                  {host.login ? 'Change login…' : 'Set login…'}
                </Button>
              ) : null;
            case 'inspect':
              return canOperate ? (
                <Button
                  key={way}
                  variant={variant}
                  disabled={busy !== undefined || inspect.isSuccess}
                  loading={inspect.isPending}
                  title={busy}
                  onClick={() => inspect.mutate({ host, action: 'inspect' })}
                >
                  Inspect
                </Button>
              ) : null;
            case 'host':
              return (
                <Link
                  key={way}
                  to={hostPath(host)}
                  className="px-1 text-sm font-medium text-accent-text first:pl-0 hover:underline"
                >
                  Go to the host
                </Link>
              );
            case 'help':
              return (
                <ButtonLink key={way} variant="ghost" href={HELP} target="_blank" rel="noreferrer" icon={<ExternalLink className="size-3.5" aria-hidden />}>
                  What to look at
                </ButtonLink>
              );
          }
        })}
      </div>
      {ways.includes('inspect') && (
        <p role="status" className="text-sm text-muted empty:hidden">
          {inspect.isSuccess && "meshi inspects the server now. This page goes on once it knows the host key; the host's page says how it went."}
          {inspect.error && `Inspect was refused: ${errorMessage(inspect.error)}`}
        </p>
      )}
      {login && (
        <LoginDialog
          host={host}
          canOperate={canOperate}
          onClose={() => {
            setLogin(false);
            onLoginClosed();
          }}
        />
      )}
    </>
  );
}
