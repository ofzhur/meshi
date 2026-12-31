// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronRight, CircleAlert, Trash2 } from 'lucide-react';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Link, useLocation, useNavigate, useParams } from 'react-router';
import { ApiError, errorMessage } from '../../api/client';
import { useAccounts, useDeleteHost, useHost, usePatchHost } from '../../api/queries';
import type { HostDetail, Operation } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Mascot } from '../../components/Mascot';
import { HostPhase } from '../../components/HostPhase';
import { PhaseDot, PowerBadge, ProviderLabel } from '../../components/status';
import { Button } from '../../components/ui/Button';
import { Card, EmptyState, Panel, Skeleton } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { AccountLink } from '../../components/AccountLink';
import { heldRefusal } from '../../lib/hold';
import { hostTitle, showsObjectName } from '../../lib/host';
import { newServerComes } from '../../lib/newServers';
import { hostsListPath, useMultiNamespace, useNamespace, withNamespace } from '../../lib/namespace';
import { ACQUISITION_PLACE, DECISION_PLACE, RESCUE_PLACE } from '../../lib/phaseWords';
import { isClaimed } from '../../lib/power';
import { takesNewServers } from '../../lib/rescueSetting';
import { ACTION_LABEL, ACTION_PERMISSION, stepsActive } from '../../lib/status';
import { objectKey } from '../../lib/util';
import { mayBeInRescue, rescueUnknown, showsRescuePanel } from '../../lib/waiting';
import { AcquisitionPanel } from './AcquisitionPanel';
import { ArchivedBanner, ArchivePanel } from './ArchivePanels';
import { DisksDecision } from './DisksDecision';
import { DisksPanel } from './DisksPanel';
import { HistoryPanel } from './HistoryPanel';
import { HeldBanner } from './HoldPanels';
import { HostActions } from './HostActions';
import { InstallsPanel } from './InstallsPanel';
import { LabelEditor } from './LabelEditor';
import { NextStep } from './NextStep';
import {
  ConditionsPanel,
  HardwarePanel,
  InspectionPanel,
  OperationStrip,
  OverviewPanel,
  ProviderDetailsPanel,
  StatusBadges,
  TimesPanel,
} from './panels';
import { RescuePanel } from './RescuePanel';
import { RescueAsking } from './RescueAsking';
import { ReadOnlyBadge } from '../hosts/ReadOnlyBadge';
import { SettingsPanel } from './SettingsPanel';

export function HostPage() {
  const { namespace = '', name = '' } = useParams();
  const query = useHost(namespace, name);
  const multi = useMultiNamespace();

  if (query.isPending) return <HostSkeleton />;
  const notFound = query.error instanceof ApiError && query.error.status === 404;
  // A host gone since it was read (deleted, its account deleted) is not
  // shown as if it were still there.
  if (notFound || (query.error && !query.data)) {
    return (
      <EmptyState
        illustration={<Mascot mood={notFound ? 'not-found' : 'error'} />}
        title={notFound ? 'Host not found' : 'Could not load the host'}
        description={
          notFound
            ? `${multi ? `${namespace}/` : ''}${name} is not in the inventory (any more).`
            : errorMessage(query.error)
        }
        action={
          <Link to={hostsListPath()} className="text-sm font-medium text-accent-text hover:underline">
            Back to the hosts
          </Link>
        }
      />
    );
  }
  return (
    <>
      {query.error && (
        <div
          role="alert"
          className="mb-4 flex items-start gap-2 rounded-lg bg-rose-50 px-4 py-3 text-sm text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
        >
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <div>
            <p className="font-medium">Could not read the host again; this is what it was when last read.</p>
            <p className="text-xs">{errorMessage(query.error)}</p>
          </div>
        </div>
      )}
      {/* Of another host everything is new: a dialog left open would go on there with what was typed for this one. */}
      <RescueAsking key={objectKey(query.data)} host={query.data}>
        <HostView host={query.data} />
      </RescueAsking>
    </>
  );
}

/** A part of the page that the words beside a phase lead to (usePlace). */
function Place({ id, children }: { id: string; children: ReactNode }) {
  return (
    <div id={id} tabIndex={-1} className="scroll-mt-52 rounded-xl md:scroll-mt-28 xl:scroll-mt-20">
      {children}
    </div>
  );
}

/** Goes to the part of the page that the address names, each time a link to it is followed. */
function usePlace() {
  const { hash, key } = useLocation();
  useEffect(() => {
    const place = hash ? document.getElementById(hash.slice(1)) : null;
    if (!place) return;
    place.scrollIntoView?.({ block: 'start' });
    place.focus({ preventScroll: true });
  }, [hash, key]);
}

function HostView({ host }: { host: HostDetail }) {
  usePlace();
  const patch = usePatchHost();
  // What the principal may do here depends on the host's namespace.
  const { can } = useAuth();
  const canOperate = can('hosts.operate', host.namespace);
  const canUpdate = can('hosts.update', host.namespace);
  const canDelete = can('hosts.delete', host.namespace);
  const canInstall = can('hosts.install', host.namespace);
  const readOnly = !canOperate && !canUpdate && !canDelete;
  const canForce = can('hosts.force', host.namespace);
  const claimed = isClaimed(host);
  // Cancelling needs hosts.operate and the action's own permission, and
  // hosts.force only on a claimed host (not for a forced request), as the API
  // checks.
  const canCancel = (op: Operation) => {
    const own = ACTION_PERMISSION[op.action];
    return canOperate && (own === null || own === undefined || can(own, host.namespace)) && (!claimed || canForce);
  };
  const title = hostTitle(host);
  const archived = host.phase === 'Archived';
  // With one namespace in use, the breadcrumb and links leave it out; the
  // page's URL keeps it.
  const multi = useMultiNamespace();
  const [ns] = useNamespace();
  // An archive or a restore removes the control that was used: the focus
  // goes to what takes its place, the banner or the title.
  const titleRef = useRef<HTMLHeadingElement>(null);
  const bannerRef = useRef<HTMLElement>(null);
  const [focusAfter, setFocusAfter] = useState<'banner' | 'title' | null>(null);
  useEffect(() => {
    const target = focusAfter === 'banner' && archived ? bannerRef.current : focusAfter === 'title' && !archived ? titleRef.current : null;
    if (!target) return;
    target.focus();
    setFocusAfter(null);
  }, [focusAfter, archived]);
  return (
    <div className="space-y-4">
      <nav aria-label="Breadcrumb" className="flex items-center gap-1 text-xs text-muted">
        {archived ? (
          <Link to={withNamespace('/archive', ns)} className="hover:text-fg hover:underline">
            Archive
          </Link>
        ) : (
          <Link to={hostsListPath()} className="hover:text-fg hover:underline">
            Hosts
          </Link>
        )}
        <ChevronRight className="size-3" aria-hidden />
        {multi && (
          <>
            <span>{host.namespace}</span>
            <ChevronRight className="size-3" aria-hidden />
          </>
        )}
        <span aria-current="page" className="text-fg">
          {title}
        </span>
      </nav>

      <Card className="px-5 py-4">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <PhaseDot host={host} className="size-2.5" />
              <h1 ref={titleRef} tabIndex={-1} className="truncate text-xl font-semibold tracking-tight focus:outline-none">
                {title}
              </h1>
              <HostPhase host={host} here />
              <PowerBadge power={host.power} />
              <StatusBadges host={host} />
              {readOnly && <ReadOnlyBadge what="hosts" namespace={host.namespace} />}
            </div>
            <p className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted">
              {showsObjectName(host) && (
                <>
                  <span className="font-mono text-xs text-fg" title="The host's object name" data-testid="host-object-name">
                    {host.name}
                  </span>
                  <span aria-hidden>·</span>
                </>
              )}
              <span className="font-mono text-xs">#{host.serverID}</span>
              <span aria-hidden>·</span>
              <ProviderLabel type={host.provider} kind={host.kind} />
              <span aria-hidden>·</span>
              <span className="inline-flex items-center gap-1">
                account <AccountLink namespace={host.namespace} account={host.account} exists={host.accountExists} />
              </span>
              {host.product && (
                <>
                  <span aria-hidden>·</span>
                  <span>{host.product}</span>
                </>
              )}
              {host.location && (
                <>
                  <span aria-hidden>·</span>
                  <span className="font-mono text-xs">{host.location}</span>
                </>
              )}
            </p>
          </div>
          {canOperate && !archived && (
            <HostActions
              host={host}
              canUpdate={canUpdate}
              canForce={canForce}
              canInstall={canInstall}
              canWriteAccount={can('accounts.write', host.namespace)}
            />
          )}
        </div>
        <NextStep host={host} />
        {host.lastOperation && (
          <div className="mt-3">
            <OperationStrip
              host={host}
              op={host.lastOperation}
              canCancel={canCancel(host.lastOperation)}
              detail={host}
              canInstall={canOperate && canInstall && !archived && !claimed}
            />
          </div>
        )}
      </Card>

      {!archived && <HeldBanner host={host} canRelease={canOperate && canInstall} />}

      {archived && (
        <ArchivedBanner ref={bannerRef} host={host} canUpdate={canUpdate} namespace={ns} onRestored={() => setFocusAfter('title')} />
      )}

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-3">
        <div className="min-w-0 space-y-4 lg:col-span-2">
          <HardwarePanel host={host} />
          {showsRescuePanel(host) && (
            <Place id={RESCUE_PLACE}>
              <RescuePanel
                host={host}
                canOperate={canOperate}
                canUpdate={canUpdate}
                canForce={canForce}
                canInstall={canInstall}
                canWriteAccount={can('accounts.write', host.namespace)}
              />
            </Place>
          )}
          <Place id={ACQUISITION_PLACE}>
            <AcquisitionPanel host={host} canOperate={canOperate} canUpdate={canUpdate} />
          </Place>
          <DisksPanel host={host} canOperate={canOperate} canUpdate={canUpdate} />
          {!claimed && !archived && (
            <Place id={DECISION_PLACE}>
              <DisksDecision host={host} canInstall={canInstall} canUpdate={canUpdate} canHold={canOperate && canUpdate} />
            </Place>
          )}
          <ProviderDetailsPanel host={host} />
          <InstallsPanel host={host} canSetRDNS={canOperate && canUpdate && !archived && host.accountCapabilities.includes('rdns')} />
          <HistoryPanel host={host} />
          <ConditionsPanel host={host} />
        </div>
        <div className="space-y-4">
          <OverviewPanel
            host={host}
            canUpdate={canUpdate}
            canSetRDNS={canOperate && canUpdate && !archived && host.accountCapabilities.includes('rdns')}
          />
          <SettingsPanel host={host} readOnly={!canUpdate} />
          <LabelEditor
            key={`${host.namespace}/${host.name}`}
            labels={host.labels}
            readOnly={!canUpdate}
            saving={patch.isPending}
            onSave={(labels) => patch.mutateAsync({ host, patch: { labels } })}
          />
          <InspectionPanel host={host} canOperate={canOperate} canUpdate={canUpdate} />
          <TimesPanel host={host} canUpdate={canUpdate} />
          {canUpdate && !archived && !claimed && <ArchivePanel host={host} onArchived={() => setFocusAfter('banner')} />}
          {canDelete && !claimed && <DeleteHostPanel host={host} />}
        </div>
      </div>
    </div>
  );
}

function DeleteHostPanel({ host }: { host: HostDetail }) {
  const [open, setOpen] = useState(false);
  const del = useDeleteHost();
  const toast = useToast();
  const navigate = useNavigate();
  const [ns] = useNamespace();
  const accounts = useAccounts(host.namespace);
  // An account whose new servers meshi takes knows each server that it ever had: none is new again.
  const remembers = takesNewServers(accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account));
  // Back where the host was listed: an archived host in the archive.
  const back = host.phase === 'Archived' ? withNamespace('/archive', ns) : hostsListPath();
  // As the API: a held host stays, and so does one whose operation of
  // several steps is under way (its cleanup needs the host).
  const op = host.lastOperation;
  const label = op ? (ACTION_LABEL[op.action] ?? op.action) : '';
  // A cleanup cannot be cancelled: then only waiting helps.
  const busy = stepsActive(op) && op
    ? op.cleanup
      ? `${label} is cleaning up; wait for its cleanup to end`
      : `${label} is under way in steps: cancel it and wait for its cleanup, or wait for it to end`
    : undefined;
  const held = heldRefusal(host);
  const disabledReason = held ?? busy;
  return (
    <Panel title="Remove from inventory" className="border-rose-200 dark:border-rose-900/60">
      <p className="text-sm text-muted">
        Deletes this host from meshi&apos;s inventory{host.phase === 'Archived' ? ' and the archive' : ''}, with its
        history. The server at the provider is not touched: if the account still lists it, the next sync brings it back
        as a new host, Pending.{host.phase !== 'Archived' && ' To keep its record, archive it instead.'}
      </p>
      {host.acquisition.arrival === 'Before' && !remembers && (
        <p className="mt-2 text-sm text-muted" data-testid="delete-forgets">
          meshi forgets with it that a person looks at this server first: it may log in to the new host by itself. To keep meshi
          out, {host.phase === 'Archived' ? 'leave it in the archive' : 'leave the server alone or archive it'} instead.
        </p>
      )}
      {newServerComes(host) && (
        <p className="mt-2 text-sm text-muted" data-testid="delete-new-server">
          The server is a new one that meshi moves to the rescue system by itself. The new host is not: it waits for you.
        </p>
      )}
      {mayBeInRescue(host) && (
        <p className="mt-2 text-sm text-muted" data-testid="delete-waits">
          {rescueUnknown(host)
            ? 'The server may be in the rescue system, and meshi forgets that.'
            : 'The server stays in the rescue system, and meshi forgets that it is there.'}{' '}
          Start it from its disks first if its old system is to run.
        </p>
      )}
      <Button
        className="mt-3"
        size="sm"
        variant="danger"
        icon={<Trash2 className="size-3.5" />}
        onClick={() => setOpen(true)}
        disabled={disabledReason !== undefined}
        title={disabledReason}
      >
        Delete from inventory
      </Button>
      {disabledReason && <p className="mt-2 text-xs break-words text-muted">{disabledReason}.</p>}
      <ConfirmDialog
        open={open}
        onClose={() => setOpen(false)}
        busy={del.isPending}
        danger
        title={`Delete ${hostTitle(host)} from the inventory?`}
        confirmLabel="Delete"
        typeToConfirm={host.name}
        typeToConfirmWhat="the host's object name"
        onConfirm={() =>
          del.mutate(host, {
            onSuccess: () => {
              toast.success('Host deleted from the inventory', hostTitle(host));
              void navigate(back);
            },
            onError: (err) => {
              setOpen(false);
              toast.error(
                'Could not delete the host',
                err instanceof ApiError && err.status === 409 && / is claimed by /.test(errorMessage(err))
                  ? `${errorMessage(err)} (a claimed host stays)`
                  : errorMessage(err),
              );
            },
          })
        }
      >
        <p>The server itself is not affected. If account {host.account} still lists it, the next sync adds it again.</p>
      </ConfirmDialog>
    </Panel>
  );
}

function HostSkeleton() {
  return (
    <div className="space-y-4" aria-busy="true" aria-label="Loading the host">
      <Skeleton className="h-3 w-48" />
      <Card className="space-y-2 px-5 py-4">
        <Skeleton className="h-6 w-72" />
        <Skeleton className="h-3 w-96" />
      </Card>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-3">
        <Card className="h-64 lg:col-span-2">
          <span className="sr-only">Loading</span>
        </Card>
        <Card className="h-64" />
      </div>
    </div>
  );
}
