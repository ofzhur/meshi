// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';
import { useBlocker, useParams } from 'react-router';
import { ApiError, errorMessage, isAuthUnavailable } from '../../api/client';
import { qk } from '../../api/keys';
import { useAccounts, useHost } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { IdleDialog } from '../../components/IdleDialog';
import { Button } from '../../components/ui/Button';
import { Spinner } from '../../components/ui/Spinner';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { hostPath } from '../../lib/namespace';
import { addAccountKey, hasTerminal } from '../../lib/ssh';
import { objectKey } from '../../lib/util';
import { forgetPress, pressedFor } from '../../terminal/pressed';
import { endOf, NO_CONNECTION, OFFLINE, type End } from '../../terminal/protocol';
import { said, type Said } from '../../terminal/said';
import type { Shell, ShellState } from '../../terminal/shell';
import { AskForm, type Agreed } from './AskForm';
import { pageValue, socketURL, useShellState, type Attempt } from './attempt';
import { Bar, Warnings } from './Bar';
import { CodeForMore } from './CodeForMore';
import { Because, EndNotice, Frame } from './Frame';
import { useTitle, useVisibleArea } from './hooks';
import { KeyProbe } from './KeyProbe';
import { linesOf, moreLabel, type SSHHost } from './lines';
import { useMoreTime } from './more';
import { Notes } from './Notes';
import { PasteQuestion } from './PasteQuestion';
import { useProof } from './proof';
import { isAway, REACH_MS, READ_MS, why, within } from './requests';
import { TerminalArea } from './TerminalArea';
import { TouchKeys } from './TouchKeys';

/** What the form asks for: it says why again, and has the field. */
const FOR_THE_FORM = ['factor', 'login-changed', 'not-looked', 'confirm'];

const ANOTHER_LOGIN = said({ ...endOf('not-opened'), problem: 'login-changed' });
const ANOTHER_CLUSTER = said({ ...endOf('not-opened'), problem: 'confirm' });

/** The cluster that a host belongs to; "" for none. */
const claimOf = (host: Pick<HostDetail, 'consumer'>) => (host.consumer ? objectKey(host.consumer) : '');

/** Whether a terminal can open without a question: somebody confirmed this very login, and the server is no cluster's. */
function opensAtOnce(host: HostDetail): host is SSHHost {
  return hasTerminal(host) && host.ssh.login !== '' && host.ssh.lookedAt && host.ssh.terminalProblem === '' && host.consumer === null;
}

/** The terminal of a host, in a tab of its own: /hosts/{namespace}/{name}/terminal. */
export default function TerminalPage() {
  const { namespace = '', name = '' } = useParams();
  const { info, can, credential, session } = useAuth();
  const query = useHost(namespace, name);
  const host = query.data;
  const { refetch } = query;
  const queries = useQueryClient();
  const reread = useCallback(
    () =>
      within(READ_MS, async (signal) => {
        signal.addEventListener('abort', () => void queries.cancelQueries({ queryKey: qk.host(namespace, name) }));
        const r = await refetch();
        if (r.error) throw r.error;
        return r.data as HostDetail;
      }),
    [refetch, queries, namespace, name],
  );
  // Read once, when the page comes: whoever loads it anew has not pressed the button again.
  const [pressed] = useState(pressedFor);
  useEffect(forgetPress, []);
  // A file that is dropped beside the terminal would take the place of the page.
  useEffect(() => {
    const stay = (e: DragEvent) => {
      if (e.dataTransfer?.types.includes('Files')) e.preventDefault();
    };
    window.addEventListener('dragover', stay);
    window.addEventListener('drop', stay);
    return () => {
      window.removeEventListener('dragover', stay);
      window.removeEventListener('drop', stay);
    };
  }, []);

  const notFound = query.error instanceof ApiError && query.error.status === 404;
  let barred: ReactNode = null;
  if (credential === 'none') {
    barred = 'This meshi has no sign-in of its own (auth mode none), and a terminal is for a person who signed in.';
  } else if (credential !== 'session' || session?.principal.kind === 'Token') {
    barred = 'A terminal is for a person who signed in: nobody is behind a shared token. Sign in as yourself.';
  } else if (info.terminal !== true) {
    barred = 'Terminals are turned off. Whoever runs meshi turns them on, with terminal.enabled.';
  } else if (!can('hosts.shell', namespace)) {
    barred = 'You may not open terminals on this host. It takes the permission hosts.shell, which the role admin has.';
  } else if (notFound) {
    barred = 'This host is not in meshi (any more).';
  } else if (!host && query.error) {
    barred = (
      <span className="space-y-3">
        <span className="block">Could not load the host: {errorMessage(query.error)}</span>
        <Button size="sm" onClick={() => void query.refetch()} loading={query.isFetching}>
          Try again
        </Button>
      </span>
    );
  } else if (host?.phase === 'Archived') {
    barred = 'This host is in the archive: there is no terminal for it.';
  } else if (host && !hasTerminal(host)) {
    barred = 'The meshi that answered cannot do this yet: an update is under way. Try again in a minute.';
  }
  const { ref, low } = useVisibleArea();
  return (
    <div ref={ref} className="fixed inset-x-0 top-0 flex h-dvh flex-col">
      {host ? (
        <HostTerminal key={objectKey(host)} host={host} pressed={pressed === objectKey(host)} barred={barred} low={low} reread={reread} />
      ) : (
        <NoHost name={name}>
          {barred ?? (
            <span role="status" className="flex items-center gap-2 text-muted">
              <Spinner className="size-3.5" /> One moment…
            </span>
          )}
        </NoHost>
      )}
    </div>
  );
}

function NoHost({ name, children }: { name: string; children: ReactNode }) {
  useTitle(`${name} – terminal`);
  return (
    <>
      <Frame title={name} link="/">
        <div className="text-sm">{children}</div>
      </Frame>
      <IdleDialog />
    </>
  );
}

/** One host's terminal, from the first question to the end, and again. */
function HostTerminal({
  host,
  pressed,
  barred,
  low,
  reread,
}: {
  host: HostDetail;
  /** The button on the host's page led here. */
  pressed: boolean;
  /** Why this page has no terminal to offer: one that is open goes on until meshi ends it. */
  barred: ReactNode;
  low: boolean;
  reread: () => Promise<HostDetail>;
}) {
  const { client, factors, refreshSession } = useAuth();
  const toast = useToast();
  const key = objectKey(host);
  const url = socketURL(client, host);
  const account = useAccounts(host.namespace).data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);

  const [attempt, setAttempt] = useState<Attempt | null>(null);
  const [shell, setShell] = useState<Shell | null>(null);
  const state = useShellState(attempt ? shell : null);
  /** The page opens a terminal without a question at most once by itself: when it comes, and the button led here. */
  const [starting, setStarting] = useState(() => pressed && barred === null && opensAtOnce(host));
  /** What stood in the way last time, and the login that it was about. */
  const [stood, setStood] = useState<{ end: End; login: string } | null>(null);
  /** Said above the form. */
  const [note, setNote] = useState<Said | null>(null);
  /** The login that this page showed last, or opened. */
  const [shown, setShown] = useState(host.ssh?.login ?? '');
  const [problem, setProblem] = useState<string | null>(null);
  /** The person's button for another one was pressed: a second click asks for nothing more. */
  const [busy, setBusy] = useState(false);
  /** When the person is signed out for want of a key, while meshi warns of it. */
  const [signOut, setSignOut] = useState<number | null>(null);
  const [hadShell, setHadShell] = useState(false);
  const attempts = useRef(0);
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);

  const ssh = host.ssh ?? null;
  const login = ssh?.login ?? '';
  if (shown === '' && login !== '') setShown(login);
  const blocked = ssh?.terminalProblem ?? '';
  const proof = useProof(key, attempt !== null || (barred === null && login !== '' && blocked === ''));
  const more = useMoreTime(shell, state, proof);

  const open = useCallback(
    (h: SSHHost, agreed: Agreed, ticket: string, unread: boolean) => {
      setStood(null);
      setNote(null);
      setProblem(null);
      setShown(agreed.login);
      setShell(null);
      setAttempt({
        id: ++attempts.current,
        target: { title: hostTitle(h), user: h.ssh.user, address: h.ssh.address, port: h.ssh.port },
        request: { ...agreed, ticket, page: pageValue(client) },
        lines: unread ? linesOf(h) : [],
      });
    },
    [client],
  );

  // One click: somebody with a ticket, on a host with a confirmed login.
  const { way } = proof.now;
  useEffect(() => {
    if (!starting || way === 'looking') return;
    setStarting(false);
    const ticket = factors.ticket();
    if (ticket !== null && opensAtOnce(host)) open(host, { login: host.ssh.login, looked: false, confirm: '' }, ticket, true);
  }, [starting, way, factors, host, open]);

  /** Goes on without the terminal that was there. */
  const leave = (end: End | null, about: Said | null) => {
    setAttempt(null);
    setShell(null);
    setStood(end && { end, login });
    setNote(about);
  };

  /** Reads the host again; null when that failed, which the page then says. */
  const read = async (): Promise<HostDetail | null> => {
    setProblem(null);
    try {
      return await reread();
    } catch (err) {
      if (!gone.current) setProblem(why(err, (e) => `The host could not be read: ${errorMessage(e)}`));
      return null;
    }
  };

  /** The person's button: opens another one, or asks for what is missing. */
  const again = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await openAgain();
    } finally {
      setBusy(false);
    }
  };
  const openAgain = async () => {
    const h = await read();
    if (!h || gone.current) return;
    setHadShell(true);
    const same = (h.ssh?.login ?? '') === shown;
    if (barred === null && same && opensAtOnce(h)) {
      const ticket = await proof.find();
      if (gone.current) return;
      if (ticket !== null) return open(h, { login: h.ssh.login, looked: false, confirm: '' }, ticket, true);
    }
    leave(null, same || shown === '' ? null : ANOTHER_LOGIN);
  };

  /** The form's button. */
  const openAgreed = async (agreed: Agreed) => {
    const h = await read();
    if (!h || gone.current) return;
    // Another login, or another cluster: the form shows it, and asks anew.
    if (!hasTerminal(h) || h.ssh.login !== agreed.login) return setNote(ANOTHER_LOGIN);
    if (h.consumer && claimOf(h) !== claimOf(host)) return setNote(ANOTHER_CLUSTER);
    const ticket = await proof.find();
    if (ticket !== null && !gone.current) open(h, agreed, ticket, false);
  };

  const reach = () =>
    within(REACH_MS, (signal) => client.info(signal)).then(
      () => true,
      (err: unknown) => !isAway(err),
    );

  /**
   * No WebSocket: why, as far as ordinary requests say it. A right that is gone
   * shows once the session is read again: then the page has no terminal to offer.
   */
  const noConnection = async (end: End): Promise<End> => {
    try {
      const [now] = await within(READ_MS, (signal) => Promise.all([client.info(signal), refreshSession()]));
      return now.terminal === true ? end : endOf('turned-off');
    } catch (err) {
      if (isAuthUnavailable(err)) return endOf('not-checked');
      return isAway(err) ? endOf(OFFLINE) : end;
    }
  };

  const ended = async (end: End, opened: boolean, ticket: string) => {
    if (end.reason === 'session-ended' || end.reason === 'not-allowed') {
      // The sign-in page comes by itself when there is no session any more.
      void refreshSession().catch(() => undefined);
    }
    if (opened) return;
    const cause = end.reason === NO_CONNECTION ? await noConnection(end) : end;
    if (end.problem === 'factor' && ticket !== '') proof.refuse(ticket);
    if (end.problem !== '') await reread().catch(() => undefined);
    if (gone.current) return;
    if (!FOR_THE_FORM.includes(end.problem)) leave(cause, null);
    // Whoever has to sign in again, or gets no terminal at all, reads that in the form.
    else leave(null, end.problem === 'factor' && end.factor !== 'code' ? null : said(cause));
  };

  const blocker = useBlocker(({ currentLocation, nextLocation }) => state?.at === 'open' && currentLocation.pathname !== nextLocation.pathname);

  const title = attempt?.target.title ?? hostTitle(host);
  const isOpen = state?.at === 'open';
  const mark = isOpen && (state.warning || signOut !== null) ? '(!) ' : '';
  useTitle(`${mark}${title} – terminal${state?.at === 'ended' && state.opened ? ' ended' : ''}`);
  const cards = {
    host,
    busy,
    problem,
    onAgain: () => void again(),
    onLoginClosed: () => void read(),
  };

  let content: ReactNode;
  if (attempt) {
    const over = state?.at === 'ended' && state.opened ? state.end : null;
    content = (
      <>
        <Bar
          target={attempt.target}
          host={hostPath(host)}
          state={state}
          low={low}
          canExtend={more.can}
          capped={more.capped}
          onEnd={() => shell?.end()}
          onExtend={more.ask}
        />
        {state?.at === 'open' && (
          <Warnings state={state} signOut={signOut} refused={more.refused} canExtend={more.can} capped={more.capped} onExtend={more.ask} />
        )}
        {more.asking && state && <CodeForMore host={key} proof={proof} more={more} label={moreLabel(state.lasts)} />}
        {attempt.lines.length > 0 && state?.at === 'open' && !low && <Notes key={`notes-${attempt.id}`} lines={attempt.lines} />}
        <TerminalArea
          key={`terminal-${attempt.id}`}
          attempt={attempt}
          url={url}
          reach={reach}
          onShell={setShell}
          onPaste={(what) =>
            what === 'too-long'
              ? toast.error('Nothing was pasted', 'The text is longer than 1 MiB. Copy it to the server as a file.')
              : toast.info('Some characters were left out', 'A pasted text loses its control characters: the shell would take them as keys.')
          }
          onEnd={(end, opened, a) => void ended(end, opened, a.request.ticket)}
        />
        {shell && state?.at === 'open' && <TouchKeys shell={shell} ctrl={state.ctrl} />}
        {over && (
          <EndNotice>
            <Because {...cards} said={said(over, true)} end={over} againLabel="Open again" />
          </EndNotice>
        )}
        {shell && state && state.question !== null && (
          <PasteQuestion
            text={state.question}
            onAnswer={(paste) => {
              shell.answer(paste);
              shell.focus();
            }}
          />
        )}
      </>
    );
  } else {
    content = (
      <Frame title={title} link={hostPath(host)} focus={hadShell}>
        {barred !== null || !hasTerminal(host) ? (
          <p className="text-sm" data-testid="terminal-barred">
            {barred}
          </p>
        ) : starting ? (
          <p role="status" className="flex items-center gap-2 text-sm text-muted">
            <Spinner className="size-3.5" /> One moment…
          </p>
        ) : blocked !== '' ? (
          <Blocked {...cards} host={host} />
        ) : stood && stood.login === login ? (
          <Stood {...cards} host={host} end={stood.end} />
        ) : login === '' ? (
          <KeyProbe url={url} page={pageValue(client)} port={host.ssh.port} onEnd={(end) => void ended(end, false, '')} />
        ) : (
          <>
            <AskForm
              // What somebody ticked or typed is for what stood there.
              key={`${login} ${claimOf(host)}`}
              host={host}
              account={account}
              proof={proof}
              note={note}
              another={shown !== '' && shown !== login}
              onOpen={openAgreed}
            />
            {problem && (
              <p role="alert" className="mt-3 text-sm text-rose-700 dark:text-rose-300">
                {problem}
              </p>
            )}
          </>
        )}
      </Frame>
    );
  }
  return (
    <>
      {content}
      <p role="status" className="sr-only" data-testid="terminal-said">
        {spoken(title, state, signOut !== null)}
      </p>
      <IdleDialog quiet={isOpen} onWarn={setSignOut} />
      <ConfirmDialog
        open={blocker.state === 'blocked'}
        title="End the terminal and leave?"
        confirmLabel="End and leave"
        cancelLabel="Stay"
        danger
        onClose={() => blocker.reset?.()}
        onConfirm={() => blocker.proceed?.()}
      >
        <p>The shell on {title} ends with this page, and with it what runs there, unless it runs in tmux.</p>
      </ConfirmDialog>
    </>
  );
}

type CardProps = Omit<Parameters<typeof Because>[0], 'said' | 'end' | 'againLabel' | 'host'>;

/** The rescue system lets in the account's key alone, whatever login the host has. */
const waysOf = (words: Said, host: SSHHost) => (host.ssh.whose === 'rescue' ? words.ways.filter((w) => w !== 'set-login') : words.ways);

/** What the host itself says is in the way: it goes when the host changes. */
function Blocked({ host, ...cards }: CardProps & { host: SSHHost }) {
  const end = { ...endOf('not-opened', host.ssh.terminalMessage), problem: host.ssh.terminalProblem };
  const words = said(end);
  const more = [words.more, addAccountKey(host.ssh)].filter(Boolean).join(' ');
  return (
    <div data-testid="terminal-blocked">
      <Because {...cards} host={host} end={end} said={{ ...words, more, ways: waysOf(words, host).filter((w) => w !== 'again') }} againLabel="" />
    </div>
  );
}

/** Why the last one did not open. */
function Stood({ host, end, ...cards }: CardProps & { host: SSHHost; end: End }) {
  const words = said(end);
  // The rescue system has a key of its own at each start: nobody sets a login for it, and meshi looks again.
  const ways: Said['ways'] = end.problem === 'host-key' && host.ssh.whose === 'rescue' ? ['inspect', 'host'] : waysOf(words, host);
  return (
    <div role="alert" data-testid="terminal-stood">
      <Because {...cards} host={host} end={end} said={{ ...words, ways }} againLabel="Try again" />
    </div>
  );
}

/** What a screen reader hears of the terminal: what happens to it, never what stands in it. */
function spoken(title: string, state: ShellState | null, signOut: boolean): string {
  if (!state) return '';
  if (state.at === 'connecting') return `Logging in to ${title}…`;
  if (state.at === 'ended') {
    if (!state.opened || !state.end) return '';
    const { what, more } = said(state.end, true);
    return `The terminal ended. ${what} ${more}`;
  }
  if (signOut) return 'Nobody has pressed a key for a while. This terminal ends soon, and you are signed out: any key keeps both.';
  if (state.warning === 'idle') return 'Nobody has pressed a key for a while. This terminal ends soon: any key keeps it.';
  if (state.warning === 'end') return 'This terminal ends in a few minutes.';
  return `The terminal on ${title} is open. Your keys go to the server.`;
}
