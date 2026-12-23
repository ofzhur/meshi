// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { PHASE_HELP, PHASE_TONE } from '../lib/status';
import { hold } from '../test/fixtures';
import { PhaseBadge } from './status';

const badge = () => screen.getByTestId('phase-badge');

describe('PhaseBadge', () => {
  it('says what the phase means, in the tone of the words beside it', () => {
    const { rerender } = render(<PhaseBadge phase="Pending" />);
    expect(badge()).toHaveTextContent(/^Pending$/);
    expect(badge()).toHaveAttribute('title', PHASE_HELP.Pending);
    expect(badge()).toHaveClass('text-sky-700');
    rerender(<PhaseBadge phase="Pending" tone="danger" />);
    expect(badge()).toHaveClass('text-rose-700');
  });

  it('says who holds a held host and why, also while it is Missing', () => {
    const held = hold({ at: null });
    const { rerender } = render(<PhaseBadge phase="Held" hold={held} />);
    expect(badge()).toHaveTextContent(/^Held$/);
    expect(badge()).toHaveAttribute('title', 'bob: it is in use\nruns the old shop');
    rerender(<PhaseBadge phase="Held" hold={{ ...held, note: '' }} />);
    expect(badge()).toHaveAttribute('title', 'bob: it is in use');
    rerender(<PhaseBadge phase="Missing" hold={{ ...held, note: '' }} />);
    expect(badge()).toHaveTextContent(/^Missing held$/);
    expect(badge()).toHaveAttribute('title', `${PHASE_HELP.Missing}\nHeld: bob: it is in use`);
    rerender(<PhaseBadge phase="Available" hold={null} />);
    expect(badge()).toHaveAttribute('title', PHASE_HELP.Available);
  });

  it("has a color of its own for each phase, and never the brand's", () => {
    const tones = Object.values(PHASE_TONE);
    expect(new Set(tones).size).toBe(tones.length);
    expect(tones).not.toContain('accent');
  });
});
