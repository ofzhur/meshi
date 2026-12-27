// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ConfirmDialog } from '../../components/ConfirmDialog';
import { plural } from '../../lib/format';
import { lineCount, visibleText } from '../../terminal/paste';

/**
 * Asks before a text goes to a shell that runs each line as it comes. It shows
 * the very text that would go, with a name for what cannot be seen in it.
 */
export function PasteQuestion({ text, onAnswer }: { text: string; onAnswer: (paste: boolean) => void }) {
  return (
    <ConfirmDialog
      open
      size="md"
      danger
      title={`Paste ${plural(lineCount(text), 'line')}?`}
      confirmLabel="Paste"
      onClose={() => onAnswer(false)}
      onConfirm={() => onAnswer(true)}
    >
      <p>
        What runs in this terminal does not say that it can tell a paste from typing. A shell then runs each line as soon as its end
        arrives. Read the text before it does.
      </p>
      <pre
        className="max-h-[40vh] overflow-auto rounded-md bg-surface-2 p-2 font-mono text-xs whitespace-pre-wrap break-all"
        data-testid="paste-text"
        tabIndex={0}
      >
        {visibleText(text)}
      </pre>
    </ConfirmDialog>
  );
}
