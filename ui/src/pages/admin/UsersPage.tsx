// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import {
  Ban,
  EllipsisVertical,
  KeyRound,
  LockOpen,
  LogOut,
  MonitorSmartphone,
  Plus,
  RotateCcw,
  ShieldOff,
  Trash2,
  UserCheck,
  UserPlus,
} from 'lucide-react';
import { useState } from 'react';
import { useNavigate } from 'react-router';
import {
  useDeleteUser,
  useIdentityProviders,
  usePatchUser,
  useResetPassword,
  useUserAction,
  useSignInSettings,
  useUsers,
  type RoleBindingCreate,
  type Subject,
  type User,
  type UserAction,
} from '../../api/admin';
import { useAuthMethods } from '../../api/queries';
import { ALL_NAMESPACES } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Menu, MenuItem, MenuSeparator } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { plural } from '../../lib/format';
import { BindingDialog } from './BindingDialog';
import { ReasonDialog, TemporaryPasswordDialog } from './dialogs';
import { NewUserDialog } from './NewUserDialog';
import { AdminTable, GrantList, LoadError, SectionHeader, SkeletonRows, Td, Th } from './parts';
import { OnlyManagerLine, TwoFactorOffLine } from './SecondFactor';
import { methodText, userState } from './text';

/** A change asked for in a dialog. */
type Pending =
  | { kind: 'password-reset' | 'mfa-reset'; user: User }
  | { kind: UserAction; user: User }
  | { kind: 'disable' | 'enable'; user: User }
  | { kind: 'delete'; user: User };

/** A temporary password to show once. */
interface Shown {
  user: string;
  password: string;
  expiresAt: string;
  created: boolean;
  resetMFA: boolean;
}

/** A grant to a user: by name for local users, by subject for provider users (design section 3.2). */
function grantFor(u: User): { initial: Partial<RoleBindingCreate>; subject: Subject } {
  const subject: Subject =
    u.type === 'External' && u.subject ? { kind: 'Subject', provider: u.provider, name: u.subject } : { kind: 'User', name: u.name };
  return { initial: { role: 'viewer', namespaces: [ALL_NAMESPACES], subjects: [subject] }, subject };
}

export function UsersPage() {
  const { can, session } = useAuth();
  const manage = can('access.manage', ALL_NAMESPACES);
  const users = useUsers();
  const providers = useIdentityProviders();
  const methods = useAuthMethods();
  // The line above the list comes from there: the rows wait for it, so that they
  // do not move under the pointer. They do not wait for a second try.
  const settings = useSignInSettings();
  const waiting = users.isPending || (settings.isPending && settings.failureCount === 0);
  const [creating, setCreating] = useState(false);
  const [shown, setShown] = useState<Shown | null>(null);
  const [pending, setPending] = useState<Pending | null>(null);
  const [granting, setGranting] = useState<User | null>(null);
  const me = session?.principal.user;

  const localOn = Boolean(methods.data?.local);
  const items = [...(users.data?.items ?? [])].sort((a, b) => a.name.localeCompare(b.name));

  return (
    <>
      <SectionHeader
        title="Users"
        description="Local users, and the people who signed in with an identity provider that a binding lets in. What a user may do comes from the role bindings that name them."
        action={
          manage && (
            <Button
              variant="primary"
              icon={<Plus className="size-4" />}
              disabled={methods.isSuccess && !localOn}
              title={methods.isSuccess && !localOn ? 'Local users are off: turn them on in the Helm values or auth.yaml' : undefined}
              onClick={() => setCreating(true)}
            >
              New local user
            </Button>
          )
        }
      />

      <TwoFactorOffLine />
      {users.data?.onlyManager && <OnlyManagerLine me={items.find((u) => u.name === me)} />}

      {users.error && <LoadError what="users" error={users.error} />}

      <AdminTable label="Users" busy={waiting}>
        <thead>
          <tr>
            <Th>User</Th>
            <Th>Signs in with</Th>
            <Th>Access</Th>
            <Th>Two-factor</Th>
            <Th>Last sign-in</Th>
            <Th>State</Th>
            {manage && (
              <Th>
                <span className="sr-only">Actions</span>
              </Th>
            )}
          </tr>
        </thead>
        <tbody>
          {waiting ? (
            <SkeletonRows columns={manage ? 7 : 6} />
          ) : items.length === 0 ? (
            <tr>
              <Td colSpan={7} className="py-8 text-center text-muted">
                No users yet.
              </Td>
            </tr>
          ) : (
            items.map((u) => {
              const st = userState(u);
              return (
                <tr key={u.name} className="group/row hover:bg-surface-2/40" data-testid="user-row" aria-label={`User ${u.name}`}>
                  <Td>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="font-mono text-[0.8125rem] font-medium">{u.name}</span>
                      {u.name === me && <Badge tone="accent">you</Badge>}
                    </div>
                    {(u.displayName || u.email) && (
                      <div className="text-xs text-muted">{[u.displayName, u.type === 'External' ? u.username : u.email].filter(Boolean).join(' · ')}</div>
                    )}
                  </Td>
                  <Td className="whitespace-nowrap">{u.type === 'Local' ? 'Local' : methodText('oidc', u.provider, providers.data?.items)}</Td>
                  <Td>
                    <GrantList roles={u.roles ?? []} />
                  </Td>
                  <Td className="text-xs whitespace-nowrap">
                    {u.type === 'External' ? (
                      <span className="text-muted">At the provider</span>
                    ) : u.mfa ? (
                      <span title={plural(u.recoveryCodesLeft, 'recovery code') + ' left'}>
                        <Badge tone="success">On</Badge> <span className="text-muted">{plural(u.recoveryCodesLeft, 'code')} left</span>
                      </span>
                    ) : (
                      <Badge tone="neutral">Off</Badge>
                    )}
                  </Td>
                  <Td className="text-xs">
                    <RelativeTime time={u.lastSignIn} />
                  </Td>
                  <Td>
                    <Badge tone={st.tone} dot title={st.help} data-testid="user-state">
                      {st.label}
                    </Badge>
                    {u.state === 'Locked' && u.lockedUntil && (
                      <div className="text-xs text-muted">
                        until <RelativeTime time={u.lockedUntil} />
                      </div>
                    )}
                  </Td>
                  {manage && (
                    <Td className="w-10 text-right">
                      <UserMenu
                        user={u}
                        self={u.name === me}
                        onGrant={() => setGranting(u)}
                        onAsk={(kind) => setPending({ kind, user: u })}
                      />
                    </Td>
                  )}
                </tr>
              );
            })
          )}
        </tbody>
      </AdminTable>

      {creating && (
        <NewUserDialog
          onClose={() => setCreating(false)}
          onCreated={(a) => {
            setCreating(false);
            setShown({ user: a.user.name, password: a.temporaryPassword, expiresAt: a.expiresAt, created: true, resetMFA: false });
          }}
        />
      )}
      {shown && (
        <TemporaryPasswordDialog
          user={shown.user}
          password={shown.password}
          expiresAt={shown.expiresAt}
          created={shown.created}
          resetMFA={shown.resetMFA}
          onClose={() => setShown(null)}
          onGrant={
            shown.created
              ? () => {
                  const u = items.find((x) => x.name === shown.user);
                  setShown(null);
                  setGranting(u ?? ({ name: shown.user, type: 'Local' } as User));
                }
              : undefined
          }
        />
      )}
      {pending && (
        <UserChange
          pending={pending}
          onClose={() => setPending(null)}
          onPassword={(p) => {
            setPending(null);
            setShown(p);
          }}
        />
      )}
      {granting && (
        <BindingDialog
          binding={null}
          initial={grantFor(granting).initial}
          context={<GrantContext user={granting} />}
          onClose={() => setGranting(null)}
        />
      )}
    </>
  );
}

/** Who a grant from the users list is for. */
function GrantContext({ user }: { user: User }) {
  const { subject } = grantFor(user);
  return (
    <p>
      For <span className="font-medium">{user.displayName || user.name}</span>
      {user.type === 'External' ? (
        <>
          {' '}
          at <span className="font-mono">{user.provider}</span>
          {subject.kind === 'Subject' ? (
            <>
              , subject <span className="font-mono break-all">{subject.name}</span>
            </>
          ) : (
            <>, by the user name <span className="font-mono">{user.name}</span></>
          )}
        </>
      ) : (
        <>
          , local user <span className="font-mono">{user.name}</span>
        </>
      )}
    </p>
  );
}

function UserMenu({
  user,
  self,
  onGrant,
  onAsk,
}: {
  user: User;
  self: boolean;
  onGrant: () => void;
  onAsk: (kind: Pending['kind']) => void;
}) {
  const navigate = useNavigate();
  const local = user.type === 'Local';
  const notSelf = self ? 'not yourself' : undefined;
  return (
    <Menu label={`Actions for ${user.name}`} trigger={<EllipsisVertical className="size-4" />} size="icon-sm" variant="ghost" align="end">
      <MenuItem icon={<UserPlus className="size-3.5" />} onSelect={onGrant} disabled={self} hint={notSelf}>
        Grant a role…
      </MenuItem>
      <MenuItem icon={<MonitorSmartphone className="size-3.5" />} onSelect={() => void navigate(`/admin/sessions?user=${encodeURIComponent(user.name)}`)}>
        Show sessions
      </MenuItem>
      <MenuSeparator />
      {local && (
        <MenuItem icon={<KeyRound className="size-3.5" />} onSelect={() => onAsk('password-reset')} disabled={self} hint={notSelf}>
          Reset password…
        </MenuItem>
      )}
      {local && user.mfa && (
        <MenuItem icon={<ShieldOff className="size-3.5" />} onSelect={() => onAsk('mfa-reset')} disabled={self} hint={notSelf}>
          Reset two-factor…
        </MenuItem>
      )}
      {user.state === 'Locked' && (
        <MenuItem icon={<LockOpen className="size-3.5" />} onSelect={() => onAsk('unlock')}>
          Unlock…
        </MenuItem>
      )}
      {user.state === 'Inactive' && (
        <MenuItem icon={<RotateCcw className="size-3.5" />} onSelect={() => onAsk('reactivate')}>
          Reactivate…
        </MenuItem>
      )}
      {user.disabled ? (
        <MenuItem icon={<UserCheck className="size-3.5" />} onSelect={() => onAsk('enable')}>
          Enable…
        </MenuItem>
      ) : (
        <MenuItem icon={<Ban className="size-3.5" />} onSelect={() => onAsk('disable')} disabled={self} hint={notSelf}>
          Disable…
        </MenuItem>
      )}
      <MenuItem icon={<LogOut className="size-3.5" />} onSelect={() => onAsk('sign-out')}>
        Sign out everywhere…
      </MenuItem>
      <MenuSeparator />
      <MenuItem danger icon={<Trash2 className="size-3.5" />} onSelect={() => onAsk('delete')} disabled={self} hint={notSelf}>
        Delete…
      </MenuItem>
    </Menu>
  );
}

/** The dialog of one change to a user, with its reason. */
function UserChange({ pending, onClose, onPassword }: { pending: Pending; onClose: () => void; onPassword: (p: Shown) => void }) {
  const toast = useToast();
  const reset = useResetPassword();
  const action = useUserAction();
  const patch = usePatchUser();
  const del = useDeleteUser();
  const { kind, user } = pending;
  const name = user.name;
  const who = user.displayName ? `${user.displayName} (${name})` : name;
  const done = (title: string) => () => {
    toast.success(title, name);
    onClose();
  };
  const resetPassword = (reason: string, resetMFA: boolean) =>
    reset.mutate(
      { name, reason, resetMFA },
      {
        onSuccess: (a) =>
          onPassword({ user: name, password: a.temporaryPassword, expiresAt: a.expiresAt, created: false, resetMFA }),
      },
    );

  switch (kind) {
    case 'password-reset':
      return (
        <ReasonDialog
          title={`Reset the password of ${name}?`}
          confirmLabel="Reset password"
          danger
          busy={reset.isPending}
          error={reset.error}
          option={{
            label: 'Also reset two-factor authentication',
            help: 'For a lost authenticator: the user sets it up again at the next sign-in.',
          }}
          onClose={onClose}
          onConfirm={resetPassword}
        >
          <p>
            meshi makes a temporary password for {who} and shows it to you once. Every session of {name} ends; at the next
            sign-in they choose a new password.
          </p>
          {user.mfa && <p className="text-muted">Two-factor authentication stays unless you reset it too: the user needs it to sign in.</p>}
        </ReasonDialog>
      );
    case 'mfa-reset':
      return (
        <ReasonDialog
          title={`Reset two-factor authentication of ${name}?`}
          confirmLabel="Reset two-factor"
          danger
          busy={reset.isPending}
          error={reset.error}
          onClose={onClose}
          onConfirm={(reason) => resetPassword(reason, true)}
        >
          <p>
            The authenticator, the recovery codes and the password of {who} stop working, and every session of {name} ends.
            meshi makes a temporary password and shows it to you once: at the next sign-in they choose a new password and set
            up two-factor authentication again.
          </p>
          <p className="text-muted">The old password alone would let anybody who knows it set up an app in their place.</p>
        </ReasonDialog>
      );
    case 'unlock':
      return (
        <ReasonDialog
          title={`Unlock ${name}?`}
          confirmLabel="Unlock"
          busy={action.isPending}
          error={action.error}
          onClose={onClose}
          onConfirm={(reason) => action.mutate({ name, action: 'unlock', reason }, { onSuccess: done('User unlocked') })}
        >
          <p>
            {who} was locked after too many failed sign-ins. Unlocking lets them try again at once; check the audit log for
            where the failures came from first.
          </p>
        </ReasonDialog>
      );
    case 'reactivate':
      return (
        <ReasonDialog
          title={`Reactivate ${name}?`}
          confirmLabel="Reactivate"
          busy={action.isPending}
          error={action.error}
          onClose={onClose}
          onConfirm={(reason) => action.mutate({ name, action: 'reactivate', reason }, { onSuccess: done('User reactivated') })}
        >
          <p>{who} did not sign in for a long time and was deactivated. Reactivated, they can sign in again.</p>
        </ReasonDialog>
      );
    case 'sign-out':
      return (
        <ReasonDialog
          title={`Sign out ${name} everywhere?`}
          confirmLabel="Sign out everywhere"
          danger
          busy={action.isPending}
          error={action.error}
          onClose={onClose}
          onConfirm={(reason) => action.mutate({ name, action: 'sign-out', reason }, { onSuccess: done('Sessions ended') })}
        >
          <p>Every session of {who} ends at once, in every browser. They can sign in again.</p>
        </ReasonDialog>
      );
    case 'disable':
    case 'enable': {
      const disable = kind === 'disable';
      return (
        <ReasonDialog
          title={disable ? `Disable ${name}?` : `Enable ${name}?`}
          confirmLabel={disable ? 'Disable' : 'Enable'}
          danger={disable}
          busy={patch.isPending}
          error={patch.error}
          onClose={onClose}
          onConfirm={(reason) =>
            patch.mutate({ name, patch: { disabled: disable, reason } }, { onSuccess: done(disable ? 'User disabled' : 'User enabled') })
          }
        >
          <p>
            {disable
              ? `${who} cannot sign in any more, and every session of ${name} ends at once. The user and their bindings stay.`
              : `${who} can sign in again, with the access their bindings give.`}
          </p>
        </ReasonDialog>
      );
    }
    case 'delete':
      return (
        <ReasonDialog
          title={`Delete ${name}?`}
          confirmLabel="Delete user"
          danger
          typeToConfirm={name}
          busy={del.isPending}
          error={del.error}
          onClose={onClose}
          onConfirm={(reason) => del.mutate({ name, reason }, { onSuccess: done('User deleted') })}
        >
          <p>
            {who} and {user.type === 'Local' ? 'their password and two-factor authentication' : 'what meshi knows of them'} are
            deleted, and every session of {name} ends. Bindings that name {name} stay: a new user of that name would get
            their access.
            {user.type === 'Local' && ' Only those that meshi made for its first administrator are deleted with them.'}
          </p>
          {user.type === 'External' && (
            <p className="text-muted">A binding that still matches them lets them in again at their next sign-in.</p>
          )}
        </ReasonDialog>
      );
  }
}
