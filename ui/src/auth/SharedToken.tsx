// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What a shared token is, and how people get accounts of their own on this
// meshi. The API says which of the ways holds here, to the admin token only
// (InfoAuth.people); it never says a flag that this meshi would refuse. The
// page knows besides at which address it is open, and whether people could sign
// in there afterwards. The Helm chart may want another value first, and the text
// says so.

import type { ReactNode } from 'react';
import type { PeopleSetup } from '../api/types';
import { CopyButton } from '../components/CopyButton';
import { Button } from '../components/ui/Button';
import { Dialog } from '../components/ui/Dialog';
import { PROJECT_URL } from '../lib/project';
import { useAuth } from './auth-context';
import { sharedTokenText } from './principal';
import { inTheClear, ownMachine, type PageAddress } from './signin';

const DOCS = `${PROJECT_URL}/blob/main/docs`;
const FLAG = '--sign-in=two-factor';

function Code({ children }: { children: string }) {
  return <code className="font-mono text-[0.9em] break-words text-fg">{children}</code>;
}

/** Something to type as it stands. */
function Line({ children, what }: { children: string; what: string }) {
  return (
    <span className="inline-flex max-w-full items-center gap-1 rounded bg-surface-2 px-1.5 py-0.5">
      <Code>{children}</Code>
      <CopyButton value={children} what={what} />
    </span>
  );
}

function Doc({ to, children }: { to: string; children: ReactNode }) {
  return (
    <a href={`${DOCS}/${to}`} target="_blank" rel="noreferrer" className="font-medium text-accent-text hover:underline">
      {children}
    </a>
  );
}

/**
 * How people get accounts of their own here: the one thing to change, and what
 * happens then. at is the address of this page.
 */
export function HowPeopleSignIn({ people, at = window.location }: { people: PeopleSetup; at?: PageAddress }) {
  const { info } = useAuth();
  const kubernetes = info.storage === 'kubernetes';
  // Several meshis, each with its own flags and its own auth.yaml.
  const several = info.storage === 'postgres';
  switch (people.how) {
    case 'accounts':
      return (
        <div className="space-y-1">
          {info.auth?.sessions === false ? (
            <p>
              People can sign in to this meshi with an account of their own, but not at this address: the sign-in page says
              where. If you have one, use it there, and leave this token to scripts.
            </p>
          ) : (
            <p>
              People can sign in to this meshi with an account of their own. If you have one, use it, and leave this token to
              scripts.
            </p>
          )}
          <p>
            If nobody has signed in yet: where meshi has made a first administrator,{' '}
            {kubernetes ? (
              <>
                the Secret <Code>meshi-auth-bootstrap</Code> has their one-time password.{' '}
                <Doc to="authentication.md#the-first-administrator">The first administrator</Doc>
              </>
            ) : (
              <>
                <Code>meshi user initial-password</Code> prints their one-time password where meshi runs.{' '}
                <Doc to="install.md#the-first-sign-in">The first sign-in</Doc>
              </>
            )}
          </p>
        </div>
      );
    case 'flag':
      return inTheClear(at) ? <OverHTTPS several={several} /> : <ByFlag people={people} several={several} />;
    case 'https':
      return <OverHTTPS several={several} />;
    case 'file':
      return (
        <div className="space-y-1">
          <p>
            Set up people: meshi reads from an <Code>auth.yaml</Code> how they sign in, and has nothing from there that lets
            them in. The file is missing, does not say it, or has a mistake, which meshi&apos;s log names.{' '}
            {several && 'Every machine with a meshi on this database needs the same file. '}
            {!kubernetes && <Doc to="install.md#an-authyaml-of-your-own">What to write there</Doc>}
          </p>
          {kubernetes && (
            <>
              <p>
                With the Helm chart: set the value <Code>api.auth.signIn: two-factor</Code>, and upgrade. The chart writes the
                file, so leave its ConfigMap alone. <Doc to="helm.md#how-people-sign-in">What it does then</Doc>
              </p>
              <p>
                With clusterctl the file is in the ConfigMap <Code>meshi-auth</Code>, and with the chart&apos;s{' '}
                <Code>api.auth.existingConfigMap</Code> in the one that you named there.{' '}
                <Doc to="install.md#clusterctl">What to write there</Doc>
              </p>
            </>
          )}
        </div>
      );
    case 'chart':
      return <ByChart people={people} at={at} />;
    default:
      return (
        <p>
          <Doc to="authentication.md#turning-sign-in-on">Set up people</Doc>
        </p>
      );
  }
}

/** Where a password would go over http: no flag of meshi helps there. */
function OverHTTPS({ several }: { several: boolean }) {
  return (
    <p>
      Set up people: over <Code>http</Code> they sign in on meshi&apos;s own machine only, at <Code>127.0.0.1</Code> and a port
      that stays the same, so that no password goes through a network in the clear. Everywhere else it takes HTTPS in front of
      meshi, and an <Code>auth.yaml</Code> that says how people sign in
      {several && ', the same on every machine with a meshi on this database'}.{' '}
      <Doc to={several ? 'install.md#one-address-for-several-machines' : 'install.md#an-authyaml-of-your-own'}>
        How to do both
      </Doc>
    </p>
  );
}

function ByChart({ people, at }: { people: PeopleSetup; at: PageAddress }) {
  const value = <Code>api.auth.signIn: two-factor</Code>;
  const flag = '--set api.auth.signIn=two-factor';
  let how: ReactNode;
  if (inTheClear(at)) {
    how = (
      <>
        Set up people: at this address their passwords would go through the network in the clear. So the Helm chart needs an{' '}
        <Code>https://</Code> address, the host of the Ingress in <Code>ingress.tls</Code> or <Code>api.auth.publicURL</Code>,
        and the value {value}. Without that address people sign in through a port-forward only.
      </>
    );
  } else if (ownMachine(at.hostname)) {
    how = (
      <>
        Set up people: the Helm chart needs the value {value}, and an upgrade. For <Code>helm upgrade</Code> that is{' '}
        <Line what="the flag">{flag}</Line>, beside the values that you have.
      </>
    );
  } else {
    // The chart knows this address only where its Ingress has TLS for it.
    how = (
      <>
        Set up people: the Helm chart needs the value {value} and this address, and an upgrade. For <Code>helm upgrade</Code>{' '}
        that is <Line what="the flags">{`${flag} --set api.auth.publicURL=${at.origin}`}</Line>, beside the values that you
        have.
      </>
    );
  }
  return (
    <div className="space-y-1">
      <p>{how}</p>
      {people.ownNamespace ? (
        <p>
          Before that, set <Code>defaultNamespace</Code> to another namespace: new ISP accounts go to meshi&apos;s own now, and
          the chart refuses people there.
        </p>
      ) : (
        <p>When the chart wants another value first, the upgrade ends with an error that names it, and changes nothing.</p>
      )}
      <p>
        <Doc to="helm.md#how-people-sign-in">What it does then</Doc>. Installed without the chart, meshi takes it from an{' '}
        <Code>auth.yaml</Code>.
      </p>
    </div>
  );
}

function ByFlag({ people, several }: { people: PeopleSetup; several: boolean }) {
  const instead = people.replaces ? (
    <>
      {' '}
      in place of <Code>{people.replaces}</Code>
    </>
  ) : null;
  return (
    <div className="space-y-1">
      {people.container ? (
        <p>
          Set up people: with Docker Compose write <Line what="the line for compose.yaml">{`- ${FLAG}`}</Line>
          {instead ?? (
            <>
              {' '}
              below <Code>command:</Code>
            </>
          )}{' '}
          in <Code>compose.yaml</Code>, then run <Line what="the command">docker compose up -d</Line>. For a container that you
          run yourself, <Code>{FLAG}</Code> goes to the flags at the end of its command{instead}.
        </p>
      ) : (
        <p>
          Set up people: add <Line what="the flag">{FLAG}</Line> to the flags of meshi{instead}. With the package that is the
          line <Code>MESHI_ARGS=</Code> in <Code>/etc/meshi/meshi.env</Code>, and then{' '}
          <Line what="the command">sudo systemctl restart meshi</Line>.
        </p>
      )}
      {several && <p>Then do the same on every other machine with a meshi on this database.</p>}
      <p>
        If meshi has no users yet, it then makes the first administrator, with a one-time password. This token goes on working
        for scripts. <Doc to="install.md#from-shared-tokens-to-people">How it goes on</Doc>
      </p>
    </div>
  );
}

/** About the shared admin token, for whoever asks: the note on the hosts page goes for good once it is closed. */
export function SharedTokenDialog({ people, onClose }: { people: PeopleSetup; onClose: () => void }) {
  return (
    <Dialog
      open
      onClose={onClose}
      title="The shared admin token"
      size="md"
      footer={
        <Button variant="primary" onClick={onClose} data-autofocus>
          Close
        </Button>
      }
    >
      <div className="space-y-3 text-sm text-muted" data-testid="shared-token">
        <p className="text-fg">{sharedTokenText('admin')}</p>
        <HowPeopleSignIn people={people} />
      </div>
    </Dialog>
  );
}
