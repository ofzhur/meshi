// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert } from 'lucide-react';
import { useId } from 'react';
import { useHosts } from '../../api/queries';
import type { Account } from '../../api/types';
import { Checkbox } from '../../components/ui/form';
import { plural } from '../../lib/format';
import { FIRST_HOST_KEY_LABEL, PASSWORD_TO_NEW_HOST_KEY_LABEL, rescueKeyUnreported } from '../../lib/rescue';
import { requiresRescue, takesNewServers } from '../../lib/rescueSetting';
import { MAX_RETURNS } from '../../lib/returns';
import { cn } from '../../lib/util';
import { readyToInstall } from '../../lib/waiting';
import { REQUIRED_FIELD, rescueLacks, takesNew, trustsFirst, type AcquisitionForm } from './accountForm';
import { AcquisitionField } from './AcquisitionField';

/** The box that has an account's hosts be Available only while their servers wait in the rescue system. */
export const RESCUE_BOX = 'Available means: waits in the rescue system, ready for an install';

/** The box that has meshi move an account's new servers there by itself. */
export const NEW_SERVERS_BOX = 'Take new servers with this key by itself';

/** Whoever came with the mouse sees where a link led, too: browsers mark a focus that a script set for the keyboard only. */
const SHOWS_FOCUS = 'focus:outline-2 focus:outline-offset-2 focus:outline-ring';

/**
 * What Available means in an account, whether meshi moves its new servers to the
 * rescue system by itself, whether it examines its hosts before they are
 * Available, and on an ISP that reports no host key of its rescue system whether
 * meshi trusts the first one. account is left out for one that is not there
 * yet; withKey and hasSSH say what the account logs in with once the form is
 * saved, and passwordGoesOut whether its password goes to new host keys then.
 * mayInstall is hosts.install in its namespace. With at the dialog opens at one
 * of the boxes.
 */
export function RescueFields({
  provider,
  value,
  onChange,
  account,
  isp = '',
  withKey,
  hasSSH,
  passwordGoesOut,
  mayInstall,
  newServersId,
  at,
  errors,
}: {
  provider: string;
  value: AcquisitionForm;
  onChange: (v: AcquisitionForm) => void;
  account?: Account;
  /** What the account's ISP cannot do that waiting needs (ispLacks). */
  isp?: string;
  withKey: boolean;
  hasSSH: boolean;
  passwordGoesOut: boolean;
  mayInstall: boolean;
  /** The id of the box for new servers, for what leads to it. */
  newServersId?: string | undefined;
  at?: 'rescue' | 'trust' | undefined;
  errors: Record<string, string>;
}) {
  const set = (patch: Partial<AcquisitionForm>) => onChange({ ...value, ...patch });
  const acquires = account?.acquisition?.enabled ?? false;
  return (
    <div className="grid gap-4">
      <RequiredField
        value={value}
        onChange={(required) => set({ required })}
        account={account}
        acquires={acquires}
        lacks={rescueLacks(isp, withKey)}
        focus={at === 'rescue'}
        error={errors[REQUIRED_FIELD]}
      />
      {value.required && (
        <NewServersField
          checked={takesNew(value)}
          onChange={(newServers) => set({ newServers })}
          account={account}
          acquires={acquires}
          mayInstall={mayInstall}
          boxId={newServersId}
          error={errors['acquisition.rescue.newServers']}
        />
      )}
      {!value.required && (
        <AcquisitionField
          checked={value.acquire}
          onChange={(acquire) => set({ acquire })}
          hasSSH={hasSSH}
          {...(account ? { wasOn: acquires } : {})}
          error={errors['acquisition.enabled'] ?? errors.acquisition}
        />
      )}
      {rescueKeyUnreported(provider) && (withKey || trustsFirst(value)) && (
        <TrustField
          checked={trustsFirst(value) || passwordGoesOut}
          onChange={(trust) => set({ trust })}
          because={value.required ? 'required' : passwordGoesOut ? 'password' : ''}
          focus={at === 'trust'}
          error={errors['acquisition.rescue.trustFirstHostKey']}
        />
      )}
    </div>
  );
}

function RequiredField({
  value,
  onChange,
  account,
  acquires,
  lacks,
  focus,
  error,
}: {
  value: AcquisitionForm;
  onChange: (required: boolean) => void;
  account: Account | undefined;
  /** The account's acquisition is on already. */
  acquires: boolean;
  /** Why its servers cannot wait there; one that is ticked can be taken away all the same. */
  lacks: string;
  focus: boolean;
  error: string | undefined;
}) {
  const id = useId();
  const { required } = value;
  const wasRequired = account !== undefined && requiresRescue(account);
  const off = lacks !== '' && !required;
  return (
    // A box that is off takes no focus: what it says does then.
    <div
      className={cn('flex items-start gap-2 rounded-md text-sm', focus && off && SHOWS_FOCUS)}
      {...(focus && off ? { tabIndex: -1, 'data-autofocus': true } : {})}
      data-testid="rescue-required"
    >
      <Checkbox
        id={id}
        checked={required}
        disabled={off}
        onChange={(e) => onChange(e.target.checked)}
        className={cn('mt-0.5', focus && SHOWS_FOCUS)}
        aria-describedby={`${id}-help`}
        data-autofocus={(focus && !off) || undefined}
      />
      <div className="min-w-0 space-y-1">
        <label htmlFor={id} className={cn('font-medium', off ? 'text-muted' : 'cursor-pointer')}>
          {RESCUE_BOX}
        </label>
        <div id={`${id}-help`} className="space-y-1 text-xs text-muted">
          {off && (
            <p className="font-medium text-fg" data-testid="rescue-required-off">
              Not possible now: {lacks}.
            </p>
          )}
          <p>
            A host is Available only while its server waits in the ISP&apos;s rescue system. Its own system does not run then. A server
            that restarts while it waits starts its old system. It is moved back after a restart, at most {MAX_RETURNS} times a day: once
            meshi sees it, within about 10 minutes, it asks that system to shut down. Where meshi does not move it back, the host is
            Pending until someone does.
          </p>
          {!wasRequired &&
            (acquires ? (
              <p>
                {takesNew(value)
                  ? 'The box below says which servers meshi logs in to by itself then.'
                  : 'meshi goes on examining each new server by itself. Someone makes it ready after that.'}
              </p>
            ) : (
              <p>
                Servers that are there now stay as they are, and meshi does not log in to them by itself: look at each one, then make it
                ready or leave it alone.{' '}
                {takesNew(value)
                  ? 'The box below says what meshi does with a server that comes later.'
                  : 'meshi logs in to each server that comes later by itself and examines it. Someone makes it ready after that.'}
              </p>
            ))}
          {account && required && !wasRequired && <BecomePending account={account} />}
          {account && !required && wasRequired && (
            <p className="text-fg" data-testid="rescue-turned-off">
              Turned off, nothing restarts: servers that wait stay in the rescue system, meshi moves none back after a restart
              {takesNewServers(account) && ' and takes no new server by itself'}, and hosts can be Available without that. A host whose disks
              somebody decided about only for an install of their own can become Pending.
            </p>
          )}
        </div>
        {error && (
          <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
            {error}
          </p>
        )}
      </div>
    </div>
  );
}

/** Whether meshi moves the account's new servers there by itself, and what it takes for a new one. */
function NewServersField({
  checked,
  onChange,
  account,
  acquires,
  mayInstall,
  boxId,
  error,
}: {
  checked: boolean;
  onChange: (newServers: boolean) => void;
  account: Account | undefined;
  /** The account's acquisition is on already: until now meshi logged in to every server that came. */
  acquires: boolean;
  /** Turning it on needs hosts.install: it says of disks that nobody has seen yet that they may be erased. Turning it off does not. */
  mayInstall: boolean;
  boxId: string | undefined;
  error: string | undefined;
}) {
  const own = useId();
  const id = boxId ?? own;
  const was = takesNewServers(account);
  const off = !mayInstall && !checked && !was;
  return (
    <div className="flex items-start gap-2 text-sm" data-testid="new-servers">
      <Checkbox
        id={id}
        checked={checked}
        disabled={off}
        onChange={(e) => onChange(e.target.checked)}
        className="mt-0.5"
        aria-describedby={`${id}-help`}
      />
      <div className="min-w-0 space-y-1">
        <label htmlFor={id} className={cn('font-medium', off ? 'text-muted' : 'cursor-pointer')}>
          {NEW_SERVERS_BOX}
        </label>
        <div id={`${id}-help`} className="space-y-1 text-xs text-muted">
          {off && (
            <p className="font-medium text-fg" data-testid="new-servers-off">
              You need the right to install (hosts.install) for this.
            </p>
          )}
          <p>
            meshi restarts a new server into the rescue system when it has the account&apos;s key and nothing but a fresh system on its
            disks. That system may be erased then. Servers with data wait for you. Do not order servers with this key that meshi is not to
            have.
          </p>
          {!was && (
            <p data-testid="new-servers-begin">
              Servers that are there now are not new ones, and none of them restarts. A server is new once meshi has listed the account twice
              with the same servers, at least 10 minutes apart, and it comes after that. The first servers of an empty account wait for you.
            </p>
          )}
          {!was && checked && acquires && (
            <p className="text-fg" data-testid="new-servers-others">
              meshi logs in by itself only to servers that may be new. Every other one that is not acquired yet waits for you, also one that it
              tries again now.
            </p>
          )}
          {was && !checked && (
            <p className="text-fg" data-testid="new-servers-turned-off">
              Turned off, servers that wait in the rescue system stay there. Every other new one is left to you, also one that meshi was about
              to restart.
            </p>
          )}
        </div>
        {error && (
          <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
            {error}
          </p>
        )}
      </div>
    </div>
  );
}

/** What saving does to the account's hosts as the setting is turned on. */
function BecomePending({ account }: { account: Account }) {
  const hosts = useHosts({ namespace: account.namespace, account: account.name, phase: ['Available'] }).data;
  const n = hosts?.items.filter((h) => !readyToInstall(h)).length ?? 0;
  return (
    <p className="text-fg" data-testid="rescue-turned-on">
      Nothing restarts now. A server that waits there already is moved back from now on when it restarts.
      {n > 0 && ` ${plural(n, 'host')} that ${n === 1 ? 'is' : 'are'} Available ${n === 1 ? 'becomes' : 'become'} Pending until someone makes ${n === 1 ? 'it' : 'them'} ready, and decides about ${n === 1 ? 'its' : 'their'} disks unless they are empty.`}
    </p>
  );
}

function TrustField({
  checked,
  onChange,
  because,
  focus,
  error,
}: {
  checked: boolean;
  onChange: (trust: boolean) => void;
  /** Another setting allows it already: this box is on with it, and cannot be turned off alone. */
  because: 'required' | 'password' | '';
  focus: boolean;
  error: string | undefined;
}) {
  const id = useId();
  return (
    <div className="flex items-start gap-2 text-sm" data-testid="trust-first-host-key">
      <Checkbox
        id={id}
        checked={checked}
        disabled={because !== ''}
        onChange={(e) => onChange(e.target.checked)}
        className={cn('mt-0.5', focus && SHOWS_FOCUS)}
        aria-describedby={`${id}-help`}
        data-autofocus={(focus && because === '') || undefined}
      />
      <div className="min-w-0">
        <label htmlFor={id} className={because ? undefined : 'cursor-pointer'}>
          {FIRST_HOST_KEY_LABEL}
        </label>
        <p
          id={`${id}-help`}
          className="mt-1 flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
        >
          <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>
            {because === 'required' && 'It goes with the first box. '}
            {because === 'password' && `“${PASSWORD_TO_NEW_HOST_KEY_LABEL}” allows it already. `}
            Hetzner Cloud reports no host key for its rescue system. On, meshi trusts the first one that a rescue system shows which it
            started, for an acquisition or an install there: someone in between at that connection can pass for the server. meshi logs in
            there with the key only and sends no password.
          </span>
        </p>
        {error && (
          <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
            {error}
          </p>
        )}
      </div>
    </div>
  );
}
