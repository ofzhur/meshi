// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, LogOut, Monitor, Moon, Sun } from 'lucide-react';
import { useId } from 'react';
import { Link, NavLink, Outlet } from 'react-router';
import { useLive } from '../../api/live-context';
import { useAuth } from '../../auth/auth-context';
import { useNamespace, withNamespace } from '../../lib/namespace';
import { nextTheme, setThemePreference, useThemePreference, type ThemePreference } from '../../lib/theme';
import { cn } from '../../lib/util';
import { Logo } from '../Logo';
import { Badge } from '../ui/Badge';
import { Button } from '../ui/Button';
import { Select } from '../ui/form';
import { Tooltip } from '../ui/misc';

export function AppShell() {
  const { info, readOnly, signOut } = useAuth();
  const [ns] = useNamespace();

  return (
    <div className="flex min-h-screen flex-col">
      <a
        href="#main"
        className="sr-only z-50 rounded bg-accent px-3 py-2 text-accent-fg focus:not-sr-only focus:absolute focus:top-2 focus:left-2"
      >
        Skip to content
      </a>
      <header className="sticky top-0 z-30 border-b border-border bg-surface/85 backdrop-blur supports-[backdrop-filter]:bg-surface/75">
        <div className="mx-auto flex min-h-14 max-w-[1680px] flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2 sm:flex-nowrap sm:py-0 lg:gap-x-5">
          <Link to={withNamespace('/', ns)} className="flex items-center gap-2.5 rounded-md" aria-label="meshi, CAPSHI inventory: hosts">
            <Logo />
            <span className="flex flex-col leading-tight">
              <span className="text-[15px] font-semibold tracking-tight">meshi</span>
              <span className="hidden text-[11px] text-muted md:block">CAPSHI inventory</span>
            </span>
          </Link>
          <nav aria-label="Main" className="flex items-center gap-1">
            <TopLink to={withNamespace('/', ns)} end>
              Hosts
            </TopLink>
            <TopLink to={withNamespace('/accounts', ns)}>Accounts</TopLink>
          </nav>
          <div className="ml-auto flex items-center gap-2">
            <NamespaceSelect namespaces={info.namespaces} />
            <LiveIndicator />
            {readOnly && (
              <Tooltip content="This token may look but not change anything" side="bottom">
                <Badge tone="warning" icon={<Eye className="size-3" aria-hidden />} data-testid="read-only-badge">
                  read-only
                </Badge>
              </Tooltip>
            )}
            <Badge tone={info.role === 'admin' ? 'accent' : 'neutral'} data-testid="role-badge" title={`Signed in as ${info.role}`}>
              {info.role}
            </Badge>
            <ThemeToggle />
            <span className="hidden font-mono text-[11px] text-subtle xl:inline" title="meshi version">
              {info.version}
            </span>
            {info.authMode === 'token' && (
              <Button variant="ghost" size="icon" aria-label="Sign out" title="Sign out" onClick={signOut} icon={<LogOut className="size-4" />} />
            )}
          </div>
        </div>
      </header>
      <main id="main" tabIndex={-1} className="mx-auto w-full max-w-[1680px] flex-1 px-4 py-5 outline-none">
        <Outlet />
      </main>
    </div>
  );
}

function TopLink({ to, end, children }: { to: string; end?: boolean; children: string }) {
  return (
    <NavLink
      to={to}
      end={end}
      className={({ isActive }) =>
        cn(
          'rounded-md px-2.5 py-1.5 text-sm font-medium transition-colors',
          isActive ? 'bg-accent-soft text-accent-text' : 'text-muted hover:bg-surface-2 hover:text-fg',
        )
      }
    >
      {children}
    </NavLink>
  );
}

function NamespaceSelect({ namespaces }: { namespaces: string[] }) {
  const [ns, setNs] = useNamespace();
  const id = useId();
  const options = ns && !namespaces.includes(ns) ? [...namespaces, ns].sort() : namespaces;
  return (
    <div className="flex shrink-0 items-center gap-1.5">
      <label htmlFor={id} className="hidden text-xs text-muted lg:inline">
        Namespace
      </label>
      <Select id={id} size="sm" value={ns} onChange={(e) => setNs(e.target.value)} aria-label="Namespace" className="max-w-40">
        <option value="">All namespaces</option>
        {options.map((n) => (
          <option key={n} value={n}>
            {n}
          </option>
        ))}
      </Select>
    </div>
  );
}

const LIVE = {
  live: { label: 'Live', help: 'Changes arrive as they happen (event stream connected)', dot: 'bg-emerald-500', pulse: true },
  connecting: { label: 'Connecting', help: 'Opening the event stream…', dot: 'bg-sky-500', pulse: true },
  polling: {
    label: 'Polling',
    help: 'The event stream is down; refreshing every 15 seconds while it reconnects',
    dot: 'bg-amber-500',
    pulse: false,
  },
  off: { label: 'Static', help: 'Live updates are off', dot: 'bg-stone-400', pulse: false },
} as const;

function LiveIndicator() {
  const { mode } = useLive();
  const s = LIVE[mode];
  return (
    <Tooltip content={s.help} side="bottom">
      <span
        role="status"
        aria-label={`Updates: ${s.label}`}
        data-testid="live-indicator"
        data-mode={mode}
        tabIndex={0}
        className="inline-flex items-center gap-1.5 rounded-full px-2 py-1 text-xs text-muted"
      >
        <span className="relative flex size-2">
          {s.pulse && <span className={cn('absolute inline-flex size-full animate-ping rounded-full opacity-60', s.dot)} />}
          <span className={cn('relative inline-flex size-2 rounded-full', s.dot)} />
        </span>
        <span className="hidden lg:inline">{s.label}</span>
      </span>
    </Tooltip>
  );
}

const THEME_ICON: Record<ThemePreference, typeof Sun> = { system: Monitor, light: Sun, dark: Moon };

function ThemeToggle() {
  const pref = useThemePreference();
  const Icon = THEME_ICON[pref];
  const next = nextTheme(pref);
  return (
    <Button
      variant="ghost"
      size="icon"
      aria-label={`Theme: ${pref}. Switch to ${next}`}
      title={`Theme: ${pref} (switch to ${next})`}
      onClick={() => setThemePreference(next)}
      icon={<Icon className="size-4" />}
    />
  );
}
