// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useCallback } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router';

/**
 * The namespace the lists show, in the URL (?namespace=): "" is all
 * namespaces. Changing it on a host's page goes back to the hosts list.
 */
export function useNamespace(): [string, (ns: string) => void] {
  const [params, setParams] = useSearchParams();
  const location = useLocation();
  const navigate = useNavigate();
  const ns = params.get('namespace') ?? '';
  const set = useCallback(
    (v: string) => {
      if (location.pathname.startsWith('/hosts/')) {
        void navigate(withNamespace('/', v));
        return;
      }
      setParams((p) => {
        const n = new URLSearchParams(p);
        if (v) n.set('namespace', v);
        else n.delete('namespace');
        // Another namespace is another list: from its first page.
        n.delete('page');
        return n;
      });
    },
    [location.pathname, navigate, setParams],
  );
  return [ns, set];
}

/** A path with the namespace parameter. */
export function withNamespace(path: string, ns: string): string {
  return ns ? `${path}?namespace=${encodeURIComponent(ns)}` : path;
}

/** The path of a host's page. */
export function hostPath(h: { namespace: string; name: string }): string {
  return `/hosts/${encodeURIComponent(h.namespace)}/${encodeURIComponent(h.name)}`;
}

let lastHostsSearch = '';

/** Remembers the hosts list's query, so "back to hosts" returns to the same view. */
export function rememberHostsSearch(search: string): void {
  lastHostsSearch = search;
}

export function hostsListPath(): string {
  return `/${lastHostsSearch}`;
}
