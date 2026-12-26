// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, TriangleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { usePatchAccount, useProviderTypes } from '../../api/queries';
import type { Account, AccountInspection, AccountPatch } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { KeyValueEditor, type KeyValueRow } from '../../components/KeyValueEditor';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Textarea } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { compactGoDuration, formatGoDuration } from '../../lib/format';
import { useMultiNamespace } from '../../lib/namespace';
import { providerLabel } from '../../lib/providers';
import { ispLacks, takesNewServers } from '../../lib/rescueSetting';
import {
  acquisitionFormOf,
  acquisitionPatch,
  checkInspection,
  checkInterval,
  checkRescue,
  inspectionFormOf,
  inspectionInput,
  labelsFromRows,
  passwordGoesOut,
  rescueLacks,
  rowsFromMap,
  withKey,
  type AcquisitionForm,
  type InspectionForm,
} from './accountForm';
import { CredentialFields, InspectionFields, RadioRow } from './fields';
import { changesKey, givesKey, keyChangeFailed, useOldKeyServers } from './oldKeyServers';
import { OldKeyWarning } from './OldKeyWarning';
import { RescueFields } from './RescueFields';
import { SSHKeyBlock } from './SSHKey';

type InspectionMode = 'keep' | 'change' | 'remove';

/** How the account logs in now, never the password: "root@:22 with the key in robot-main-ssh and a password". */
function inspectionSummary(i: AccountInspection): string {
  const ways = [i.sshKeySecret ? `the key in ${i.sshKeySecret}` : '', i.passwordSet ? 'a password' : ''].filter(Boolean);
  const newKey = i.passwordToNewHostKey && i.passwordSet ? ', the password also to new host keys' : '';
  return `${i.user}@:${i.port} with ${ways.join(' and ') || 'no key or password'}${newKey}${i.auto ? ', automatic' : ''}`;
}

function sameMap(a: Record<string, string>, b: Record<string, string>): boolean {
  const ka = Object.keys(a);
  return ka.length === Object.keys(b).length && ka.every((k) => a[k] === b[k]);
}

/**
 * Edits an account. The account may change while the dialog is open (a
 * new SSH key): what it shows follows, the form keeps what was entered.
 * With at it opens at the checkbox that has servers wait in the rescue system,
 * or at the one that trusts a rescue system's first host key; ticking it stays
 * with the person, who reads what stands beside it.
 */
export function EditAccountDialog({
  account,
  at,
  onClose,
}: {
  account: Account | null;
  at?: 'rescue' | 'trust' | undefined;
  onClose: () => void;
}) {
  if (!account) return null;
  return <EditAccount account={account} at={at} onClose={onClose} />;
}

function EditAccount({ account, at, onClose }: { account: Account; at: 'rescue' | 'trust' | undefined; onClose: () => void }) {
  const id = useId();
  const toast = useToast();
  const { can } = useAuth();
  const multi = useMultiNamespace();
  const types = useProviderTypes();
  const patch = usePatchAccount();
  const type = types.data?.find((t) => t.name === account.type);
  const managedSecret = account.credentialsSecret === `${account.name}-credentials`;

  const [description, setDescription] = useState(account.description);
  // The stored interval as the user would write it ("15m", not "15m0s");
  // it is sent only when the user changes it.
  const shownInterval = compactGoDuration(account.syncInterval);
  const [syncInterval, setSyncInterval] = useState(shownInterval);
  const [labels, setLabels] = useState<KeyValueRow[]>(() => rowsFromMap(account.hostLabels));
  const [rotate, setRotate] = useState(false);
  const [credentials, setCredentials] = useState<Record<string, string>>({});
  const [inspMode, setInspMode] = useState<InspectionMode>('keep');
  const [insp, setInsp] = useState<InspectionForm>(() => inspectionFormOf(account.inspection));
  const acquires = account.acquisition?.enabled ?? false;
  const [acquisition, setAcquisition] = useState<AcquisitionForm>(() => acquisitionFormOf(account));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [general, setGeneral] = useState<string | null>(null);

  // The account's key and password once this is saved.
  const keyAfter = inspMode === 'change' ? withKey(insp) : inspMode === 'keep' && Boolean(account.inspection?.sshKeySecret);
  const goesOut =
    inspMode === 'change'
      ? passwordGoesOut(insp)
      : inspMode === 'keep' && account.inspection !== null && account.inspection.passwordSet && account.inspection.passwordToNewHostKey;
  const isp = ispLacks(account);
  const nextInspection = inspMode === 'keep' ? undefined : inspMode === 'remove' ? null : inspectionInput(insp);
  const otherKey = changesKey(account, nextInspection);
  const oldKeyServers = useOldKeyServers(account, otherKey);

  const buildPatch = (): { patch: AccountPatch; problems: Record<string, string> } => {
    const p: AccountPatch = {};
    const problems: Record<string, string> = {};
    // Only a description the user changed: a stored one may have white
    // space around it (a YAML block scalar ends in a line break).
    if (description !== account.description && description.trim() !== account.description) p.description = description.trim();
    if (syncInterval.trim() !== shownInterval) {
      const problem = checkInterval(syncInterval.trim());
      if (problem) problems.syncInterval = problem;
      p.syncInterval = syncInterval.trim();
    }
    const { labels: map, errors: rowErrors } = labelsFromRows(labels);
    const labelProblem = rowErrors.find(Boolean);
    if (labelProblem) problems.hostLabels = labelProblem;
    if (!sameMap(map, account.hostLabels)) p.hostLabels = map;
    if (rotate) {
      const creds: Record<string, string> = {};
      for (const f of type?.fields ?? []) {
        const v = (credentials[f.key] ?? '').trim();
        if (v) creds[f.key] = v;
        else if (f.required) problems[`credentials.${f.key}`] = 'is required';
      }
      p.credentials = creds;
    }
    if (nextInspection !== undefined) p.inspection = nextInspection;
    if (inspMode === 'change') Object.assign(problems, checkInspection(insp));
    Object.assign(problems, checkRescue(acquisition, rescueLacks(isp, keyAfter)));
    Object.assign(p, acquisitionPatch(acquisition, account, nextInspection, keyAfter));
    // Only for servers that the dialog shows: whoever saves read of them.
    if (otherKey && oldKeyServers.there.length > 0) p.force = true;
    return { patch: p, problems };
  };

  // A save that deletes or replaces the key meshi made: servers that hold
  // its public half no longer let meshi in by key.
  const dropsGeneratedKey =
    Boolean(account.ssh?.generated) &&
    (inspMode === 'remove' || (inspMode === 'change' && ['paste', 'existing', 'none'].includes(insp.keyMode)));

  const submit = () => {
    const { patch: body, problems } = buildPatch();
    setErrors(problems);
    setGeneral(null);
    if (Object.keys(problems).length > 0) return;
    if (Object.keys(body).length === 0) {
      onClose();
      return;
    }
    patch.mutate(
      { account, patch: body },
      {
        onSuccess: () => {
          toast.success('Account saved', multi ? `${account.namespace}/${account.name}` : account.name);
          onClose();
        },
        onError: (err) => {
          if (err instanceof ApiError && err.status === 422 && Object.keys(err.fieldErrors).length > 0) {
            setErrors(err.fieldErrors);
            setGeneral('Some settings were not accepted; see the fields below.');
          } else {
            setGeneral(otherKey ? keyChangeFailed(err, oldKeyServers) : errorMessage(err));
          }
        },
      },
    );
  };

  return (
    <Dialog
      open
      onClose={onClose}
      busy={patch.isPending}
      title={`Edit ${account.name}`}
      description={multi ? `${providerLabel(account.type)} · ${account.namespace}` : providerLabel(account.type)}
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose} disabled={patch.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={patch.isPending}>
            Save
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {general && (
          <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            {general}
          </p>
        )}
        <Field id={`${id}-desc`} label="Description" error={errors.description}>
          <Textarea {...fieldAria(`${id}-desc`, errors.description)} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <Field
          id={`${id}-interval`}
          label="Sync interval"
          error={errors.syncInterval}
          help={`Now ${formatGoDuration(account.syncInterval)}. At least 1m; empty: the manager's default.`}
        >
          <Input {...fieldAria(`${id}-interval`, errors.syncInterval, true)} mono className="w-40" value={syncInterval} onChange={(e) => setSyncInterval(e.target.value)} />
        </Field>
        <div>
          <p className="mb-1 text-xs font-medium">Host labels</p>
          <p className="mb-2 text-xs text-muted">Replace the labels the account puts on its hosts.</p>
          <KeyValueEditor
            label="Host label"
            rows={labels}
            onChange={setLabels}
            errors={errors.hostLabels ? labelsFromRows(labels).errors : undefined}
          />
          {errors.hostLabels && <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{errors.hostLabels}</p>}
        </div>

        <section aria-label="Credentials" className="grid gap-3 rounded-lg border border-border p-3">
          <label className="flex cursor-pointer items-start gap-2 text-sm">
            <Checkbox checked={rotate} onChange={(e) => setRotate(e.target.checked)} disabled={!managedSecret} className="mt-0.5" />
            <span>
              <span className="font-medium">Rotate credentials</span>
              <span className="block text-xs text-muted">
                {managedSecret ? (
                  <>
                    Replaces the data of the Secret <span className="font-mono">{account.credentialsSecret}</span>, or makes it again when it is gone.
                    {acquires &&
                      (takesNewServers(account)
                        ? ' Servers that only the new credentials list are not new ones: each waits until somebody looks at it.'
                        : ' Servers that only the new credentials list count as new: meshi logs in to them by itself.')}
                  </>
                ) : (
                  <>
                    The account reads the Secret <span className="font-mono">{account.credentialsSecret}</span>; change that
                    Secret instead.
                  </>
                )}
              </span>
            </span>
          </label>
          {errors.credentials && <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">{errors.credentials}</p>}
          {rotate && type && (
            <CredentialFields fields={type.fields} values={credentials} onChange={setCredentials} errors={errors} idPrefix={id} rotate />
          )}
        </section>

        <section aria-label="SSH inspection" className="grid min-w-0 gap-3 rounded-lg border border-border p-3">
          <p className="text-sm font-medium">SSH inspection</p>
          <p className="-mt-2 text-xs text-muted" data-testid="inspection-now">
            {account.inspection ? `Now: ${inspectionSummary(account.inspection)}.` : 'Not set up.'}
          </p>
          <SSHKeyBlock
            account={account}
            canWrite
            inDialog
            // The public key's one line is cut, not the texts below it.
            className="min-w-0"
            onNewKey={(acct) =>
              // The account has a key now: "No key" would take it away, and
              // the box for the ISP shows what is saved for it.
              setInsp((f) =>
                f.keySaved
                  ? f
                  : {
                      ...f,
                      keySaved: true,
                      keyMode: f.keyMode === 'none' ? 'keep' : f.keyMode,
                      registerKey: acct.inspection?.registerKey ?? false,
                    },
              )
            }
            // Saving a change must not turn it off again.
            onKept={() => setInsp((f) => ({ ...f, registerKey: true }))}
          />
          <RadioRow
            name={`${id}-insp`}
            label="SSH inspection"
            value={inspMode}
            onChange={setInspMode}
            options={[
              { value: 'keep', label: account.inspection ? 'Keep' : 'Leave off' },
              { value: 'change', label: account.inspection ? 'Change' : 'Set up' },
              ...(account.inspection ? [{ value: 'remove' as const, label: 'Remove' }] : []),
            ]}
          />
          {inspMode === 'change' && (
            <InspectionFields
              provider={account.type}
              value={insp}
              onChange={setInsp}
              errors={errors}
              showToggle={false}
              acquires={acquires}
            />
          )}
          {inspMode === 'remove' && (
            <p className="text-xs text-muted">
              The inspection settings go; the key and password Secrets meshi made for the account are deleted.
            </p>
          )}
          {dropsGeneratedKey && (
            <p
              data-testid="generated-key-warning"
              className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
            >
              <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              <span>
                The key meshi made is deleted or replaced when you save. Servers that hold it no longer let meshi in by key.
              </span>
            </p>
          )}
          <OldKeyWarning servers={oldKeyServers} given={givesKey(nextInspection)} />
        </section>

        <section aria-label="Acquisition" className="rounded-lg border border-border p-3">
          <RescueFields
            provider={account.type}
            value={acquisition}
            onChange={setAcquisition}
            account={account}
            isp={isp}
            withKey={keyAfter}
            hasSSH={inspMode === 'change' || (inspMode === 'keep' && account.inspection !== null)}
            passwordGoesOut={goesOut}
            mayInstall={can('hosts.install', account.namespace)}
            at={at}
            errors={errors}
          />
        </section>
      </div>
    </Dialog>
  );
}
