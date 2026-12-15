// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { usePatchHost } from '../../api/queries';
import type { HostDetail, HostPatch, PriceInput } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input, Select } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { parseAmountInput } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { amountText, ispPriceText } from '../../lib/price';

const CURRENCY = /^[A-Z]{3}$/;

/**
 * Sets the price you pay for a host, which wins over the ISP's, or
 * removes it. Hourly prices count 730 hours a month.
 */
export function PriceDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const id = useId();
  const toast = useToast();
  const patch = usePatchHost();
  const yours = host.price?.source === 'manual';
  const [amount, setAmount] = useState(amountText(host.price));
  const [currency, setCurrency] = useState(host.price?.currency ?? 'EUR');
  const [period, setPeriod] = useState<PriceInput['period']>(host.price?.period === 'hour' ? 'hour' : 'month');
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [general, setGeneral] = useState<string | null>(null);

  const send = (body: HostPatch, done: string) => {
    setGeneral(null);
    patch.mutate(
      { host, patch: body },
      {
        onSuccess: () => {
          toast.success(done, hostTitle(host));
          onClose();
        },
        onError: (err) => {
          const fields = err instanceof ApiError && err.status === 422 ? err.fieldErrors : {};
          const known = Object.fromEntries(Object.entries(fields).filter(([k]) => k.startsWith('price.')));
          if (Object.keys(known).length > 0) {
            setErrors(known);
            setGeneral('The price was not accepted; see the fields below.');
          } else {
            setGeneral(errorMessage(err));
          }
        },
      },
    );
  };

  const submit = () => {
    const problems: Record<string, string> = {};
    const parsed = parseAmountInput(amount);
    if ('problem' in parsed) problems['price.amount'] = parsed.problem;
    const cur = currency.trim().toUpperCase();
    if (!CURRENCY.test(cur)) problems['price.currency'] = 'Three capital letters, such as EUR or USD';
    setErrors(problems);
    if (Object.keys(problems).length > 0 || 'problem' in parsed) return;
    // Saving the price as it is would make the ISP's yours, and keep it
    // when the ISP's changes.
    const p = host.price;
    if (p && p.amount === parsed.amount && p.currency === cur && p.period === period) {
      onClose();
      return;
    }
    send({ price: { amount: parsed.amount, currency: cur, period } }, 'Price saved');
  };

  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={patch.isPending}
      title={`The price of ${hostTitle(host)}`}
      description="What you pay for this server. Your price wins over the ISP's in the cost card and the hosts table."
      onSubmit={submit}
      footer={
        <>
          {yours && (
            <Button
              variant="ghost"
              className="mr-auto"
              disabled={patch.isPending}
              onClick={() => send({ price: null }, host.providerPrice ? "Back to the ISP's price" : 'Price removed')}
            >
              {host.providerPrice ? "Use the ISP's price" : 'Remove your price'}
            </Button>
          )}
          <Button onClick={onClose} disabled={patch.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={patch.isPending}>
            Save
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {general && (
          <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            {general}
          </p>
        )}
        <p className="text-xs text-muted" data-testid="isp-price">
          {ispPriceText(host)}.
        </p>
        <div className="grid grid-cols-[1fr_5rem] gap-3">
          <Field id={`${id}-amount`} label="Amount" error={errors['price.amount']} help="Such as 39.90; at most 6 decimals.">
            <Input
              {...fieldAria(`${id}-amount`, errors['price.amount'], true)}
              inputMode="decimal"
              autoComplete="off"
              className="tabular"
              value={amount}
              onChange={(e) => setAmount(e.target.value)}
            />
          </Field>
          <Field id={`${id}-currency`} label="Currency" error={errors['price.currency']}>
            <Input
              {...fieldAria(`${id}-currency`, errors['price.currency'])}
              mono
              maxLength={3}
              autoComplete="off"
              spellCheck={false}
              value={currency}
              onChange={(e) => setCurrency(e.target.value.toUpperCase())}
            />
          </Field>
        </div>
        <Field id={`${id}-period`} label="Per" error={errors['price.period']} help="Hourly prices count 730 hours a month.">
          <Select
            {...fieldAria(`${id}-period`, errors['price.period'], true)}
            className="w-40"
            value={period}
            onChange={(e) => setPeriod(e.target.value === 'hour' ? 'hour' : 'month')}
          >
            <option value="month">month</option>
            <option value="hour">hour</option>
          </Select>
        </Field>
      </div>
    </Dialog>
  );
}
