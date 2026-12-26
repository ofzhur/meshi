// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import type { ReactNode } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Dialog } from './Dialog';

describe('a dialog', () => {
  afterEach(() => vi.restoreAllMocks());

  /** Opens a dialog with this in it, and returns how it gave the focus to what has it. */
  function focused(children: ReactNode) {
    const focus = vi.spyOn(HTMLElement.prototype, 'focus');
    render(
      <Dialog open onClose={() => undefined} title="Restart it?">
        {children}
      </Dialog>,
    );
    return focus.mock.lastCall;
  }

  it('opens at its beginning, although the field that has the focus is at its end', () => {
    const how = focused(
      <>
        <p>What happens to the server.</p>
        <input type="radio" aria-label="Afterwards" />
        <input aria-label="Name" />
      </>,
    );
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveFocus();
    expect(how).toEqual([{ preventScroll: true }]);
  });

  it('scrolls to what it was opened for', () => {
    const how = focused(
      <>
        <input aria-label="Name" />
        <input type="checkbox" aria-label="The setting" data-autofocus />
      </>,
    );
    expect(screen.getByRole('checkbox', { name: 'The setting' })).toHaveFocus();
    expect(how).toEqual([]);
  });
});
