// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

// AtTerminal has m take its standard input for a terminal, at which it may ask.
func (m *Main) AtTerminal() { m.terminal = func() bool { return true } }
