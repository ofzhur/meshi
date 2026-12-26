// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { endsNewServer } from '../../lib/newServers';
import { checkPTRName, firstAddress, isCloudDefaultPTR, ptrOf, sameName } from '../../lib/rdns';

/**
 * Sets the reverse DNS entry of one of a host's addresses at the ISP, or
 * removes it: the operation set-rdns, which needs hosts.update besides
 * hosts.operate. address is the entry's address; null asks for one of
 * the host's IPv6 prefix. name fills in the name to set; the entry's own
 * by default.
 */
export function ReverseDNSDialog({
  host,
  address,
  name: initial,
  onClose,
}: {
  host: HostDetail;
  address: string | null;
  name?: string;
  onClose: () => void;
}) {
  const id = useId();
  const toast = useToast();
  const action = useHostAction();
  const entry = address ? ptrOf(host, address) : undefined;
  const [ip, setIP] = useState(address ?? firstAddress(host.ipv6));
  const [name, setName] = useState(initial ?? entry?.name ?? '');
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [general, setGeneral] = useState<string | null>(null);
  // Hetzner Cloud gives an IPv4 address its default name back when its
  // entry is removed; an IPv6 address's entry is simply gone.
  const cloudIPv4 = host.provider === 'hetzner-cloud' && address !== null && !address.includes(':');
  // Removing an entry that has the default name already changes nothing.
  const removable = !!entry?.name && !(cloudIPv4 && address !== null && isCloudDefaultPTR(address, entry.name));

  const send = (value: string, done: string) => {
    setGeneral(null);
    action.mutate(
      { host, action: 'set-rdns', params: { ip: ip.trim(), name: value } },
      {
        onSuccess: () => {
          toast.success(done, `${hostTitle(host)}: the operation runs in the background.`);
          onClose();
        },
        onError: (err) => {
          const fields = err instanceof ApiError && err.status === 422 ? err.fieldErrors : {};
          // With a fixed address there is no Address field to show its problem at.
          const shown = address ? ['params.name'] : ['params.ip', 'params.name'];
          const known = Object.fromEntries(Object.entries(fields).filter(([k]) => shown.includes(k)));
          const ipProblem = address ? fields['params.ip'] : undefined;
          setErrors(known);
          if (ipProblem) {
            setGeneral(ipProblem);
          } else if (Object.keys(known).length > 0) {
            setGeneral('The entry was not accepted; see the fields below.');
          } else {
            setGeneral(errorMessage(err));
          }
        },
      },
    );
  };

  const submit = () => {
    const problems: Record<string, string> = {};
    if (!ip.trim()) problems['params.ip'] = 'Enter an address of the IPv6 prefix';
    const checked = checkPTRName(name);
    if ('problem' in checked) problems['params.name'] = checked.problem;
    setErrors(problems);
    if (Object.keys(problems).length > 0 || 'problem' in checked) return;
    if (entry && sameName(entry.name, checked.name)) {
      onClose();
      return;
    }
    send(checked.name, 'Reverse DNS change requested');
  };

  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={action.isPending}
      title={address ? `Reverse DNS of ${address}` : `A reverse DNS entry in ${host.ipv6}`}
      description={['The name the address points to (its PTR record), as the ISP keeps it. meshi changes it as an operation of the host.', endsNewServer(host, 'set-rdns')]
        .filter(Boolean)
        .join(' ')}
      onSubmit={submit}
      footer={
        <>
          {removable && (
            <Button
              variant="ghost"
              className="mr-auto"
              disabled={action.isPending}
              title={cloudIPv4 ? 'Hetzner Cloud then gives the address its default name' : undefined}
              onClick={() => send('', 'Reverse DNS removal requested')}
            >
              Remove the entry
            </Button>
          )}
          <Button onClick={onClose} disabled={action.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={action.isPending}>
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
        {address ? (
          <p className="text-xs text-muted">
            Address <span className="font-mono text-fg">{address}</span>
          </p>
        ) : (
          <Field id={`${id}-ip`} label="Address" error={errors['params.ip']} help={`An address of ${host.ipv6}.`}>
            <Input
              {...fieldAria(`${id}-ip`, errors['params.ip'], true)}
              mono
              autoComplete="off"
              spellCheck={false}
              value={ip}
              onChange={(e) => setIP(e.target.value)}
            />
          </Field>
        )}
        <Field
          id={`${id}-name`}
          label="Name"
          error={errors['params.name']}
          help="A fully qualified host name, such as mail.example.com. Mail servers also check that the name points back to the address."
        >
          <Input
            {...fieldAria(`${id}-name`, errors['params.name'], true)}
            mono
            autoComplete="off"
            spellCheck={false}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </Field>
        {cloudIPv4 && removable && (
          <p className="text-xs text-muted">Removing the entry of an IPv4 address gives it Hetzner Cloud&apos;s default name again.</p>
        )}
        {cloudIPv4 && entry?.name && !removable && (
          <p className="text-xs text-muted">This is Hetzner Cloud&apos;s default name for the address: there is no entry of its own to remove.</p>
        )}
      </div>
    </Dialog>
  );
}
