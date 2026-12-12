// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Navigate, useLocation } from 'react-router';

/** /hosts is the list too: go to / keeping the query. */
export function HostsRedirect() {
  const { search } = useLocation();
  return <Navigate to={`/${search}`} replace />;
}
