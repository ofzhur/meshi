// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { PHASE_HELP } from '../lib/status';
import { PhaseBadge } from './status';

const badge = () => screen.getByTestId('phase-badge');

describe('PhaseBadge', () => {
  it.each([
    ['waiting', 'waiting for acquisition'],
    ['inProgress', 'acquiring'],
    ['failed', 'acquisition failed'],
    ['ruledOut', 'ruled out'],
  ] as const)('says next to Pending that a host is %s, and why', (state, label) => {
    render(<PhaseBadge phase="Pending" acquisition={{ state, message: 'the server is off' }} />);
    expect(badge()).toHaveTextContent(`Pending ${label}`);
    expect(badge()).toHaveAttribute('title', 'the server is off');
  });

  it('says nothing of an acquisition that is not what keeps the host', () => {
    const { rerender } = render(<PhaseBadge phase="Pending" acquisition={{ state: '', message: '' }} />);
    expect(badge()).toHaveTextContent(/^Pending$/);
    expect(badge()).toHaveAttribute('title', PHASE_HELP.Pending);
    rerender(<PhaseBadge phase="Maintenance" acquisition={{ state: 'waiting', message: 'the host is in maintenance' }} />);
    expect(badge()).toHaveTextContent(/^Maintenance$/);
    rerender(<PhaseBadge phase="Available" acquisition={{ state: 'acquired', message: 'every check passed' }} />);
    expect(badge()).toHaveTextContent(/^Available$/);
    rerender(<PhaseBadge phase="Pending" />);
    expect(badge()).toHaveTextContent(/^Pending$/);
  });
});
