// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { AccountsAt } from './AccountsAt';
import { ownMachine } from './signin';

const at = (url: string, pageHost: string) => render(<AccountsAt url={new URL(url)} pageHost={pageHost} />).container;

describe('where to sign in with an account', () => {
  it('links to an address that is the same from everywhere', () => {
    const text = at('https://meshi.example.com', '192.0.2.10');
    expect(screen.getByRole('link')).toHaveAttribute('href', 'https://meshi.example.com/');
    expect(text).toHaveTextContent(/^If you have an account, sign in at https:\/\/meshi\.example\.com$/);
  });

  it.each(['meshi.example.com', '192.0.2.10', '[2001:db8::1]'])(
    'does not send whoever opened %s to their own computer',
    (host) => {
      const text = at('http://localhost:8080', host);
      expect(text).toHaveTextContent(
        'Accounts do not work at this address. They work at http://localhost:8080 on the machine that runs meshi, or on your own computer through a tunnel; with Kubernetes, through a port-forward.',
      );
      // compose.yaml may publish 9000:8080: then 8080 does not answer there.
      expect(text).toHaveTextContent('Where meshi runs in a container, its port on that machine can be another one.');
      expect(screen.getAllByRole('link').map((a) => a.getAttribute('href'))).toEqual([
        expect.stringMatching(/^https:\/\/github\.com\/ofzhur\/meshi\/blob\/main\/docs\/authentication\.md#sign-in-over-http$/),
      ]);
    },
  );

  it.each(['localhost', '127.0.0.1', '[::1]'])('links from %s with another port, and says what has that port', (host) => {
    const text = at('http://localhost:8080', host);
    expect(screen.getByRole('link')).toHaveAttribute('href', 'http://localhost:8080/');
    expect(text).toHaveTextContent('A tunnel or a port-forward has to have this port on your side.');
  });

  it('knows the names of the computer itself', () => {
    expect(['localhost', 'LOCALHOST', '127.0.0.1', '[::1]'].map(ownMachine)).toEqual([true, true, true, true]);
    expect(['localhost.example.com', '192.0.2.10', '10.0.0.1', ''].map(ownMachine)).toEqual([false, false, false, false]);
  });
});
