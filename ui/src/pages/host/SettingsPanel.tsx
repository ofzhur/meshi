// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId, useState } from 'react';
import { errorMessage } from '../../api/client';
import { usePatchHost } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Switch, Textarea } from '../../components/ui/form';
import { Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { endsNewServer } from '../../lib/newServers';

/** Maintenance and the operators' description of a host. */
export function SettingsPanel({ host, readOnly }: { host: HostDetail; readOnly: boolean }) {
  const id = useId();
  const toast = useToast();
  const maintenance = usePatchHost();
  const description = usePatchHost();
  const [text, setText] = useState(host.description);
  const [seen, setSeen] = useState(host.description);
  if (host.description !== seen) {
    // The host changed elsewhere: follow unless the user is editing.
    setSeen(host.description);
    if (text === seen) setText(host.description);
  }
  const dirty = text !== host.description;
  const archived = host.phase === 'Archived';

  return (
    <Panel title="Operations" data-testid="settings-panel">
      <div className="flex items-start justify-between gap-4">
        <div>
          <label htmlFor={`${id}-maint`} className="text-sm font-medium">
            Maintenance
          </label>
          <p id={`${id}-maint-help`} className="text-xs text-muted">
            {archived
              ? 'Does not apply to an archived host.'
              : ['A host in maintenance is not given to clusters.', readOnly || host.maintenance ? '' : endsNewServer(host, 'maintenance')].filter(Boolean).join(' ')}
          </p>
        </div>
        <Switch
          id={`${id}-maint`}
          checked={host.maintenance}
          disabled={readOnly || archived || maintenance.isPending}
          aria-describedby={`${id}-maint-help`}
          onChange={(checked) =>
            maintenance.mutate(
              { host, patch: { maintenance: checked } },
              {
                onSuccess: () => toast.success(checked ? 'Maintenance on' : 'Maintenance off', hostTitle(host)),
                onError: (err) => toast.error('Could not change maintenance', errorMessage(err)),
              },
            )
          }
        />
      </div>
      <div className="mt-4">
        <label htmlFor={`${id}-desc`} className="text-sm font-medium">
          Description
        </label>
        <Textarea
          id={`${id}-desc`}
          className="mt-1"
          rows={3}
          placeholder={readOnly ? 'No description' : 'Notes for operators: what runs here, what was replaced…'}
          readOnly={readOnly}
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
        {dirty && !readOnly && (
          <div className="mt-2 flex justify-end gap-2">
            <Button size="sm" variant="ghost" onClick={() => setText(host.description)} disabled={description.isPending}>
              Cancel
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={description.isPending}
              onClick={() =>
                description.mutate(
                  { host, patch: { description: text } },
                  {
                    onSuccess: () => toast.success('Description saved', hostTitle(host)),
                    onError: (err) => toast.error('Could not save the description', errorMessage(err)),
                  },
                )
              }
            >
              Save description
            </Button>
          </div>
        )}
      </div>
    </Panel>
  );
}
