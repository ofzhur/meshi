// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { HostDetail } from '../../api/types';
import { createMockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

// db-01: inspected over SSH, with the DMI facts, the boot mode, a BMC
// and the disks' WWN, firmware and health.
const INSPECTED = '/hosts/default/robot-main-2345679';
// worker-07: the provider's catalog facts only.
const ROBOT = '/hosts/default/robot-main-2345678';

async function openHardware(path: string, title: string, change?: (h: HostDetail) => void) {
  const state = createMockState();
  if (change) {
    const h = state.hosts.find((x) => `/hosts/${x.namespace}/${x.name}` === path);
    if (!h) throw new Error(`no host ${path} in the fixtures`);
    change(h);
  }
  renderApp({ path, state });
  await screen.findByRole('heading', { level: 1, name: title });
  return screen.getByTestId('hardware-panel');
}

/** The value next to a label of the machine's facts. */
function fact(machine: HTMLElement, label: string): HTMLElement {
  const dt = within(machine).getByText(label, { selector: 'dt' });
  const dd = dt.nextElementSibling;
  if (!(dd instanceof HTMLElement)) throw new Error(`no value for ${label}`);
  return dd;
}

describe('the hardware panel', () => {
  it("shows what the firmware says of the machine, how it booted and its BMC", async () => {
    const hw = await openHardware(INSPECTED, 'db-01');
    const machine = within(hw).getByTestId('hardware-machine');
    expect(fact(machine, 'System')).toHaveTextContent('Example Systems EX-1U-W680');
    expect(fact(machine, 'Serial')).toHaveTextContent('EXAMPLE-SYS-01');
    expect(within(fact(machine, 'Serial')).getByRole('button', { name: /copy serial number of the system/i })).toBeInTheDocument();
    expect(fact(machine, 'UUID')).toHaveTextContent('f1e2d3c4-0000-1000-8000-000000000001');
    expect(fact(machine, 'Board')).toHaveTextContent('Example Boards W680M');
    expect(fact(machine, 'Board serial')).toHaveTextContent('EXAMPLE-BRD-01');
    expect(fact(machine, 'BIOS')).toHaveTextContent('American Megatrends Inc. 3601 (05/21/2024)');
    expect(fact(machine, 'Boot')).toHaveTextContent('UEFI');
    const bmc = fact(machine, 'BMC');
    expect(bmc).toHaveTextContent('IPMI');
    expect(bmc).toHaveTextContent('192.0.2.118');
    expect(bmc).toHaveTextContent('02:00:00:00:00:a1');
  });

  it("shows each disk's WWN, firmware revision and health", async () => {
    const hw = await openHardware(INSPECTED, 'db-01');
    const disks = within(hw).getByRole('table', { name: 'Disks' });
    for (const column of ['WWN', 'Firmware', 'Health']) {
      expect(within(disks).getByRole('columnheader', { name: column })).toBeInTheDocument();
    }
    const rows = within(disks).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(2);
    const [first, second] = rows;
    if (!first || !second) throw new Error('two disks expected');
    expect(first).toHaveTextContent('eui.0000000000000001');
    expect(first).toHaveTextContent('EX1A');
    const ok = within(first).getByTestId('disk-health');
    expect(ok).toHaveTextContent('ok');
    expect(ok).toHaveTextContent('smartctl: PASSED');
    const failed = within(second).getByTestId('disk-health');
    expect(failed).toHaveTextContent('failed');
    expect(failed).toHaveTextContent('NVMe critical warning 0x04: reliability');
    expect(within(failed).getByText('failed')).toHaveAttribute('title', 'NVMe critical warning 0x04: reliability');
  });

  it('leaves out the facts that are not known', async () => {
    const hw = await openHardware(INSPECTED, 'db-01', (h) => {
      if (!h.hardware?.dmi) throw new Error('no DMI facts in the fixture');
      // an inspection as another user than root: no serials, no UUID;
      // no BMC, no health: an inspection checks neither
      h.hardware.dmi = { ...h.hardware.dmi, systemSerial: '', systemUUID: '', boardSerial: '', boardVendor: '', boardProduct: '' };
      h.hardware.bmc = null;
      h.hardware.firmware = 'bios';
      h.hardware.disks = h.hardware.disks.map((d) => ({ ...d, health: '', healthMessage: '', firmwareRevision: '' }));
    });
    const machine = within(hw).getByTestId('hardware-machine');
    for (const label of ['Serial', 'UUID', 'Board', 'Board serial', 'BMC']) {
      expect(within(machine).queryByText(label, { selector: 'dt' })).not.toBeInTheDocument();
    }
    expect(fact(machine, 'System')).toHaveTextContent('Example Systems EX-1U-W680');
    expect(fact(machine, 'Boot')).toHaveTextContent('BIOS');
    const disks = within(hw).getByRole('table', { name: 'Disks' });
    expect(within(disks).getByRole('columnheader', { name: 'WWN' })).toBeInTheDocument();
    expect(within(disks).queryByRole('columnheader', { name: 'Firmware' })).not.toBeInTheDocument();
    expect(within(disks).queryByRole('columnheader', { name: 'Health' })).not.toBeInTheDocument();
    expect(within(hw).queryByTestId('disk-health')).not.toBeInTheDocument();
  });

  it("says when the BMC is missing or could not be told, and a disk's health unknown", async () => {
    const hw = await openHardware(INSPECTED, 'db-01', (h) => {
      if (!h.hardware) throw new Error('no hardware in the fixture');
      h.hardware.bmc = { present: 'no', mac: '', ipv4: '' };
      h.hardware.disks = h.hardware.disks.map((d, i) =>
        i === 1 ? { ...d, health: 'unknown', healthMessage: 'the login user is not root' } : d,
      );
    });
    expect(within(hw).getByTestId('hardware-bmc')).toHaveTextContent('none');
    const health = within(hw).getAllByTestId('disk-health');
    expect(health[1]).toHaveTextContent('unknown');
    expect(health[1]).toHaveTextContent('the login user is not root');
  });

  it("shows no machine facts for the provider's", async () => {
    const hw = await openHardware(ROBOT, 'worker-07');
    expect(within(hw).queryByTestId('hardware-machine')).not.toBeInTheDocument();
    const disks = within(hw).getByRole('table', { name: 'Disks' });
    for (const column of ['WWN', 'Firmware', 'Health']) {
      expect(within(disks).queryByRole('columnheader', { name: column })).not.toBeInTheDocument();
    }
  });
});
