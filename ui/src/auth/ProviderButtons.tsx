// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { KeyRound } from 'lucide-react';
import { useId } from 'react';
import type { ProviderButton } from '../api/types';
import github from '../assets/providers/github.svg';
import gitlab from '../assets/providers/gitlab.svg';
import google from '../assets/providers/google.svg';
import keycloak from '../assets/providers/keycloak.svg';
import microsoft from '../assets/providers/microsoft.svg';
import okta from '../assets/providers/okta.svg';
import { cn } from '../lib/util';
import { providerHref, rememberProvider, returnPath } from './signin';

// Bundled marks: the CSP allows images from meshi only, so no avatar or
// logo ever comes from a provider. Dark marks are inverted in the dark
// theme.
const ICONS: Record<string, { src: string; dark?: boolean }> = {
  google: { src: google },
  github: { src: github, dark: true },
  microsoft: { src: microsoft },
  gitlab: { src: gitlab },
  okta: { src: okta },
  keycloak: { src: keycloak, dark: true },
};

/** A provider's mark; a key for generic OIDC and any icon meshi does not bundle. */
export function ProviderIcon({ icon, className }: { icon: string; className?: string }) {
  const i = ICONS[icon];
  if (!i) return <KeyRound className={cn('size-[18px] shrink-0 text-muted', className)} aria-hidden />;
  return (
    <img
      src={i.src}
      alt=""
      width={18}
      height={18}
      draggable={false}
      data-icon={icon}
      className={cn('size-[18px] shrink-0', i.dark && 'dark:invert', className)}
    />
  );
}

const LINK =
  'flex min-h-10 w-full items-center gap-3 rounded-md border border-border-strong bg-surface px-3 py-1 text-sm font-medium text-fg shadow-xs transition-colors dark:shadow-none';

/**
 * The buttons of the identity providers. Each is a link to
 * /auth/login/<id>: sign-in starts with a navigation, not a form (the
 * CSP's form-action would stop the redirect to the provider).
 */
export function ProviderButtons({ providers }: { providers: readonly ProviderButton[] }) {
  const ret = returnPath();
  return (
    <ul aria-label="Identity providers" className="space-y-2">
      {providers.map((p) => (
        <li key={p.id}>
          <ProviderLink provider={p} ret={ret} />
        </li>
      ))}
    </ul>
  );
}

function ProviderLink({ provider: p, ret }: { provider: ProviderButton; ret: string }) {
  const id = useId();
  const href = p.available ? providerHref(p.loginURL, ret) : null;
  if (!href) {
    return (
      <button type="button" disabled aria-describedby={`${id}-why`} className={cn(LINK, 'cursor-not-allowed opacity-60')}>
        <ProviderIcon icon={p.icon} />
        <span className="flex min-w-0 flex-col items-start text-left leading-tight">
          <span className="max-w-full truncate">Sign in with {p.displayName}</span>
          <span id={`${id}-why`} className="text-xs font-normal text-muted">
            Unavailable right now
          </span>
        </span>
      </button>
    );
  }
  return (
    <a href={href} onClick={() => rememberProvider(p.id)} className={cn(LINK, 'hover:bg-surface-2')}>
      <ProviderIcon icon={p.icon} />
      <span className="truncate">Sign in with {p.displayName}</span>
    </a>
  );
}
