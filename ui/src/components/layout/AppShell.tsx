// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronDown, Eye, KeyRound, LogOut, MonitorSmartphone, Monitor, Moon, ShieldCheck, Sun, UserPlus } from 'lucide-react';
import { useId, useState } from 'react';
import { Link, NavLink, Outlet } from 'react-router';
import { useLive } from '../../api/live-context';
import { useAuthMethods } from '../../api/queries';
import type { Role, RoleGrant } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ChangePasswordDialog } from '../../auth/ChangePasswordDialog';
import { OwnSessionsDialog } from '../../auth/OwnSessionsDialog';
import { initials, methodLabel, principalName, rolesSummary, sharedTokenText, tokenRole } from '../../auth/principal';
import { SharedTokenDialog } from '../../auth/SharedToken';
import { NewAppDialog, TwoFactorDialog } from '../../auth/TwoFactorDialog';
import { useMultiNamespace, useNamespace, withNamespace } from '../../lib/namespace';
import { nextTheme, setThemePreference, useThemePreference, type ThemePreference } from '../../lib/theme';
import { cn } from '../../lib/util';
import { IdleDialog } from '../IdleDialog';
import { Logo } from '../Logo';
import { ProjectCredit } from '../ProjectCredit';
import { RelativeTime } from '../RelativeTime';
import { Badge } from '../ui/Badge';
import { Button } from '../ui/Button';
import { Select } from '../ui/form';
import { Menu, MenuItem, MenuSeparator } from '../ui/Menu';
import { Tooltip } from '../ui/misc';

export function AppShell() {
  const { info, readOnly, signOut, credential, can } = useAuth();
  const [ns] = useNamespace();
  const multi = useMultiNamespace();

  return (
    <div className="flex min-h-screen flex-col">
      <a
        href="#main"
        className="sr-only z-50 rounded bg-accent px-3 py-2 text-accent-fg focus:not-sr-only focus:absolute focus:top-2 focus:left-2"
      >
        Skip to content
      </a>
      <header className="sticky top-0 z-30 border-b border-border bg-surface/85 backdrop-blur supports-[backdrop-filter]:bg-surface/75">
        <div className="mx-auto flex min-h-14 max-w-[1680px] flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2 lg:gap-x-5">
          <Link to={withNamespace('/', ns)} className="flex items-center gap-2.5 rounded-md" aria-label="meshi, CAPSHI inventory: hosts">
            <Logo />
            <span className="flex flex-col leading-tight">
              <span className="text-[15px] font-semibold tracking-tight">meshi</span>
              <span className="hidden text-[11px] text-muted md:block">CAPSHI inventory</span>
            </span>
          </Link>
          <nav aria-label="Main" className="flex flex-wrap items-center gap-1">
            <TopLink to={withNamespace('/', ns)} end>
              Hosts
            </TopLink>
            <TopLink to={withNamespace('/accounts', ns)}>Accounts</TopLink>
            <TopLink to={withNamespace('/profiles', ns)}>OS profiles</TopLink>
            <TopLink to={withNamespace('/archive', ns)}>Archive</TopLink>
            {can('access.read', '*') && <TopLink to={withNamespace('/admin', ns)}>Administration</TopLink>}
          </nav>
          {/* On a phone the tooltips stand below all of these, not each below its own: there is no room for that. */}
          <div className="relative ml-auto flex flex-wrap items-center justify-end gap-2">
            {multi && <NamespaceSelect namespaces={info.namespaces} />}
            <LiveIndicator />
            {readOnly && (
              <Tooltip
                content={credential === 'session' ? 'You may look but not change anything' : 'This token may look but not change anything'}
                side="bottom"
                align="end"
                className="max-sm:static"
              >
                <Badge tone="warning" icon={<Eye className="size-3" aria-hidden />} data-testid="read-only-badge">
                  read-only
                </Badge>
              </Tooltip>
            )}
            {credential !== 'session' && info.role && <TokenBadge role={info.role} />}
            <ThemeToggle />
            {credential === 'session' ? (
              <UserMenu />
            ) : (
              info.authMode === 'token' && (
                <Button variant="ghost" size="icon" aria-label="Sign out" title="Sign out" onClick={signOut} icon={<LogOut className="size-4" />} />
              )
            )}
          </div>
        </div>
      </header>
      <main id="main" tabIndex={-1} className="mx-auto w-full max-w-[1680px] flex-1 px-4 py-5 outline-none">
        <Outlet />
      </main>
      <footer className="border-t border-border">
        <div className="mx-auto max-w-[1680px] px-4 py-3">
          <ProjectCredit version={info.version} />
        </div>
      </footer>
      <NewAppDialog />
      <IdleDialog />
    </div>
  );
}

/** The token's role, or the highest role of a person; title says more. */
function RoleBadge({ role, title }: { role: Role; title: string }) {
  return (
    <Badge tone={role === 'admin' || role === 'user-admin' ? 'accent' : 'neutral'} data-testid="role-badge" title={title}>
      {role}
    </Badge>
  );
}

/**
 * The role of a tab that has no menu of its own: with a shared token, or
 * without a sign-in. For the shared admin token it opens what that is, and how
 * people get accounts of their own.
 */
function TokenBadge({ role }: { role: Role }) {
  const { info, credential } = useAuth();
  const [open, setOpen] = useState(false);
  const people = info.auth?.people;
  const title = credential === 'token' ? `Signed in with the shared ${role} token: no name, no second factor` : `Signed in as ${role}`;
  if (!people) return <RoleBadge role={role} title={title} />;
  return (
    <>
      <button
        type="button"
        aria-haspopup="dialog"
        aria-label={`${role}: about this token`}
        onClick={() => setOpen(true)}
        className="inline-flex cursor-pointer rounded-full"
      >
        <RoleBadge role={role} title={title} />
      </button>
      {open && <SharedTokenDialog people={people} onClose={() => setOpen(false)} />}
    </>
  );
}

type AccountDialog = 'sessions' | 'password' | 'two-factor' | 'token' | null;

/**
 * Who is signed in, with a session: the initials, the name and the
 * highest role; the menu says how they signed in, their roles per
 * namespace and their session, and leads to their sessions, the password
 * and two-factor authentication (local users) and Sign out.
 */
function UserMenu() {
  const { info, session, signOut } = useAuth();
  const multi = useMultiNamespace();
  const methods = useAuthMethods();
  const [dialog, setDialog] = useState<AccountDialog>(null);
  const p = session?.principal ?? null;
  const name = p ? principalName(p) : info.role || 'Signed in';
  const role = p ? tokenRole(p) : null;
  const how = p ? methodLabel(p, methods.data?.identityProviders, role) : 'Signed in';
  const roles: RoleGrant[] = session?.roles ?? [];
  const local = p?.method === 'local' && p.kind === 'User';
  const people = info.auth?.people;
  const s = session?.session ?? null;

  return (
    <>
      <Menu
        label={`Signed in as ${name}`}
        variant="ghost"
        align="end"
        data-testid="user-menu"
        className="shrink-0"
        trigger={
          <span className="flex items-center gap-2">
            {p?.kind === 'Token' ? (
              <span aria-hidden className="flex size-6 items-center justify-center rounded-full bg-surface-3 text-muted">
                <KeyRound className="size-3.5" />
              </span>
            ) : (
              <span
                aria-hidden
                className="flex size-6 items-center justify-center rounded-full bg-accent-soft text-[11px] font-semibold text-accent-text"
              >
                {initials(name)}
              </span>
            )}
            <span className="hidden max-w-36 truncate xl:inline">{name}</span>
            {info.role && <RoleBadge role={info.role} title={roles.length ? rolesSummary(roles, multi) : `Signed in as ${info.role}`} />}
            <ChevronDown className="size-3.5 text-muted" aria-hidden />
          </span>
        }
      >
        <div className="max-w-72 px-2 pt-1.5 pb-2 text-xs" data-testid="user-menu-who">
          <p className="truncate text-sm font-semibold text-fg">{name}</p>
          <p className="text-muted">{how}</p>
          {p?.kind === 'Token' && <p className="mt-1 text-muted">{sharedTokenText(role)}</p>}
          {roles.length > 0 && <p className="mt-1 text-muted">{rolesSummary(roles, multi)}</p>}
          {s && (
            <p className="mt-1 text-muted">
              Signed in <RelativeTime time={s.createdAt} />, ends <RelativeTime time={s.expiresAt} /> at the latest
            </p>
          )}
        </div>
        <MenuSeparator />
        <MenuItem onSelect={() => setDialog('sessions')} icon={<MonitorSmartphone className="size-4" />}>
          Your sessions
        </MenuItem>
        {local && (
          <MenuItem onSelect={() => setDialog('password')} icon={<KeyRound className="size-4" />}>
            Change password
          </MenuItem>
        )}
        {local && (
          <MenuItem onSelect={() => setDialog('two-factor')} icon={<ShieldCheck className="size-4" />}>
            Two-factor authentication
          </MenuItem>
        )}
        {people && (
          <MenuItem onSelect={() => setDialog('token')} icon={<UserPlus className="size-4" />}>
            Accounts for people…
          </MenuItem>
        )}
        <MenuSeparator />
        <MenuItem onSelect={signOut} icon={<LogOut className="size-4" />}>
          Sign out
        </MenuItem>
      </Menu>
      <OwnSessionsDialog open={dialog === 'sessions'} onClose={() => setDialog(null)} />
      <ChangePasswordDialog open={dialog === 'password'} onClose={() => setDialog(null)} />
      <TwoFactorDialog open={dialog === 'two-factor'} onClose={() => setDialog(null)} />
      {people && dialog === 'token' && <SharedTokenDialog people={people} onClose={() => setDialog(null)} />}
    </>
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
      <label htmlFor={id} className="hidden text-xs text-muted xl:inline">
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
    <Tooltip content={s.help} side="bottom" align="end" className="max-sm:static">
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
        <span className="hidden xl:inline">{s.label}</span>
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
