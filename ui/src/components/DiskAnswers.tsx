// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId } from 'react';
import { DECIDING_NEEDS, OTHERS_LABEL, OTHERS_LABEL_MANY } from '../lib/decision';
import { DISK_ANSWERS, type DiskAnswer } from '../lib/diskAnswers';
import { cn } from '../lib/util';
import { Checkbox } from './ui/form';

/**
 * What may happen to the disks at a later install, asked before one server or
 * many move to the rescue system. All four answers stand there for everybody:
 * why one is not to be had is said below it (off), and who may not decide
 * (hosts.install) reads that too. The answer is a decision about the disks, and
 * may free them for others with it. many is for a selection.
 */
export function DiskAnswers({
  answer,
  onAnswer,
  mayDecide,
  many = false,
  help,
  off = () => '',
  free,
  onFree,
}: {
  answer: DiskAnswer;
  onAnswer: (answer: DiskAnswer) => void;
  mayDecide: boolean;
  many?: boolean;
  /** What an answer means here. */
  help: (answer: DiskAnswer) => string;
  /** Why an answer cannot be given here; '' where it can. */
  off?: (answer: DiskAnswer) => string;
  free: boolean;
  /** null while nothing is decided that could free the disks. */
  onFree: ((free: boolean) => void) | null;
}) {
  const id = useId();
  return (
    <div className="space-y-2" data-testid="disk-answers">
      <fieldset className="space-y-1.5" aria-describedby={mayDecide ? undefined : `${id}-needs`}>
        <legend className="mb-1 font-medium">What may happen to {many ? 'their' : 'its'} disks later, at an install</legend>
        {DISK_ANSWERS.map(({ answer: value, label }) => {
          const why = off(value);
          const disabled = why !== '' || (value !== 'ask' && !mayDecide);
          const text = why ? `${why}.` : help(value);
          return (
            <div key={value} className={cn('flex items-start gap-2', disabled && 'text-muted')}>
              <input
                type="radio"
                id={`${id}-${value}`}
                name={`${id}-answer`}
                checked={answer === value}
                disabled={disabled}
                onChange={() => onAnswer(value)}
                aria-describedby={text ? `${id}-${value}-help` : undefined}
                className="mt-1 size-3.5 shrink-0 accent-[var(--c-accent)]"
              />
              <div className="min-w-0">
                <label htmlFor={`${id}-${value}`}>{label}</label>
                {text && (
                  <p id={`${id}-${value}-help`} className="text-xs text-muted">
                    {text}
                  </p>
                )}
              </div>
            </div>
          );
        })}
      </fieldset>
      {!mayDecide && (
        <p id={`${id}-needs`} className="text-xs text-muted" data-testid="disk-answers-needs">
          {DECIDING_NEEDS} You may move {many ? 'the servers' : 'the server'}; somebody with that right decides about {many ? 'their' : 'its'} disks then.
        </p>
      )}
      {onFree && (
        <div className="flex items-start gap-2">
          <Checkbox id={`${id}-free`} checked={free} onChange={(e) => onFree(e.target.checked)} aria-describedby={`${id}-free-help`} className="mt-0.5 shrink-0" />
          <div>
            <label htmlFor={`${id}-free`}>{many ? OTHERS_LABEL_MANY : OTHERS_LABEL}</label>
            <p id={`${id}-free-help`} className="text-xs text-muted">
              Without this the decision is for an install that a person asks for, and does not free the {many ? 'servers' : 'server'} for others.
            </p>
          </div>
        </div>
      )}
    </div>
  );
}
