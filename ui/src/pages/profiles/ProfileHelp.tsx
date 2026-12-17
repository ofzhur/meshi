// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { ReactNode } from 'react';
import { PROFILE_DOCS } from '../../lib/profiles';

const FIELDS: [field: string, help: ReactNode][] = [
  ['os', <>The system to install, such as <C>debian-13</C>: the OS of a published profile.</>],
  [
    'disks',
    <>
      A layout of the storage by its name (<C>lvm-linear</C>, <C>lvm-raid1</C>, <C>zfs</C>), or one of your own with its{' '}
      <C>parts</C>.
    </>,
  ],
  [
    'users',
    <>
      Users of the storage by name (<C>ump</C>, the administrator of the published profiles), or your own with their{' '}
      <C>name</C>, <C>sudo</C> and <C>keys</C>. A key is <C>ump</C>, the SSH key of the host&apos;s account, or a whole
      public key line.
    </>,
  ],
  [
    'userdata',
    <>
      Scripts that run as root in the new system before its first boot, by name or as a <C>name</C> and a <C>script</C>. No
      passwords or tokens: everyone who reads the inventory reads them.
    </>,
  ],
  ['firewall', <>What the server lets in: a firewall by name (<C>default</C>, <C>web</C>), or <C>{'{policy: drop, allow: [icmp, ssh, tcp/443]}'}</C>.</>],
  ['network', <><C>rename: true</C> names the interfaces ext01, int01 and so on. meshi sets up no <C>private</C> networks.</>],
];

/** The fields of a profile that matter, above its YAML. */
export function ProfileHelp() {
  return (
    <section aria-label="Help with the fields" className="rounded-lg border border-border bg-surface-2/40 px-3 py-2 text-xs">
      <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
        {FIELDS.map(([field, help]) => (
          <div key={field} className="contents">
            <dt className="font-mono font-medium">{field}</dt>
            <dd className="text-muted">{help}</dd>
          </div>
        ))}
      </dl>
      <p className="mt-2 text-muted">
        Every field is in{' '}
        <a href={PROFILE_DOCS} target="_blank" rel="noreferrer" className="font-medium text-accent-text hover:underline">
          ump&apos;s description of profiles
        </a>
        .
      </p>
    </section>
  );
}

function C({ children }: { children: ReactNode }) {
  return <code className="font-mono text-fg">{children}</code>;
}
