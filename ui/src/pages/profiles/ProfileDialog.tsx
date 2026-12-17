// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, CircleCheck, CircleHelp } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useCheckOSProfile, useOSProfileCatalogue, usePublishedProfile, useSaveOSProfile, type ProfileWrite } from '../../api/profiles';
import type { OSProfile } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input, Select, Textarea } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { useMultiNamespace } from '../../lib/namespace';
import { archsText, checkProfileName, profileProblems, withoutName } from '../../lib/profiles';
import { cn } from '../../lib/util';
import { startNamespace, writableNamespaces } from '../accounts/accountForm';
import { ProfileHelp } from './ProfileHelp';

/** The value of the start-from select for no profile at all. */
const EMPTY = '';

/**
 * A new profile of your own: from a published one (from, else the first
 * meshi offers), comments and all, or from nothing.
 */
export function NewProfileDialog({ namespace, from, onClose }: { namespace: string; from: string | null; onClose: () => void }) {
  const id = useId();
  const { info, namespacesWith } = useAuth();
  const multi = useMultiNamespace();
  const grant = namespacesWith('accounts.write');
  const catalogue = useOSProfileCatalogue();
  const profiles = catalogue.data?.profiles ?? [];
  const offered = profiles.filter((p) => p.offered);
  const others = profiles.filter((p) => !p.offered);

  const [name, setName] = useState('');
  const [ns, setNs] = useState(() => startNamespace(namespace, grant, info));
  const [picked, setPicked] = useState<string | null>(from);
  const start = picked ?? offered.find((p) => !p.problem)?.name ?? EMPTY;
  const file = usePublishedProfile(start || null);
  const template = start && file.data ? withoutName(file.data.yaml) : '';
  // The text as changed here, and the start it was changed from; null
  // follows the start.
  const [edited, setEdited] = useState<{ yaml: string; from: string } | null>(null);
  const yaml = edited?.yaml ?? template;

  const pick = (v: string) => {
    setPicked(v);
    if (edited && !edited.yaml.trim()) setEdited(null);
  };
  const reading = catalogue.isPending || (start !== EMPTY && file.isPending);

  return (
    <ProfileForm
      title="New OS profile"
      description="A profile of your own, for the hosts of its namespace."
      saveLabel="Create profile"
      write={{ namespace: ns.trim(), name: name.trim(), yaml, exists: false }}
      dirty={edited !== null && edited.yaml.trim() !== '' && edited.yaml !== template}
      onClose={onClose}
      savedText={(p) => ['OS profile created', `${multi ? `${p.namespace}/` : ''}${p.name}: meshi checks it now.`]}
      check={() => {
        const problems: Record<string, string> = {};
        const bad = checkProfileName(name.trim());
        if (bad) problems.name = bad;
        if (!ns.trim()) problems.namespace = 'is required';
        else if (!grant.all && !grant.names.includes(ns.trim())) {
          problems.namespace = `you may add profiles only in ${grant.names.join(', ')}`;
        }
        return problems;
      }}
      reading={reading ? (start ? `Reading ${start}…` : 'Reading the published profiles…') : null}
      onYAML={(v) => setEdited({ yaml: v, from: edited?.from ?? start })}
    >
      {(errors) => (
        <>
          <div className={cn('grid gap-3', multi && 'sm:grid-cols-[1fr_11rem]')}>
            <Field
              id={`${id}-name`}
              label="Name"
              required
              error={errors.name}
              help="Lower-case, such as debian-13-web; the profile's name in its namespace."
            >
              <Input
                {...fieldAria(`${id}-name`, errors.name, true)}
                data-autofocus
                mono
                autoComplete="off"
                spellCheck={false}
                placeholder="debian-13-web"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            {multi && (
              <Field id={`${id}-ns`} label="Namespace" required error={errors.namespace}>
                <Input
                  {...fieldAria(`${id}-ns`, errors.namespace)}
                  mono
                  list={`${id}-ns-list`}
                  autoComplete="off"
                  value={ns}
                  onChange={(e) => setNs(e.target.value)}
                />
                <datalist id={`${id}-ns-list`}>
                  {writableNamespaces(grant, info).map((n) => (
                    <option key={n} value={n} />
                  ))}
                </datalist>
              </Field>
            )}
          </div>
          <Field
            id={`${id}-start`}
            label="Start from"
            help="The published file with its comments, which say what each field does; its name is left out."
            error={file.error ? `could not read ${start}: ${errorMessage(file.error)}` : file.data?.problem || null}
          >
            <Select
              {...fieldAria(`${id}-start`, file.error ? 'error' : file.data?.problem, true)}
              className="w-full"
              value={start}
              onChange={(e) => pick(e.target.value)}
            >
              {offered.length > 0 && (
                <optgroup label="Published profiles">
                  {offered.map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.name}
                    </option>
                  ))}
                </optgroup>
              )}
              {others.length > 0 && (
                <optgroup label="Other published profiles">
                  {others.map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.name}
                    </option>
                  ))}
                </optgroup>
              )}
              <option value={EMPTY}>an empty profile</option>
            </Select>
          </Field>
          {edited && edited.from !== start && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
            >
              <span>The text below is still the one you changed.</span>
              <Button size="sm" onClick={() => setEdited(null)}>
                Replace it with {start || 'an empty profile'}
              </Button>
            </div>
          )}
        </>
      )}
    </ProfileForm>
  );
}

/** Replaces the YAML of a profile of your own. */
export function EditProfileDialog({ profile: p, onClose }: { profile: OSProfile; onClose: () => void }) {
  const multi = useMultiNamespace();
  const [yaml, setYAML] = useState(p.yaml);
  return (
    <ProfileForm
      title={`Edit OS profile ${p.name}`}
      description={multi ? `In namespace ${p.namespace}.` : undefined}
      saveLabel="Save"
      write={{ namespace: p.namespace, name: p.name, yaml, exists: true }}
      dirty={yaml !== p.yaml}
      onClose={onClose}
      savedText={(s) => ['OS profile saved', `${multi ? `${s.namespace}/` : ''}${s.name}: meshi checks it now.`]}
      onYAML={setYAML}
    />
  );
}

type Errors = Record<string, string>;

/**
 * The YAML of a profile with the help above it, Check and the button that
 * stores it. Check asks for the write without doing it, so it says what
 * ump says, and what the API would refuse, at the same places. A profile
 * that ump refuses for an entry the storage lacks may be stored: meshi
 * checks it again, and shows it as not valid until then.
 */
function ProfileForm({
  title,
  description,
  saveLabel,
  write,
  dirty,
  reading = null,
  check,
  savedText,
  onYAML,
  onClose,
  children,
}: {
  title: string;
  description?: string;
  saveLabel: string;
  write: ProfileWrite;
  /** Closing would lose text. */
  dirty: boolean;
  /** What the text waits for; null for nothing. */
  reading?: string | null;
  /** The problems to say before the API is asked, by field. */
  check?: () => Errors;
  savedText: (p: OSProfile) => [title: string, description: string];
  onYAML: (v: string) => void;
  onClose: () => void;
  children?: (errors: Errors) => ReactNode;
}) {
  const id = useId();
  const multi = useMultiNamespace();
  const toast = useToast();
  const save = useSaveOSProfile();
  const dryRun = useCheckOSProfile();
  // What the last try brought, for the profile as it was then: a change
  // makes it void.
  const [answer, setAnswer] = useState<{ of: string; errors: Errors; general: string | null; checked: OSProfile | null } | null>(null);
  const [leaving, setLeaving] = useState(false);
  const key = JSON.stringify(write);
  const now = answer?.of === key ? answer : null;
  const errors = now?.errors ?? {};
  const busy = save.isPending || dryRun.isPending;

  // The form is longer than the dialog: what the answer says must be seen
  // wherever one has scrolled to.
  const bodyRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (now) bodyRef.current?.querySelector('[data-testid=profile-note], [role=alert]')?.scrollIntoView?.({ block: 'nearest' });
  }, [now]);

  const say = (errs: Errors, general: string | null = null, checked: OSProfile | null = null) => {
    // Without the namespace field, its problem is said above the form.
    const { namespace, ...rest } = errs;
    if (namespace && !multi) setAnswer({ of: key, errors: rest, general: `namespace ${write.namespace}: ${namespace}`, checked });
    else setAnswer({ of: key, errors: errs, general, checked });
  };
  const refused = (err: unknown) => {
    // A new profile's name is in use; one that exists kept changing.
    if (err instanceof ApiError && err.status === 409 && !write.exists) return say({ name: errorMessage(err) });
    const problems = err instanceof ApiError && err.status === 422 ? profileProblems(err) : {};
    const onForm = write.exists ? ['yaml'] : ['name', 'namespace', 'yaml'];
    if (Object.keys(problems).length > 0 && Object.keys(problems).every((k) => onForm.includes(k))) say(problems);
    else say({}, errorMessage(err));
  };
  /** Whether the API may be asked; says the problems that are known without it. */
  const ready = () => {
    const problems = check?.() ?? {};
    if (!write.yaml.trim()) problems.yaml = 'is required: the profile, as ump writes it';
    if (Object.keys(problems).length === 0) return true;
    say(problems);
    return false;
  };

  const submit = () => {
    if (busy || reading || !ready()) return;
    save.mutate(write, {
      onSuccess: (p) => {
        toast.success(...savedText(p));
        onClose();
      },
      onError: refused,
    });
  };
  const runCheck = () => {
    if (!ready()) return;
    dryRun.mutate(write, { onSuccess: (p) => say({}, null, p), onError: refused });
  };
  const close = () => {
    if (dirty && !leaving) setLeaving(true);
    else onClose();
  };

  return (
    <Dialog
      open
      size="lg"
      busy={save.isPending}
      onClose={close}
      title={title}
      description={description}
      onSubmit={submit}
      footer={
        leaving ? (
          <>
            <span role="alert" className="mr-auto text-sm">
              The text is not saved.
            </span>
            <Button onClick={() => setLeaving(false)}>Keep editing</Button>
            <Button variant="danger" onClick={onClose}>
              Discard it
            </Button>
          </>
        ) : (
          <>
            <Button className="mr-auto" loading={dryRun.isPending} disabled={busy || reading !== null} onClick={runCheck}>
              Check
            </Button>
            <Button onClick={close} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" loading={save.isPending} disabled={busy || reading !== null}>
              {saveLabel}
            </Button>
          </>
        )
      }
    >
      <div ref={bodyRef} className="grid gap-4">
        {now?.general && <Note tone="bad">{now.general}</Note>}
        {children?.(errors)}
        <ProfileHelp />
        <Field id={`${id}-yaml`} label="Profile (YAML)" required error={errors.yaml}>
          <Textarea
            {...fieldAria(`${id}-yaml`, errors.yaml)}
            mono
            rows={18}
            wrap="off"
            spellCheck={false}
            autoComplete="off"
            autoCapitalize="off"
            className="leading-5"
            aria-busy={reading !== null}
            readOnly={reading !== null}
            placeholder={reading ?? 'os: debian-13'}
            value={write.yaml}
            onChange={(e) => {
              setLeaving(false);
              onYAML(e.target.value);
            }}
          />
        </Field>
        {now?.checked && <CheckAnswer profile={now.checked} />}
      </div>
    </Dialog>
  );
}

/** What ump says of the text, after Check. */
function CheckAnswer({ profile: p }: { profile: OSProfile }) {
  switch (p.valid.status) {
    case 'True':
      return (
        <Note tone="good">
          ump takes the profile: {p.os} ({p.family}), architectures {archsText(p.archs)}.
        </Note>
      );
    case 'False':
      return <Note tone="bad">{p.valid.message}</Note>;
    default:
      return (
        <Note tone="unsure">
          {p.valid.message}
          {'\n'}You may store the profile: meshi checks it again every minute.
        </Note>
      );
  }
}

const NOTES = {
  good: { Icon: CircleCheck, role: 'status', className: 'bg-emerald-50 text-emerald-900 dark:bg-emerald-500/10 dark:text-emerald-200' },
  bad: { Icon: CircleAlert, role: 'alert', className: 'bg-rose-50 text-rose-800 dark:bg-rose-500/10 dark:text-rose-300' },
  unsure: { Icon: CircleHelp, role: 'status', className: 'bg-amber-50 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200' },
} as const;

function Note({ tone, children }: { tone: keyof typeof NOTES; children: ReactNode }) {
  const { Icon, role, className } = NOTES[tone];
  return (
    <p role={role} data-testid="profile-note" className={cn('flex items-start gap-2 rounded-md px-3 py-2 text-xs', className)}>
      <Icon className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      <span className="min-w-0 break-words whitespace-pre-line">{children}</span>
    </p>
  );
}
