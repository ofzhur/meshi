// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Button } from '../../components/ui/Button';
import type { MoreTime } from './more';
import { useCode, type Proof } from './proof';
import { CodeField } from './ProofField';

/** Asks for the code between the bar and the terminal: it is typed here, and never in the black area. */
export function CodeForMore({ host, proof, more, label }: { host: string; proof: Proof; more: MoreTime; label: string }) {
  const code = useCode(host, proof.over);
  const submit = async () => {
    if (await code.prove()) more.give();
  };
  return (
    <form
      noValidate
      className="flex shrink-0 flex-wrap items-start gap-3 border-b border-border bg-surface px-3 py-2"
      data-testid="terminal-more"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <CodeField code={code} autoFocus />
      {/* Beside the field, which has its label above it. */}
      <div className="flex gap-3 sm:mt-5">
        <Button type="submit" variant="primary" loading={code.busy}>
          {label}
        </Button>
        <Button onClick={more.close}>Cancel</Button>
      </div>
    </form>
  );
}
