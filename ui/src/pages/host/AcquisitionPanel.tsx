// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { BadgeCheck, KeyRound, ShieldCheck } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { AcquisitionCheck, AcquisitionRecord, AcquisitionState, Hardware, HostDetail } from '../../api/types';
import { Mascot } from '../../components/Mascot';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { DefinitionList, Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import {
  ACQUISITION_LABEL,
  ACQUISITION_TONE,
  acquisitionLabel,
  CHECK_RESULT,
  checkLabel,
  isAcceptable,
  mayBeRuledOut,
} from '../../lib/acquisition';
import { formatMemory, summarizeDisks } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { LOGIN_HELP, LOGIN_MISSING, loginProblem } from '../../lib/login';
import { busyProblem } from '../../lib/power';
import { ACTION_HELP, ACTION_LABEL, isOperationActive } from '../../lib/status';
import { rescueRequired } from '../../lib/waiting';
import { AcceptDialog } from './AcceptDialog';
import { LoginDialog } from './LoginDialog';

/** What a host needs before it is Available that waits, or is ruled out; where its account requires the rescue system, required, being taken is not enough. */
function untilTaken(required: boolean): string {
  return `until an acquisition finds it in order or someone accepts it${required ? ', and its server waits in the rescue system' : ''}`;
}

/** What each state means for the host, and what helps. */
const stateHelp = (required: boolean): Record<AcquisitionState, string> => ({
  waiting: `The host does not become Available ${untilTaken(required)}.`,
  inProgress: 'Benihime is logged in over SSH, reads the hardware, checks the disks and looks at what is on them. This takes up to four minutes.',
  failed: 'A failed acquisition says nothing about the server. meshi tries again by itself an hour later; Acquire tries now.',
  ruledOut: `The host does not become Available ${untilTaken(required)}. meshi does not try again by itself.`,
  acquired: 'The last acquisition found nothing wrong with the host.',
  overridden: 'Someone took the host as it is.',
  grandfathered: "The host was Available when the account's acquisition was turned on: it counts as acquired.",
  notRequired: "The account's acquisition is off: its hosts are Available once their details were read.",
});

/** The same where meshi does nothing by itself, as the server was there before. */
const beforeHelp = (required: boolean): Partial<Record<AcquisitionState, string>> => ({
  waiting: `meshi logs in to it only when somebody asks. The host does not become Available ${untilTaken(required)}.`,
  failed: 'A failed acquisition says nothing about the server. meshi does not try again by itself; Acquire does.',
});

/** What inProgress means for an acquisition through the rescue system. */
const RESCUE_HELP =
  "meshi restarts the server into the ISP's rescue system, where Benihime reads the hardware, checks the disks and looks at what is on them. Then the server starts from its disks again, or stays there, as it was asked for. This takes several minutes, and up to 15 more where its system is slow to shut down.";

const RESULT_LABEL: Record<AcquisitionRecord['result'], string> = {
  Acquired: 'acquired',
  RuledOut: 'ruled out',
  Failed: 'failed',
  '': '',
};

/**
 * Where a host's acquisition is, what the last one found, and for those
 * who may ask for them Acquire, Enter login… and Accept…: canOperate is
 * hosts.operate in the host's namespace, canUpdate hosts.update, which a
 * login needs, and accept needs too.
 */
export function AcquisitionPanel({ host, canOperate, canUpdate }: { host: HostDetail; canOperate: boolean; canUpdate: boolean }) {
  const { state, message, arrival } = host.acquisition;
  const record = host.acquisitionRecord;
  const known: AcquisitionState = state || 'notRequired';
  const required = rescueRequired(host);
  const help = (arrival === 'Before' && beforeHelp(required)[known]) || stateHelp(required)[known];
  const running = state === 'inProgress';
  const op = host.lastOperation;
  const throughRescue = running && op?.action === 'acquire-rescue' && isOperationActive(op.state);
  return (
    <Panel
      title="Acquisition"
      data-testid="acquisition-panel"
      actions={
        <Badge tone={ACQUISITION_TONE[known] ?? 'neutral'} dot data-testid="acquisition-state">
          {acquisitionLabel(known)}
        </Badge>
      }
    >
      <div className="space-y-5">
        <div className="flex items-center gap-4" role={running ? 'status' : undefined}>
          {running && <Mascot mood="inspecting" />}
          <div className="min-w-0 text-sm">
            {/* What the help says of an account without acquisition is all there is to say. */}
            {message && known !== 'notRequired' && !running && (
              <p className="break-words" data-testid="acquisition-message">
                {message}
              </p>
            )}
            <p className="text-muted">{throughRescue ? RESCUE_HELP : help}</p>
          </div>
        </div>
        {record && <Decisions record={record} />}
        <Comparison expected={record?.expected ?? null} found={host.hardware?.source === 'ssh' ? host.hardware : null} />
        {record && record.checks.length > 0 && <Checks checks={record.checks} />}
        <AcquisitionActions host={host} canOperate={canOperate} canUpdate={canUpdate} />
      </div>
    </Panel>
  );
}

/** How the last acquisition went, and what people and the account's setting decided about the host. */
function Decisions({ record }: { record: AcquisitionRecord }) {
  const items: { label: string; value: ReactNode }[] = [];
  if (record.result) {
    items.push({
      label: 'Last acquisition',
      value: (
        <span data-testid="last-acquisition">
          {RESULT_LABEL[record.result]} <RelativeTime time={record.at} />
          {record.via === 'rescue' && ', through the rescue system'}
          {record.by && `, asked by ${record.by}`}
          {record.message && <span className="block text-xs break-words text-muted">{record.message}</span>}
        </span>
      ),
    });
  }
  if (record.acquiredAt && record.result !== 'Acquired') {
    items.push({ label: 'Last in order', value: <RelativeTime time={record.acquiredAt} /> });
  }
  if (record.grandfatheredAt) {
    items.push({
      label: 'Available before',
      value: (
        <span data-testid="acquisition-grandfathered">
          when the account&apos;s acquisition was turned on, <RelativeTime time={record.grandfatheredAt} />
        </span>
      ),
    });
  }
  if (record.override) {
    const o = record.override;
    items.push({
      label: 'Accepted',
      value: (
        <span data-testid="acquisition-override">
          by {o.by || 'unknown'} <RelativeTime time={o.at} />
          {o.note && <span className="block text-xs break-words text-muted">{o.note}</span>}
        </span>
      ),
    });
  }
  return items.length > 0 ? <DefinitionList items={items} /> : null;
}

/** The hardware the provider names against what a login found on the server. */
function Comparison({ expected, found }: { expected: Hardware | null; found: Hardware | null }) {
  if (!expected) return null;
  const rows = [
    { label: 'Memory', expected: formatMemory(expected.memoryBytes), found: found ? formatMemory(found.memoryBytes) : null },
    { label: 'Disks', expected: summarizeDisks(expected.disks), found: found ? summarizeDisks(found.disks) : null },
  ];
  return (
    <Table label="Expected and found hardware" head={['', 'The provider says', 'The server has']}>
      {rows.map((r) => (
        <tr key={r.label} className="border-t border-border">
          <th scope="row" className="px-3 py-1.5 text-left font-normal text-muted">
            {r.label}
          </th>
          <td className="px-3 py-1.5 tabular">{r.expected}</td>
          <td className="px-3 py-1.5 tabular">{r.found ?? <span className="text-subtle">not read over SSH yet</span>}</td>
        </tr>
      ))}
    </Table>
  );
}

/** The checks of the last acquisition that logged in. */
function Checks({ checks }: { checks: AcquisitionCheck[] }) {
  return (
    <Table label="Checks" head={['Check', 'Result', 'What it found']}>
      {checks.map((c) => {
        const r = CHECK_RESULT[c.result] ?? { label: c.result, tone: 'neutral' as const };
        return (
          <tr key={c.name} className="border-t border-border align-top" data-testid="acquisition-check" data-check={c.name}>
            <td className="px-3 py-1.5">{checkLabel(c.name)}</td>
            <td className="px-3 py-1.5">
              <Badge tone={r.tone} dot>
                {r.label}
              </Badge>
            </td>
            <td className="px-3 py-1.5 break-words text-muted">{c.message || '—'}</td>
          </tr>
        );
      })}
    </Table>
  );
}

function Table({ label, head, children }: { label: string; head: string[]; children: ReactNode }) {
  return (
    <div className="overflow-x-auto rounded-lg border border-border">
      <table className="w-full text-sm" aria-label={label}>
        <thead className="bg-surface-2/50 text-left text-xs text-muted">
          <tr>
            {head.map((h, i) =>
              h ? (
                <th key={i} scope="col" className="px-3 py-1.5 font-medium">
                  {h}
                </th>
              ) : (
                <td key={i} />
              ),
            )}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

/**
 * Acquire, the server's own login for a host that meshi could not log in
 * to yet, and Accept…, and what an acquire may do to a host that is
 * Available.
 */
function AcquisitionActions({ host, canOperate, canUpdate }: { host: HostDetail; canOperate: boolean; canUpdate: boolean }) {
  const toast = useToast();
  const acquire = useHostAction();
  const [accepting, setAccepting] = useState(false);
  const [entering, setEntering] = useState(false);
  const { state } = host.acquisition;
  const archived = host.phase === 'Archived';
  const canAcquire = canOperate && !archived && host.inspectionConfigured;
  const canAccept = canOperate && canUpdate && !archived && isAcceptable(state);
  const canLogin = canUpdate && !archived && (state === 'waiting' || state === 'failed');
  const loginReason = canLogin ? loginProblem(host) : null;
  // A dialog stays, whatever becomes of the host's acquisition meanwhile:
  // somebody types in it.
  if (!canAcquire && !canAccept && !canLogin && !accepting && !entering) return null;
  const busyReason = busyProblem(host);
  const mayRuleOut = canAcquire && mayBeRuledOut(state);
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Acquisition actions">
        {canAcquire && (
          <Button
            size="sm"
            icon={<ShieldCheck className="size-3.5" />}
            disabled={Boolean(busyReason) || acquire.isPending}
            loading={acquire.isPending}
            title={busyReason ?? ACTION_HELP.acquire}
            onClick={() =>
              acquire.mutate(
                { host, action: 'acquire' },
                {
                  onSuccess: () => toast.success('Acquire requested', `${hostTitle(host)}: the operation runs in the background.`),
                  onError: (err) => toast.error('Acquire was refused', errorMessage(err)),
                },
              )
            }
          >
            {ACTION_LABEL.acquire}
          </Button>
        )}
        {canLogin && (
          <Button
            size="sm"
            icon={<KeyRound className="size-3.5" />}
            disabled={loginReason !== null}
            title={loginReason ?? LOGIN_HELP}
            onClick={() => setEntering(true)}
          >
            Enter login…
          </Button>
        )}
        {canAccept && (
          <Button
            size="sm"
            icon={<BadgeCheck className="size-3.5" />}
            disabled={Boolean(busyReason)}
            title={busyReason ?? ACTION_HELP.accept}
            onClick={() => setAccepting(true)}
          >
            Accept…
          </Button>
        )}
      </div>
      {loginReason === LOGIN_MISSING && <p className="mt-2 text-xs text-muted">{loginReason}.</p>}
      {mayRuleOut && (
        <p className="mt-2 text-xs text-muted" data-testid="acquire-warning">
          An acquisition that finds something wrong takes the host out: it is {ACQUISITION_LABEL.ruledOut}, and does not become
          Available {untilTaken(rescueRequired(host))}.
        </p>
      )}
      {accepting && <AcceptDialog host={host} onClose={() => setAccepting(false)} />}
      {entering && <LoginDialog host={host} canOperate={canOperate} onClose={() => setEntering(false)} />}
    </div>
  );
}
