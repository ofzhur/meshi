// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations, VIEWER_TOKEN } from '../../test/mockApi';
import { renderApp } from '../../test/render';

// worker-07: Robot, €39.00/mo set by hand, no ISP price.
const ROBOT = '/hosts/default/robot-main-2345678';
// db-01: Robot, €104.30/mo and since Jun 15, 2023 set by hand.
const INSPECTED = '/hosts/default/robot-main-2345679';
// api-1: Cloud, the ISP's €0.0238/h.
const CLOUD = '/hosts/default/cloud-main-41000001';
// edge-1: Cloud, €4.60/mo set by hand over the ISP's €0.0063/h.
const EDGE = '/hosts/default/cloud-main-41000002';
// old-box: lab, Missing, no price.
const LAB_HOST = '/hosts/lab/robot-lab-777001';

const TITLES: Record<string, string> = {
  [ROBOT]: 'worker-07',
  [INSPECTED]: 'db-01',
  [CLOUD]: 'api-1',
  [EDGE]: 'edge-1',
  [LAB_HOST]: 'old-box',
};

async function openHost(path: string, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[path] });
  return r;
}

const price = () => screen.getByTestId('host-price');
const since = () => screen.getByTestId('host-since');

describe("a host's price", () => {
  it("shows the ISP's price as from the ISP", async () => {
    await openHost(CLOUD);
    expect(price()).toHaveTextContent('€0.0238/h');
    const badge = within(price()).getByTestId('price-source');
    expect(badge).toHaveTextContent('from the ISP');
    expect(badge).toHaveAttribute('title', "As Hetzner Cloud states it; a price you set wins over it");
  });

  it('shows a price set by hand as yours, with what the ISP says', async () => {
    await openHost(EDGE);
    expect(price()).toHaveTextContent('€4.60/mo');
    expect(within(price()).getByTestId('price-source')).toHaveTextContent('yours');
    expect(price()).toHaveTextContent('Hetzner Cloud says €0.0063/h');
  });

  it("says a Robot host's price is yours and that Robot states none", async () => {
    await openHost(ROBOT);
    const badge = within(price()).getByTestId('price-source');
    expect(badge).toHaveTextContent('yours');
    expect(badge).toHaveAttribute('title', 'Set by hand; Hetzner Robot states no price');
    expect(price()).not.toHaveTextContent('says');
  });

  it('closes without a request when nothing changed', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toHaveLength(0);
  });

  it("leaves the ISP's price the ISP's when saved unchanged", async () => {
    const state = createMockState();
    const { user } = await openHost(CLOUD, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toHaveLength(0);
    expect(within(price()).getByTestId('price-source')).toHaveTextContent('from the ISP');
  });

  it('refuses an amount with a thousands separator and sends nothing', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog');
    const amount = within(dialog).getByLabelText('Amount');
    await user.clear(amount);
    await user.type(amount, '1,200');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(amount).toHaveAccessibleDescription('Use a point for decimals and no thousands separator, such as 1200 or 1.2'),
    );
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);
  });

  it('sets a price, with a comma for the decimals', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(within(price()).getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog', { name: 'The price of worker-07' });
    expect(within(dialog).getByTestId('isp-price')).toHaveTextContent('Hetzner Robot states no price.');
    const amount = within(dialog).getByLabelText('Amount');
    expect(amount).toHaveValue('39.00');
    expect(within(dialog).getByLabelText('Currency')).toHaveValue('EUR');
    expect(within(dialog).getByLabelText('Per')).toHaveValue('month');
    await user.clear(amount);
    await user.type(amount, '49,5');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('Price saved')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'PATCH', path: '/api/v1/hosts/default/robot-main-2345678', body: { price: { amount: 49.5, currency: 'EUR', period: 'month' } } },
    ]);
    await waitFor(() => expect(price()).toHaveTextContent('€49.50/mo'));
    expect(within(price()).getByTestId('price-source')).toHaveTextContent('yours');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('sets an hourly price in another currency', async () => {
    const state = createMockState();
    const { user } = await openHost(CLOUD, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog');
    // The ISP's price is where an own one starts.
    expect(within(dialog).getByLabelText('Amount')).toHaveValue('0.0238');
    expect(within(dialog).getByLabelText('Per')).toHaveValue('hour');
    // Only a price set by hand can be removed.
    expect(within(dialog).queryByRole('button', { name: "Use the ISP's price" })).not.toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText('Currency'));
    await user.type(within(dialog).getByLabelText('Currency'), 'usd');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Price saved');
    expect(mutations(state)[0]?.body).toEqual({ price: { amount: 0.0238, currency: 'USD', period: 'hour' } });
    await waitFor(() => expect(price()).toHaveTextContent('$0.0238/h'));
    expect(price()).toHaveTextContent('Hetzner Cloud says €0.0238/h');
  });

  it('says what is wrong with an amount and a currency, and sends nothing', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog');
    const amount = within(dialog).getByLabelText('Amount');
    const currency = within(dialog).getByLabelText('Currency');
    for (const [text, problem] of [
      ['', 'Enter an amount'],
      ['ten', 'Enter a number, such as 39.90'],
      ['-5', 'Not negative'],
      ['1.1234567', 'At most 6 decimals'],
      ['1000000000', 'Less than 1,000,000,000'],
    ] as const) {
      await user.clear(amount);
      if (text) await user.type(amount, text);
      await user.click(within(dialog).getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(amount).toHaveAccessibleDescription(problem));
    }
    await user.clear(currency);
    await user.type(currency, 'E1');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(currency).toHaveAccessibleDescription('Three capital letters, such as EUR or USD'));
    expect(mutations(state)).toHaveLength(0);
  });

  it("puts the API's problems on the fields", async () => {
    const { user } = await openHost(ROBOT, {
      overrides: [
        http.patch('*/api/v1/hosts/default/robot-main-2345678', () =>
          HttpResponse.json(
            { error: { code: 'invalid', message: 'price.amount: must be less than 1000000000, not 1e+09; price.currency: must be three capital letters (EUR, USD), not "eur"' } },
            { status: 422 },
          ),
        ),
      ],
    });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog');
    await user.clear(within(dialog).getByLabelText('Amount'));
    await user.type(within(dialog).getByLabelText('Amount'), '999999999.999999');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(within(dialog).getByLabelText('Amount')).toHaveAccessibleDescription('must be less than 1000000000, not 1e+09'));
    expect(within(dialog).getByLabelText('Currency')).toHaveAccessibleDescription('must be three capital letters (EUR, USD), not "eur"');
    expect(within(dialog).getByText('The price was not accepted; see the fields below.')).toBeInTheDocument();
  });

  it("goes back to the ISP's price", async () => {
    const state = createMockState();
    const { user } = await openHost(EDGE, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: "Use the ISP's price" }));
    expect(await screen.findByText("Back to the ISP's price")).toBeInTheDocument();
    expect(mutations(state)[0]?.body).toEqual({ price: null });
    await waitFor(() => expect(price()).toHaveTextContent('€0.0063/h'));
    expect(within(price()).getByTestId('price-source')).toHaveTextContent('from the ISP');
  });

  it('removes a Robot price, leaving the host without one', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the price' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove your price' }));
    expect(await screen.findByText('Price removed')).toBeInTheDocument();
    expect(mutations(state)[0]?.body).toEqual({ price: null });
    await waitFor(() => expect(price()).toHaveTextContent('—'));
    expect(within(price()).queryByTestId('price-source')).not.toBeInTheDocument();
  });
});

describe("a host's date", () => {
  it('shows the day meshi first saw the server', async () => {
    await openHost(ROBOT);
    expect(since()).toHaveTextContent('Dec 1, 2026');
    expect(within(since()).getByTestId('since-source')).toHaveTextContent('first seen');
    // Not the day the object was made.
    expect(screen.queryByText('In inventory since')).not.toBeInTheDocument();
  });

  it('shows a date set by hand as yours, with first seen in its title', async () => {
    await openHost(INSPECTED);
    expect(since()).toHaveTextContent('Jun 15, 2023');
    const badge = within(since()).getByTestId('since-source');
    expect(badge).toHaveTextContent('yours');
    expect(badge).toHaveAttribute('title', 'Set by hand; first seen Dec 1, 2026');
  });

  it('sets a date', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(within(since()).getByRole('button', { name: 'Edit the date' }));
    const dialog = screen.getByRole('dialog', { name: 'When worker-07 came to you' });
    const date = within(dialog).getByLabelText('Date');
    expect(date).toHaveValue('2026-12-01');
    expect(date).toHaveAccessibleDescription('meshi first saw it on Dec 1, 2026 (UTC).');
    // Nobody had the server before it was there.
    expect(within(dialog).queryByRole('button', { name: 'Use first seen' })).not.toBeInTheDocument();
    fireEvent.change(date, { target: { value: '2024-02-29' } });
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('Date saved')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'PATCH', path: '/api/v1/hosts/default/robot-main-2345678', body: { since: '2024-02-29' } }]);
    await waitFor(() => expect(since()).toHaveTextContent('Feb 29, 2024'));
    expect(within(since()).getByTestId('since-source')).toHaveTextContent('yours');
  });

  it('leaves first seen first seen when saved unchanged', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the date' }));
    expect(within(screen.getByRole('dialog')).getByLabelText('Date')).toHaveValue('2026-12-01');
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toHaveLength(0);
    expect(within(since()).getByTestId('since-source')).toHaveTextContent('first seen');
  });

  it('refuses a date after today and sends nothing', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the date' }));
    const dialog = screen.getByRole('dialog');
    const date = within(dialog).getByLabelText('Date');
    fireEvent.change(date, { target: { value: '2999-01-01' } });
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(date).toHaveAccessibleDescription('Not after today'));
    fireEvent.change(date, { target: { value: '' } });
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(date).toHaveAccessibleDescription('Enter a date'));
    expect(mutations(state)).toHaveLength(0);
  });

  it('goes back to first seen', async () => {
    const state = createMockState();
    const { user } = await openHost(INSPECTED, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the date' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Use first seen' }));
    expect(await screen.findByText('Back to first seen')).toBeInTheDocument();
    expect(mutations(state)[0]?.body).toEqual({ since: null });
    await waitFor(() => expect(since()).toHaveTextContent('Dec 1, 2026'));
    expect(within(since()).getByTestId('since-source')).toHaveTextContent('first seen');
  });
});

describe('who may change a price and a date', () => {
  it('gives an operator the edit controls in their namespace', async () => {
    const state = createMockState();
    const { user } = await openHost(LAB_HOST, { state, signedInAs: 'otto' });
    expect(price()).toHaveTextContent('—');
    await user.click(within(price()).getByRole('button', { name: 'Edit the price' }));
    const dialog = screen.getByRole('dialog', { name: 'The price of old-box' });
    expect(within(dialog).getByLabelText('Amount')).toHaveValue('');
    await user.type(within(dialog).getByLabelText('Amount'), '19');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Price saved');
    expect(mutations(state)).toEqual([
      { method: 'PATCH', path: '/api/v1/hosts/lab/robot-lab-777001', body: { price: { amount: 19, currency: 'EUR', period: 'month' } } },
    ]);
    expect(within(since()).getByRole('button', { name: 'Edit the date' })).toBeInTheDocument();
  });

  it('shows the same operator no edit control where they only read', async () => {
    await openHost(ROBOT, { signedInAs: 'otto' });
    expect(price()).toHaveTextContent('€39.00/mo');
    expect(screen.queryByRole('button', { name: 'Edit the price' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit the date' })).not.toBeInTheDocument();
  });

  it('shows a viewer the price and the date without edit controls', async () => {
    await openHost(INSPECTED, { token: VIEWER_TOKEN });
    expect(within(price()).getByTestId('price-source')).toHaveTextContent('yours');
    expect(within(since()).getByTestId('since-source')).toHaveTextContent('yours');
    expect(screen.queryByRole('button', { name: 'Edit the price' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit the date' })).not.toBeInTheDocument();
  });
});
