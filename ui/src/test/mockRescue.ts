// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/**
 * A host that waits in the ISP's rescue system, for the mock API
 * (mockApi.ts): what the parameters of acquire-rescue may be, and what the host
 * controller says of the server as an operation begins and ends.
 */
import type { HostDetail, HostRescue, Operation } from '../api/types';
import { holderText } from '../lib/hold';

/** What the acquire-rescue requests waiting say becomes of the server then, by request. */
export const rescueThen = new WeakMap<Operation, 'wait' | 'back'>();

/** As v1alpha1.CheckParams for acquire-rescue: "field: problem". */
export function rescueParamProblems(params: Record<string, string>): string[] {
  const then = params.then ?? 'back';
  return [
    ...Object.keys(params)
      .filter((k) => k !== 'then' && k !== 'hard')
      .sort()
      .map((k) => `params.${k}: acquire-rescue takes no parameter ${k} (it takes then and hard)`),
    ...(then !== 'wait' && then !== 'back' ? [`params.then: "${then}" is neither wait nor back`] : []),
    ...('hard' in params && params.hard !== 'true' ? [`params.hard: "${params.hard}" is not true: leave it out not to allow the reset`] : []),
  ];
}

/** As v1alpha1.WaitsInRescue: the server was left in the rescue system, and nothing says that it left that. */
export function waitsInRescue(h: Pick<HostDetail, 'rescue'>): boolean {
  return h.rescue?.state === 'Ready' || h.rescue?.state === 'NoAnswer';
}

/** As v1alpha1.StillInRescue: it runs a rescue system, ready there or not. */
export function stillInRescue(h: Pick<HostDetail, 'rescue'>): boolean {
  return waitsInRescue(h) || (h.rescue?.state === 'NotThere' && h.rescue.runs === 'Rescue');
}

/** The same of a server that was off before, as the ISP said. */
const SWITCHED_ON = { done: 'switched it on: it starts from its disks', runs: '' };

/**
 * What a power action does to a server, as somebody asks for it and once the
 * ISP took it, and what is known then of the system there, as the host
 * controller's powerWords: the mock's power is off after a power-off.
 */
const POWER_WORDS: Partial<Record<Operation['action'], { asked: string; done: string; runs: string }>> = {
  reset: { asked: 'reset it', done: 'reset it: it starts from its disks', runs: 'Leaving' },
  reboot: { asked: 'reboot it', done: 'asked to reboot it, and the ISP took that: check again whether it still waits', runs: 'Leaving' },
  'power-off': { asked: 'switch it off', done: 'switched it off', runs: '' },
  'power-off-hard': { asked: 'switch it off', done: 'switched it off', runs: '' },
  'power-on': { asked: 'switch it on', done: 'switched it on, and it starts from its disks if it was off: check again whether it still waits', runs: 'Leaving' },
};

/** What the operations that took a server out of the rescue system say as they end, by request. */
const tookOut = new WeakMap<Operation, { done: string; runs: string }>();

/**
 * Writes what the host controller says of the server in the rescue system as it
 * takes up an operation or as that ends. A failed one leaves it as it is: the
 * tests say how.
 */
export function noteRescue(h: HostDetail, req: Operation, op: Operation, now: string, profile: string): void {
  const by = req.requestedBy;
  const who = holderText(by);
  const ended = op.state === 'Succeeded';
  if (op.state !== 'Running' && !ended) return;
  const was = h.rescue;
  // It runs in steps, as an install does; the tests set the others.
  if (req.action === 'acquire-rescue' && !ended) Object.assign(op, { step: 'check', stepIndex: 1, stepCount: 7 });
  /** same says that this is no news: the time stays, and the history says nothing. */
  const change = (
    next: Pick<HostRescue, 'state' | 'message' | 'by'> & { runs?: string; readyAt?: string; clean?: boolean | null },
    same = false,
  ) => {
    h.rescue = {
      state: next.state,
      message: next.message,
      runs: next.runs ?? '',
      since: same && h.rescue ? h.rescue.since : now,
      readyAt: next.readyAt ?? was?.readyAt ?? null,
      by: next.by,
      clean: next.clean === undefined ? (was?.clean ?? null) : next.clean,
    };
    if (same) return;
    const type = next.state === 'NotThere' ? 'LeftRescue' : 'InRescue';
    h.history = [...h.history, { time: now, type, phase: '', action: '', state: '', operationID: req.id, by, message: next.message }].slice(-100);
    h.historyAt = now;
  };
  // Whether nobody has seen yet that another system runs, as mayRunThere.
  const open = was !== null && (waitsInRescue(h) || (was.state === 'NotThere' && was.runs !== ''));
  const again = tookOut.has(req);
  const power = POWER_WORDS[req.action];
  const wasOff = h.power === 'off';
  // Switching one on that is on does nothing, unless somebody asked before to
  // switch it off: it may be going down.
  const last = h.history.findLast((e) => e.type === 'LeftRescue');
  const goingDown = h.history.some((e) => e.type === 'Operation' && e.operationID === last?.operationID && e.action.startsWith('power-off'));
  const on = req.action === 'power-on' && !wasOff && (was?.state === 'Ready' || was?.runs === 'Rescue' || (was?.runs === 'Unknown' && h.power === 'on' && !goingDown));
  if (power && (again || (open && !on))) {
    const words = tookOut.get(req) ?? (req.action === 'power-on' && wasOff ? SWITCHED_ON : power);
    tookOut.set(req, words);
    // Nobody saw it go off yet.
    const runs = !ended && req.action.startsWith('power-off') ? 'Unknown' : words.runs;
    // Out of the rescue system, nobody can say that nothing else ran since.
    change({ state: 'NotThere', message: `${who} ${ended ? words.done : `asked to ${power.asked}`}`, runs, by, clean: null }, again);
  }
  if (req.action === 'install' && was) {
    // Until the install loads ump's rescue system, or resets the server into a
    // fresh one, the host says what it said: it has no news as somebody asks.
    const there = stillInRescue(h) || (was.state === 'NotThere' && was.runs === 'Unknown');
    if (ended && there) change({ state: 'NotThere', message: `an install runs, asked for by ${who}`, runs: 'Unknown', by, clean: null });
    if (ended) change({ state: 'NotThere', message: `${who} installed ${profile} on it`, by, clean: null }, there);
  }
  if (!ended) return;
  if (req.action === 'acquire-rescue') {
    if (rescueThen.get(req) === 'wait') {
      // Of a server that is ready there, what the first move said stays. Where
      // nobody knew which system ran, or the server was off, nobody knows how the
      // old one ended; one whose power the ISP does not tell is reset.
      const unknown = was?.state === 'NoAnswer' || was?.runs === 'Unknown' || h.power === 'off';
      const clean = was?.state === 'Ready' ? was.clean : unknown ? null : h.power === 'on';
      change({ state: 'Ready', message: 'ready in the rescue system', by, readyAt: now, clean });
    } else if (was) change({ state: 'NotThere', message: `${who} started it from its disks`, by, clean: null });
  }
  if ((req.action === 'inspect' || req.action === 'acquire') && was) {
    if (waitsInRescue(h)) {
      const silent = was.state === 'NoAnswer';
      change({ state: 'Ready', message: silent ? 'it answers again: ready in the rescue system' : was.message, by: was.by, readyAt: now }, !silent);
    } else if (was.state === 'NotThere' && (was.runs === 'Unknown' || was.runs === 'Leaving')) {
      // It logged in to the server's own system.
      const asked = was.runs === 'Leaving';
      change({ state: 'NotThere', message: 'it restarted: its own system runs again', by: asked ? was.by : '', clean: null }, asked);
    }
  }
}
